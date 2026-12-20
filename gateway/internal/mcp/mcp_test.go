package mcp_test

import (
	"net/http"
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
