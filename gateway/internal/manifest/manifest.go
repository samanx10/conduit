// Package manifest is config as code (Phase 10, ADR-011): a workspace's MCP
// servers, agents and approval policies as one JSON manifest, which the CLI makes from
// conduit.yaml.
//
// Decode checks a manifest strictly (unknown fields are errors, every problem
// is reported with its JSON path) and puts it in canonical form, with the
// dashboard's own rules. Compute plans it against the workspace: what would
// be created, updated, adopted from the dashboard, left alone or, with
// prune, removed. Apply makes the plan in one transaction through the same
// store and approvals code the dashboard's routes call, so the admin log and
// every side effect match. Export writes a workspace as a manifest.
//
// The server never parses YAML. Resources a file manages carry a marker
// (store.Marker); edits in the dashboard stay allowed and show as drift.
package manifest

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// Limits of one manifest (the CLI's file has the same).
const (
	MaxBytes    = 1 << 20
	MaxAgents   = 100
	MaxPolicies = 500
	// Version is the only manifest version there is.
	Version = 1
)

// Rules are what a manifest is checked against: the dashboard routes' own
// cleaners and presets, passed in by the server so a file and the dashboard
// can never disagree about what is valid, and the workspace's tools.
type Rules struct {
	// CleanText trims a name or description and refuses what the dashboard
	// refuses; CleanGroups and CleanTools likewise (routes_agents.go).
	CleanText   func(v string, maxLen int, what string) (string, error)
	CleanGroups func([]string) ([]string, error)
	CleanTools  func([]string) ([]string, error)
	// Preset is a preset's tools, false for no such preset.
	Preset func(slug string) ([]string, bool)
	// Tools is every tool the gateway knows, by name.
	Tools map[string]Tool
	// MaxAgents caps a workspace's active agents (0: no cap); MCPKeyTTL is
	// how long an MCP key lasts when mcp_key.days is not set.
	MaxAgents int
	MCPKeyTTL time.Duration
	// Servers checks the file's MCP servers; nil when they are switched off.
	Servers *ServerRules
}

// Tool is what a manifest may do with a tool.
type Tool struct {
	// System tools every agent has: they can't be granted or have a policy.
	System bool
	// Policy is true when the tool is implemented and enabled, so a policy
	// for it means something (the dashboard's PUT /v1/policies checks the same).
	Policy bool
}

// Desired is a decoded, checked manifest in canonical form.
type Desired struct {
	Source   *store.Source
	Servers  []ServerWant // by key
	Agents   []AgentWant  // by key
	Policies []PolicyWant // by key (policyKey)
}

// AgentWant is one agent the file wants.
type AgentWant struct {
	Key  string
	Spec store.AgentSpec
	// Preset filled the grants (recorded on agent.create, like the dashboard).
	Preset string
	// SamplePeople and MCPKey only apply when the agent is created.
	SamplePeople bool
	MCPKey       *MCPKeyWant
	// Adopt is the id of the dashboard agent this key takes over, for when
	// several share its name. It only picks the agent to match: it is not
	// part of the spec, so it never shows as drift or changes the agent.
	Adopt string
}

// MCPKeyWant is mcp_key: also mint an MCP key when the agent is created.
type MCPKeyWant struct {
	Days *int   `json:"days,omitempty"`
	Name string `json:"name,omitempty"`
}

// PolicyWant is one approval policy the file wants. Path is where it is in
// the manifest (policies[3]), for errors that need the workspace to find.
type PolicyWant struct {
	Spec approvals.PolicySpec
	Path string
}

// Key is the policy's key in plans and markers: the tool for every agent,
// tool@agent for one.
func (w PolicyWant) Key() string { return policyKey(w.Spec.Tool, w.Spec.Agent) }

func policyKey(tool string, agent *string) string {
	if agent == nil {
		return tool
	}
	return tool + "@" + *agent
}

// Problem is one thing wrong, as the API returns it.
type Problem struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Path   string `json:"path"`
}

// Error is a refusal: Status, a code a client can branch on, a sentence a
// person can act on and the JSON path it is about. A manifest that fails
// validation has every problem in Errors; plan_stale carries the fresh Plan.
type Error struct {
	Status int
	Problem
	Errors []Problem
	Plan   *Plan
}

func (e *Error) Error() string { return e.Code + ": " + e.Detail }

// Body is the error as JSON: {"code", "detail", "path"} plus "errors" or
// "plan" when there are any.
func (e *Error) Body() map[string]any {
	out := map[string]any{"code": e.Code, "detail": e.Detail, "path": e.Path}
	if len(e.Errors) > 0 {
		out["errors"] = e.Errors
	}
	if e.Plan != nil {
		out["plan"] = e.Plan
	}
	return out
}

// invalid is the 400 for a manifest with problems: the first one leads.
// more counts problems found but not listed; a last item says how many.
func invalid(problems []Problem, more int) *Error {
	detail := problems[0].Detail
	if n := len(problems) + more; n > 1 {
		detail = fmt.Sprintf("The manifest has %d problems. The first: %s", n, detail)
	}
	if more > 0 {
		problems = append(slices.Clip(problems), Problem{Code: "too_many_problems", Path: "",
			Detail: fmt.Sprintf("%d more problems are not listed. Fix these, then check again.", more)})
	}
	return &Error{Status: http.StatusBadRequest, Errors: problems,
		Problem: Problem{Code: "invalid_manifest", Detail: detail, Path: problems[0].Path}}
}

func refuse(status int, code, path, detail string) *Error {
	return &Error{Status: status, Problem: Problem{Code: code, Detail: detail, Path: path}}
}

// quoteList is a, b and c for a sentence.
func quoteList(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}
