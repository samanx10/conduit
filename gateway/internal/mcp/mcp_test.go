package mcp_test

import (
	"net/http"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samanx10/conduit/gateway/internal/mcp"
)

func TestTraceID(t *testing.T) {
	tp := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	h := http.Header{}
	h.Set("traceparent", tp)
	cases := []struct {
		name   string
		meta   sdk.Meta
		header http.Header
		want   string
	}{
		{"meta trace_id", sdk.Meta{"trace_id": "run-42:step-3"}, nil, "run-42:step-3"},
		{"meta traceparent", sdk.Meta{"traceparent": tp}, nil, "4bf92f3577b34da6a3ce929d0e0e4736"},
		{"header traceparent", nil, h, "4bf92f3577b34da6a3ce929d0e0e4736"},
		{"trace_id wins", sdk.Meta{"trace_id": "mine"}, h, "mine"},
		{"junk dropped", sdk.Meta{"trace_id": "<script>alert(1)</script>"}, nil, ""},
		{"non-string dropped", sdk.Meta{"trace_id": 42}, nil, ""},
		{"bad traceparent", sdk.Meta{"traceparent": "00-xyz"}, nil, ""},
		{"nothing", nil, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mcp.TraceID(tc.meta, tc.header); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

// The caller's _meta (contract K3) is kept only when it fits: an http(s)
// trace URL, a caller object of short strings, a printable key.
func TestCallerMeta(t *testing.T) {
	long := strings.Repeat("a", 2050)
	cases := []struct {
		name             string
		meta             sdk.Meta
		url, caller, key string
	}{
		{"all good", sdk.Meta{"trace_url": "https://tb.example/runs/1?x=1", "idempotency_key": "run-1:step-2",
			"caller": map[string]any{"product": "tracebase", "agent": "it", "version": "v2", "other": "x"}},
			"https://tb.example/runs/1?x=1", `{"agent":"it","product":"tracebase","version":"v2"}`, "run-1:step-2"},
		{"javascript url", sdk.Meta{"trace_url": "javascript:alert(1)"}, "", "", ""},
		{"no host", sdk.Meta{"trace_url": "https:///x"}, "", "", ""},
		{"credentials in url", sdk.Meta{"trace_url": "https://u:p@tb.example/x"}, "", "", ""},
		{"too long", sdk.Meta{"trace_url": "https://tb.example/" + long}, "", "", ""},
		{"caller not an object", sdk.Meta{"caller": "tracebase"}, "", "", ""},
		{"caller newline", sdk.Meta{"caller": map[string]any{"product": "a\nb"}}, "", "", ""},
		{"key with space", sdk.Meta{"idempotency_key": "a b"}, "", "", ""},
		{"key too long", sdk.Meta{"idempotency_key": strings.Repeat("k", 201)}, "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, c, k := mcp.CallerMeta(tc.meta)
			if u != tc.url || string(c) != tc.caller || k != tc.key {
				t.Fatalf("got %q %s %q", u, c, k)
			}
		})
	}
}
