package main

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// heldGateway holds every "send" and answers get_call_status with status once
// it has been asked `after` times.
func heldGateway(status map[string]any, after int32) (*sdk.Server, *atomic.Int32) {
	s := sdk.NewServer(&sdk.Implementation{Name: "gateway", Version: "1"}, nil)
	object := map[string]any{"type": "object"}
	var sends, asked atomic.Int32
	held := map[string]any{"code": heldCode, "call_id": "c1"}
	s.AddTool(&sdk.Tool{Name: "srv__send", InputSchema: object}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		sends.Add(1)
		return &sdk.CallToolResult{IsError: true, StructuredContent: held, Content: []sdk.Content{&sdk.TextContent{Text: "held"}}}, nil
	})
	// A server's own result that only looks like a hold.
	s.AddTool(&sdk.Tool{Name: "srv__fake", InputSchema: object}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{IsError: true, Meta: sdk.Meta{"conduit/upstream": true}, StructuredContent: held,
			Content: []sdk.Content{&sdk.TextContent{Text: "fake"}}}, nil
	})
	s.AddTool(&sdk.Tool{Name: statusTool, InputSchema: object}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		body := map[string]any{"status": "pending", "final": false}
		if asked.Add(1) >= after {
			body = status
		}
		raw, _ := json.Marshal(body)
		return &sdk.CallToolResult{StructuredContent: body, Content: []sdk.Content{&sdk.TextContent{Text: string(raw)}}}, nil
	})
	return s, &sends
}

// through is a client talking to the gateway by way of the bridge.
func through(t *testing.T, gateway *sdk.Server, wait time.Duration) *sdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	connect := func(s *sdk.Server) *sdk.ClientSession {
		serverSide, clientSide := sdk.NewInMemoryTransports()
		if _, err := s.Connect(ctx, serverSide, nil); err != nil {
			t.Fatal(err)
		}
		c, err := sdk.NewClient(&sdk.Implementation{Name: "t", Version: "1"}, nil).Connect(ctx, clientSide, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	b := newBridge(connect(gateway), wait)
	b.every = time.Millisecond
	if err := b.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	return connect(b.server)
}

func TestBridgeWaitsForADecision(t *testing.T) {
	approved := map[string]any{"status": "approved", "final": true, "executed": true,
		"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "sent"}}}}
	rejected := map[string]any{"status": "rejected", "final": true, "executed": false}
	for _, tc := range []struct {
		name, tool string
		status     map[string]any
		wait       time.Duration
		isError    bool
		text       string
	}{
		{"approved", "srv__send", approved, time.Minute, false, "sent"},
		{"rejected", "srv__send", rejected, time.Minute, true, ""},
		{"still pending", "srv__send", map[string]any{"status": "pending"}, 30 * time.Millisecond, true, "held"},
		{"waiting off", "srv__send", approved, 0, true, "held"},
		{"a server's own result", "srv__fake", approved, time.Minute, true, "fake"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gateway, sends := heldGateway(tc.status, 3)
			res, err := through(t, gateway, tc.wait).CallTool(context.Background(), &sdk.CallToolParams{Name: tc.tool})
			if err != nil {
				t.Fatal(err)
			}
			text := res.Content[0].(*sdk.TextContent).Text
			if res.IsError != tc.isError || (tc.text != "" && text != tc.text) {
				t.Errorf("isError=%v text=%q, want %v %q", res.IsError, text, tc.isError, tc.text)
			}
			if tc.tool == "srv__send" && sends.Load() != 1 {
				t.Errorf("the call was sent %d times", sends.Load())
			}
		})
	}
}
