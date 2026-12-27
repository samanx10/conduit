package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// agentRow is an agent as the store reads it; managedAs adds the marker an
// earlier apply left, with drift computed the way the store does.
func agentRow(id, name string, grants ...string) store.Agent {
	if grants == nil {
		grants = []string{}
	}
	return store.Agent{ID: id, Name: name, Grants: grants, Groups: []string{}}
}

func managedAs(a store.Agent, key string, applied store.AgentSpec) store.Agent {
	raw, _ := json.Marshal(applied.Canonical())
	a.ConfigKey = key
	a.Marker = &store.Marker{Key: key, AppliedAt: time.Unix(1700000000, 0).UTC(), AppliedBy: "user_1", Spec: raw}
	a.Managed = a.Marker.View(a.Spec().Diff(applied))
	return a
}

func policyRow(id, tool string, agentID *string, mode string) approvals.Policy {
	return approvals.Policy{ID: id, Tool: tool, AgentID: agentID, Mode: mode}
}

func managedPolicy(p approvals.Policy, key string, applied approvals.PolicySpec) approvals.Policy {
	raw, _ := json.Marshal(applied)
	p.Marker = &store.Marker{Key: key, Spec: raw}
	p.Managed = p.Marker.View(p.Spec(applied.Agent).Diff(applied))
	return p
}

func plan(t *testing.T, doc string, st State, prune bool) *Plan {
	t.Helper()
	p, err := Compute(decode(t, doc), st, prune, testRules())
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return p
}

func byKey(p *Plan) map[string]Change {
	out := map[string]Change{}
	for _, c := range p.Changes {
		out[c.Kind+":"+c.Key] = c
	}
	return out
}

func fieldNames(c Change) string {
	var out []string
	for _, f := range c.Fields {
		out = append(out, f.Field)
	}
	return strings.Join(out, ",")
}

func TestPlanActions(t *testing.T) {
	st := State{Agents: []store.Agent{
		managedAs(agentRow("id-same", "same", "search_documents"), "same", store.AgentSpec{Name: "same", Grants: []string{"search_documents"}}),
		managedAs(agentRow("id-gone", "gone"), "gone", store.AgentSpec{Name: "gone"}),
		agentRow("id-docs", "Docs bot", "search_documents"),
		agentRow("id-other", "Someone else's"),
	}}
	doc := `{"version": 1, "agents": {
		"same": {"grants": ["search_documents"]},
		"docs": {"name": "Docs bot", "grants": ["search_documents", "get_passage"], "sample_people": true},
		"fresh": {"name": "Fresh", "description": "New.", "grants": ["lookup_user"], "groups": ["it"], "mcp_key": {}}
	}}`

	p := plan(t, doc, st, false)
	got := byKey(p)
	if c := got["agent:same"]; c.Action != ActionNoop || len(c.Fields) != 0 || len(c.Notes) != 0 || *c.ID != "id-same" {
		t.Errorf("same: %+v", c)
	}
	if c := got["agent:docs"]; c.Action != ActionAdopt || *c.ID != "id-docs" || fieldNames(c) != "grants" ||
		!strings.Contains(strings.Join(c.Notes, " "), `Adopts "Docs bot"`) ||
		!strings.Contains(strings.Join(c.Notes, " "), "sample_people only applies when the agent is created") {
		t.Errorf("docs: %+v", c)
	}
	c := got["agent:fresh"]
	if c.Action != ActionCreate || c.ID != nil || fieldNames(c) != "name,description,grants,groups" ||
		!strings.Contains(strings.Join(c.Notes, " "), "MCP key that lasts 90 days") {
		t.Errorf("fresh: %+v", c)
	}
	for _, f := range c.Fields {
		if f.From != nil {
			t.Errorf("a create's fields come from null: %+v", f)
		}
	}
	if _, ok := got["agent:gone"]; ok || len(p.Warnings) != 1 ||
		p.Warnings[0] != "Managed by this file but no longer in it, so left as it is: agent gone. Apply with prune (conduit apply --prune) to revoke it." {
		t.Errorf("without prune a missing managed agent is a warning only: %+v %v", got["agent:gone"], p.Warnings)
	}
	if p.Summary != (Summary{Create: 1, Adopt: 1, Noop: 1}) {
		t.Errorf("summary %+v", p.Summary)
	}

	p = plan(t, doc, st, true)
	if c := byKey(p)["agent:gone"]; c.Action != ActionDelete || *c.ID != "id-gone" || len(p.Warnings) != 0 {
		t.Errorf("with prune: %+v %v", c, p.Warnings)
	}
	var keys []string
	for _, c := range p.Changes {
		keys = append(keys, c.Key)
	}
	if strings.Join(keys, ",") != "docs,fresh,gone,same" {
		t.Errorf("agents in key order, deletes included: %v", keys)
	}
}

// A dashboard edit to a managed agent is drift: the plan says what changed
// there and puts the file's values back.
func TestPlanRestoresDrift(t *testing.T) {
	a := agentRow("id-1", "triage", "search_documents", "lookup_user")
	a.Groups = []string{"hr"}
	a = managedAs(a, "triage", store.AgentSpec{Name: "triage", Grants: []string{"search_documents"}})
	if got := strings.Join(a.Managed.Drift, ","); got != "grants,groups" {
		t.Fatalf("drift %q", got)
	}
	p := plan(t, `{"version": 1, "agents": {"triage": {"grants": ["search_documents"]}}}`, State{Agents: []store.Agent{a}}, false)
	c := p.Changes[0]
	if c.Action != ActionUpdate || fieldNames(c) != "grants,groups" ||
		!strings.Contains(strings.Join(c.Notes, " "), "Changed in the dashboard since the last apply: grants, groups.") {
		t.Fatalf("%+v", c)
	}
	if from, to := c.Fields[0].From.([]string), c.Fields[0].To.([]string); strings.Join(from, ",") != "lookup_user,search_documents" ||
		strings.Join(to, ",") != "search_documents" {
		t.Fatalf("grants from %v to %v", from, to)
	}

	// Edited in the dashboard to exactly the file's new values (or the file
	// is an export of the drifted workspace): nothing changes on the agent,
	// the file takes the dashboard's values on, and the marker is rewritten.
	b := managedAs(agentRow("id-2", "triage", "get_passage"), "triage", store.AgentSpec{Name: "triage", Grants: []string{"search_documents"}})
	p = plan(t, `{"version": 1, "agents": {"triage": {"grants": ["get_passage"]}}}`, State{Agents: []store.Agent{b}}, false)
	if c := p.Changes[0]; c.Action != ActionAdopt || len(c.Fields) != 0 ||
		c.Notes[0] != "Takes the changes made here (grants) into the file. Nothing on the agent changes." {
		t.Fatalf("drift the file agrees with: %+v", c)
	}
}

func TestPlanRefusesAmbiguousAdopt(t *testing.T) {
	twins := State{Agents: []store.Agent{agentRow("id-a", "Twin"), agentRow("id-b", "Twin")}}
	_, err := Compute(decode(t, `{"version": 1, "agents": {"twin": {"name": "Twin", "grants": []}}}`), twins, false, testRules())
	var e *Error
	if !errors.As(err, &e) || e.Status != 409 || e.Code != "ambiguous_adopt" || e.Path != "agents.twin" || e.Detail !=
		`2 agents made in the dashboard are named "Twin", so agents.twin can't tell which one to adopt. Add adopt: <id> to agents.twin with the one it takes over (id-a and id-b), or rename all but one in the dashboard.` {
		t.Fatalf("two candidates: %v", err)
	}
	one := State{Agents: []store.Agent{agentRow("id-a", "Twin")}}
	_, err = Compute(decode(t, `{"version": 1, "agents": {"a": {"name": "Twin", "grants": []}, "b": {"name": "Twin", "grants": []}}}`),
		one, false, testRules())
	if !errors.As(err, &e) || e.Code != "ambiguous_adopt" || e.Path != "agents.b" || !strings.Contains(e.Detail, "add adopt: id-a to that one") {
		t.Fatalf("two file agents, one candidate: %v", err)
	}
	// A managed agent is never a candidate, whatever its name.
	managed := State{Agents: []store.Agent{managedAs(agentRow("id-m", "Twin"), "elsewhere", store.AgentSpec{Name: "Twin"})}}
	if p := plan(t, `{"version": 1, "agents": {"twin": {"name": "Twin", "grants": []}}}`, managed, false); p.Changes[0].Action != ActionCreate {
		t.Fatalf("managed agents are matched by key only: %+v", p.Changes[0])
	}
}

// Agent ids for adopt, which takes only a UUID.
const (
	idOne   = "00000000-0000-4000-8000-000000000001"
	idTwo   = "00000000-0000-4000-8000-000000000002"
	idThree = "00000000-0000-4000-8000-000000000003"
	idFour  = "00000000-0000-4000-8000-000000000004"
)

// adopt names which dashboard agent a key takes over, where a name can't.
func TestPlanAdoptByID(t *testing.T) {
	st := State{Agents: []store.Agent{agentRow(idOne, "Twin"), agentRow(idTwo, "Twin", "search_documents")}}
	p := plan(t, `{"version": 1, "agents": {
		"first": {"adopt": "`+idTwo+`", "name": "Twin", "grants": ["search_documents"]},
		"second": {"adopt": "`+idOne+`", "name": "Twin", "grants": ["get_passage"]}
	}}`, st, false)
	got := byKey(p)
	if c := got["agent:first"]; c.Action != ActionAdopt || *c.ID != idTwo || len(c.Fields) != 0 ||
		c.Notes[0] != `Adopts "Twin" (`+idTwo+`), made in the dashboard, by the id adopt names. From now on this file manages it.` {
		t.Errorf("first: %+v", c)
	}
	if c := got["agent:second"]; c.Action != ActionAdopt || *c.ID != idOne || fieldNames(c) != "grants" {
		t.Errorf("second: %+v", c)
	}

	// adopt wins over the name: the file's agent may be named anything.
	p = plan(t, `{"version": 1, "agents": {"renamed": {"adopt": "`+idOne+`", "name": "Other", "grants": []}}}`, st, false)
	if c := p.Changes[0]; c.Action != ActionAdopt || *c.ID != idOne || fieldNames(c) != "name" {
		t.Errorf("adopt by id, renaming: %+v", c)
	}

	// The agent adopt names is no one else's; the other name match is left.
	p = plan(t, `{"version": 1, "agents": {
		"a": {"adopt": "`+idOne+`", "name": "Twin", "grants": []},
		"b": {"name": "Twin", "grants": ["search_documents"]}
	}}`, st, false)
	if got := byKey(p); *got["agent:a"].ID != idOne || got["agent:b"].Action != ActionAdopt || *got["agent:b"].ID != idTwo {
		t.Errorf("one by id, the other by name: %+v", p.Changes)
	}
	single := State{Agents: []store.Agent{agentRow(idOne, "Twin")}}
	p = plan(t, `{"version": 1, "agents": {
		"a": {"adopt": "`+idOne+`", "name": "Twin", "grants": []},
		"b": {"name": "Twin", "grants": []}
	}}`, single, false)
	if got := byKey(p); got["agent:a"].Action != ActionAdopt || got["agent:b"].Action != ActionCreate {
		t.Errorf("the name's only match is taken by adopt, so b is new: %+v", p.Changes)
	}

	// Once the key manages that agent, adopt is done: noted, nothing else.
	done := State{Agents: []store.Agent{managedAs(agentRow(idOne, "Twin"), "first", store.AgentSpec{Name: "Twin"}), agentRow(idTwo, "Twin")}}
	p = plan(t, `{"version": 1, "agents": {"first": {"adopt": "`+idOne+`", "name": "Twin", "grants": []}}}`, done, false)
	if c := p.Changes[0]; c.Action != ActionNoop || len(c.Notes) != 1 ||
		c.Notes[0] != "adopt is done: this file manages the agent with this key, so adopt changes nothing now. You can remove it." {
		t.Errorf("adopt after it is done: %+v", c)
	}
	withoutAdopt := plan(t, `{"version": 1, "agents": {"first": {"name": "Twin", "grants": []}}}`, done, false)
	if withoutAdopt.PlanID != p.PlanID {
		t.Error("a done adopt changes the plan id")
	}
}

// adopt only takes an active, unmanaged agent of this workspace, for a key
// that manages nothing yet. Each refusal names the file's path.
func TestPlanRefusesAdoptItCantDo(t *testing.T) {
	st := State{
		Agents: []store.Agent{
			agentRow(idOne, "Free"),
			managedAs(agentRow(idTwo, "Taken"), "taken", store.AgentSpec{Name: "Taken"}),
		},
		// A revoked agent, or another workspace's, is not in the state at all.
		Revoked: map[string]time.Time{"gone": time.Unix(1700000000, 0)},
	}
	for name, tc := range map[string]struct{ doc, detail string }{
		"managed by another key": {
			`{"version": 1, "agents": {"mine": {"adopt": "` + idTwo + `", "grants": []}}}`,
			"Agent " + idTwo + " is already managed in code with key taken. Use that key in the file instead of adopt, or stop managing it in the dashboard first.",
		},
		"revoked or another workspace's": {
			`{"version": 1, "agents": {"gone": {"adopt": "` + idThree + `", "grants": []}}}`,
			"No active agent in this workspace has id " + idThree + ". A revoked agent can't be adopted: remove adopt to create a new agent with this key.",
		},
		"the key already manages another agent": {
			`{"version": 1, "agents": {"taken": {"adopt": "` + idOne + `", "grants": []}}}`,
			"agents.taken already manages agent " + idTwo + ", so it can't adopt " + idOne + ". Remove adopt, or use another key for that agent.",
		},
	} {
		_, err := Compute(decode(t, tc.doc), st, false, testRules())
		var e *Error
		if !errors.As(err, &e) || e.Status != 400 || e.Code != "invalid_manifest" || len(e.Errors) != 1 ||
			e.Errors[0].Code != "invalid_adopt" || !strings.HasSuffix(e.Errors[0].Path, ".adopt") || e.Errors[0].Detail != tc.detail {
			t.Errorf("%s: %v %+v", name, err, e)
		}
	}
}

// adopt stays done when the agent it named is revoked in the dashboard
// later: the key is like any revoked key the file lists, and nothing else in
// the file is blocked. Export writes adopt into the file people keep.
func TestPlanAfterAnAdoptedAgentIsRevoked(t *testing.T) {
	revokedAt := time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC)
	st := State{
		// An unmanaged agent with the same name is left alone: adopt named one agent.
		Agents:        []store.Agent{agentRow(idTwo, "Other"), agentRow(idThree, "Twin")},
		Revoked:       map[string]time.Time{"first": revokedAt},
		RevokedAdopts: map[string]string{idOne: "first"},
	}
	doc := `{"version": 1, "agents": {
		"first": {"adopt": "` + idOne + `", "name": "Twin", "grants": []},
		"x": {"name": "Other", "grants": []}
	}}`
	spent := "adopt names agent " + idOne + ", which this key managed until it was revoked, so adopt changes nothing now. You can remove it."
	p := plan(t, doc, st, false)
	got := byKey(p)
	if c := got["agent:first"]; c.Action != ActionCreate || c.ID != nil ||
		!slices.Contains(c.Notes, "An agent with this key was revoked here on 2026-12-20. This creates a new one; remove it from the file to keep it revoked.") ||
		c.Notes[len(c.Notes)-1] != spent {
		t.Errorf("first: %+v", c)
	}
	if c := got["agent:x"]; c.Action != ActionAdopt || *c.ID != idTwo {
		t.Errorf("x is planned as before: %+v", c)
	}
	if len(p.Changes) != 2 || len(p.Warnings) != 1 || p.Warnings[0] !=
		"Agent first was revoked in this workspace, and the file still lists it, so apply creates it again with new credentials. Remove it from the file to keep it revoked." {
		t.Errorf("changes %+v, warnings %q", p.Changes, p.Warnings)
	}

	// After that apply the key manages the new agent; adopt is still done.
	st.Agents = append(st.Agents, managedAs(agentRow(idFour, "Twin"), "first", store.AgentSpec{Name: "Twin"}))
	p = plan(t, doc, st, false)
	if c := byKey(p)["agent:first"]; c.Action != ActionNoop || *c.ID != idFour || len(c.Notes) != 1 || c.Notes[0] != spent {
		t.Errorf("first after the apply: %+v", c)
	}

	// A revoked agent another key managed is still not this key's to adopt.
	st = State{RevokedAdopts: map[string]string{idOne: "someone-else"}, Revoked: map[string]time.Time{"someone-else": revokedAt}}
	_, err := Compute(decode(t, `{"version": 1, "agents": {"first": {"adopt": "`+idOne+`", "grants": []}}}`), st, false, testRules())
	var e *Error
	if !errors.As(err, &e) || e.Code != "invalid_manifest" || len(e.Errors) != 1 || e.Errors[0].Code != "invalid_adopt" {
		t.Errorf("another key's revoked agent: %v", err)
	}
}

func TestPlanPolicies(t *testing.T) {
	triageID := "id-triage"
	st := State{
		Agents: []store.Agent{managedAs(agentRow(triageID, "triage"), "triage", store.AgentSpec{Name: "triage"})},
		Policies: []approvals.Policy{
			policyRow("p-dash", "reset_password", nil, "hold"),
			managedPolicy(policyRow("p-managed", "lookup_user", &triageID, "deny"), "lookup_user@triage",
				approvals.PolicySpec{Tool: "lookup_user", Agent: ptr("triage"), Mode: "allow"}),
			managedPolicy(policyRow("p-old", "get_passage", nil, "deny"), "get_passage",
				approvals.PolicySpec{Tool: "get_passage", Mode: "deny"}),
		},
	}
	doc := `{"version": 1,
		"agents": {"triage": {"grants": []}, "new-bot": {"grants": []}},
		"policies": [
			{"tool": "reset_password", "mode": "hold", "ttl_seconds": 900},
			{"tool": "lookup_user", "agent": "triage", "mode": "allow"},
			{"tool": "search_documents", "agent": "new-bot", "mode": "deny"}
		]}`
	p := plan(t, doc, st, true)
	got := byKey(p)
	if c := got["policy:reset_password"]; c.Action != ActionAdopt || *c.ID != "p-dash" || fieldNames(c) != "ttl_seconds" ||
		c.Fields[0].From != nil || c.Fields[0].To != 900 {
		t.Errorf("dashboard policy: %+v", c)
	}
	if c := got["policy:lookup_user@triage"]; c.Action != ActionUpdate || fieldNames(c) != "mode" ||
		!strings.Contains(strings.Join(c.Notes, " "), "Changed in the dashboard since the last apply: mode.") {
		t.Errorf("drifted managed policy: %+v", c)
	}
	if c := got["policy:search_documents@new-bot"]; c.Action != ActionCreate || c.ID != nil {
		t.Errorf("policy for an agent this apply creates: %+v", c)
	}
	if c := got["policy:get_passage"]; c.Action != ActionDelete || *c.ID != "p-old" {
		t.Errorf("pruned policy: %+v", c)
	}
	var order []string
	for _, c := range p.Changes {
		order = append(order, c.Kind+":"+c.Key)
	}
	if strings.Join(order, " ") != "agent:new-bot agent:triage policy:get_passage policy:lookup_user@triage policy:reset_password policy:search_documents@new-bot" {
		t.Errorf("order: %v", order)
	}

	// A policy must name an agent the file has or one managed in code.
	_, err := Compute(decode(t, `{"version": 1, "policies": [{"tool": "lookup_user", "agent": "ghost", "mode": "deny"}]}`),
		st, false, testRules())
	var e *Error
	if !errors.As(err, &e) || e.Code != "invalid_manifest" || e.Errors[0].Code != "unknown_agent" || e.Errors[0].Path != "policies[0].agent" {
		t.Fatalf("unknown agent: %v", err)
	}
	// ...and not one prune is about to revoke.
	_, err = Compute(decode(t, `{"version": 1, "policies": [{"tool": "lookup_user", "agent": "triage", "mode": "allow"}]}`),
		st, true, testRules())
	if !errors.As(err, &e) || e.Errors[0].Code != "unknown_agent" || !strings.Contains(e.Errors[0].Detail, "prune revokes it") {
		t.Fatalf("pruned agent: %v", err)
	}
	// Without prune, a managed agent outside the file can still be named.
	if p := plan(t, `{"version": 1, "policies": [{"tool": "lookup_user", "agent": "triage", "mode": "allow"}]}`, st, false); byKey(p)["policy:lookup_user@triage"].Action != ActionUpdate {
		t.Fatalf("policy for a managed agent outside the file: %+v", p.Changes)
	}
}

func ptr(s string) *string { return &s }

func TestPlanIDTracksManifestStateAndPrune(t *testing.T) {
	doc := `{"version": 1, "agents": {"triage": {"grants": ["search_documents"]}}}`
	st := State{Agents: []store.Agent{managedAs(agentRow("id-1", "triage", "search_documents"), "triage",
		store.AgentSpec{Name: "triage", Grants: []string{"search_documents"}})}}
	base := plan(t, doc, st, false).PlanID
	if len(base) != 64 {
		t.Fatalf("plan_id %q is not a sha256", base)
	}
	if again := plan(t, doc, st, false).PlanID; again != base {
		t.Fatalf("same input, different plan_id")
	}
	withSource := `{"version": 1, "source": {"commit": "abcdef1"}, "agents": {"triage": {"grants": ["search_documents"]}}}`
	if plan(t, withSource, st, false).PlanID != base {
		t.Fatalf("the source is not part of the plan")
	}
	for name, id := range map[string]string{
		"prune":    plan(t, doc, st, true).PlanID,
		"manifest": plan(t, `{"version": 1, "agents": {"triage": {"grants": []}}}`, st, false).PlanID,
		"state": plan(t, doc, State{Agents: []store.Agent{managedAs(agentRow("id-1", "triage", "get_passage"), "triage",
			store.AgentSpec{Name: "triage", Grants: []string{"search_documents"}})}}, false).PlanID,
	} {
		if id == base {
			t.Errorf("a different %s planned the same plan_id", name)
		}
	}
}

func TestPlanWarnsAboutTheAgentCap(t *testing.T) {
	rules := testRules()
	rules.MaxAgents = 1
	st := State{Agents: []store.Agent{agentRow("id-1", "existing")}}
	p, err := Compute(decode(t, `{"version": 1, "agents": {"new": {"grants": []}}}`), st, false, rules)
	if err != nil || len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "the workspace allows 1") {
		t.Fatalf("%v %+v", err, p)
	}
}

func TestErrorBody(t *testing.T) {
	e := invalid([]Problem{{Code: "required", Detail: "tool is required.", Path: "policies[0].tool"}}, 0)
	b, _ := json.Marshal(e.Body())
	if got := string(b); got != `{"code":"invalid_manifest","detail":"tool is required.","errors":[{"code":"required","detail":"tool is required.","path":"policies[0].tool"}],"path":"policies[0].tool"}` {
		t.Fatal(got)
	}
	e = invalid([]Problem{{Detail: "One.", Path: "a"}, {Detail: "Two.", Path: "b"}}, 0)
	if e.Detail != "The manifest has 2 problems. The first: One." {
		t.Fatal(e.Detail)
	}
	e = invalid([]Problem{{Detail: "One.", Path: "a"}}, 7)
	if e.Detail != "The manifest has 8 problems. The first: One." || len(e.Errors) != 2 ||
		e.Errors[1] != (Problem{Code: "too_many_problems", Detail: "7 more problems are not listed. Fix these, then check again."}) {
		t.Fatalf("unlisted problems: %+v", e)
	}
	_ = fmt.Sprint(e)
}

// fromFile sets the source an earlier apply recorded on a resource's marker.
func fromFile(m *store.Marker, repo, path string) {
	m.Source = &store.Source{Repo: repo, Path: path, Commit: "aaaaaaa"}
}

// Two files can manage one workspace (two teams, two repositories): prune
// from one revokes and deletes only what it applied itself, and names what
// it leaves to the other.
func TestPlanPruneOnlyTouchesItsOwnFile(t *testing.T) {
	teamA := managedAs(agentRow("id-a", "a-bot"), "a-bot", store.AgentSpec{Name: "a-bot"})
	fromFile(teamA.Marker, "github.com/acme/team-a", "conduit.yaml")
	old := managedAs(agentRow("id-old", "b-old"), "b-old", store.AgentSpec{Name: "b-old"})
	fromFile(old.Marker, "github.com/acme/team-b", "conduit.yaml")
	unsourced := managedAs(agentRow("id-n", "local"), "local", store.AgentSpec{Name: "local"})
	aID := "id-a"
	pol := managedPolicy(policyRow("p-a", "lookup_user", &aID, "deny"), "lookup_user@a-bot",
		approvals.PolicySpec{Tool: "lookup_user", Agent: ptr("a-bot"), Mode: "deny"})
	fromFile(pol.Marker, "github.com/acme/team-a", "conduit.yaml")
	st := State{Agents: []store.Agent{teamA, old, unsourced}, Policies: []approvals.Policy{pol}}

	// Team B, from another commit than the one it applied before.
	doc := `{"version": 1, "source": {"repo": "github.com/acme/team-b", "path": "conduit.yaml", "commit": "bbbbbbb"},
		"agents": {"b-bot": {"grants": []}}}`
	p := plan(t, doc, st, true)
	got := byKey(p)
	if c := got["agent:b-old"]; c.Action != ActionDelete || *c.ID != "id-old" {
		t.Errorf("team B prunes what it applied: %+v", c)
	}
	for _, key := range []string{"agent:a-bot", "agent:local", "policy:lookup_user@a-bot"} {
		if c, ok := got[key]; ok {
			t.Errorf("prune touched %s, which another file manages: %+v", key, c)
		}
	}
	if p.Summary != (Summary{Create: 1, Delete: 1}) || len(p.Warnings) != 1 || p.Warnings[0] !=
		"Managed by another file, so prune leaves them alone: agent a-bot (github.com/acme/team-a conduit.yaml), "+
			"agent local (applied with no source) and policy lookup_user@a-bot (github.com/acme/team-a conduit.yaml)." {
		t.Errorf("summary %+v, warnings %q", p.Summary, p.Warnings)
	}
	// Without prune, only this file's own leftovers are named.
	if p := plan(t, doc, st, false); len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], ": agent b-old.") {
		t.Errorf("without prune: %q", p.Warnings)
	}
	// A manifest with no source prunes only what was applied with none.
	p = plan(t, `{"version": 1, "agents": {}}`, st, true)
	if c := byKey(p)["agent:local"]; c.Action != ActionDelete || p.Summary.Delete != 1 {
		t.Errorf("no source: %+v", p.Changes)
	}

	// A file that changes an agent another file applied says so; the agent
	// is this file's from then on.
	doc = `{"version": 1, "source": {"repo": "github.com/acme/team-b", "path": "conduit.yaml"},
		"agents": {"a-bot": {"grants": ["search_documents"]}}}`
	c := byKey(plan(t, doc, st, false))["agent:a-bot"]
	if c.Action != ActionUpdate || !slices.Contains(c.Notes, "Applied from github.com/acme/team-a conduit.yaml until now. From now on it counts as this file's.") {
		t.Errorf("taking over: %+v", c)
	}
	// An agent applied with no source says that, not a file name.
	doc = `{"version": 1, "source": {"repo": "github.com/acme/team-b", "path": "conduit.yaml"},
		"agents": {"local": {"grants": ["search_documents"]}}}`
	if c := byKey(plan(t, doc, st, false))["agent:local"]; c.Action != ActionUpdate ||
		!slices.Contains(c.Notes, "Applied with no source until now. From now on it counts as this file's.") {
		t.Errorf("taking over an agent applied with no source: %+v", c)
	}
	// Listing it unchanged changes nothing, the marker included.
	doc = `{"version": 1, "source": {"repo": "github.com/acme/team-b", "path": "conduit.yaml"}, "agents": {"a-bot": {"grants": []}}}`
	if c := byKey(plan(t, doc, st, false))["agent:a-bot"]; c.Action != ActionNoop {
		t.Errorf("listed by both files, unchanged: %+v", c)
	}
}

// A managed agent revoked in the dashboard keeps its policy rows, which
// decide nothing any more. A file that still lists the agent plans a new one
// (and says that one was revoked), a new policy for it, and no orphan.
func TestPlanAfterADashboardRevoke(t *testing.T) {
	revokedID := "id-revoked"
	st := State{
		Policies: []approvals.Policy{managedPolicy(policyRow("p-orphan", "lookup_user", &revokedID, "deny"), "lookup_user@helpdesk",
			approvals.PolicySpec{Tool: "lookup_user", Agent: ptr("helpdesk"), Mode: "deny"})},
		Revoked: map[string]time.Time{"helpdesk": time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC), "other": time.Now()},
	}
	doc := `{"version": 1, "agents": {"helpdesk": {"grants": []}},
		"policies": [{"tool": "lookup_user", "agent": "helpdesk", "mode": "deny"}]}`
	for _, prune := range []bool{false, true} {
		p := plan(t, doc, st, prune)
		got := byKey(p)
		if c := got["policy:lookup_user@helpdesk"]; c.Action != ActionCreate || len(p.Changes) != 2 || p.Summary.Delete != 0 {
			t.Errorf("prune %v: a new policy for the new agent, the old row left out: %+v", prune, p.Changes)
		}
		c := got["agent:helpdesk"]
		if c.Action != ActionCreate || !slices.Contains(c.Notes,
			"An agent with this key was revoked here on 2026-12-20. This creates a new one; remove it from the file to keep it revoked.") {
			t.Errorf("prune %v: create after a revoke: %+v", prune, c)
		}
		if len(p.Warnings) != 1 || p.Warnings[0] !=
			"Agent helpdesk was revoked in this workspace, and the file still lists it, so apply creates it again with new credentials. Remove it from the file to keep it revoked." {
			t.Errorf("prune %v: warnings %q", prune, p.Warnings)
		}
	}
}

// Without mcp_key.days a key lasts MCP_KEY_TTL exactly, as in the dashboard,
// even when that is not whole days.
func TestPlanMCPKeyLifetime(t *testing.T) {
	for ttl, want := range map[time.Duration]string{
		12 * time.Hour:   "lasts 12 hours",
		36 * time.Hour:   "lasts 36 hours",
		24 * time.Hour:   "lasts 1 day",
		2160 * time.Hour: "lasts 90 days",
		time.Duration(0): "lasts 90 days",
		90 * time.Minute: "lasts 90 minutes",
	} {
		rules := testRules()
		rules.MCPKeyTTL = ttl
		w := MCPKeyWant{}
		if got := w.TTL(rules); ttl > 0 && got != ttl {
			t.Errorf("TTL %v: %v", ttl, got)
		}
		p, err := Compute(decode(t, `{"version": 1, "agents": {"k": {"grants": [], "mcp_key": {}}}}`), State{}, false, rules)
		if err != nil || !strings.Contains(strings.Join(p.Changes[0].Notes, " "), "MCP key that "+want+".") {
			t.Errorf("TTL %v: %v %+v", ttl, err, p)
		}
	}
	days := 30
	if got := (&MCPKeyWant{Days: &days}).TTL(testRules()); got != 30*24*time.Hour {
		t.Errorf("days: %v", got)
	}
}

// Create-only settings are mentioned where they could be expected to act
// (adopting an agent), not on every later change to it.
func TestPlanCreateOnlyNote(t *testing.T) {
	st := State{Agents: []store.Agent{managedAs(agentRow("id-1", "triage"), "triage", store.AgentSpec{Name: "triage"})}}
	p := plan(t, `{"version": 1, "agents": {"triage": {"grants": ["search_documents"], "sample_people": true, "mcp_key": {}}}}`, st, false)
	if c := p.Changes[0]; c.Action != ActionUpdate || len(c.Notes) != 0 {
		t.Errorf("an update of a managed agent: %+v", c)
	}
	st = State{Agents: []store.Agent{agentRow("id-1", "triage")}}
	p = plan(t, `{"version": 1, "agents": {"triage": {"grants": [], "sample_people": true, "mcp_key": {}}}}`, st, false)
	if c := p.Changes[0]; c.Action != ActionAdopt ||
		!slices.Contains(c.Notes, "sample_people and mcp_key only apply when the agent is created, so the apply ignores them here.") {
		t.Errorf("adopt: %+v", c)
	}
}

func TestPlanWarningsCount(t *testing.T) {
	st := State{Agents: []store.Agent{
		managedAs(agentRow("id-1", "one"), "one", store.AgentSpec{Name: "one"}),
		managedAs(agentRow("id-2", "two"), "two", store.AgentSpec{Name: "two"}),
	}}
	p := plan(t, `{"version": 1}`, st, false)
	if len(p.Warnings) != 1 || p.Warnings[0] !=
		"Managed by this file but no longer in it, so left as they are: agents one and two. Apply with prune (conduit apply --prune) to revoke them." {
		t.Errorf("%q", p.Warnings)
	}
}
