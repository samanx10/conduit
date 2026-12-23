package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestIDKeptOrMade(t *testing.T) {
	var seen string
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = RequestIDFrom(r.Context())
	}))
	for _, tc := range []struct{ sent, want string }{
		{"abc-123", "abc-123"},
		{"6f1c2e1a-4bde-4d38-9a43-9d4f1c3b8e10", "6f1c2e1a-4bde-4d38-9a43-9d4f1c3b8e10"},
		{"", ""},
		{"has space", ""},
		{"<script>", ""},
		{strings.Repeat("a", 129), ""},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		if tc.sent != "" {
			req.Header.Set(RequestIDHeader, tc.sent)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		got := rec.Header().Get(RequestIDHeader)
		if got != seen {
			t.Fatalf("sent %q: header %q but handler saw %q", tc.sent, got, seen)
		}
		if tc.want != "" && got != tc.want {
			t.Fatalf("sent %q: got %q", tc.sent, got)
		}
		if tc.want == "" && (len(got) != 32 || got == tc.sent) {
			t.Fatalf("sent %q: want a fresh id, got %q", tc.sent, got)
		}
	}
}

func TestLogLinesCarryTheRequestsNotes(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(NewLogHandler(slog.NewJSONHandler(&buf, nil)))
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Annotate(r.Context(), slog.String("tenant", "acme"), slog.String("agent", ""))
		log.InfoContext(r.Context(), "one")
		Annotate(r.Context(), slog.String("tenant", "acme2"), slog.String("trace_id", "t1"))
		log.InfoContext(r.Context(), "two")
		log.Info("no context")
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set(RequestIDHeader, "rid-1")
	h.ServeHTTP(httptest.NewRecorder(), req)

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines: %q", lines)
	}
	var one, two, three map[string]any
	for i, dst := range []*map[string]any{&one, &two, &three} {
		if err := json.Unmarshal([]byte(lines[i]), dst); err != nil {
			t.Fatal(err)
		}
	}
	if one["request_id"] != "rid-1" || one["tenant"] != "acme" || one["agent"] != nil {
		t.Fatalf("first line: %v", one)
	}
	if two["tenant"] != "acme2" || two["trace_id"] != "t1" {
		t.Fatalf("second line: %v", two)
	}
	if _, ok := three["request_id"]; ok {
		t.Fatalf("a line without a context got notes: %v", three)
	}
	// Outside a request, annotating is a no-op, not a panic.
	Annotate(context.Background(), slog.String("tenant", "x"))
}

func TestRecoverAnswers500WithTheRequestID(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(NewLogHandler(slog.NewJSONHandler(&buf, nil)))
	before := Panics.Value("http")
	h := RequestID(Recover(log, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	})))
	req := httptest.NewRequest("GET", "/v1/x", nil)
	req.Header.Set(RequestIDHeader, "rid-panic")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["request_id"] != "rid-panic" || body["detail"] == "" {
		t.Fatalf("body %q (%v)", rec.Body.String(), err)
	}
	if strings.Contains(rec.Body.String(), "boom") {
		t.Fatal("the panic value reached the caller")
	}
	if !strings.Contains(buf.String(), `"panic":"boom"`) || !strings.Contains(buf.String(), `"request_id":"rid-panic"`) {
		t.Fatalf("log: %s", buf.String())
	}
	if Panics.Value("http") != before+1 {
		t.Fatal("panic not counted")
	}

	// After the response started, the status stands and nothing is appended.
	late := Recover(log, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("partial"))
		panic("late")
	}))
	rec = httptest.NewRecorder()
	late.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusAccepted || rec.Body.String() != "partial" {
		t.Fatalf("late panic: %d %q", rec.Code, rec.Body.String())
	}

	// http.ErrAbortHandler is passed on: it is how a handler aborts on purpose.
	abort := Recover(log, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	func() {
		defer func() {
			if v := recover(); v != http.ErrAbortHandler {
				t.Fatalf("recovered %v", v)
			}
		}()
		abort.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	}()
}

func TestMetricsText(t *testing.T) {
	c := newCounter("test_things_total", "Things.", "kind")
	c.Inc("a")
	c.Add(2, "b\"q")
	c.Inc("wrong", "arity") // dropped
	h := newHistogram("test_seconds", "Latency.", []float64{0.1, 1}, "stage")
	h.Observe(0.0625, "x")
	h.Observe(0.5, "x")
	h.Observe(1, "x") // le is inclusive
	h.Observe(3, "x")

	var buf bytes.Buffer
	if err := WriteMetrics(&buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"# TYPE test_things_total counter\n",
		`test_things_total{kind="a"} 1` + "\n",
		`test_things_total{kind="b\"q"} 2` + "\n",
		"# TYPE test_seconds histogram\n",
		`test_seconds_bucket{stage="x",le="0.1"} 1` + "\n",
		`test_seconds_bucket{stage="x",le="1"} 3` + "\n",
		`test_seconds_bucket{stage="x",le="+Inf"} 4` + "\n",
		`test_seconds_sum{stage="x"} 4.5625` + "\n",
		`test_seconds_count{stage="x"} 4` + "\n",
		"# TYPE conduit_tool_calls_total counter\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "wrong") {
		t.Error("a sample with the wrong number of labels was kept")
	}

	rec := httptest.NewRecorder()
	MetricsHandler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain; version=0.0.4") {
		t.Fatalf("content type %q", ct)
	}
}
