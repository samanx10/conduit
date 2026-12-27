package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

const samplePlan = `{
  "plan_id": "abc",
  "changes": [
    {"kind": "agent", "key": "docs", "action": "noop", "id": "a0", "fields": [], "notes": []},
    {"kind": "agent", "key": "helpdesk", "action": "update", "id": "a1",
     "fields": [{"field": "grants", "from": ["get_passage", "lookup_user"], "to": ["get_passage", "reset_password"]},
                {"field": "description", "from": "", "to": "Resets passwords"}],
     "notes": ["Changed in the dashboard since the last apply: grants. This apply puts back the file's values."]},
    {"kind": "agent", "key": "legacy", "action": "adopt", "id": "a2", "fields": [], "notes": ["Adopts \"Legacy\", made in the dashboard. From now on this file manages it."]},
    {"kind": "agent", "key": "triage-bot", "action": "create", "id": null,
     "fields": [{"field": "name", "from": null, "to": "Triage bot"}, {"field": "grants", "from": null, "to": ["search_documents"]}],
     "notes": ["Creates the agent with a new client secret. The apply output shows it once."]},
    {"kind": "policy", "key": "reset_password", "action": "update", "id": "p1",
     "fields": [{"field": "ttl_seconds", "from": null, "to": 900}], "notes": []},
    {"kind": "policy", "key": "lookup_user@old", "action": "delete", "id": "p2", "fields": [], "notes": ["Not in the file, so prune removes it: the tool's risk decides again."]}
  ],
  "summary": {"create": 1, "update": 2, "adopt": 1, "delete": 1, "noop": 1},
  "warnings": ["Managed in code but not in the file, so left as they are: agents old. Apply with prune to revoke them."]
}`

func TestWritePlan(t *testing.T) {
	p, err := decodePlan([]byte(samplePlan))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	writePlan(&buf, palette{}, p, "conduit.yaml")
	want := `Conduit will make these changes (+ create, ~ update, < adopt, - delete):

  ~ agent   helpdesk
            grants       [get_passage, lookup_user] -> [get_passage, reset_password]  (+reset_password -lookup_user)
            description  "" -> "Resets passwords"
            # Changed in the dashboard since the last apply: grants. This apply puts back the file's values.

  < agent   legacy  (from the dashboard)
            # Adopts "Legacy", made in the dashboard. From now on this file manages it.

  + agent   triage-bot
            name    "Triage bot"
            grants  [search_documents]
            # Creates the agent with a new client secret. The apply output shows it once.

  ~ policy  reset_password
            ttl_seconds  none -> 900

  - policy  lookup_user@old
            # Not in the file, so prune removes it: the tool's risk decides again.

Warning: Managed in code but not in the file, so left as they are: agents old. Apply with prune to revoke them.

Plan: 1 to create, 2 to update, 1 to adopt, 1 to delete. 1 unchanged.
`
	if got := buf.String(); got != want {
		t.Fatalf("plan output:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(buf.String(), "\x1b[") {
		t.Fatal("colors without a terminal")
	}
	if strings.Contains(buf.String(), "docs") {
		t.Fatal("noop changes are only counted")
	}
}

func TestWritePlanNoChanges(t *testing.T) {
	var buf bytes.Buffer
	writePlan(&buf, palette{}, &planDoc{PlanID: "x", Summary: summaryDoc{Noop: 4}}, "conduit.yaml")
	if got := buf.String(); got != "No changes. The workspace matches conduit.yaml. (4 resources checked)\n" {
		t.Fatalf("got %q", got)
	}
	// Warnings end the output: no blank line after them, as there is no summary.
	buf.Reset()
	writePlan(&buf, palette{}, &planDoc{PlanID: "x", Summary: summaryDoc{Noop: 1}, Warnings: []string{"Left as it is: agent old."}}, "conduit.yaml")
	if got, want := buf.String(), "No changes. The workspace matches conduit.yaml. (1 resource checked)\nWarning: Left as it is: agent old.\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestColorsOnlyOnATerminal(t *testing.T) {
	vars := map[string]string{}
	e := &env{getenv: func(k string) string { return vars[k] }}
	if !colorsFor(e, true).on {
		t.Fatal("a terminal gets colors")
	}
	if colorsFor(e, false).on {
		t.Fatal("a pipe gets none")
	}
	vars["NO_COLOR"] = "1"
	if colorsFor(e, true).on {
		t.Fatal("NO_COLOR turns them off")
	}
	delete(vars, "NO_COLOR")
	vars["TERM"] = "dumb"
	if colorsFor(e, true).on {
		t.Fatal("TERM=dumb turns them off")
	}
	if got := (palette{on: true}).green("+"); got != "\x1b[32m+\x1b[0m" {
		t.Fatalf("green: %q", got)
	}
}

func TestWriteCredentials(t *testing.T) {
	creds := map[string]json.RawMessage{
		"triage-bot": json.RawMessage(`{"agent_id":"ag1","client_id":"agt_1","client_secret":"cs_secret","mcp_key":"cak_key","connect":{}}`),
		"reader":     json.RawMessage(`{"agent_id":"ag2","client_id":"agt_2","client_secret":"cs_other","mcp_key":null,"connect":{}}`),
	}
	var buf bytes.Buffer
	writeCredentials(&buf, palette{}, creds)
	out := buf.String()
	for _, want := range []string{"Credentials for 2 new agents. Shown once", "│  reader", "│    client_secret  cs_other", "│    mcp_key        cak_key", "└─"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Index(out, "reader") > strings.Index(out, "triage-bot") {
		t.Error("agents are listed by key")
	}
	if strings.Count(out, "mcp_key") != 1 {
		t.Errorf("only triage-bot has an MCP key row:\n%s", out)
	}
}

func TestFormatValue(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want string
	}{
		{nil, "none"},
		{"x", `"x"`},
		{true, "true"},
		{float64(900), "900"},
		{0.15, "0.15"},
		{[]any{"a", "b c"}, `[a, "b c"]`},
		{[]any{}, "[]"},
		{map[string]any{"k": 1}, `{"k":1}`},
	} {
		if got := formatValue(tc.in); got != tc.want {
			t.Errorf("formatValue(%v) = %s, want %s", tc.in, got, tc.want)
		}
	}
}
