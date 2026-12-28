package manifest

// A file's MCP servers (Phase 11, C2). The key is the server's slug, the
// prefix of its tools' names. The file says how to reach it and which tools
// only read; the credential is given to the server separately.
//
// A server's tools are only known once the gateway has read them, which it
// does after an apply commits. So a file that connects a server can name its
// tools in the same breath (they are "pending"), and plans, but agents and
// policies that use them apply only after a first apply of the servers.

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/upstream"
)

// ServerRules is what a manifest's servers are checked against; nil when the
// gateway has MCP servers switched off.
type ServerRules struct {
	// Check is the dashboard's own checks (upstream.Service.CheckSpec).
	Check func(slug string, in upstream.Spec) (upstream.Spec, error)
	// Imported is the servers whose tools have been read, by slug.
	Imported map[string]bool
	Max      int
}

// ServerWant is one server the file wants.
type ServerWant struct {
	Key  string        `json:"key"`
	Spec upstream.Spec `json:"spec"`
}

// ServerDoc is one server in a manifest. Name is left out when it is the key,
// auth when there is none.
type ServerDoc struct {
	Name     string             `json:"name,omitempty"`
	URL      string             `json:"url"`
	Auth     *upstream.SpecAuth `json:"auth,omitempty"`
	ReadOnly *[]string          `json:"read_only,omitempty"`
}

// maxServersInFile is more than any gateway lets a workspace connect.
const maxServersInFile = 200

func (d *decoder) servers(raw json.RawMessage) []ServerWant {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		d.add("invalid_type", "servers", "servers must be an object of MCP servers by short name.")
		return nil
	}
	if len(obj) == 0 {
		return nil
	}
	if d.rules.Servers == nil {
		d.add("servers_disabled", "servers", "MCP servers are switched off on this gateway (UPSTREAMS_ENABLED). Remove servers from the file.")
		return nil
	}
	if len(obj) > maxServersInFile {
		d.add("too_many_servers", "servers", "A manifest can hold at most %d servers.", maxServersInFile)
		return nil
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []ServerWant
	for _, key := range keys {
		path := join("servers", key)
		fields, ok := d.object(obj[key], path, "name", "url", "auth", "read_only")
		if !ok {
			continue
		}
		before := d.count()
		spec := upstream.Spec{}
		if raw, ok := present(fields, "name"); ok {
			spec.Name, _ = d.str(raw, path+".name")
		}
		if raw, ok := present(fields, "url"); ok {
			spec.URL, _ = d.str(raw, path+".url")
		} else {
			d.add("required", path+".url", "url is required.")
		}
		if raw, ok := present(fields, "auth"); ok {
			if auth, ok := d.object(raw, path+".auth", "kind", "header"); ok {
				if raw, ok := present(auth, "kind"); ok {
					spec.Auth.Kind, _ = d.str(raw, path+".auth.kind")
				}
				if raw, ok := present(auth, "header"); ok {
					spec.Auth.Header, _ = d.str(raw, path+".auth.header")
				}
			}
		}
		if raw, ok := present(fields, "read_only"); ok {
			if list, ok := d.strs(raw, path+".read_only"); ok {
				slices.Sort(list)
				list = slices.Compact(list)
				spec.ReadOnly = &list
			}
		}
		if d.count() != before {
			continue
		}
		checked, err := d.rules.Servers.Check(key, spec)
		if err != nil {
			d.add("invalid_value", path, "%s", err.Error())
			continue
		}
		out = append(out, ServerWant{Key: key, Spec: checked})
	}
	return out
}

// pendingServers are the file's servers whose tools nobody has read yet.
func pendingServers(want []ServerWant, rules Rules) []string {
	var out []string
	for _, w := range want {
		if rules.Servers != nil && !rules.Servers.Imported[w.Key] {
			out = append(out, w.Key)
		}
	}
	return out
}

// serverOf is the server a tool's name says it is from, "" for a built-in.
func serverOf(tool string) string {
	slug, _, ok := strings.Cut(tool, "__")
	if !ok {
		return ""
	}
	return slug
}

// unimported is the first use of a tool that no server has offered yet.
func unimported(d *Desired, rules Rules) *Error {
	missing := func(tool string) bool {
		_, known := rules.Tools[tool]
		return !known && serverOf(tool) != ""
	}
	say := func(path, what, tool string) *Error {
		return refuse(409, "sync_first", path, fmt.Sprintf(
			"%s %s, but no tools have been read from server %s yet. Apply the servers on their own first, give the server its credential if it needs one (conduit server set-credential %s), then apply again.",
			what, tool, serverOf(tool), serverOf(tool)))
	}
	for _, a := range d.Agents {
		for _, t := range a.Spec.Grants {
			if missing(t) {
				return say("agents."+a.Key+".grants", "Agent "+a.Key+" grants", t)
			}
		}
	}
	for _, p := range d.Policies {
		if missing(p.Spec.Tool) {
			return say(p.Path+".tool", "A policy is for", p.Spec.Tool)
		}
	}
	return nil
}

// serverEntry plans one server the file lists; cur is nil for a new one.
func serverEntry(w *ServerWant, cur *upstream.Current, src *store.Source) entry {
	e := entry{Change: Change{Kind: KindServer, Key: w.Key, Fields: []FieldChange{}, Notes: []string{}},
		step: step{server: w, srv: cur}}
	if cur == nil {
		e.Action = ActionCreate
		e.Fields = []FieldChange{{"name", nil, w.Spec.Name}, {"url", nil, w.Spec.URL}, {"auth", nil, w.Spec.Auth.String()}}
		e.Notes = append(e.Notes, "Connects the server. Its tools are read after the apply, and every tool not in read_only waits for approval.")
		if w.Spec.ReadOnly != nil && len(*w.Spec.ReadOnly) > 0 {
			e.Notes = append(e.Notes, "read_only takes effect on the next apply, once the tools have been read.")
		}
		return e
	}
	e.ID = &cur.ID
	have := cur.Spec
	if have.Name != w.Spec.Name {
		e.Fields = append(e.Fields, FieldChange{"name", have.Name, w.Spec.Name})
	}
	if have.URL != w.Spec.URL {
		e.Fields = append(e.Fields, FieldChange{"url", have.URL, w.Spec.URL})
	}
	if have.Auth != w.Spec.Auth {
		e.Fields = append(e.Fields, FieldChange{"auth", have.Auth.String(), w.Spec.Auth.String()})
	}
	if cur.MovesCredential(w.Spec) {
		e.Notes = append(e.Notes, fmt.Sprintf("The stored credential was not given for this, so the apply removes it. Set it again: conduit server set-credential %s.", w.Key))
	}
	planReviews(&e, w, cur)
	switch {
	case cur.Marker == nil:
		e.Action = ActionAdopt
		e.Notes = append(e.Notes, "Adopts the server connected in the dashboard. From now on this file manages it.")
	case len(e.Fields) == 0 && cur.Marker.Key == w.Key && serverMarkerIs(cur.Marker, w.Spec):
		e.Action = ActionNoop
	default:
		e.Action = ActionUpdate
		if len(e.Fields) == 0 {
			e.Notes = append(e.Notes, "Already matches the file. The apply records it as applied.")
		}
	}
	if e.Action != ActionNoop {
		e.Notes = append(e.Notes, movesNote(cur.Marker, src)...)
	}
	return e
}

// planReviews is what read_only changes. It reviews a tool nobody has looked
// at, but never accepts a changed definition: a file applied on every merge
// would approve it unseen.
func planReviews(e *entry, w *ServerWant, cur *upstream.Current) {
	if w.Spec.ReadOnly == nil {
		return
	}
	listed := map[string]bool{}
	for _, name := range *w.Spec.ReadOnly {
		listed[name] = true
	}
	found := map[string]bool{}
	after := []string{}
	var changed []string
	for _, t := range cur.Tools {
		found[t.UpstreamName] = true
		low := t.State == store.ReviewOK && t.Risk == "low"
		switch {
		case listed[t.UpstreamName] && t.State == store.ReviewChanged:
			changed = append(changed, t.UpstreamName)
		case listed[t.UpstreamName] && !low:
			e.reviews = append(e.reviews, upstream.Review{Name: t.Name, SpecHash: t.Hash, Risk: "low"})
			low = true
		case !listed[t.UpstreamName] && low:
			e.reviews = append(e.reviews, upstream.Review{Name: t.Name, SpecHash: t.Hash, Risk: "high"})
			low = false
		}
		if low {
			after = append(after, t.UpstreamName)
		}
	}
	slices.Sort(after)
	if !slices.Equal(after, *cur.Spec.ReadOnly) {
		e.Fields = append(e.Fields, FieldChange{"read_only", *cur.Spec.ReadOnly, after})
	}
	if len(changed) > 0 {
		e.Notes = append(e.Notes, fmt.Sprintf("Changed since it was reviewed, so apply leaves it waiting for approval: %s. Look at it on the Tools page.", quoteList(changed)))
	}
	var missing []string
	for _, name := range *w.Spec.ReadOnly {
		if !found[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 && len(cur.Tools) > 0 {
		e.Notes = append(e.Notes, fmt.Sprintf("The server offers no tool named %s, so read_only does nothing for it.", quoteList(missing)))
	}
}

func serverMarkerIs(m *store.Marker, want upstream.Spec) bool {
	a, errA := json.Marshal(want)
	var applied upstream.Spec
	if json.Unmarshal(m.Spec, &applied) != nil {
		return false
	}
	b, errB := json.Marshal(applied)
	return errA == nil && errB == nil && string(a) == string(b)
}

// planServers adds the file's servers and, with prune, the ones it managed
// and no longer lists. It returns the slugs prune removes.
func planServers(d *Desired, st State, prune bool, entries *[]entry, warnings *[]string) map[string]bool {
	have := map[string]*upstream.Current{}
	for i := range st.Servers {
		have[st.Servers[i].Slug] = &st.Servers[i]
	}
	inFile := map[string]bool{}
	for i := range d.Servers {
		w := &d.Servers[i]
		inFile[w.Key] = true
		cur := have[w.Key]
		*entries = append(*entries, serverEntry(w, cur, d.Source))
		if w.Spec.Auth.Kind == upstream.AuthHeader && (cur == nil || !cur.HasCredential || cur.MovesCredential(w.Spec)) {
			*warnings = append(*warnings, fmt.Sprintf(
				"Server %s has no credential yet, so its tools can't be read or called. After apply, run conduit server set-credential %s.", w.Key, w.Key))
		}
	}
	gone := map[string]bool{}
	var left, elsewhere []string
	for i := range st.Servers {
		s := &st.Servers[i]
		switch {
		case s.Marker == nil || inFile[s.Slug]:
		case !sameFile(s.Marker.Source, d.Source):
			elsewhere = append(elsewhere, fmt.Sprintf("server %s (%s)", s.Slug, fileName(s.Marker.Source)))
		case !prune:
			left = append(left, s.Slug)
		default:
			gone[s.Slug] = true
			*entries = append(*entries, entry{
				Change: Change{Kind: KindServer, Key: s.Slug, Action: ActionDelete, ID: &s.ID, Fields: []FieldChange{},
					Notes: []string{"Not in the file, so prune removes it, with its tools, their grants and their approval policies."}},
				step: step{srv: s},
			})
		}
	}
	if len(left) > 0 {
		*warnings = append(*warnings, fmt.Sprintf("Managed by this file but no longer in it, so left as %s: %s. Apply with prune (conduit apply --prune) to remove %s.",
			itIs(len(left)), nameList("server", left), them(len(left))))
	}
	if prune && len(elsewhere) > 0 {
		*warnings = append(*warnings, fmt.Sprintf("Managed by another file, so prune leaves %s alone: %s.", them(len(elsewhere)), quoteList(elsewhere)))
	}
	return gone
}

// exportServers writes every connected server.
func exportServers(list []upstream.Current) map[string]ServerDoc {
	if len(list) == 0 {
		return nil
	}
	out := map[string]ServerDoc{}
	for _, s := range list {
		doc := ServerDoc{URL: s.Spec.URL, ReadOnly: s.Spec.ReadOnly}
		if s.Spec.Name != s.Slug {
			doc.Name = s.Spec.Name
		}
		if s.Spec.Auth.Kind != upstream.AuthNone {
			doc.Auth = &s.Spec.Auth
		}
		out[s.Slug] = doc
	}
	return out
}
