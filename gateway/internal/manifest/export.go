package manifest

import (
	"sort"
	"strconv"
	"strings"

	"github.com/samanx10/conduit/gateway/internal/store"
)

// Manifest is a manifest on the wire: what Export writes, and the shape the
// CLI sends (Decode reads it field by field, strictly).
type Manifest struct {
	Version  int                  `json:"version"`
	Source   *store.Source        `json:"source,omitempty"`
	Servers  map[string]ServerDoc `json:"servers,omitempty"`
	Agents   map[string]AgentDoc  `json:"agents"`
	Policies []PolicyDoc          `json:"policies"`
}

// AgentDoc is one agent in a manifest. Name is left out when it is the key.
// Adopt is set only where a name can't tell dashboard agents apart.
type AgentDoc struct {
	Adopt       string   `json:"adopt,omitempty"`
	Name        string   `json:"name,omitempty"`
	Description string   `json:"description,omitempty"`
	Grants      []string `json:"grants"`
	Groups      []string `json:"groups,omitempty"`
}

// PolicyDoc is one approval policy in a manifest. Agent is left out for
// every agent.
type PolicyDoc struct {
	Tool            string  `json:"tool"`
	Agent           *string `json:"agent,omitempty"`
	Mode            string  `json:"mode"`
	TTLSeconds      *int    `json:"ttl_seconds,omitempty"`
	RequireDistinct bool    `json:"require_distinct_from_creator,omitempty"`
}

// Export writes a workspace as a manifest: every agent that is not revoked
// and every policy of one (or of every agent). Managed agents keep their key;
// the others get one made from their name (KeyFor), oldest agent first, so
// applying the export adopts them and changes nothing else. Dashboard agents
// that share a name also get adopt: their id, since a name can't say which
// key takes over which. No secrets.
func Export(st State) *Manifest {
	out := &Manifest{Version: Version, Servers: exportServers(st.Servers), Agents: map[string]AgentDoc{}, Policies: []PolicyDoc{}}
	taken := map[string]bool{}
	names := map[string]int{} // unmanaged agents by name
	for _, a := range st.Agents {
		if a.Marker != nil {
			taken[a.ConfigKey] = true
		} else {
			names[a.Name]++
		}
	}
	keys := map[string]string{} // agent id -> key
	for _, a := range st.Agents {
		key := a.ConfigKey
		if a.Marker == nil {
			key = freeKey(KeyFor(a.Name), taken)
			taken[key] = true
		}
		keys[a.ID] = key
		spec := a.Spec()
		doc := AgentDoc{Description: spec.Description, Grants: spec.Grants, Groups: spec.Groups}
		if spec.Name != key {
			doc.Name = spec.Name
		}
		if a.Marker == nil && names[a.Name] > 1 {
			doc.Adopt = a.ID
		}
		out.Agents[key] = doc
	}
	for _, pol := range st.Policies {
		doc := PolicyDoc{Tool: pol.Tool, Mode: pol.Mode, TTLSeconds: pol.TTLSeconds, RequireDistinct: pol.RequireDistinct}
		if pol.AgentID != nil {
			key, ok := keys[*pol.AgentID]
			if !ok {
				continue // a revoked agent's policy: it decides nothing any more
			}
			doc.Agent = &key
		}
		out.Policies = append(out.Policies, doc)
	}
	sort.SliceStable(out.Policies, func(i, j int) bool {
		a, b := out.Policies[i], out.Policies[j]
		if a.Tool != b.Tool {
			return a.Tool < b.Tool
		}
		if (a.Agent == nil) != (b.Agent == nil) {
			return a.Agent == nil
		}
		return a.Agent != nil && *a.Agent < *b.Agent
	})
	return out
}

// KeyFor makes an agent key from a name: lowercase letters and digits, runs
// of anything else as one dash, at most 63 characters ("Triage bot" is
// triage-bot). A name with nothing usable is "agent".
func KeyFor(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		default:
			dash = true
		}
		if b.Len() >= 63 {
			break
		}
	}
	key := strings.TrimRight(b.String(), "-")
	if len(key) > 63 {
		key = strings.TrimRight(key[:63], "-")
	}
	if key == "" {
		return "agent"
	}
	return key
}

// freeKey is base, or base-2, base-3 ... the first not taken, shortened so
// it stays a valid key.
func freeKey(base string, taken map[string]bool) string {
	if !taken[base] {
		return base
	}
	for n := 2; ; n++ {
		suffix := "-" + strconv.Itoa(n)
		stem := base
		if len(stem)+len(suffix) > 63 {
			stem = strings.TrimRight(stem[:63-len(suffix)], "-")
		}
		if key := stem + suffix; !taken[key] {
			return key
		}
	}
}
