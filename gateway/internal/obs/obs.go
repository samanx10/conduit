// Package obs is what an operator needs from the gateway at 3 a.m.: a
// request id on every response and every log line of that request, the
// tenant, agent and trace a line belongs to, panics turned into a 500 (and an
// audit row, see pipeline.Run) instead of a dropped connection, and the
// Prometheus metrics in metrics.go.
//
// It has no dependencies beyond the standard library so every package can
// use it.
package obs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"slices"
	"sync"
)

// RequestIDHeader is read from the caller (the web app sends one per API
// call, lib/api.ts) and always written back, so a support request that
// quotes it finds the gateway's log lines.
const RequestIDHeader = "X-Request-Id"

// An id the caller sent is kept only if it is short and plain: it goes into
// logs and a response header as is.
var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._:\-]{1,128}$`)

// NewRequestID is 16 random bytes in hex.
func NewRequestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Notes are the attributes every log line of one request carries: its
// request id, then whatever later middleware learns (tenant, agent, trace).
// One request's handlers share them, so a line logged after the tenant is
// known has it, and so does the request's own summary line at the end.
type Notes struct {
	mu    sync.Mutex
	attrs []slog.Attr
}

// Add sets attributes, replacing one of the same key. Empty strings are
// skipped, so callers need not check.
func (n *Notes) Add(attrs ...slog.Attr) {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, a := range attrs {
		if a.Value.Kind() == slog.KindString && a.Value.String() == "" {
			continue
		}
		if i := slices.IndexFunc(n.attrs, func(b slog.Attr) bool { return b.Key == a.Key }); i >= 0 {
			n.attrs[i] = a
			continue
		}
		n.attrs = append(n.attrs, a)
	}
}

func (n *Notes) snapshot() []slog.Attr {
	if n == nil {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.attrs)
}

// RequestID is the request's id, or "".
func (n *Notes) RequestID() string {
	for _, a := range n.snapshot() {
		if a.Key == "request_id" {
			return a.Value.String()
		}
	}
	return ""
}

type notesKey struct{}

// From returns the request's notes, nil outside a request.
func From(ctx context.Context) *Notes {
	n, _ := ctx.Value(notesKey{}).(*Notes)
	return n
}

// Attach puts notes on a context that did not come from the request (the MCP
// SDK hands tool calls a context of its own).
func Attach(ctx context.Context, n *Notes) context.Context {
	if n == nil {
		return ctx
	}
	return context.WithValue(ctx, notesKey{}, n)
}

// Annotate adds attributes to the request's notes; outside a request it does
// nothing.
func Annotate(ctx context.Context, attrs ...slog.Attr) { From(ctx).Add(attrs...) }

// RequestIDFrom is the id of the request ctx belongs to, or "".
func RequestIDFrom(ctx context.Context) string { return From(ctx).RequestID() }

// RequestID gives every request an id (the caller's, if it sent a plain one)
// and echoes it in the response.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(RequestIDHeader)
		if !validRequestID.MatchString(id) {
			id = NewRequestID()
		}
		w.Header().Set(RequestIDHeader, id)
		n := &Notes{attrs: []slog.Attr{slog.String("request_id", id)}}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), notesKey{}, n)))
	})
}

// LogHandler adds a request's notes to every record logged with its context
// (log.InfoContext and friends; the plain log.Info has no context to read).
type LogHandler struct{ inner slog.Handler }

func NewLogHandler(inner slog.Handler) *LogHandler { return &LogHandler{inner: inner} }

func (h *LogHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.inner.Enabled(ctx, l) }

func (h *LogHandler) Handle(ctx context.Context, r slog.Record) error {
	if attrs := From(ctx).snapshot(); len(attrs) > 0 {
		r = r.Clone()
		r.AddAttrs(attrs...)
	}
	return h.inner.Handle(ctx, r)
}

func (h *LogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &LogHandler{inner: h.inner.WithAttrs(attrs)}
}

func (h *LogHandler) WithGroup(name string) slog.Handler {
	return &LogHandler{inner: h.inner.WithGroup(name)}
}

// Recover turns a handler's panic into a 500 with the request id, logs it
// with its stack and counts it. If the handler had already started its
// response, the status can't change: the response is cut short, and the log
// line says so. http.ErrAbortHandler is the standard library's way to abort
// a response on purpose and is passed on.
func Recover(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tw := &trackingWriter{ResponseWriter: w}
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(v)
			}
			Panics.Inc("http")
			log.ErrorContext(r.Context(), "panic serving request",
				"panic", fmt.Sprint(v), "method", r.Method, "path", r.URL.Path,
				"response_started", tw.wrote, "stack", string(debug.Stack()))
			if tw.wrote {
				return
			}
			body, _ := json.Marshal(map[string]string{
				"detail":     "Something went wrong on our side. Try again; if it keeps happening, quote the request id.",
				"request_id": RequestIDFrom(r.Context()),
			})
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write(append(body, '\n'))
		}()
		next.ServeHTTP(tw, r)
	})
}

// trackingWriter notes whether the response has started.
type trackingWriter struct {
	http.ResponseWriter
	wrote bool
}

func (t *trackingWriter) WriteHeader(code int) {
	t.wrote = true
	t.ResponseWriter.WriteHeader(code)
}

func (t *trackingWriter) Write(b []byte) (int, error) {
	t.wrote = true
	return t.ResponseWriter.Write(b)
}

func (t *trackingWriter) Flush() {
	t.wrote = true
	_ = http.NewResponseController(t.ResponseWriter).Flush()
}

// Unwrap lets http.ResponseController reach the connection (per-route deadlines).
func (t *trackingWriter) Unwrap() http.ResponseWriter { return t.ResponseWriter }
