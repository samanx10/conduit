package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTarget(t *testing.T) {
	cases := []struct{ addr, path, want string }{
		{"", "/readyz", "http://127.0.0.1:8080/readyz"},
		{":8001", "/readyz", "http://127.0.0.1:8001/readyz"},
		{"0.0.0.0:9000", "livez", "http://127.0.0.1:9000/livez"},
		{"not an addr", "/readyz", "http://127.0.0.1:8080/readyz"},
	}
	for _, c := range cases {
		if got := target(c.addr, c.path); got != c.want {
			t.Errorf("target(%q, %q) = %q, want %q", c.addr, c.path, got, c.want)
		}
	}
}

func TestProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	if err := probe(srv.URL + "/readyz"); err != nil {
		t.Fatalf("ready: %v", err)
	}
	if err := probe(srv.URL + "/down"); err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("down: got %v, want a 503 error", err)
	}
}
