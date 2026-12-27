package main

// The CLI end to end, in process, against a fake gateway that keeps state:
// plan, apply (If-Match, prune, credentials, roles) and export behave like
// the real routes closely enough to run the whole flow, including an export
// that applies as no changes. docs/CONFIG-AS-CODE.md lists the real-gateway
// run.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeCall struct {
	Method, Path, Query, IfMatch string
	Body                         map[string]any
}

type fakeAgent struct {
	// ID is only for export's adopt, as the gateway writes it.
	ID          string   `json:"-"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Grants      []string `json:"grants"`
	Groups      []string `json:"groups"`
}

type fakePolicy struct {
	Tool            string  `json:"tool"`
	Agent           *string `json:"agent,omitempty"`
	Mode            string  `json:"mode"`
	TTLSeconds      *int    `json:"ttl_seconds,omitempty"`
	RequireDistinct bool    `json:"require_distinct_from_creator,omitempty"`
}

// fakeGateway is a stand-in for the config routes, with real state.
type fakeGateway struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	agents   map[string]fakeAgent
	policies map[string]fakePolicy
	calls    []fakeCall
	// beforeApply runs once at the start of the next apply (a dashboard edit
	// between plan and apply).
	beforeApply func(*fakeGateway)
	// exportExtra adds a field the CLI doesn't know to the export.
	exportExtra bool
}

var fakePresets = map[string][]string{"support-triage": {"get_passage", "lookup_user", "search_documents"}}

func newFakeGateway(t *testing.T) *fakeGateway {
	f := &fakeGateway{t: t, agents: map[string]fakeAgent{}, policies: map[string]fakePolicy{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGateway) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := fakeCall{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, IfMatch: r.Header.Get("If-Match")}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &call.Body)
	f.calls = append(f.calls, call)

	role := map[string]string{"Bearer admin-key": "admin", "Bearer read-key": "demo"}[r.Header.Get("Authorization")]
	w.Header().Set("X-Request-Id", "req-1")
	if role == "" {
		writeTestJSON(w, 401, map[string]any{"detail": "Invalid API key"})
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /me":
		writeTestJSON(w, 200, map[string]any{"tenant": "acme", "role": role, "kind": "api_key"})
	case "POST /v1/config/plan":
		plan, _, status, body := f.plan(raw, r.URL.Query().Get("prune") == "true")
		if status != 200 {
			writeTestJSON(w, status, body)
			return
		}
		writeTestJSON(w, 200, plan)
	case "POST /v1/config/apply":
		if role != "admin" {
			writeTestJSON(w, 403, map[string]any{"detail": "You need the admin role to do this.", "code": "FORBIDDEN_ROLE"})
			return
		}
		if f.beforeApply != nil {
			f.beforeApply(f)
			f.beforeApply = nil
		}
		f.apply(w, raw, r.URL.Query().Get("prune") == "true", strings.Trim(call.IfMatch, `"`))
	case "GET /v1/config/export":
		writeTestJSON(w, 200, f.export())
	default:
		writeTestJSON(w, 404, map[string]any{"detail": "Not found"})
	}
}

func writeTestJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type fakeManifest struct {
	Version int `json:"version"`
	Agents  map[string]struct {
		Name        *string   `json:"name"`
		Description string    `json:"description"`
		Grants      *[]string `json:"grants"`
		Preset      string    `json:"preset"`
		Groups      []string  `json:"groups"`
		MCPKey      any       `json:"mcp_key"`
	} `json:"agents"`
	Policies []fakePolicy `json:"policies"`
}

type fakeStep struct {
	change map[string]any
	agent  *fakeAgent
	policy *fakePolicy
	mcpKey bool
}

// plan diffs the manifest against the state: create, update, noop, delete.
func (f *fakeGateway) plan(raw []byte, prune bool) (map[string]any, []fakeStep, int, map[string]any) {
	var m fakeManifest
	if err := json.Unmarshal(raw, &m); err != nil || m.Version != 1 {
		return nil, nil, 400, map[string]any{"code": "invalid_json", "detail": "The body must be one JSON object (the manifest).", "path": ""}
	}
	var steps []fakeStep
	for _, key := range sortedKeys(m.Agents) {
		a := m.Agents[key]
		want := fakeAgent{Name: key, Description: a.Description, Groups: append([]string{}, a.Groups...)}
		if a.Name != nil {
			want.Name = *a.Name
		}
		if a.Grants != nil {
			want.Grants = append([]string{}, *a.Grants...)
		} else {
			want.Grants = append([]string{}, fakePresets[a.Preset]...)
		}
		for i, g := range want.Grants {
			if g == "serch_documents" {
				return nil, nil, 400, map[string]any{"code": "invalid_manifest", "detail": `No tool named "serch_documents".`, "path": "agents." + key + ".grants[" + strconv.Itoa(i) + "]",
					"errors": []map[string]any{{"code": "unknown_tool", "detail": `No tool named "serch_documents".`, "path": "agents." + key + ".grants[" + strconv.Itoa(i) + "]"}}}
			}
		}
		sort.Strings(want.Grants)
		sort.Strings(want.Groups)
		cur, ok := f.agents[key]
		ch := map[string]any{"kind": "agent", "key": key, "fields": []any{}, "notes": []any{}}
		switch {
		case !ok:
			ch["action"] = "create"
			ch["fields"] = []any{map[string]any{"field": "grants", "from": nil, "to": want.Grants}}
		case !sameJSON(cur, want):
			ch["action"] = "update"
			ch["fields"] = []any{map[string]any{"field": "grants", "from": cur.Grants, "to": want.Grants}}
		default:
			ch["action"] = "noop"
		}
		w := want
		steps = append(steps, fakeStep{change: ch, agent: &w, mcpKey: a.MCPKey != nil})
	}
	if prune {
		for _, key := range sortedKeys(f.agents) {
			if _, ok := m.Agents[key]; !ok {
				steps = append(steps, fakeStep{change: map[string]any{"kind": "agent", "key": key, "action": "delete", "fields": []any{}, "notes": []any{}}})
			}
		}
	}
	for _, p := range m.Policies {
		key := p.Tool
		if p.Agent != nil {
			key += "@" + *p.Agent
		}
		cur, ok := f.policies[key]
		ch := map[string]any{"kind": "policy", "key": key, "fields": []any{}, "notes": []any{}}
		switch {
		case !ok:
			ch["action"] = "create"
		case !sameJSON(cur, p):
			ch["action"] = "update"
		default:
			ch["action"] = "noop"
		}
		pol := p
		steps = append(steps, fakeStep{change: ch, policy: &pol})
	}
	summary := map[string]int{"create": 0, "update": 0, "adopt": 0, "delete": 0, "noop": 0}
	changes := []any{}
	for _, s := range steps {
		summary[s.change["action"].(string)]++
		changes = append(changes, s.change)
	}
	state, _ := json.Marshal([]any{f.agents, f.policies, prune})
	sum := sha256.Sum256(append(append([]byte{}, raw...), state...))
	return map[string]any{"plan_id": hex.EncodeToString(sum[:]), "changes": changes, "summary": summary, "warnings": []string{}}, steps, 200, nil
}

func (f *fakeGateway) apply(w http.ResponseWriter, raw []byte, prune bool, ifMatch string) {
	plan, steps, status, body := f.plan(raw, prune)
	if status != 200 {
		writeTestJSON(w, status, body)
		return
	}
	if ifMatch != "" && ifMatch != plan["plan_id"] {
		writeTestJSON(w, 409, map[string]any{"code": "plan_stale", "detail": "The workspace changed since this plan.", "path": "", "plan": plan})
		return
	}
	creds := map[string]any{}
	for _, s := range steps {
		key := s.change["key"].(string)
		switch {
		case s.change["action"] == "delete":
			delete(f.agents, key)
		case s.agent != nil:
			if s.change["action"] == "create" {
				var mcp any
				if s.mcpKey {
					mcp = "cak_" + key
				}
				creds[key] = map[string]any{"agent_id": "id-" + key, "client_id": "agt_" + key, "client_secret": "cs_secret_" + key, "mcp_key": mcp, "connect": map[string]any{}}
			}
			f.agents[key] = *s.agent
		case s.policy != nil:
			f.policies[key] = *s.policy
		}
	}
	plan["applied"] = true
	plan["credentials"] = creds
	writeTestJSON(w, 200, plan)
}

func (f *fakeGateway) export() map[string]any {
	names := map[string]int{}
	for _, a := range f.agents {
		names[a.Name]++
	}
	agents := map[string]any{}
	for key, a := range f.agents {
		doc := map[string]any{"grants": a.Grants}
		if names[a.Name] > 1 && a.ID != "" {
			doc["adopt"] = a.ID
		}
		if a.Name != key {
			doc["name"] = a.Name
		}
		if a.Description != "" {
			doc["description"] = a.Description
		}
		if len(a.Groups) > 0 {
			doc["groups"] = a.Groups
		}
		if f.exportExtra {
			doc["rotation"] = "90d"
		}
		agents[key] = doc
	}
	policies := []fakePolicy{}
	for _, key := range sortedKeys(f.policies) {
		policies = append(policies, f.policies[key])
	}
	return map[string]any{"version": 1, "agents": agents, "policies": policies}
}

func sameJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func (f *fakeGateway) callsTo(path string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.calls {
		if c.Path == path {
			out = append(out, c)
		}
	}
	return out
}

// syncBuffer is a bytes.Buffer a test can read while the CLI writes to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// cliRun is how one CLI run is set up.
type cliRun struct {
	args     []string
	env      map[string]string
	stdin    string
	stdinTTY bool
	// terminal makes stdout and stderr terminals, where apply may print
	// new agents' secrets (with NO_COLOR, so output stays comparable).
	terminal bool
}

type cliResult struct {
	code           int
	stdout, stderr string
}

func (f *fakeGateway) run(t *testing.T, r cliRun) cliResult {
	t.Helper()
	vars := map[string]string{"CONDUIT_API_URL": f.srv.URL, "CONDUIT_API_KEY": "admin-key"}
	if r.terminal {
		vars["NO_COLOR"] = "1"
	}
	for k, v := range r.env {
		vars[k] = v
	}
	var stdout, stderr bytes.Buffer
	e := &env{
		args: r.args, stdin: strings.NewReader(r.stdin), stdout: &stdout, stderr: &stderr,
		getenv: func(k string) string { return vars[k] }, stdinTTY: r.stdinTTY, stdoutTTY: r.terminal, stderrTTY: r.terminal,
		git: fakeGit(nil), now: func() time.Time { return time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC) },
	}
	code := run(context.Background(), e)
	return cliResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

const exampleFile = `version: 1
agents:
  triage-bot:
    name: Triage bot
    preset: support-triage
    groups: [it]
    mcp_key: {days: 30}
  reader:
    grants: [search_documents]
policies:
  - tool: reset_password
    mode: hold
    ttl_seconds: 900
`

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	return filepath.Join(writeFiles(t, map[string]string{"conduit.yaml": body}), "conduit.yaml")
}

func TestUsageAndExitCodes(t *testing.T) {
	f := newFakeGateway(t)
	file := writeConfig(t, exampleFile)
	cases := []struct {
		name string
		r    cliRun
		code int
		out  string // in stdout or stderr
	}{
		{"no command", cliRun{}, exitUsage, "Usage:"},
		{"help", cliRun{args: []string{"help"}}, exitOK, "Usage:"},
		{"unknown command", cliRun{args: []string{"deploy"}}, exitUsage, `unknown command "deploy"`},
		{"unknown flag", cliRun{args: []string{"plan", "--nope"}}, exitUsage, "flag provided but not defined: -nope"},
		{"stray argument", cliRun{args: []string{"plan", "conduit.yaml"}}, exitUsage, `unexpected argument "conduit.yaml"`},
		{"command help", cliRun{args: []string{"apply", "-h"}}, exitOK, "-credentials-out"},
		{"help once", cliRun{args: []string{"plan", "-h"}}, exitOK, "Usage: conduit plan"},
		{"version", cliRun{args: []string{"version"}}, exitOK, "conduit "},
		{"--version", cliRun{args: []string{"--version"}}, exitOK, "conduit "},
		{"no url", cliRun{args: []string{"plan", "-f", file}, env: map[string]string{"CONDUIT_API_URL": ""}}, exitUsage, "set CONDUIT_API_URL"},
		{"no key", cliRun{args: []string{"plan", "-f", file}, env: map[string]string{"CONDUIT_API_KEY": ""}}, exitUsage, "set CONDUIT_API_KEY"},
		{"bad url", cliRun{args: []string{"plan", "-f", file, "--url", "localhost:8001"}}, exitUsage, "is not a gateway URL"},
		{"key in url", cliRun{args: []string{"plan", "-f", file, "--url", "https://k:secret@example.com"}}, exitUsage, "not in the URL"},
		{"missing file", cliRun{args: []string{"validate", "-f", filepath.Join(t.TempDir(), "conduit.yaml")}}, exitUsage, "not found"},
		{"validate", cliRun{args: []string{"validate", "--file", file}}, exitOK, "2 agents, 1 policy"},
		{"bad key", cliRun{args: []string{"plan", "-f", file}, env: map[string]string{"CONDUIT_API_KEY": "nope"}}, exitError, "refused the API key"},
		{"no such routes", cliRun{args: []string{"plan", "-f", file, "--url", f.srv.URL + "/old"}}, exitError, "no config-as-code routes"},
		{"unreachable", cliRun{args: []string{"plan", "-f", file, "--url", "http://127.0.0.1:1"}}, exitError, "could not reach the gateway"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := f.run(t, tc.r)
			if res.code != tc.code || !strings.Contains(res.stdout+res.stderr, tc.out) {
				t.Fatalf("exit %d (want %d), output:\n%s%s\nwant %q", res.code, tc.code, res.stdout, res.stderr, tc.out)
			}
			if n := strings.Count(res.stdout+res.stderr, "Usage:"); n > 1 {
				t.Fatalf("usage printed %d times:\n%s", n, res.stdout)
			}
		})
	}
}

func TestInvalidFileNeverCallsTheGateway(t *testing.T) {
	f := newFakeGateway(t)
	file := writeConfig(t, "version: 1\nagents:\n  a:\n    grnats: []\n")
	for _, cmd := range []string{"validate", "plan", "apply"} {
		args := []string{cmd, "-f", file}
		if cmd == "apply" {
			args = append(args, "--yes")
		}
		res := f.run(t, cliRun{args: args})
		if res.code != exitUsage || !strings.Contains(res.stderr, "conduit.yaml:4:5: agents.a.grnats") {
			t.Fatalf("%s: exit %d\n%s", cmd, res.code, res.stderr)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("the gateway was called: %+v", f.calls)
	}
}

func TestPlanApplyAndDriftCheck(t *testing.T) {
	f := newFakeGateway(t)
	file := writeConfig(t, exampleFile)

	res := f.run(t, cliRun{args: []string{"plan", "-f", file}})
	if res.code != exitOK || !strings.Contains(res.stdout, "+ agent   triage-bot") || !strings.Contains(res.stdout, "Plan: 3 to create") {
		t.Fatalf("plan: %d\n%s%s", res.code, res.stdout, res.stderr)
	}
	if res := f.run(t, cliRun{args: []string{"plan", "-f", file, "--detailed-exitcode"}}); res.code != exitChanges {
		t.Fatalf("--detailed-exitcode with changes: %d", res.code)
	}
	// The manifest went with its source, resolved and without YAML.
	last := f.callsTo("/v1/config/plan")[0]
	if src, _ := last.Body["source"].(map[string]any); src["path"] != "conduit.yaml" {
		t.Fatalf("source: %v", last.Body["source"])
	}
	if last.Query != "" {
		t.Fatalf("query without --prune: %q", last.Query)
	}

	res = f.run(t, cliRun{args: []string{"apply", "-f", file, "--yes"}, terminal: true})
	if res.code != exitOK || !strings.Contains(res.stdout, "Applied to workspace acme: 3 created, 0 updated, 0 adopted, 0 deleted.") {
		t.Fatalf("apply: %d\n%s%s", res.code, res.stdout, res.stderr)
	}
	if applied := f.callsTo("/v1/config/apply"); len(applied) != 1 || applied[0].IfMatch == "" {
		t.Fatalf("apply calls: %+v", applied)
	}

	// Applying again changes nothing and doesn't call apply at all.
	res = f.run(t, cliRun{args: []string{"apply", "-f", file, "--yes"}})
	if res.code != exitOK || !strings.Contains(res.stdout, "No changes. The workspace matches") {
		t.Fatalf("second apply: %d\n%s", res.code, res.stdout)
	}
	if n := len(f.callsTo("/v1/config/apply")); n != 1 {
		t.Fatalf("apply called %d times", n)
	}
	if res := f.run(t, cliRun{args: []string{"plan", "-f", file, "--detailed-exitcode"}}); res.code != exitOK {
		t.Fatalf("--detailed-exitcode in sync: %d", res.code)
	}
	// With nothing to change a read key is enough, and --json says so.
	res = f.run(t, cliRun{args: []string{"apply", "-f", file, "--yes", "--json"}, env: map[string]string{"CONDUIT_API_KEY": "read-key"}})
	var noop map[string]any
	if res.code != exitOK || json.Unmarshal([]byte(res.stdout), &noop) != nil || noop["applied"] != false {
		t.Fatalf("no-change apply --json: %d\n%s%s", res.code, res.stdout, res.stderr)
	}

	// Drift: an edit in the dashboard shows up as a change, exit 3.
	f.mu.Lock()
	a := f.agents["reader"]
	a.Grants = []string{"get_passage", "search_documents"}
	f.agents["reader"] = a
	f.mu.Unlock()
	res = f.run(t, cliRun{args: []string{"plan", "-f", file, "--detailed-exitcode"}})
	if res.code != exitChanges || !strings.Contains(res.stdout, "(-get_passage)") {
		t.Fatalf("drift: %d\n%s", res.code, res.stdout)
	}

	// --json prints the gateway's own response.
	res = f.run(t, cliRun{args: []string{"plan", "-f", file, "--json", "--prune"}})
	var body map[string]any
	if res.code != exitOK || json.Unmarshal([]byte(res.stdout), &body) != nil || body["plan_id"] == nil {
		t.Fatalf("--json: %d\n%s", res.code, res.stdout)
	}
	if q := f.callsTo("/v1/config/plan"); q[len(q)-1].Query != "prune=true" {
		t.Fatalf("--prune query: %q", q[len(q)-1].Query)
	}
}

func TestApplyAsksOnATerminalAndRefusesWithout(t *testing.T) {
	f := newFakeGateway(t)
	file := writeConfig(t, exampleFile)

	// No terminal, no --yes: refused before anything is sent.
	res := f.run(t, cliRun{args: []string{"apply", "-f", file}})
	if res.code != exitUsage || !strings.Contains(res.stderr, "stdin is not a terminal") || len(f.calls) != 0 {
		t.Fatalf("non-TTY: %d %s %d calls", res.code, res.stderr, len(f.calls))
	}

	res = f.run(t, cliRun{args: []string{"apply", "-f", file}, stdinTTY: true, stdin: "n\n", terminal: true})
	if res.code != exitError || !strings.Contains(res.stderr, "Apply 3 changes to workspace acme? [y/N]") ||
		!strings.Contains(res.stderr, "Apply cancelled. Nothing changed.") {
		t.Fatalf("answer n: %d\n%s", res.code, res.stderr)
	}
	if len(f.callsTo("/v1/config/apply")) != 0 {
		t.Fatal("applied after no")
	}
	// An empty answer (Enter, or EOF) is no.
	if res := f.run(t, cliRun{args: []string{"apply", "-f", file}, stdinTTY: true, terminal: true}); res.code != exitError {
		t.Fatalf("empty answer: %d", res.code)
	}

	// Ctrl-C at the prompt cancels; it doesn't wait for a line.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	blocked, _ := io.Pipe()
	stderr := &syncBuffer{}
	vars := map[string]string{"CONDUIT_API_URL": f.srv.URL, "CONDUIT_API_KEY": "admin-key"}
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, &env{args: []string{"apply", "-f", file}, stdin: blocked, stdout: io.Discard, stderr: stderr,
			getenv: func(k string) string { return vars[k] }, stdinTTY: true, stderrTTY: true, git: fakeGit(nil)})
	}()
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(stderr.String(), "[y/N]"); {
		if time.Now().After(deadline) {
			t.Fatalf("no prompt: %s", stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != exitError || !strings.Contains(stderr.String(), "Apply cancelled") {
			t.Fatalf("Ctrl-C: %d %s", code, stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ctrl-C at the prompt hung")
	}

	res = f.run(t, cliRun{args: []string{"apply", "-f", file}, stdinTTY: true, stdin: "yes\n", terminal: true})
	if res.code != exitOK || len(f.callsTo("/v1/config/apply")) != 1 {
		t.Fatalf("answer yes: %d\n%s%s", res.code, res.stdout, res.stderr)
	}
	// The apply was pinned to the plan the person saw.
	if got := f.callsTo("/v1/config/apply")[0].IfMatch; !strings.HasPrefix(got, `"`) || len(got) != 66 {
		t.Fatalf("If-Match: %q", got)
	}
}

func TestApplyRefusesAStalePlan(t *testing.T) {
	f := newFakeGateway(t)
	file := writeConfig(t, exampleFile)
	f.beforeApply = func(f *fakeGateway) {
		f.agents["reader"] = fakeAgent{Name: "reader", Grants: []string{"get_passage"}}
	}
	res := f.run(t, cliRun{args: []string{"apply", "-f", file, "--yes"}, terminal: true})
	if res.code != exitError || !strings.Contains(res.stderr, "the workspace changed since this plan was made, so nothing was applied") ||
		!strings.Contains(res.stderr, "~ agent   reader") || !strings.Contains(res.stderr, "run conduit apply again") {
		t.Fatalf("stale: %d\n%s", res.code, res.stderr)
	}
	if _, ok := f.agents["triage-bot"]; ok {
		t.Fatal("a stale plan was applied")
	}
}

func TestApplyCredentials(t *testing.T) {
	f := newFakeGateway(t)
	dir := t.TempDir()
	file := writeConfig(t, exampleFile)
	creds := filepath.Join(dir, "creds.json")

	// Refused before applying when the file can't be written.
	res := f.run(t, cliRun{args: []string{"apply", "-f", file, "--yes", "--credentials-out", filepath.Join(dir, "missing", "c.json")}})
	if res.code != exitUsage || len(f.calls) != 0 {
		t.Fatalf("missing dir: %d %s", res.code, res.stderr)
	}

	res = f.run(t, cliRun{args: []string{"apply", "-f", file, "--yes", "--credentials-out", creds, "--json"}})
	if res.code != exitOK {
		t.Fatalf("apply: %d\n%s", res.code, res.stderr)
	}
	if strings.Contains(res.stdout+res.stderr, "cs_secret") {
		t.Fatalf("secrets printed with --credentials-out:\n%s%s", res.stdout, res.stderr)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.stdout), &out); err != nil || out["applied"] != true || out["credentials"] != nil {
		t.Fatalf("--json output: %v %s", err, res.stdout)
	}
	info, err := os.Stat(creds)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file mode %v, want 0600", info.Mode().Perm())
	}
	var saved map[string]credential
	b, _ := os.ReadFile(creds)
	if err := json.Unmarshal(b, &saved); err != nil || saved["triage-bot"].ClientSecret != "cs_secret_triage-bot" ||
		saved["triage-bot"].MCPKey == nil || saved["reader"].MCPKey != nil {
		t.Fatalf("saved: %v %s", err, b)
	}

	// A second apply must not write over a file that may hold the first
	// one's secrets: refused before anything is applied.
	fx := newFakeGateway(t)
	before, _ := os.ReadFile(creds)
	res = fx.run(t, cliRun{args: []string{"apply", "-f", file, "--yes", "--credentials-out", creds}})
	if after, _ := os.ReadFile(creds); res.code != exitUsage || !strings.Contains(res.stderr, "already exists") ||
		len(fx.callsTo("/v1/config/apply")) != 0 || !bytes.Equal(before, after) {
		t.Fatalf("existing credentials file: %d\n%s", res.code, res.stderr)
	}

	// Without a file, on a terminal, they go to stderr, once, never to stdout.
	f2 := newFakeGateway(t)
	res = f2.run(t, cliRun{args: []string{"apply", "-f", file, "--yes"}, terminal: true})
	if res.code != exitOK || strings.Contains(res.stdout, "cs_secret") || strings.Count(res.stderr, "cs_secret_reader") != 1 {
		t.Fatalf("stderr credentials: %d\nstdout:\n%s\nstderr:\n%s", res.code, res.stdout, res.stderr)
	}

	// Off a terminal (any CI, a redirect) they would land in a log: the
	// apply is refused before anything is created, with --json too, and in
	// GitHub Actions as well (a masked secret is a lost one).
	for name, r := range map[string]cliRun{
		"CI":             {args: []string{"apply", "-f", file, "--yes"}},
		"GitHub Actions": {args: []string{"apply", "-f", file, "--yes"}, env: map[string]string{"GITHUB_ACTIONS": "true"}},
		"--json":         {args: []string{"apply", "-f", file, "--yes", "--json"}},
	} {
		f3 := newFakeGateway(t)
		res = f3.run(t, r)
		if res.code != exitUsage || strings.Contains(res.stdout+res.stderr, "cs_secret") || len(f3.callsTo("/v1/config/apply")) != 0 ||
			!strings.Contains(res.stderr, "this apply creates 2 agents, whose secrets are shown only once") ||
			!strings.Contains(res.stderr, "Pass --credentials-out FILE") {
			t.Fatalf("%s: %d\n%s%s", name, res.code, res.stdout, res.stderr)
		}
	}
	// --json on a terminal prints the response, secrets included.
	f5 := newFakeGateway(t)
	res = f5.run(t, cliRun{args: []string{"apply", "-f", file, "--yes", "--json"}, terminal: true})
	if res.code != exitOK || strings.Count(res.stdout, "cs_secret_reader") != 1 {
		t.Fatalf("--json on a terminal: %d\n%s%s", res.code, res.stdout, res.stderr)
	}
	// Applies that create nothing need no file, terminal or not.
	if res := f5.run(t, cliRun{args: []string{"apply", "-f", file, "--yes", "--prune"}}); res.code != exitOK {
		t.Fatalf("no creates: %d\n%s", res.code, res.stderr)
	}

	// A file that can't be written after the apply: the secrets are not
	// printed into what is probably a CI log.
	f4 := newFakeGateway(t)
	blocked := filepath.Join(t.TempDir(), "creds.json")
	f4.beforeApply = func(*fakeGateway) { _ = os.Mkdir(blocked, 0o755) }
	res = f4.run(t, cliRun{args: []string{"apply", "-f", file, "--yes", "--credentials-out", blocked}})
	if res.code != exitError || strings.Contains(res.stdout+res.stderr, "cs_secret") || !strings.Contains(res.stderr, "Rotate the secrets of reader, triage-bot") {
		t.Fatalf("unwritable file: %d\n%s%s", res.code, res.stdout, res.stderr)
	}

	// A directory that exists but can't be written is refused up front too.
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return
	}
	readOnly := t.TempDir()
	if err := os.Chmod(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnly, 0o700) })
	f6 := newFakeGateway(t)
	res = f6.run(t, cliRun{args: []string{"apply", "-f", file, "--yes", "--credentials-out", filepath.Join(readOnly, "c.json")}})
	if res.code != exitUsage || !strings.Contains(res.stderr, "can't write in") || len(f6.calls) != 0 {
		t.Fatalf("read-only directory: %d %s", res.code, res.stderr)
	}
	if entries, _ := os.ReadDir(readOnly); len(entries) != 0 {
		t.Fatalf("the check left files: %v", entries)
	}
}

func TestGatewayRefusals(t *testing.T) {
	f := newFakeGateway(t)
	file := writeConfig(t, "version: 1\nagents:\n  a:\n    grants:\n      - search_documents\n      - serch_documents\n")
	res := f.run(t, cliRun{args: []string{"plan", "-f", file}})
	if res.code != exitUsage || !strings.Contains(res.stderr, `conduit.yaml:6:9: agents.a.grants[1]: No tool named "serch_documents".`) {
		t.Fatalf("invalid manifest: %d\n%s", res.code, res.stderr)
	}

	// A read key sees the plan, but is told it can't apply before it is
	// asked to agree to anything.
	file = writeConfig(t, exampleFile)
	res = f.run(t, cliRun{args: []string{"apply", "-f", file}, env: map[string]string{"CONDUIT_API_KEY": "read-key"},
		stdinTTY: true, stdin: "y\n", terminal: true})
	if res.code != exitError || !strings.Contains(res.stderr, "this API key's role is demo, so it can plan but not apply") ||
		!strings.Contains(res.stderr, "Applying needs an admin API key") || strings.Contains(res.stderr, "[y/N]") ||
		!strings.Contains(res.stdout, "+ agent   triage-bot") || len(f.callsTo("/v1/config/apply")) != 0 {
		t.Fatalf("read key: %d\n%s%s", res.code, res.stdout, res.stderr)
	}
}

func TestExportRoundTrip(t *testing.T) {
	f := newFakeGateway(t)
	file := writeConfig(t, exampleFile)
	if res := f.run(t, cliRun{args: []string{"apply", "-f", file, "--yes"}, terminal: true}); res.code != exitOK {
		t.Fatalf("apply: %s", res.stderr)
	}
	out := filepath.Join(t.TempDir(), "exported.yaml")
	res := f.run(t, cliRun{args: []string{"export", "-o", out}})
	if res.code != exitOK || !strings.Contains(res.stdout, "2 agents and 1 policy from workspace acme") ||
		!strings.Contains(res.stdout, "It shows adopt for what the dashboard made or changed, and no other change.") {
		t.Fatalf("export: %d\n%s%s", res.code, res.stdout, res.stderr)
	}
	b, _ := os.ReadFile(out)
	want := schemaComment + `
# Exported from workspace acme on 2026-12-27 by conduit export.
# Review it, then run conduit plan: it shows adopt for what the dashboard made or changed, and no other change.
version: 1

agents:
  reader:
    grants: [search_documents]

  triage-bot:
    name: Triage bot
    grants: [get_passage, lookup_user, search_documents]
    groups: [it]

policies:
  - tool: reset_password
    mode: hold
    ttl_seconds: 900
`
	if string(b) != want {
		t.Fatalf("exported:\n%s\nwant:\n%s", b, want)
	}

	// The export is a valid file, and applying it changes nothing.
	if _, err := loadFile(out); err != nil {
		t.Fatalf("exported file doesn't load: %v", err)
	}
	if res := f.run(t, cliRun{args: []string{"plan", "-f", out, "--detailed-exitcode"}}); res.code != exitOK || !strings.Contains(res.stdout, "No changes") {
		t.Fatalf("round trip: %d\n%s", res.code, res.stdout)
	}

	// It never overwrites without --force.
	if res := f.run(t, cliRun{args: []string{"export", "-o", out}}); res.code != exitUsage || !strings.Contains(res.stderr, "already exists") {
		t.Fatalf("overwrite: %d %s", res.code, res.stderr)
	}
	if res := f.run(t, cliRun{args: []string{"export", "-o", out, "--force"}}); res.code != exitOK {
		t.Fatalf("--force: %d %s", res.code, res.stderr)
	}
	res = f.run(t, cliRun{args: []string{"export", "-o", "-"}})
	if res.code != exitOK || !strings.HasPrefix(res.stdout, schemaComment+"\n") {
		t.Fatalf("-o -: %d\n%s", res.code, res.stdout)
	}
	res = f.run(t, cliRun{args: []string{"export", "--json"}})
	var m map[string]any
	if res.code != exitOK || json.Unmarshal([]byte(res.stdout), &m) != nil || m["version"] != float64(1) {
		t.Fatalf("--json: %d\n%s", res.code, res.stdout)
	}

	// A field this CLI doesn't know is not silently dropped.
	f.exportExtra = true
	res = f.run(t, cliRun{args: []string{"export", "-o", filepath.Join(t.TempDir(), "x.yaml")}})
	if res.code != exitError || !strings.Contains(res.stderr, "Update the CLI") {
		t.Fatalf("unknown field: %d %s", res.code, res.stderr)
	}
}

// Dashboard agents that share a name export with adopt: <id>, so the file
// says which key takes over which and applies as it is: no warning, the usual
// advice, and adopt goes to the gateway as written.
func TestExportNamesAgentsThatShareANameByID(t *testing.T) {
	f := newFakeGateway(t)
	f.agents["dup"] = fakeAgent{ID: "0b5f2c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f", Name: "Dup", Grants: []string{}}
	f.agents["dup-2"] = fakeAgent{ID: "7c9d0e1f-2a3b-4c5d-8e6f-7a8b9c0d1e2f", Name: "Dup", Grants: []string{"search_documents"}}
	f.agents["solo"] = fakeAgent{ID: "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", Name: "solo", Grants: []string{}}
	out := filepath.Join(t.TempDir(), "conduit.yaml")
	res := f.run(t, cliRun{args: []string{"export", "-o", out}})
	b, _ := os.ReadFile(out)
	want := schemaComment + `
# Exported from workspace acme on 2026-12-27 by conduit export.
# Review it, then run conduit plan: it shows adopt for what the dashboard made or changed, and no other change.
version: 1

agents:
  dup:
    adopt: 0b5f2c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f
    name: Dup
    grants: []

  dup-2:
    adopt: 7c9d0e1f-2a3b-4c5d-8e6f-7a8b9c0d1e2f
    name: Dup
    grants: [search_documents]

  solo:
    grants: []

policies: []
`
	if res.code != exitOK || res.stderr != "" || string(b) != want || !strings.Contains(res.stdout, "It shows adopt") {
		t.Fatalf("export with shared names: %d\n%s%s\n%s", res.code, res.stdout, res.stderr, b)
	}

	l, err := loadFile(out)
	if err != nil || len(l.warnings) != 0 {
		t.Fatalf("the exported file loads: %v %+v", err, l.warnings)
	}
	if res := f.run(t, cliRun{args: []string{"plan", "-f", out}}); res.code != exitOK {
		t.Fatalf("plan: %d %s", res.code, res.stderr)
	}
	sent := f.callsTo("/v1/config/plan")
	agents, _ := sent[len(sent)-1].Body["agents"].(map[string]any)
	if a, _ := agents["dup-2"].(map[string]any); a["adopt"] != "7c9d0e1f-2a3b-4c5d-8e6f-7a8b9c0d1e2f" {
		t.Fatalf("adopt in the manifest: %v", agents)
	}
	if a, _ := agents["solo"].(map[string]any); a["adopt"] != nil {
		t.Fatalf("no adopt where the file has none: %v", agents)
	}
}

func TestValidateChecksAdopt(t *testing.T) {
	dir := writeFiles(t, map[string]string{"c.yaml": `version: 1
agents:
  a: {adopt: 0B5F2C1E-5D4A-4C2B-9E7F-0A1B2C3D4E5F, grants: []}
  b: {adopt: 0b5f2c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f, grants: []}
  c: {adopt: Triage bot, grants: []}
`})
	_, err := loadFile(filepath.Join(dir, "c.yaml"))
	inv, ok := err.(*invalidFile)
	if !ok || len(inv.problems) != 2 {
		t.Fatalf("validate: %v", err)
	}
	got := []string{inv.problems[0].format("c.yaml"), inv.problems[1].format("c.yaml")}
	if !strings.HasPrefix(got[0], "c.yaml:4:") || !strings.Contains(got[0], ": agents.b.adopt: agents.a already adopts agent 0b5f2c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f.") ||
		!strings.HasPrefix(got[1], "c.yaml:5:") || !strings.Contains(got[1], ": agents.c.adopt: adopt must be an agent id") {
		t.Fatalf("problems: %q", got)
	}
}

func TestExportQuotesWhatYAMLWouldMisread(t *testing.T) {
	doc := &exportDoc{Version: 1, Agents: map[string]*fileAgent{
		"a": {Name: ptrTo("true"), Description: ptrTo("Line one\nLine two"), Grants: &[]string{}},
		"b": {Name: ptrTo("123"), Grants: &[]string{"search_documents"}, Groups: []string{"null", "it"}},
	}, Policies: []*filePolicy{}}
	b, err := exportYAML(doc, []string{schemaComment})
	if err != nil {
		t.Fatal(err)
	}
	dir := writeFiles(t, map[string]string{"c.yaml": string(b)})
	l, err := loadFile(filepath.Join(dir, "c.yaml"))
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if *l.manifest.Agents["a"].Name != "true" || *l.manifest.Agents["b"].Name != "123" ||
		*l.manifest.Agents["a"].Description != "Line one\nLine two" || !slices.Equal(l.manifest.Agents["b"].Groups, []string{"null", "it"}) {
		t.Fatalf("round trip changed values:\n%s", b)
	}
	if !strings.Contains(string(b), "policies: []") || !strings.Contains(string(b), "description: |-") {
		t.Fatalf("layout:\n%s", b)
	}
}
