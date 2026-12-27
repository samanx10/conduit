package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
)

// testRules stand in for the server's: the same limits and messages as the
// dashboard's cleaners (routes_agents.go), which the server passes in for
// real and its integration tests exercise.
func testRules() Rules {
	return Rules{
		CleanText: func(v string, maxLen int, what string) (string, error) {
			v = strings.TrimSpace(v)
			if len([]rune(v)) > maxLen {
				return "", fmt.Errorf("%s must be at most %d characters", what, maxLen)
			}
			if strings.IndexFunc(v, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) >= 0 {
				return "", fmt.Errorf("%s can't contain control characters", what)
			}
			return v, nil
		},
		CleanGroups: func(in []string) ([]string, error) {
			out := []string{}
			for _, g := range in {
				g = strings.TrimSpace(g)
				if g == "" || slices.Contains(out, g) {
					continue
				}
				if strings.IndexFunc(g, unicode.IsControl) >= 0 {
					return nil, errors.New("Each group must be 1 to 200 characters with no control characters")
				}
				out = append(out, g)
			}
			slices.Sort(out)
			return out, nil
		},
		CleanTools: func(in []string) ([]string, error) {
			for _, t := range in {
				if t == "" || strings.ToLower(t) != t || strings.ContainsAny(t, " -") {
					return nil, fmt.Errorf("%q is not a tool name", t)
				}
			}
			return in, nil
		},
		Preset: func(slug string) ([]string, bool) {
			switch slug {
			case "support-triage":
				return []string{"search_documents", "get_passage", "lookup_user"}, true
			case "custom":
				return []string{}, true
			}
			return nil, false
		},
		Tools: map[string]Tool{
			"search_documents": {Policy: true},
			"get_passage":      {Policy: true},
			"lookup_user":      {Policy: true},
			"reset_password":   {Policy: true},
			"unbuilt_tool":     {},
			"get_call_status":  {System: true},
		},
		MaxAgents: 100,
		MCPKeyTTL: 90 * 24 * time.Hour,
	}
}

func decode(t *testing.T, doc string) *Desired {
	t.Helper()
	d, err := Decode([]byte(doc), testRules())
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return d
}

func decodeErr(t *testing.T, doc string) *Error {
	t.Helper()
	_, err := Decode([]byte(doc), testRules())
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("decode %s: got %v, want an *Error", doc, err)
	}
	return e
}

func TestDecodeCanonicalForm(t *testing.T) {
	d := decode(t, `{
		"version": 1,
		"source": {"repo": "github.com/acme/agents", "path": "conduit.yaml", "commit": "4f2c1ab", "dirty": false},
		"agents": {
			"zeta": {"grants": ["get_passage", "search_documents", "get_passage"], "groups": ["it", " hr ", "it"]},
			"alpha": {"name": "  Alpha bot ", "description": " Reads docs. ", "preset": "support-triage", "sample_people": true,
				"mcp_key": {"days": 30, "name": "CI"}},
			"mid": {"preset": "support-triage", "grants": ["search_documents"]},
			"empty": {"grants": []}
		},
		"policies": [
			{"tool": "reset_password", "agent": "zeta", "mode": "deny"},
			{"tool": "reset_password", "mode": "hold", "ttl_seconds": 900, "require_distinct_from_creator": true},
			{"tool": "lookup_user", "agent": null, "mode": "allow"}
		]
	}`)
	if d.Source == nil || d.Source.Commit != "4f2c1ab" || d.Source.Dirty == nil || *d.Source.Dirty {
		t.Fatalf("source: %+v", d.Source)
	}
	var keys []string
	for _, a := range d.Agents {
		keys = append(keys, a.Key)
	}
	if strings.Join(keys, ",") != "alpha,empty,mid,zeta" {
		t.Fatalf("agents not in key order: %v", keys)
	}
	alpha, empty, mid, zeta := d.Agents[0], d.Agents[1], d.Agents[2], d.Agents[3]
	if alpha.Spec.Name != "Alpha bot" || alpha.Spec.Description != "Reads docs." || alpha.Preset != "support-triage" ||
		strings.Join(alpha.Spec.Grants, ",") != "get_passage,lookup_user,search_documents" ||
		!alpha.SamplePeople || alpha.MCPKey == nil || *alpha.MCPKey.Days != 30 || alpha.MCPKey.Name != "CI" {
		t.Fatalf("alpha: %+v", alpha)
	}
	if empty.Spec.Name != "empty" || empty.Spec.Grants == nil || len(empty.Spec.Grants) != 0 || empty.Spec.Groups == nil {
		t.Fatalf("an empty grant list is set, and name defaults to the key: %+v", empty.Spec)
	}
	if strings.Join(mid.Spec.Grants, ",") != "search_documents" {
		t.Fatalf("grants win over the preset: %v", mid.Spec.Grants)
	}
	if strings.Join(zeta.Spec.Grants, ",") != "get_passage,search_documents" || strings.Join(zeta.Spec.Groups, ",") != "hr,it" {
		t.Fatalf("zeta not deduplicated and sorted: %+v", zeta.Spec)
	}
	var pkeys []string
	for _, p := range d.Policies {
		pkeys = append(pkeys, p.Key())
	}
	if strings.Join(pkeys, ",") != "lookup_user,reset_password,reset_password@zeta" {
		t.Fatalf("policies not in order: %v", pkeys)
	}
	if p := d.Policies[1]; p.Spec.TTLSeconds == nil || *p.Spec.TTLSeconds != 900 || !p.Spec.RequireDistinct || p.Path != "policies[1]" {
		t.Fatalf("hold policy: %+v", p)
	}
}

// adopt is an agent id, lowercased, and kept apart from the spec: it picks
// the agent, it is never a field the agent has.
func TestDecodeAdopt(t *testing.T) {
	d := decode(t, `{"version": 1, "agents": {
		"a": {"adopt": "0B5F2C1E-5D4A-4C2B-9E7F-0A1B2C3D4E5F", "name": "Dup", "grants": []},
		"b": {"name": "Dup", "grants": [], "adopt": null}
	}}`)
	if d.Agents[0].Adopt != "0b5f2c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f" || d.Agents[1].Adopt != "" {
		t.Fatalf("adopt: %+v", d.Agents)
	}
	if len(d.Agents[0].Spec.Diff(d.Agents[1].Spec)) != 0 {
		t.Fatalf("adopt is not part of the spec: %+v %+v", d.Agents[0].Spec, d.Agents[1].Spec)
	}

	e := decodeErr(t, `{"version": 1, "agents": {
		"a": {"adopt": "3f2b8c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f", "grants": []},
		"b": {"adopt": "3F2B8C1E-5D4A-4C2B-9E7F-0A1B2C3D4E5F", "grants": []},
		"c": {"adopt": "Triage bot", "grants": []},
		"d": {"adopt": 42, "grants": []},
		"e": {"adpot": "3f2b8c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f", "grants": []}
	}}`)
	got := map[string]string{}
	for _, p := range e.Errors {
		got[p.Path] = p.Code + ": " + p.Detail
	}
	want := map[string]string{
		"agents.b.adopt": "invalid_value: agents.a already adopts agent 3f2b8c1e-5d4a-4c2b-9e7f-0a1b2c3d4e5f.",
		"agents.c.adopt": "invalid_value: adopt must be an agent id",
		"agents.d.adopt": "invalid_type: agents.d.adopt must be a string.",
		"agents.e.adpot": `unknown_field: "adpot" is not a field here. Did you mean adopt?`,
	}
	for path, prefix := range want {
		if !strings.HasPrefix(got[path], prefix) {
			t.Errorf("%s: got %q, want %q...", path, got[path], prefix)
		}
	}
	if len(e.Errors) != len(want) {
		t.Errorf("got %d problems, want %d: %v", len(e.Errors), len(want), got)
	}
}

// Every problem comes back at once, each with the JSON path a person can
// find in their file.
func TestDecodeReportsEveryProblemWithItsPath(t *testing.T) {
	e := decodeErr(t, `{
		"version": 1,
		"sorce": {},
		"source": {"commit": "HEAD", "branch": "main"},
		"agents": {
			"triage": {"grnats": ["search_documents"]},
			"Bad_Key": {"grants": []},
			"tools": {"grants": ["search_documents", "no_such_tool", "get_call_status"], "preset": "nope"},
			"named": {"name": "two\nlines", "grants": [], "groups": ["ok", "bad\u0007"], "mcp_key": {"days": 0}},
			"typed": {"grants": "search_documents", "sample_people": "yes"}
		},
		"policies": [
			{"tool": "reset_password", "mode": "maybe"},
			{"tool": "lookup_user", "mode": "allow"},
			{"tool": "lookup_user", "mode": "hold"},
			{"tool": "get_call_status", "mode": "deny"},
			{"tool": "unbuilt_tool", "mode": "deny"},
			{"tool": "search_documents", "mode": "hold", "ttl_seconds": 30},
			{"tool": "get_passage", "mode": "deny", "agent": "Not A Key", "extra": 1},
			{"mode": "deny"},
			{"tool": "get_passage", "mode": "allow", "ttl_seconds": 120}
		]
	}`)
	if e.Status != 400 || e.Code != "invalid_manifest" || !strings.HasPrefix(e.Detail, "The manifest has ") {
		t.Fatalf("error: %+v", e)
	}
	got := map[string]string{}
	for _, p := range e.Errors {
		got[p.Path] = p.Code
		if p.Detail == "" || !strings.HasSuffix(p.Detail, ".") && !strings.HasSuffix(p.Detail, "?") {
			t.Errorf("%s: detail %q should be a sentence", p.Path, p.Detail)
		}
	}
	want := map[string]string{
		"sorce":                      "unknown_field",
		"source.branch":              "unknown_field",
		"source.commit":              "invalid_value",
		"agents.triage.grnats":       "unknown_field",
		"agents.triage.grants":       "required",
		"agents.Bad_Key":             "invalid_key",
		"agents.tools.grants[1]":     "unknown_tool",
		"agents.tools.grants[2]":     "system_tool",
		"agents.tools.preset":        "unknown_preset",
		"agents.named.name":          "invalid_value",
		"agents.named.groups":        "invalid_value",
		"agents.named.mcp_key.days":  "invalid_value",
		"agents.typed.grants":        "invalid_type",
		"agents.typed.sample_people": "invalid_type",
		"policies[0].mode":           "invalid_value",
		"policies[2]":                "duplicate_policy",
		"policies[3].tool":           "system_tool",
		"policies[4].tool":           "unknown_tool",
		"policies[5].ttl_seconds":    "invalid_value",
		"policies[6].agent":          "invalid_value",
		"policies[6].extra":          "unknown_field",
		"policies[7].tool":           "required",
		"policies[8]":                "invalid_value",
	}
	for path, code := range want {
		if got[path] != code {
			t.Errorf("%s: got %q, want %q", path, got[path], code)
		}
	}
	if len(e.Errors) != len(want) {
		t.Errorf("got %d problems, want %d: %v", len(e.Errors), len(want), got)
	}
	for _, p := range e.Errors {
		if p.Path == "agents.triage.grnats" && !strings.Contains(p.Detail, "Did you mean grants?") {
			t.Errorf("a typo names the field it looks like: %q", p.Detail)
		}
	}
	if e.Path != e.Errors[0].Path {
		t.Errorf("the top-level path is the first problem's: %q vs %q", e.Path, e.Errors[0].Path)
	}
}

func TestDecodeRefusesOtherVersionsFirst(t *testing.T) {
	for _, doc := range []string{`{}`, `{"version": 2, "grnats": 1}`, `{"version": "1"}`, `{"version": 1.5}`} {
		e := decodeErr(t, doc)
		if e.Status != 400 || e.Code != "unsupported_manifest_version" || e.Path != "version" || len(e.Errors) != 0 {
			t.Errorf("%s: %+v", doc, e)
		}
	}
	for _, doc := range []string{``, `[]`, `null`, `{"version": 1} {}`, `{"version": 1`} {
		if e := decodeErr(t, doc); e.Code != "invalid_json" || e.Status != 400 {
			t.Errorf("%q: %+v", doc, e)
		}
	}
	if d := decode(t, `{"version": 1}`); len(d.Agents) != 0 || len(d.Policies) != 0 || d.Source != nil {
		t.Fatalf("an empty manifest: %+v", d)
	}
}

func TestDecodeLimits(t *testing.T) {
	agents := map[string]any{}
	for i := range MaxAgents + 1 {
		agents[fmt.Sprintf("a%d", i)] = map[string]any{"grants": []string{}}
	}
	b, _ := json.Marshal(map[string]any{"version": 1, "agents": agents})
	if e := decodeErr(t, string(b)); e.Errors[0].Code != "too_many_agents" || e.Errors[0].Path != "agents" {
		t.Fatalf("101 agents: %+v", e)
	}
	policies := make([]map[string]any, MaxPolicies+1)
	for i := range policies {
		policies[i] = map[string]any{"tool": "lookup_user", "mode": "allow"}
	}
	b, _ = json.Marshal(map[string]any{"version": 1, "policies": policies})
	if e := decodeErr(t, string(b)); e.Errors[0].Code != "too_many_policies" {
		t.Fatalf("501 policies: %+v", e)
	}
}

// A key twice in one object is an error with its path: JSON decoders keep
// the last one silently, so a reviewer could read one value and the apply
// use the other.
func TestDecodeRefusesDuplicateKeys(t *testing.T) {
	e := decodeErr(t, `{"version": 1,
		"agents": {
			"bot": {"grants": ["get_passage"], "grants": ["lookup_user", "reset_password"]},
			"x": {"grants": []},
			"x": {"grants": ["search_documents"]}
		},
		"policies": [{"tool": "lookup_user", "mode": "allow", "mode": "deny"}],
		"agents": {}
	}`)
	got := map[string]string{}
	for _, p := range e.Errors {
		got[p.Path] = p.Code + ": " + p.Detail
	}
	want := map[string]string{
		"agents.bot.grants": `duplicate_field: "grants" appears more than once in agents.bot. Keep one.`,
		"agents.x":          `duplicate_field: "x" appears more than once in agents. Keep one.`,
		"policies[0].mode":  `duplicate_field: "mode" appears more than once in policies[0]. Keep one.`,
		"agents":            `duplicate_field: "agents" appears more than once in the manifest. Keep one.`,
	}
	for path, w := range want {
		if got[path] != w {
			t.Errorf("%s: got %q, want %q", path, got[path], w)
		}
	}
	if len(e.Errors) != len(want) {
		t.Errorf("problems: %v", got)
	}
	// The same key in two different objects is fine.
	decode(t, `{"version": 1, "agents": {"a": {"grants": []}, "b": {"grants": []}},
		"policies": [{"tool": "lookup_user", "mode": "allow"}, {"tool": "get_passage", "mode": "allow"}]}`)
}

// A body of junk can't make the answer much bigger than itself: at most
// maxProblems are listed, then one item counts the rest, and every path is
// clipped.
func TestDecodeCapsTheProblemsItLists(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"version": 1`)
	n := 0
	for b.Len() < MaxBytes-5100 {
		fmt.Fprintf(&b, `,"%d":0`, n)
		n++
	}
	b.WriteString(`,"` + strings.Repeat("k", 5000) + `":0}`)
	body := b.String()
	if len(body) > MaxBytes {
		t.Fatalf("test body is %d bytes", len(body))
	}
	_, err := Decode([]byte(body), testRules())
	var e *Error
	if !errors.As(err, &e) || len(e.Errors) != maxProblems+1 {
		t.Fatalf("got %v", err)
	}
	last := e.Errors[maxProblems]
	if last.Code != "too_many_problems" || last.Detail != fmt.Sprintf("%d more problems are not listed. Fix these, then check again.", n+1-maxProblems) ||
		e.Detail != fmt.Sprintf("The manifest has %d problems. The first: %s", n+1, e.Errors[0].Detail) {
		t.Fatalf("summary item %+v, detail %q", last, e.Detail)
	}
	out, _ := json.Marshal(e.Body())
	if len(out) > 32<<10 {
		t.Fatalf("a %d byte body made a %d byte answer", len(body), len(out))
	}
	for _, p := range e.Errors {
		if len(p.Path) > 80 {
			t.Fatalf("path not clipped: %d characters", len(p.Path))
		}
	}

	// Long unknown keys inside an agent are clipped in the path too.
	long := strings.Repeat("z", 3000)
	e = decodeErr(t, `{"version": 1, "agents": {"a": {"grants": [], "`+long+`": 1}}}`)
	if p := e.Errors[0]; p.Code != "unknown_field" || p.Path != "agents.a."+strings.Repeat("z", 64)+"..." {
		t.Fatalf("%+v", p)
	}
}
