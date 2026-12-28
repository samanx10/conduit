package tools

import (
	"encoding/json"
	"strings"
)

// MCPResult is what a tool on an MCP server answered: passed to the agent as
// it is, rather than wrapped as a built-in tool's result (contract K-3). The
// upstream client has already removed every _meta from it.
type MCPResult struct {
	Content           []json.RawMessage `json:"content"`
	StructuredContent json.RawMessage   `json:"structuredContent,omitempty"`
	// IsError: the tool ran and says it failed.
	IsError bool `json:"isError,omitempty"`
}

// UpstreamToolError is the audit error of a call whose tool answered isError.
const UpstreamToolError = "UPSTREAM_TOOL_ERROR"

const cutNote = "\n[cut: the full result was too large to keep]"

// Fit returns r in at most max bytes of JSON, still readable: structured
// content and media go first, then text is cut, with a note saying so.
func (r *MCPResult) Fit(max int) *MCPResult {
	size := func(v any) int { b, _ := json.Marshal(v); return len(b) }
	if size(r) <= max {
		return r
	}
	out := &MCPResult{Content: []json.RawMessage{}, IsError: r.IsError}
	note, _ := json.Marshal(map[string]string{"type": "text", "text": cutNote[1:]})
	left := max - size(out) - len(note) - 2
	for _, block := range r.Content {
		var text struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(block, &text) != nil || text.Type != "text" {
			continue
		}
		if len(block)+1 <= left {
			out.Content = append(out.Content, block)
			left -= len(block) + 1
			continue
		}
		// Escaping can grow text up to six times, so shrink until it fits.
		for keep := min(len(text.Text), left); keep > 0; keep /= 2 {
			cut, _ := json.Marshal(map[string]string{"type": "text", "text": strings.ToValidUTF8(text.Text[:keep], "")})
			if len(cut)+1 <= left {
				out.Content = append(out.Content, cut)
				break
			}
		}
		break
	}
	out.Content = append(out.Content, note)
	return out
}

// CodedError is a tool failure the agent may be told apart from any other
// (contract K-4). Its Error text is for the log and the audit row only.
type CodedError interface {
	error
	// ToolCode is what the agent sees, with the fixed sentence CodeDetails has.
	ToolCode() string
	// MayHaveRun is true when the tool may have acted. Such a call is never
	// repeated, and an approved one ends as execution_unknown.
	MayHaveRun() bool
}

// Codes of failed calls to MCP servers.
const (
	CodeRunnerOffline       = "RUNNER_OFFLINE"
	CodeUpstreamUnavailable = "UPSTREAM_UNAVAILABLE"
	CodeUpstreamAuth        = "UPSTREAM_AUTH"
	CodeUpstreamTimeout     = "UPSTREAM_TIMEOUT"
	CodeUpstreamProtocol    = "UPSTREAM_PROTOCOL"
)

// CodeDetails is what each code means, in words for the agent.
var CodeDetails = map[string]string{
	CodeRunnerOffline:       "the machine hosting this tool is offline; the tool did not run",
	CodeUpstreamUnavailable: "the server behind this tool can't be reached right now; the tool did not run",
	CodeUpstreamAuth:        "the server behind this tool refused Conduit's credential; the tool did not run. A workspace admin has to fix it",
	CodeUpstreamTimeout:     "the server behind this tool didn't answer in time; the tool may have run, so check before calling it again",
	CodeUpstreamProtocol:    "the server behind this tool sent an answer Conduit can't use",
}
