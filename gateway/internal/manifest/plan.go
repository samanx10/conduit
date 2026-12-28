package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/upstream"
)

// Actions a plan can hold.
const (
	ActionCreate = "create"
	ActionUpdate = "update"
	ActionAdopt  = "adopt"
	ActionNoop   = "noop"
	ActionDelete = "delete"
)

// Kinds of resource a manifest manages.
const (
	KindServer = "server"
	KindAgent  = "agent"
	KindPolicy = "policy"
)

// State is what a plan starts from: the workspace's agents that are not
// revoked (revoked ones are invisible to config as code) and every policy.
// Revoked is when the last revoked agent with each key was revoked, so a
// plan can say that it creates one again. RevokedAdopts is, for the ids the
// file's adopts name, the key each revoked agent among them was managed
// with: an adopt whose agent its key managed until a revoke is done, not
// wrong.
type State struct {
	Servers       []upstream.Current
	Agents        []store.Agent
	Policies      []approvals.Policy
	Revoked       map[string]time.Time
	RevokedAdopts map[string]string
}

// FieldChange is one field a change sets. From is null for a create.
type FieldChange struct {
	Field string `json:"field"`
	From  any    `json:"from"`
	To    any    `json:"to"`
}

// Change is what a plan does to one resource.
type Change struct {
	Kind   string        `json:"kind"`
	Key    string        `json:"key"`
	Action string        `json:"action"`
	ID     *string       `json:"id"`
	Fields []FieldChange `json:"fields"`
	Notes  []string      `json:"notes"`
}

// Summary counts a plan's changes by action.
type Summary struct {
	Create int `json:"create"`
	Update int `json:"update"`
	Adopt  int `json:"adopt"`
	Delete int `json:"delete"`
	Noop   int `json:"noop"`
}

// Changed is how many changes are not noops.
func (s Summary) Changed() int { return s.Create + s.Update + s.Adopt + s.Delete }

// Plan is what applying a manifest would do. PlanID hashes the canonical
// manifest, prune, and the current state of every resource the plan touches,
// so an apply sent with If-Match: <plan_id> is refused if anything moved.
type Plan struct {
	PlanID   string   `json:"plan_id"`
	Changes  []Change `json:"changes"`
	Summary  Summary  `json:"summary"`
	Warnings []string `json:"warnings"`
	// PendingServers are the file's servers whose tools haven't been read, so
	// their names in grants and policies are not checked yet.
	PendingServers []string `json:"pending_servers,omitempty"`

	steps []step
}

// step is one change and what Apply needs to make it.
type step struct {
	change  int
	server  *ServerWant       // server create, update, adopt, noop
	srv     *upstream.Current // server update, adopt, noop, delete
	reviews []upstream.Review // server: what read_only changes
	agent   *AgentWant        // agent create, update, adopt, noop
	cur     *store.Agent      // agent update, adopt, noop, delete
	policy  *PolicyWant       // policy create, update, adopt, noop
	pol     *approvals.Policy // policy update, adopt, noop, delete
	// A policy's agent: an existing agent's id, or the key of one this apply
	// creates. Both empty: every agent.
	agentID, newAgent string
}

// entry is a change before ordering.
type entry struct {
	Change
	step
	tool, agentKey string // policy order
}

// Compute plans d against st. With prune, resources this file manages but
// no longer lists are removed; what another file manages is left alone.
// Errors are *Error: 400 invalid_manifest for a policy naming an agent that
// doesn't exist or an adopt naming an agent that can't be adopted, 409
// ambiguous_adopt when a file agent could adopt more than one dashboard agent.
func Compute(d *Desired, st State, prune bool, rules Rules) (*Plan, error) {
	managed := map[string]*store.Agent{}
	byName := map[string][]*store.Agent{}
	byID := map[string]*store.Agent{}
	for i := range st.Agents {
		a := &st.Agents[i]
		byID[a.ID] = a
		if a.Marker != nil {
			managed[a.ConfigKey] = a
		} else {
			byName[a.Name] = append(byName[a.Name], a)
		}
	}
	var entries []entry
	warnings := []string{}
	gone := planServers(d, st, prune, &entries, &warnings)
	policies := slices.DeleteFunc(livePolicies(st), func(p *approvals.Policy) bool { return gone[serverOf(p.Tool)] })
	var removed []Problem
	for _, a := range d.Agents {
		for _, t := range a.Spec.Grants {
			if gone[serverOf(t)] {
				removed = append(removed, Problem{Code: "unknown_tool", Path: "agents." + a.Key + ".grants", Detail: fmt.Sprintf(
					"Server %s is not in the file, so prune removes it and %s with it. Remove the grant, or put the server back.", serverOf(t), t)})
			}
		}
	}
	for _, p := range d.Policies {
		if gone[serverOf(p.Spec.Tool)] {
			removed = append(removed, Problem{Code: "unknown_tool", Path: p.Path + ".tool", Detail: fmt.Sprintf(
				"Server %s is not in the file, so prune removes it and %s with it. Remove this policy, or put the server back.", serverOf(p.Spec.Tool), p.Spec.Tool)})
		}
	}
	if len(removed) > 0 {
		return nil, invalid(removed, 0)
	}

	// adopt names the dashboard agent a key takes over, so these are settled
	// before any name is matched: an agent adopt names is no one else's.
	adopts, spent, bad := adoptions(d, st, managed, byID)
	if len(bad) > 0 {
		return nil, invalid(bad, 0)
	}
	claimed := map[string]string{} // dashboard agent id -> the key adopting it
	named := map[string]bool{}     // dashboard agent ids an adopt names
	for key, a := range adopts {
		claimed[a.ID], named[a.ID] = key, true
	}

	inFile := map[string]bool{}
	agentIDs := map[string]string{} // key -> id of the agent it matches
	var again []string              // keys of revoked agents the file creates again
	for i := range d.Agents {
		w := &d.Agents[i]
		inFile[w.Key] = true
		if a, ok := managed[w.Key]; ok {
			e := agentEntry(w, a, "", d.Source)
			switch {
			case spent[w.Key]:
				e.Notes = append(e.Notes, spentNote(w.Adopt))
			case w.Adopt != "":
				// Settled by adoptions: this is the agent adopt names.
				e.Notes = append(e.Notes, "adopt is done: this file manages the agent with this key, so adopt changes nothing now. You can remove it.")
			}
			entries = append(entries, e)
			agentIDs[w.Key] = a.ID
			continue
		}
		if spent[w.Key] {
			// The agent adopt named was this key's until a revoke. adopt
			// pinned that one agent, so no other is matched by name: the key
			// gets a new agent, as any revoked key the file lists does.
			if _, ok := st.Revoked[w.Key]; ok {
				again = append(again, w.Key)
			}
			e := createAgentEntry(w, rules, st.Revoked)
			e.Notes = append(e.Notes, spentNote(w.Adopt))
			entries = append(entries, e)
			continue
		}
		if a, ok := adopts[w.Key]; ok {
			entries = append(entries, agentEntry(w, a, adoptByID, d.Source))
			agentIDs[w.Key] = a.ID
			continue
		}
		var candidates []*store.Agent
		for _, a := range byName[w.Spec.Name] {
			if !named[a.ID] {
				candidates = append(candidates, a)
			}
		}
		switch {
		case len(candidates) > 1:
			ids := make([]string, len(candidates))
			for j, c := range candidates {
				ids[j] = c.ID
			}
			return nil, refuse(http.StatusConflict, "ambiguous_adopt", "agents."+w.Key, fmt.Sprintf(
				"%d agents made in the dashboard are named %s, so agents.%s can't tell which one to adopt. Add adopt: <id> to agents.%s with the one it takes over (%s), or rename all but one in the dashboard.",
				len(candidates), quoted(w.Spec.Name), w.Key, w.Key, quoteList(ids)))
		case len(candidates) == 1:
			a := candidates[0]
			if other, taken := claimed[a.ID]; taken {
				return nil, refuse(http.StatusConflict, "ambiguous_adopt", "agents."+w.Key, fmt.Sprintf(
					"agents.%s and agents.%s are both named %s, and so is one agent made in the dashboard (%s). Only one of them can adopt it: add adopt: %s to that one, or give the other another name.",
					other, w.Key, quoted(w.Spec.Name), a.ID, a.ID))
			}
			claimed[a.ID] = w.Key
			entries = append(entries, agentEntry(w, a, adoptByName, d.Source))
			agentIDs[w.Key] = a.ID
		default:
			if _, ok := st.Revoked[w.Key]; ok {
				again = append(again, w.Key)
			}
			entries = append(entries, createAgentEntry(w, rules, st.Revoked))
		}
	}

	if len(again) > 0 {
		warnings = append(warnings, fmt.Sprintf(
			"%s %s revoked in this workspace, and the file still lists %s, so apply creates %s again with new credentials. Remove %s from the file to keep %s revoked.",
			nameList("Agent", again), wasWere(len(again)), them(len(again)), them(len(again)), them(len(again)), them(len(again))))
	}
	pruned := map[string]bool{}
	// Prune only touches what this file manages: resources another file
	// applied last are that file's to remove, and are only named.
	var left, elsewhere []string
	for key, a := range managed {
		if inFile[key] {
			continue
		}
		if !sameFile(a.Marker.Source, d.Source) {
			elsewhere = append(elsewhere, fmt.Sprintf("agent %s (%s)", key, fileName(a.Marker.Source)))
			continue
		}
		if !prune {
			left = append(left, key)
			continue
		}
		pruned[key] = true
		entries = append(entries, entry{
			Change: Change{Kind: KindAgent, Key: key, Action: ActionDelete, ID: &a.ID, Fields: []FieldChange{},
				Notes: []string{"Not in the file, so prune revokes it: its client secret, tokens and MCP keys stop working at once."}},
			step: step{cur: a},
		})
	}
	if len(left) > 0 {
		sort.Strings(left)
		warnings = append(warnings, fmt.Sprintf("Managed by this file but no longer in it, so left as %s: %s. Apply with prune (conduit apply --prune) to revoke %s.",
			itIs(len(left)), nameList("agent", left), them(len(left))))
	}

	// Policies: identity is (tool, agent). The table keeps that unique, so a
	// match is at most one row, managed or made in the dashboard.
	byIdentity := map[string]*approvals.Policy{}
	for _, pol := range policies {
		byIdentity[identity(pol.Tool, deref(pol.AgentID))] = pol
	}
	var problems []Problem
	matched := map[string]bool{}
	for i := range d.Policies {
		w := &d.Policies[i]
		var agentID, newAgent string
		if k := w.Spec.Agent; k != nil {
			switch {
			case inFile[*k]:
				if id, ok := agentIDs[*k]; ok {
					agentID = id
				} else {
					newAgent = *k
				}
			case pruned[*k]:
				problems = append(problems, Problem{Code: "unknown_agent", Path: w.Path + ".agent", Detail: fmt.Sprintf(
					"Agent %s is not in the file, so prune revokes it. Remove this policy too, or put the agent back.", *k)})
				continue
			case managed[*k] != nil:
				agentID = managed[*k].ID
			default:
				problems = append(problems, Problem{Code: "unknown_agent", Path: w.Path + ".agent", Detail: fmt.Sprintf(
					"No agent with key %s in this file or managed in code in this workspace.", quoted(*k))})
				continue
			}
		}
		var cur *approvals.Policy
		if newAgent == "" {
			cur = byIdentity[identity(w.Spec.Tool, agentID)]
		}
		if cur != nil {
			matched[cur.ID] = true
		}
		entries = append(entries, policyEntry(w, cur, agentID, newAgent, d.Source))
	}
	if len(problems) > 0 {
		return nil, invalid(problems, 0)
	}
	left = nil
	for _, pol := range policies {
		if pol.Marker == nil || matched[pol.ID] {
			continue
		}
		if !sameFile(pol.Marker.Source, d.Source) {
			elsewhere = append(elsewhere, fmt.Sprintf("policy %s (%s)", pol.Marker.Key, fileName(pol.Marker.Source)))
			continue
		}
		if !prune {
			left = append(left, pol.Marker.Key)
			continue
		}
		var applied approvals.PolicySpec
		_ = json.Unmarshal(pol.Marker.Spec, &applied)
		entries = append(entries, entry{
			Change: Change{Kind: KindPolicy, Key: pol.Marker.Key, Action: ActionDelete, ID: &pol.ID, Fields: []FieldChange{},
				Notes: []string{"Not in the file, so prune removes it: the tool's risk decides again."}},
			step:     step{pol: pol},
			tool:     pol.Tool,
			agentKey: deref(applied.Agent),
		})
	}
	if len(left) > 0 {
		sort.Strings(left)
		warnings = append(warnings, fmt.Sprintf("Managed by this file but no longer in it, so left as %s: %s. Apply with prune (conduit apply --prune) to remove %s.",
			itIs(len(left)), nameList("policy", left), them(len(left))))
	}
	if prune && len(elsewhere) > 0 {
		sort.Strings(elsewhere)
		warnings = append(warnings, fmt.Sprintf("Managed by another file, so prune leaves %s alone: %s.", them(len(elsewhere)), quoteList(elsewhere)))
	}

	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.Kind != b.Kind {
			return kindOrder[a.Kind] < kindOrder[b.Kind]
		}
		if a.Kind != KindPolicy {
			return a.Key < b.Key
		}
		if a.tool != b.tool {
			return a.tool < b.tool
		}
		if (a.agentKey == "") != (b.agentKey == "") {
			return a.agentKey == ""
		}
		return a.agentKey < b.agentKey
	})
	p := &Plan{Changes: make([]Change, 0, len(entries)), Warnings: warnings, PendingServers: pendingServers(d.Servers, rules)}
	for i, e := range entries {
		e.step.change = i
		p.Changes = append(p.Changes, e.Change)
		p.steps = append(p.steps, e.step)
		switch e.Action {
		case ActionCreate:
			p.Summary.Create++
		case ActionUpdate:
			p.Summary.Update++
		case ActionAdopt:
			p.Summary.Adopt++
		case ActionDelete:
			p.Summary.Delete++
		default:
			p.Summary.Noop++
		}
	}
	if rules.MaxAgents > 0 {
		agentDeletes := 0
		agentCreates := 0
		for _, c := range p.Changes {
			if c.Kind == KindAgent && c.Action == ActionDelete {
				agentDeletes++
			}
			if c.Kind == KindAgent && c.Action == ActionCreate {
				agentCreates++
			}
		}
		if n := len(st.Agents) - agentDeletes + agentCreates; agentCreates > 0 && n > rules.MaxAgents {
			p.Warnings = append(p.Warnings, fmt.Sprintf(
				"This would make %d active agents, and the workspace allows %d, so apply will refuse. Revoke some first, or apply with prune.",
				n, rules.MaxAgents))
		}
	}
	p.PlanID = planID(d, prune, p)
	return p, nil
}

var kindOrder = map[string]int{KindServer: 0, KindAgent: 1, KindPolicy: 2}

func identity(tool, agentID string) string { return tool + "\x00" + agentID }

// livePolicies are the policies of every agent and of agents that are not
// revoked. A revoked agent keeps its rows (and their markers), but they decide
// nothing any more, and a file that names its key again means a new agent.
func livePolicies(st State) []*approvals.Policy {
	active := make(map[string]bool, len(st.Agents))
	for _, a := range st.Agents {
		active[a.ID] = true
	}
	out := make([]*approvals.Policy, 0, len(st.Policies))
	for i := range st.Policies {
		if pol := &st.Policies[i]; pol.AgentID == nil || active[*pol.AgentID] {
			out = append(out, pol)
		}
	}
	return out
}

// sameFile reports whether two sources name the same file: the same
// repository and path (the commit doesn't matter). A source with neither,
// or none at all, is only the same as another like it.
func sameFile(a, b *store.Source) bool {
	var ar, ap, br, bp string
	if a != nil {
		ar, ap = a.Repo, a.Path
	}
	if b != nil {
		br, bp = b.Repo, b.Path
	}
	return ar == br && ap == bp
}

// fileName is a source as a person reads it: github.com/acme/agents
// conduit.yaml, either half alone, or "applied with no source".
// hasSource is true when s names a repo or a path: what fileName prints.
func hasSource(s *store.Source) bool { return s != nil && (s.Repo != "" || s.Path != "") }

func fileName(s *store.Source) string {
	var parts []string
	if s != nil {
		for _, p := range []string{s.Repo, s.Path} {
			if p != "" {
				parts = append(parts, p)
			}
		}
	}
	if len(parts) == 0 {
		return "applied with no source"
	}
	return strings.Join(parts, " ")
}

// nameList is "agent a" or "agents a and b".
func nameList(kind string, names []string) string {
	if len(names) != 1 {
		kind += "s"
		if strings.HasSuffix(kind, "ys") {
			kind = strings.TrimSuffix(kind, "ys") + "ies"
		}
	}
	return kind + " " + quoteList(names)
}

func them(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}

func wasWere(n int) string {
	if n == 1 {
		return "was"
	}
	return "were"
}

func itIs(n int) string {
	if n == 1 {
		return "it is"
	}
	return "they are"
}

// adoptions settles each file agent's adopt: the dashboard agent it takes
// over, by key. adopt is for a key no agent is managed with yet, and names an
// active, unmanaged agent of this workspace (st holds no other workspace's
// agents and no revoked ones, so an id from either is simply not found, and
// the answer doesn't tell which). Once the key manages the agent adopt
// names, adopt is done and only noted. It stays done when that agent is
// revoked later (spent, by key): the key is then like any other revoked key
// the file lists, so a revoke in the dashboard never makes the file invalid.
func adoptions(d *Desired, st State, managed, byID map[string]*store.Agent) (map[string]*store.Agent, map[string]bool, []Problem) {
	out := map[string]*store.Agent{}
	spent := map[string]bool{}
	var problems []Problem
	for _, w := range d.Agents {
		if w.Adopt == "" {
			continue
		}
		path := "agents." + w.Key + ".adopt"
		a := byID[w.Adopt]
		key, revoked := st.RevokedAdopts[w.Adopt]
		switch cur := managed[w.Key]; {
		case cur != nil && cur.ID == w.Adopt:
			// Done: the key manages it.
		case a == nil && revoked && key == w.Key:
			// Done, then revoked: the key managed it until then.
			spent[w.Key] = true
		case cur != nil:
			problems = append(problems, Problem{Code: "invalid_adopt", Path: path, Detail: fmt.Sprintf(
				"agents.%s already manages agent %s, so it can't adopt %s. Remove adopt, or use another key for that agent.",
				w.Key, cur.ID, w.Adopt)})
		case a == nil:
			problems = append(problems, Problem{Code: "invalid_adopt", Path: path, Detail: fmt.Sprintf(
				"No active agent in this workspace has id %s. A revoked agent can't be adopted: remove adopt to create a new agent with this key.",
				w.Adopt)})
		case a.Marker != nil:
			problems = append(problems, Problem{Code: "invalid_adopt", Path: path, Detail: fmt.Sprintf(
				"Agent %s is already managed in code with key %s. Use that key in the file instead of adopt, or stop managing it in the dashboard first.",
				w.Adopt, a.ConfigKey)})
		default:
			out[w.Key] = a
		}
	}
	return out, spent, problems
}

// spentNote is the note on a key whose adopt names the agent it managed
// until someone revoked it.
func spentNote(id string) string {
	return fmt.Sprintf("adopt names agent %s, which this key managed until it was revoked, so adopt changes nothing now. You can remove it.", id)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// How an agent entry adopts a dashboard agent: not at all, by name, or by
// the id adopt names.
const (
	adoptByName = "name"
	adoptByID   = "id"
)

func agentEntry(w *AgentWant, a *store.Agent, adopt string, src *store.Source) entry {
	cur, want := a.Spec(), w.Spec
	fields := []FieldChange{}
	if cur.Name != want.Name {
		fields = append(fields, FieldChange{"name", cur.Name, want.Name})
	}
	if cur.Description != want.Description {
		fields = append(fields, FieldChange{"description", cur.Description, want.Description})
	}
	if !slices.Equal(cur.Grants, want.Grants) {
		fields = append(fields, FieldChange{"grants", cur.Grants, want.Grants})
	}
	if !slices.Equal(cur.Groups, want.Groups) {
		fields = append(fields, FieldChange{"groups", cur.Groups, want.Groups})
	}
	notes := []string{}
	action := ActionUpdate
	switch {
	case adopt != "":
		action = ActionAdopt
		if adopt == adoptByID {
			notes = append(notes, fmt.Sprintf("Adopts %s (%s), made in the dashboard, by the id adopt names. From now on this file manages it.",
				quoted(a.Name), a.ID))
		} else {
			notes = append(notes, fmt.Sprintf("Adopts %s, made in the dashboard. From now on this file manages it.", quoted(a.Name)))
		}
		// Said once, where someone could expect them to act.
		notes = append(notes, createOnlyNote(w)...)
	case len(fields) == 0 && a.ConfigKey == w.Key && agentMarkerIs(a.Marker, want):
		action = ActionNoop
	case len(fields) == 0 && a.Managed != nil && len(a.Managed.Drift) > 0:
		// The file already has what was changed here (an export of a
		// drifted workspace): it takes those values on, nothing changes.
		action = ActionAdopt
		notes = append(notes, fmt.Sprintf("Takes the changes made here (%s) into the file. Nothing on the agent changes.",
			strings.Join(a.Managed.Drift, ", ")))
	case len(fields) == 0:
		notes = append(notes, "Already matches the file. The apply records it as applied.")
	case a.Managed != nil && len(a.Managed.Drift) > 0:
		notes = append(notes, fmt.Sprintf("Changed in the dashboard since the last apply: %s. This apply puts back the file's values.",
			strings.Join(a.Managed.Drift, ", ")))
	}
	if action != ActionNoop {
		notes = append(notes, movesNote(a.Marker, src)...)
	}
	return entry{
		Change: Change{Kind: KindAgent, Key: w.Key, Action: action, ID: &a.ID, Fields: fields, Notes: notes},
		step:   step{agent: w, cur: a},
	}
}

// agentMarkerIs reports whether a marker's spec is want: when it isn't, an
// apply rewrites the marker even if the agent itself already matches.
func agentMarkerIs(m *store.Marker, want store.AgentSpec) bool {
	if m == nil {
		return false
	}
	var applied store.AgentSpec
	if json.Unmarshal(m.Spec, &applied) != nil {
		return false
	}
	return len(want.Diff(applied)) == 0
}

// movesNote says when a resource another file applied last is now changed
// from this one: from then on, prune from that file leaves it alone.
func movesNote(m *store.Marker, src *store.Source) []string {
	if m == nil || sameFile(m.Source, src) {
		return nil
	}
	if !hasSource(m.Source) {
		return []string{"Applied with no source until now. From now on it counts as this file's."}
	}
	return []string{fmt.Sprintf("Applied from %s until now. From now on it counts as this file's.", fileName(m.Source))}
}

func createOnlyNote(w *AgentWant) []string {
	var set []string
	if w.SamplePeople {
		set = append(set, "sample_people")
	}
	if w.MCPKey != nil {
		set = append(set, "mcp_key")
	}
	if len(set) == 0 {
		return nil
	}
	verb := "applies"
	if len(set) > 1 {
		verb = "apply"
	}
	return []string{fmt.Sprintf("%s only %s when the agent is created, so the apply ignores %s here.", quoteList(set), verb, them(len(set)))}
}

func createAgentEntry(w *AgentWant, rules Rules, revoked map[string]time.Time) entry {
	s := w.Spec
	fields := []FieldChange{{"name", nil, s.Name}}
	if s.Description != "" {
		fields = append(fields, FieldChange{"description", nil, s.Description})
	}
	fields = append(fields, FieldChange{"grants", nil, s.Grants})
	if len(s.Groups) > 0 {
		fields = append(fields, FieldChange{"groups", nil, s.Groups})
	}
	notes := []string{"Creates the agent with a new client secret. The apply output shows it once."}
	if at, ok := revoked[w.Key]; ok {
		notes = append(notes, fmt.Sprintf("An agent with this key was revoked here on %s. This creates a new one; remove it from the file to keep it revoked.",
			at.UTC().Format("2006-01-02")))
	}
	if w.MCPKey != nil {
		notes = append(notes, fmt.Sprintf("Also creates an MCP key that lasts %s.", lasts(w.MCPKey.TTL(rules))))
	}
	if w.SamplePeople {
		notes = append(notes, "Adds the sample company's people if the workspace has none.")
	}
	return entry{
		Change: Change{Kind: KindAgent, Key: w.Key, Action: ActionCreate, Fields: fields, Notes: notes},
		step:   step{agent: w},
	}
}

// TTL is how long the key lasts: mcp_key.days, or else the gateway's
// MCP_KEY_TTL exactly as POST /v1/agents uses it (it can be hours).
func (k *MCPKeyWant) TTL(rules Rules) time.Duration {
	if k.Days != nil {
		return time.Duration(*k.Days) * 24 * time.Hour
	}
	if rules.MCPKeyTTL > 0 {
		return rules.MCPKeyTTL
	}
	return 90 * 24 * time.Hour
}

// lasts is a key's lifetime in words, in the largest whole unit: 90 days,
// 36 hours, 90 minutes.
func lasts(d time.Duration) string {
	unit, size := "minute", time.Minute
	switch {
	case d%(24*time.Hour) == 0:
		unit, size = "day", 24*time.Hour
	case d%time.Hour == 0:
		unit, size = "hour", time.Hour
	}
	if n := d / size; n != 1 {
		return fmt.Sprintf("%d %ss", n, unit)
	}
	return "1 " + unit
}

func policyEntry(w *PolicyWant, cur *approvals.Policy, agentID, newAgent string, src *store.Source) entry {
	e := entry{
		Change:   Change{Kind: KindPolicy, Key: w.Key(), Fields: []FieldChange{}, Notes: []string{}},
		step:     step{policy: w, pol: cur, agentID: agentID, newAgent: newAgent},
		tool:     w.Spec.Tool,
		agentKey: deref(w.Spec.Agent),
	}
	want := w.Spec
	if cur == nil {
		e.Action = ActionCreate
		e.Fields = append(e.Fields, FieldChange{"mode", nil, want.Mode})
		if want.TTLSeconds != nil {
			e.Fields = append(e.Fields, FieldChange{"ttl_seconds", nil, *want.TTLSeconds})
		}
		if want.RequireDistinct {
			e.Fields = append(e.Fields, FieldChange{"require_distinct_from_creator", nil, true})
		}
		return e
	}
	e.ID = &cur.ID
	have := cur.Spec(want.Agent)
	for _, f := range have.Diff(want) {
		switch f {
		case "mode":
			e.Fields = append(e.Fields, FieldChange{f, have.Mode, want.Mode})
		case "ttl_seconds":
			e.Fields = append(e.Fields, FieldChange{f, intOrNil(have.TTLSeconds), intOrNil(want.TTLSeconds)})
		case "require_distinct_from_creator":
			e.Fields = append(e.Fields, FieldChange{f, have.RequireDistinct, want.RequireDistinct})
		}
	}
	switch {
	case cur.Marker == nil:
		e.Action = ActionAdopt
		e.Notes = append(e.Notes, "Adopts the policy made in the dashboard. From now on this file manages it.")
	case len(e.Fields) == 0 && cur.Marker.Key == w.Key() && policyMarkerIs(cur.Marker, want):
		e.Action = ActionNoop
	case len(e.Fields) == 0 && cur.Managed != nil && len(cur.Managed.Drift) > 0:
		e.Action = ActionAdopt
		e.Notes = append(e.Notes, fmt.Sprintf("Takes the changes made here (%s) into the file. Nothing on the policy changes.",
			strings.Join(cur.Managed.Drift, ", ")))
	case len(e.Fields) == 0:
		e.Action = ActionUpdate
		e.Notes = append(e.Notes, "Already matches the file. The apply records it as applied.")
	default:
		e.Action = ActionUpdate
		if cur.Managed != nil && len(cur.Managed.Drift) > 0 {
			e.Notes = append(e.Notes, fmt.Sprintf("Changed in the dashboard since the last apply: %s. This apply puts back the file's values.",
				strings.Join(cur.Managed.Drift, ", ")))
		}
	}
	if e.Action != ActionNoop {
		e.Notes = append(e.Notes, movesNote(cur.Marker, src)...)
	}
	return e
}

func policyMarkerIs(m *store.Marker, want approvals.PolicySpec) bool {
	var applied approvals.PolicySpec
	if json.Unmarshal(m.Spec, &applied) != nil {
		return false
	}
	return applied.Tool == want.Tool && deref(applied.Agent) == deref(want.Agent) && len(want.Diff(applied)) == 0
}

func intOrNil(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

// planID is the sha256 of the canonical manifest, prune, and each change's
// resource as it is now (its current spec and marker). The source is left
// out: a new commit with the same content plans the same.
func planID(d *Desired, prune bool, p *Plan) string {
	type agentDoc struct {
		Key          string          `json:"key"`
		Spec         store.AgentSpec `json:"spec"`
		Preset       string          `json:"preset"`
		SamplePeople bool            `json:"sample_people"`
		MCPKey       *MCPKeyWant     `json:"mcp_key"`
	}
	type resource struct {
		Kind    string        `json:"kind"`
		Key     string        `json:"key"`
		Action  string        `json:"action"`
		ID      *string       `json:"id"`
		Current any           `json:"current"`
		Marker  *store.Marker `json:"marker"`
	}
	doc := struct {
		Version   int                    `json:"version"`
		Prune     bool                   `json:"prune"`
		Servers   []ServerWant           `json:"servers,omitempty"`
		Agents    []agentDoc             `json:"agents"`
		Policies  []approvals.PolicySpec `json:"policies"`
		Resources []resource             `json:"resources"`
	}{Version: Version, Prune: prune, Servers: d.Servers, Agents: []agentDoc{}, Policies: []approvals.PolicySpec{}, Resources: []resource{}}
	for _, a := range d.Agents {
		doc.Agents = append(doc.Agents, agentDoc{a.Key, a.Spec, a.Preset, a.SamplePeople, a.MCPKey})
	}
	for _, pol := range d.Policies {
		doc.Policies = append(doc.Policies, pol.Spec)
	}
	for i, c := range p.Changes {
		r := resource{Kind: c.Kind, Key: c.Key, Action: c.Action, ID: c.ID}
		s := p.steps[i]
		switch {
		case s.srv != nil:
			// With its tools' definitions: an apply never reviews one the plan didn't see.
			r.Current, r.Marker = []any{s.srv.Spec, s.srv.HasCredential, s.srv.Tools}, s.srv.Marker
		case s.cur != nil:
			r.Current, r.Marker = s.cur.Spec(), s.cur.Marker
		case s.pol != nil:
			r.Current, r.Marker = s.pol.Spec(nil), s.pol.Marker
		}
		doc.Resources = append(doc.Resources, r)
	}
	b, _ := json.Marshal(doc)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
