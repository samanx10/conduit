package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/store"
)

var (
	keyPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	commitPattern = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	// idPattern is an agent id: a UUID, any case (Postgres writes lowercase).
	idPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// Decode reads a manifest strictly and puts it in canonical form. Problems
// come back together as one *Error (400 invalid_manifest) listing each with
// its JSON path; a version other than 1 is refused before anything else is
// read (400 unsupported_manifest_version).
func Decode(body []byte, rules Rules) (*Desired, error) {
	var top map[string]json.RawMessage
	if err := oneValue(body, &top); err != nil || top == nil {
		detail := "The body must be one JSON object (the manifest)."
		if err != nil {
			detail = "The body must be one JSON object (the manifest): " + jsonProblem(err)
		}
		return nil, refuse(http.StatusBadRequest, "invalid_json", "", detail)
	}
	raw, ok := top["version"]
	if !ok {
		return nil, refuse(http.StatusBadRequest, "unsupported_manifest_version", "version",
			"version is required. This gateway reads manifest version 1.")
	}
	if v := string(bytes.TrimSpace(raw)); v != "1" {
		return nil, refuse(http.StatusBadRequest, "unsupported_manifest_version", "version",
			fmt.Sprintf("This gateway reads manifest version 1, not %s. Update the CLI or the file.", clip(v, 20)))
	}

	d := &decoder{rules: rules}
	d.duplicates(body)
	d.known(top, "", "version", "source", "servers", "agents", "policies")
	out := &Desired{Agents: []AgentWant{}, Policies: []PolicyWant{}}
	if raw, ok := present(top, "source"); ok {
		out.Source = d.source(raw)
	}
	// Servers first: agents and policies may name tools a new one will offer.
	if raw, ok := present(top, "servers"); ok {
		out.Servers = d.servers(raw)
		d.pending = map[string]bool{}
		for _, slug := range pendingServers(out.Servers, rules) {
			d.pending[slug] = true
		}
	}
	if raw, ok := present(top, "agents"); ok {
		out.Agents = d.agents(raw)
	}
	if raw, ok := present(top, "policies"); ok {
		out.Policies = d.policies(raw)
	}
	if d.count() > 0 {
		return nil, invalid(d.problems, d.more)
	}
	return out, nil
}

// oneValue decodes exactly one JSON value: trailing data is an error.
func oneValue(body []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the manifest")
	}
	return nil
}

func jsonProblem(err error) string {
	msg := strings.TrimPrefix(err.Error(), "json: ")
	return clip(msg, 120)
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// present is a field that is there and not null (null means "not set").
func present(obj map[string]json.RawMessage, key string) (json.RawMessage, bool) {
	raw, ok := obj[key]
	if !ok || string(bytes.TrimSpace(raw)) == "null" {
		return nil, false
	}
	return raw, true
}

// join is path.key, with the key clipped: a path names where a problem is,
// and a key of thousands of characters would only make the answer bigger.
func join(path, key string) string {
	key = clip(key, 64)
	if path == "" {
		return key
	}
	return path + "." + key
}

// maxProblems caps the problems one manifest lists. Past it they are only
// counted, so a body of junk can't make an answer many times its own size.
const maxProblems = 50

type decoder struct {
	rules    Rules
	problems []Problem
	// more counts the problems past maxProblems, which are not listed.
	more int
	// pending is the file's servers whose tools aren't known yet.
	pending map[string]bool
}

// tool is what the file may do with a tool.
func (d *decoder) tool(name string) (Tool, bool) {
	t, ok := d.rules.Tools[name]
	if !ok && d.pending[serverOf(name)] {
		return Tool{Policy: true}, true
	}
	return t, ok
}

func (d *decoder) add(code, path, format string, args ...any) {
	if d.full() {
		d.more++
		return
	}
	d.problems = append(d.problems, Problem{Code: code, Path: path, Detail: fmt.Sprintf(format, args...)})
}

func (d *decoder) full() bool { return len(d.problems) >= maxProblems }

// count is every problem found, listed or not.
func (d *decoder) count() int { return len(d.problems) + d.more }

// known reports every key of obj that is not one of allowed, in order, with
// the nearest allowed name when it looks like a typo (grnats: grants).
func (d *decoder) known(obj map[string]json.RawMessage, path string, allowed ...string) {
	keys := make([]string, 0, len(obj))
	for k := range obj {
		if !slices.Contains(allowed, k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for i, k := range keys {
		if d.full() {
			d.more += len(keys) - i
			return
		}
		hint := ""
		if near := closest(k, allowed); near != "" {
			hint = fmt.Sprintf(" Did you mean %s?", near)
		}
		d.add("unknown_field", join(path, k), "%s is not a field here.%s Known fields: %s.",
			quoted(k), hint, strings.Join(allowed, ", "))
	}
}

// duplicates reports every key that appears twice in one JSON object. A
// decoder keeps the last one without a word, so a reviewer could read the
// first value while the apply used the second. (YAML refuses this itself;
// this is for manifests sent to the API directly.) body is one valid JSON
// value already.
func (d *decoder) duplicates(body []byte) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	d.walk(dec, "")
}

func (d *decoder) walk(dec *json.Decoder, path string) {
	tok, err := dec.Token()
	if err != nil {
		return
	}
	switch tok {
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			t, err := dec.Token()
			if err != nil {
				return
			}
			key, _ := t.(string)
			at := join(path, key)
			if seen[key] {
				where := path
				if where == "" {
					where = "the manifest"
				}
				d.add("duplicate_field", at, "%s appears more than once in %s. Keep one.", quoted(key), where)
			}
			seen[key] = true
			d.walk(dec, at)
		}
		_, _ = dec.Token()
	case json.Delim('['):
		for i := 0; dec.More(); i++ {
			d.walk(dec, fmt.Sprintf("%s[%d]", path, i))
		}
		_, _ = dec.Token()
	}
}

func quoted(s string) string {
	b, _ := json.Marshal(clip(s, 60))
	return string(b)
}

func (d *decoder) object(raw json.RawMessage, path string, allowed ...string) (map[string]json.RawMessage, bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		d.add("invalid_type", path, "%s must be an object.", path)
		return nil, false
	}
	d.known(obj, path, allowed...)
	return obj, true
}

func (d *decoder) str(raw json.RawMessage, path string) (string, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		d.add("invalid_type", path, "%s must be a string.", path)
		return "", false
	}
	return s, true
}

func (d *decoder) strs(raw json.RawMessage, path string) ([]string, bool) {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		d.add("invalid_type", path, "%s must be a list of strings.", path)
		return nil, false
	}
	out := make([]string, 0, len(items))
	ok := true
	for i, item := range items {
		s, good := d.str(item, fmt.Sprintf("%s[%d]", path, i))
		ok = ok && good
		out = append(out, s)
	}
	return out, ok
}

func (d *decoder) boolean(raw json.RawMessage, path string) (bool, bool) {
	var b bool
	if json.Unmarshal(raw, &b) != nil {
		d.add("invalid_type", path, "%s must be true or false.", path)
		return false, false
	}
	return b, true
}

func (d *decoder) integer(raw json.RawMessage, path string) (int, bool) {
	var f float64
	if json.Unmarshal(raw, &f) != nil || f != math.Trunc(f) || math.Abs(f) > math.MaxInt32 {
		d.add("invalid_type", path, "%s must be a whole number.", path)
		return 0, false
	}
	return int(f), true
}

// plainText is a short source field: at most 200 characters, one line.
func plainText(s string) bool {
	return len([]rune(s)) <= 200 && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (d *decoder) source(raw json.RawMessage) *store.Source {
	obj, ok := d.object(raw, "source", "repo", "path", "commit", "dirty")
	if !ok {
		return nil
	}
	src := &store.Source{}
	for _, f := range []struct {
		name string
		dst  *string
	}{{"repo", &src.Repo}, {"path", &src.Path}, {"commit", &src.Commit}} {
		raw, ok := present(obj, f.name)
		if !ok {
			continue
		}
		path := "source." + f.name
		s, ok := d.str(raw, path)
		if !ok {
			continue
		}
		if !plainText(s) {
			d.add("invalid_value", path, "%s must be at most 200 characters on one line.", path)
			continue
		}
		*f.dst = s
	}
	if src.Commit != "" && !commitPattern.MatchString(src.Commit) {
		d.add("invalid_value", "source.commit", "source.commit must be a git commit: 7 to 40 lowercase hex characters.")
	}
	if raw, ok := present(obj, "dirty"); ok {
		if b, ok := d.boolean(raw, "source.dirty"); ok {
			src.Dirty = &b
		}
	}
	return src
}

func (d *decoder) agents(raw json.RawMessage) []AgentWant {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		d.add("invalid_type", "agents", "agents must be an object of agents by key.")
		return []AgentWant{}
	}
	if len(obj) > MaxAgents {
		d.add("too_many_agents", "agents", "A manifest can hold at most %d agents; this one has %d.", MaxAgents, len(obj))
		return []AgentWant{}
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := []AgentWant{}
	adopted := map[string]string{} // agent id -> the first key that adopts it
	for _, key := range keys {
		path := join("agents", key)
		if !keyPattern.MatchString(key) {
			d.add("invalid_key", path, "%s is not an agent key: use 1 to 63 lowercase letters, digits and dashes, starting with a letter or digit.",
				quoted(key))
			continue
		}
		w, ok := d.agent(obj[key], path, key)
		if ok && w.Adopt != "" {
			if first, dup := adopted[w.Adopt]; dup {
				d.add("invalid_value", path+".adopt", "agents.%s already adopts agent %s. One key can adopt an agent; remove adopt from one of them.",
					first, w.Adopt)
				continue
			}
			adopted[w.Adopt] = key
		}
		if ok {
			out = append(out, w)
		}
	}
	return out
}

func (d *decoder) agent(raw json.RawMessage, path, key string) (AgentWant, bool) {
	obj, ok := d.object(raw, path, "adopt", "name", "description", "grants", "preset", "groups", "sample_people", "mcp_key")
	if !ok {
		return AgentWant{}, false
	}
	before := d.count()
	w := AgentWant{Key: key, Spec: store.AgentSpec{Name: key}}

	if raw, ok := present(obj, "adopt"); ok {
		if id, ok := d.str(raw, path+".adopt"); ok {
			if idPattern.MatchString(id) {
				w.Adopt = strings.ToLower(id)
			} else {
				d.add("invalid_value", path+".adopt",
					"adopt must be an agent id, like 3f2b8c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f: the id of the dashboard agent this key takes over (on its page, or in the export).")
			}
		}
	}

	if raw, ok := present(obj, "name"); ok {
		if s, ok := d.str(raw, path+".name"); ok {
			name, err := d.rules.CleanText(s, 80, "Name")
			if err != nil || name == "" || strings.Contains(name, "\n") {
				d.add("invalid_value", path+".name", "Name must be 1 to 80 characters on one line.")
			} else {
				w.Spec.Name = name
			}
		}
	}
	if raw, ok := present(obj, "description"); ok {
		if s, ok := d.str(raw, path+".description"); ok {
			desc, err := d.rules.CleanText(s, 500, "Description")
			if err != nil {
				d.add("invalid_value", path+".description", "%s.", err.Error())
			} else {
				w.Spec.Description = desc
			}
		}
	}
	if raw, ok := present(obj, "groups"); ok {
		if list, ok := d.strs(raw, path+".groups"); ok {
			groups, err := d.rules.CleanGroups(list)
			if err != nil {
				d.add("invalid_value", path+".groups", "%s.", err.Error())
			} else {
				w.Spec.Groups = groups
			}
		}
	}

	var grants []string
	grantsSet := false
	if raw, ok := present(obj, "grants"); ok {
		if list, ok := d.strs(raw, path+".grants"); ok {
			grants, grantsSet = list, true
		}
	}
	presetOK := false
	if raw, ok := present(obj, "preset"); ok {
		if slug, ok := d.str(raw, path+".preset"); ok {
			tools, found := d.rules.Preset(slug)
			switch {
			case !found:
				d.add("unknown_preset", path+".preset", "No preset named %s.", quoted(slug))
			default:
				presetOK, w.Preset = true, slug
				if !grantsSet {
					grants = tools
				}
			}
		}
	}
	_, hadGrants := present(obj, "grants")
	_, hadPreset := present(obj, "preset")
	switch {
	case !hadGrants && !hadPreset:
		d.add("required", path+".grants", "grants is required unless preset is set. An empty list grants nothing.")
	case grantsSet:
		w.Spec.Grants = d.grants(grants, path+".grants")
	case presetOK:
		w.Spec.Grants = d.grants(grants, path+".preset")
	}

	if raw, ok := present(obj, "sample_people"); ok {
		w.SamplePeople, _ = d.boolean(raw, path+".sample_people")
	}
	if raw, ok := present(obj, "mcp_key"); ok {
		w.MCPKey = d.mcpKey(raw, path+".mcp_key")
	}
	w.Spec = w.Spec.Canonical()
	return w, d.count() == before
}

// grants checks a grant list the way POST /v1/agents does (cleanTools), then
// names each tool the gateway doesn't have or that can't be granted.
func (d *decoder) grants(list []string, path string) []string {
	if _, err := d.rules.CleanTools(list); err != nil {
		d.add("invalid_value", path, "%s.", err.Error())
		return nil
	}
	for i, t := range list {
		tool, ok := d.tool(t)
		at := path
		if strings.HasSuffix(path, ".grants") {
			at = fmt.Sprintf("%s[%d]", path, i)
		}
		switch {
		case !ok:
			d.add("unknown_tool", at, "No tool named %s.", quoted(t))
		case tool.System:
			d.add("system_tool", at, "%s is a system tool every agent has; it can't be granted.", t)
		}
	}
	return list
}

func (d *decoder) mcpKey(raw json.RawMessage, path string) *MCPKeyWant {
	obj, ok := d.object(raw, path, "days", "name")
	if !ok {
		return nil
	}
	k := &MCPKeyWant{}
	if raw, ok := present(obj, "days"); ok {
		if n, ok := d.integer(raw, path+".days"); ok {
			if n < 1 || n > 365 {
				d.add("invalid_value", path+".days", "An MCP key lasts 1 to 365 days.")
			} else {
				k.Days = &n
			}
		}
	}
	if raw, ok := present(obj, "name"); ok {
		if s, ok := d.str(raw, path+".name"); ok {
			name, err := d.rules.CleanText(s, 80, "Key name")
			if err != nil || name == "" {
				d.add("invalid_value", path+".name", "Key name must be 1 to 80 characters.")
			} else {
				k.Name = name
			}
		}
	}
	return k
}

func (d *decoder) policies(raw json.RawMessage) []PolicyWant {
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		d.add("invalid_type", "policies", "policies must be a list.")
		return []PolicyWant{}
	}
	if len(items) > MaxPolicies {
		d.add("too_many_policies", "policies", "A manifest can hold at most %d policies; this one has %d.", MaxPolicies, len(items))
		return []PolicyWant{}
	}
	out := []PolicyWant{}
	seen := map[string]string{}
	for i, item := range items {
		path := fmt.Sprintf("policies[%d]", i)
		w, ok := d.policy(item, path)
		if !ok {
			continue
		}
		if first, dup := seen[w.Key()]; dup {
			who := "every agent"
			if w.Spec.Agent != nil {
				who = "agent " + *w.Spec.Agent
			}
			d.add("duplicate_policy", path, "%s already sets %s for %s. Keep one.", first, w.Spec.Tool, who)
			continue
		}
		seen[w.Key()] = path
		out = append(out, w)
	}
	sort.SliceStable(out, func(i, j int) bool { return policyLess(out[i].Spec, out[j].Spec) })
	return out
}

// policyLess orders policies by tool, the every-agent one first, then by agent key.
func policyLess(a, b approvals.PolicySpec) bool {
	if a.Tool != b.Tool {
		return a.Tool < b.Tool
	}
	if (a.Agent == nil) != (b.Agent == nil) {
		return a.Agent == nil
	}
	return a.Agent != nil && *a.Agent < *b.Agent
}

func (d *decoder) policy(raw json.RawMessage, path string) (PolicyWant, bool) {
	obj, ok := d.object(raw, path, "tool", "agent", "mode", "ttl_seconds", "require_distinct_from_creator")
	if !ok {
		return PolicyWant{}, false
	}
	before := d.count()
	w := PolicyWant{Path: path}
	if raw, ok := present(obj, "tool"); !ok {
		d.add("required", path+".tool", "tool is required.")
	} else if name, ok := d.str(raw, path+".tool"); ok {
		w.Spec.Tool = name
		tool, known := d.tool(name)
		switch {
		case !known:
			d.add("unknown_tool", path+".tool", "No tool named %s.", quoted(name))
		case tool.System:
			d.add("system_tool", path+".tool", "%s is a system tool every agent has; it can't have a policy.", name)
		case !tool.Policy:
			d.add("unknown_tool", path+".tool", "%s is not available in this gateway, so it can't have a policy.", name)
		}
	}
	if raw, ok := present(obj, "agent"); ok {
		if key, ok := d.str(raw, path+".agent"); ok {
			if !keyPattern.MatchString(key) {
				d.add("invalid_value", path+".agent", "%s is not an agent key. Leave agent out for every agent.", quoted(key))
			} else {
				w.Spec.Agent = &key
			}
		}
	}
	modeOK := false
	if raw, ok := present(obj, "mode"); !ok {
		d.add("required", path+".mode", "mode is required: allow, hold or deny.")
	} else if mode, ok := d.str(raw, path+".mode"); ok {
		w.Spec.Mode, modeOK = mode, true
	}
	if raw, ok := present(obj, "ttl_seconds"); ok {
		if n, ok := d.integer(raw, path+".ttl_seconds"); ok {
			w.Spec.TTLSeconds = &n
		}
	}
	if raw, ok := present(obj, "require_distinct_from_creator"); ok {
		w.Spec.RequireDistinct, _ = d.boolean(raw, path+".require_distinct_from_creator")
	}
	if modeOK {
		// The same check PUT /v1/policies makes (approvals.Policies.Put).
		err := approvals.CheckPolicy(approvals.PolicyInput{Tool: w.Spec.Tool, Mode: w.Spec.Mode,
			TTLSeconds: w.Spec.TTLSeconds, RequireDistinct: w.Spec.RequireDistinct})
		if err != nil {
			at := path
			switch w.Spec.Mode {
			case pipeline.PolicyAllow, pipeline.PolicyDeny:
			case pipeline.PolicyHold:
				at = path + ".ttl_seconds"
			default:
				at = path + ".mode"
			}
			msg := strings.TrimPrefix(err.Error(), approvals.ErrBadPolicy.Error()+": ")
			d.add("invalid_value", at, "%s.", upperFirst(msg))
		}
	}
	return w, d.count() == before
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// closest is the allowed name within two edits of key, or "".
func closest(key string, allowed []string) string {
	best, bestDist := "", 3
	for _, a := range allowed {
		if dist := editDistance(key, a); dist < bestDist {
			best, bestDist = a, dist
		}
	}
	return best
}

func editDistance(a, b string) int {
	if len(a) > 64 || len(b) > 64 {
		return 99
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
