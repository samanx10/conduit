package manifest

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/store"
)

func TestKeyFor(t *testing.T) {
	for name, want := range map[string]string{
		"Triage bot":                 "triage-bot",
		"  IT -- Helpdesk!! ":        "it-helpdesk",
		"knowledge-reader-2":         "knowledge-reader-2",
		"Ünïcode Agent":              "n-code-agent",
		"日本語":                        "agent",
		"":                           "agent",
		strings.Repeat("ab ", 40):    strings.TrimRight(strings.Repeat("ab-", 21), "-"),
		strings.Repeat("x", 70) + "": strings.Repeat("x", 63),
	} {
		got := KeyFor(name)
		if got != want {
			t.Errorf("KeyFor(%q) = %q, want %q", name, got, want)
		}
		if !keyPattern.MatchString(got) {
			t.Errorf("KeyFor(%q) = %q is not a valid key", name, got)
		}
	}
	taken := map[string]bool{"bot": true, "bot-2": true, strings.Repeat("y", 63): true}
	if got := freeKey("bot", taken); got != "bot-3" {
		t.Errorf("freeKey: %q", got)
	}
	if got := freeKey(strings.Repeat("y", 63), taken); got != strings.Repeat("y", 61)+"-2" {
		t.Errorf("a long key keeps room for its suffix: %q", got)
	}
}

// What export writes, applied back, adopts or leaves alone: never a create or
// an update. Checked here on the pure functions and in the server's tests
// against a real database.
func TestExportRoundTripAdoptsOrNoops(t *testing.T) {
	triage := "id-triage"
	reader := "id-reader"
	revoked := "id-revoked"
	support := agentRow("id-support", "Support triage", "lookup_user", "search_documents")
	support.Description = "Routes tickets."
	support.Groups = []string{"it", "hr"}
	st := State{
		Agents: []store.Agent{
			managedAs(agentRow(triage, "Triage bot", "search_documents"), "triage",
				store.AgentSpec{Name: "Triage bot", Grants: []string{"search_documents"}}),
			agentRow(reader, "knowledge-reader"),
			agentRow("id-bot1", "Bot"),
			agentRow("id-bot2", "bot!"),
			agentRow("id-clash", "Triage"), // its key would be "triage", which the managed agent has
			support,
		},
		Policies: []approvals.Policy{
			policyRow("p1", "reset_password", nil, "hold"),
			policyRow("p2", "lookup_user", &reader, "deny"),
			policyRow("p3", "lookup_user", &revoked, "deny"),
			managedPolicy(policyRow("p4", "search_documents", &triage, "allow"), "search_documents@triage",
				approvals.PolicySpec{Tool: "search_documents", Agent: ptr("triage"), Mode: "allow"}),
		},
	}
	st.Policies[0].TTLSeconds = ptrInt(600)

	m := Export(st)
	if m.Version != 1 || m.Source != nil {
		t.Fatalf("envelope: %+v", m)
	}
	keys := []string{}
	for k := range m.Agents {
		keys = append(keys, k)
	}
	for _, want := range []string{"triage", "knowledge-reader", "bot", "bot-2", "triage-2", "support-triage"} {
		if _, ok := m.Agents[want]; !ok {
			t.Errorf("no agent %q in %v", want, keys)
		}
	}
	if m.Agents["knowledge-reader"].Name != "" || m.Agents["triage"].Name != "Triage bot" {
		t.Errorf("name is left out only when it is the key: %+v", m.Agents)
	}
	if s := m.Agents["support-triage"]; s.Description != "Routes tickets." || strings.Join(s.Groups, ",") != "hr,it" {
		t.Errorf("support: %+v", s)
	}
	if len(m.Policies) != 3 {
		t.Fatalf("a revoked agent's policy is left out: %+v", m.Policies)
	}
	if p := m.Policies[0]; p.Tool != "lookup_user" || *p.Agent != "knowledge-reader" {
		t.Errorf("policies keyed by the agents' new keys: %+v", p)
	}

	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "secret") || strings.Contains(string(body), "client_id") {
		t.Fatalf("export carries no credentials: %s", body)
	}
	p := plan(t, string(body), st, true)
	for _, c := range p.Changes {
		if c.Action != ActionAdopt && c.Action != ActionNoop {
			t.Errorf("round trip planned %s for %s %s: %+v", c.Action, c.Kind, c.Key, c)
		}
		if c.Action == ActionAdopt && len(c.Fields) != 0 {
			t.Errorf("round trip adopts %s with changes: %+v", c.Key, c.Fields)
		}
	}
	if p.Summary.Adopt != 7 || p.Summary.Noop != 2 {
		t.Errorf("summary %+v", p.Summary)
	}
}

// An export of a workspace with drift (a managed agent and policy edited in
// the dashboard since the last apply) plans as adopt, with no field changes:
// the file takes the dashboard's values on. Never an update (contract rule 9).
func TestExportOfADriftedWorkspaceAdopts(t *testing.T) {
	triage := "id-triage"
	edited := agentRow(triage, "Triage bot", "search_documents")
	edited.Description = "Changed in the dashboard."
	st := State{
		Agents: []store.Agent{managedAs(edited, "triage", store.AgentSpec{Name: "Triage bot", Grants: []string{"search_documents"}})},
		Policies: []approvals.Policy{managedPolicy(policyRow("p1", "lookup_user", &triage, "deny"), "lookup_user@triage",
			approvals.PolicySpec{Tool: "lookup_user", Agent: ptr("triage"), Mode: "allow"})},
	}
	body, _ := json.Marshal(Export(st))
	p := plan(t, string(body), st, true)
	got := byKey(p)
	if c := got["agent:triage"]; c.Action != ActionAdopt || len(c.Fields) != 0 ||
		c.Notes[0] != "Takes the changes made here (description) into the file. Nothing on the agent changes." {
		t.Errorf("drifted agent: %+v", c)
	}
	if c := got["policy:lookup_user@triage"]; c.Action != ActionAdopt || len(c.Fields) != 0 ||
		c.Notes[0] != "Takes the changes made here (mode) into the file. Nothing on the policy changes." {
		t.Errorf("drifted policy: %+v", c)
	}
	if p.Summary != (Summary{Adopt: 2}) {
		t.Errorf("summary %+v", p.Summary)
	}
}

// Dashboard agents with one name can't be told apart by name, so the export
// names each by id (adopt) and the round trip still adopts every one. Only
// those get adopt: an agent with a name of its own, or a managed one, doesn't.
func TestExportOfAgentsThatShareANameAdoptsByID(t *testing.T) {
	st := State{Agents: []store.Agent{
		agentRow(idOne, "Dup", "search_documents"),
		agentRow(idTwo, "Dup"),
		agentRow(idThree, "Solo"),
		managedAs(agentRow("id-m", "Dup"), "managed-dup", store.AgentSpec{Name: "Dup"}),
	}}
	m := Export(st)
	if m.Agents["dup"].Adopt != idOne || m.Agents["dup-2"].Adopt != idTwo || m.Agents["dup"].Name != "Dup" ||
		m.Agents["solo"].Adopt != "" || m.Agents["managed-dup"].Adopt != "" {
		t.Fatalf("export: %+v", m.Agents)
	}
	body, _ := json.Marshal(m)
	if !strings.Contains(string(body), `"adopt":"`+idOne+`"`) {
		t.Fatalf("adopt on the wire: %s", body)
	}
	p := plan(t, string(body), st, true)
	if p.Summary != (Summary{Adopt: 3, Noop: 1}) {
		t.Fatalf("round trip: %+v", p.Changes)
	}
	if c := byKey(p)["agent:dup"]; *c.ID != idOne || len(c.Fields) != 0 {
		t.Fatalf("dup adopts the agent it was exported from: %+v", c)
	}
	if c := byKey(p)["agent:dup-2"]; *c.ID != idTwo || len(c.Fields) != 0 {
		t.Fatalf("dup-2 adopts the agent it was exported from: %+v", c)
	}
}

func ptrInt(n int) *int { return &n }
