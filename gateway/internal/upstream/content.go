package upstream

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samanx10/conduit/gateway/internal/tools"
)

// allowedContent are the block types an agent may get (MCP 2025-11-25).
var allowedContent = map[string]bool{"text": true, "image": true, "audio": true, "resource": true, "resource_link": true}

// convert makes a server's answer safe to pass on: no _meta anywhere (a
// server must not be able to write conduit/* keys), known block types only,
// and at most maxResult bytes.
func convert(res *sdk.CallToolResult) (*tools.MCPResult, error) {
	if res.NeedsInput() {
		return nil, errors.New("the tool asks for more input, which Conduit doesn't support")
	}
	out := &tools.MCPResult{Content: []json.RawMessage{}, IsError: res.IsError}
	size := 0
	for _, block := range res.Content {
		raw, err := json.Marshal(block)
		if err != nil {
			return nil, fmt.Errorf("content: %w", err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("content: %w", err)
		}
		delete(m, "_meta")
		if inner, ok := m["resource"].(map[string]any); ok {
			delete(inner, "_meta")
		}
		if typ, _ := m["type"].(string); !allowedContent[typ] {
			m = map[string]any{"type": "text", "text": fmt.Sprintf("[a %q block was left out: Conduit doesn't pass that type on]", clip(cleanText(typ), 40))}
		}
		raw, err = json.Marshal(noNUL(m))
		if err != nil {
			return nil, err
		}
		size += len(raw)
		out.Content = append(out.Content, raw)
	}
	if res.StructuredContent != nil {
		raw, err := json.Marshal(noNUL(res.StructuredContent))
		if err != nil {
			return nil, fmt.Errorf("structured content: %w", err)
		}
		size += len(raw)
		out.StructuredContent = raw
	}
	if size > maxResult {
		return nil, fmt.Errorf("the result is %d bytes; Conduit passes on at most %d", size, maxResult)
	}
	return out, nil
}

// noNUL drops U+0000 from every string: Postgres can't store it in jsonb, and
// an approved call's result has to be recorded.
func noNUL(v any) any {
	switch v := v.(type) {
	case string:
		return strings.ReplaceAll(v, "\x00", "")
	case []any:
		for i := range v {
			v[i] = noNUL(v[i])
		}
	case map[string]any:
		for k, item := range v {
			delete(v, k)
			v[strings.ReplaceAll(k, "\x00", "")] = noNUL(item)
		}
	}
	return v
}

// cleanText removes what a person can't see in a server's text: control
// characters, and the format characters (bidirectional overrides, zero-width
// and tag characters) that make it read differently to them than to a model.
func cleanText(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar:
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "")))
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
