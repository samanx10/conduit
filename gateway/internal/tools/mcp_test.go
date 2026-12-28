package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFitKeepsAReadableResult(t *testing.T) {
	block := func(m map[string]string) json.RawMessage { b, _ := json.Marshal(m); return b }
	big := &MCPResult{IsError: true, StructuredContent: json.RawMessage(`{"a":1}`), Content: []json.RawMessage{
		block(map[string]string{"type": "text", "text": "first"}),
		block(map[string]string{"type": "image", "data": strings.Repeat("A", 5000), "mimeType": "image/png"}),
		block(map[string]string{"type": "text", "text": strings.Repeat("é\"<", 2000)}),
	}}
	for _, limit := range []int{200, 1000, 4000} {
		out := big.Fit(limit)
		b, err := json.Marshal(out)
		if err != nil || len(b) > limit {
			t.Fatalf("limit %d: %d bytes, %v", limit, len(b), err)
		}
		if s := string(b); !out.IsError || !strings.Contains(s, "first") || !strings.Contains(s, "cut:") || strings.Contains(s, "\ufffd") {
			t.Fatalf("limit %d: %s", limit, s)
		}
	}
	if small := big.Fit(1 << 20); small != big {
		t.Fatal("a result that fits was changed")
	}
}
