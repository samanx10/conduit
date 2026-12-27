package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// writeFiles makes a directory with files (path -> content) and returns it.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// loadProblems loads a file that must be invalid and returns its problems.
func loadProblems(t *testing.T, path string) []problem {
	t.Helper()
	_, err := loadFile(path)
	var inv *invalidFile
	if !errors.As(err, &inv) {
		t.Fatalf("loadFile(%s) = %v, want an invalid file", path, err)
	}
	return inv.problems
}

// findProblem is the problem at path, or fails the test listing all of them.
func findProblem(t *testing.T, ps []problem, path string) problem {
	t.Helper()
	for _, p := range ps {
		if p.Path == path {
			return p
		}
	}
	t.Fatalf("no problem at %s in %+v", path, ps)
	return problem{}
}

func TestLoadFileBuildsTheManifest(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"conduit.yaml": `# yaml-language-server: $schema=../schemas/conduit.schema.json
version: 1
agents:
  triage-bot:
    name: Triage bot
    description_file: ./descriptions/triage.md
    preset: support-triage
    groups: [it, support]
    sample_people: true
    mcp_key: {days: 30, name: CI}
  reader:
    grants: []
policies:
  - tool: reset_password
    mode: hold
    ttl_seconds: 900
    require_distinct_from_creator: true
  - tool: lookup_user
    agent: triage-bot
    mode: allow
`,
		"descriptions/triage.md": "Routes tickets.\r\nNever resets passwords.\n\n",
	})
	l, err := loadFile(filepath.Join(dir, "conduit.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(l.manifest)
	want := `{"version":1,"agents":{"reader":{"grants":[]},"triage-bot":{"name":"Triage bot","description":"Routes tickets.\nNever resets passwords.","preset":"support-triage","groups":["it","support"],"sample_people":true,"mcp_key":{"days":30,"name":"CI"}}},"policies":[{"tool":"reset_password","mode":"hold","ttl_seconds":900,"require_distinct_from_creator":true},{"tool":"lookup_user","agent":"triage-bot","mode":"allow"}]}`
	if string(got) != want {
		t.Fatalf("manifest:\n got %s\nwant %s", got, want)
	}
	if len(l.warnings) != 0 {
		t.Fatalf("warnings: %+v", l.warnings)
	}
}

func TestLoadFileWarnings(t *testing.T) {
	dir := writeFiles(t, map[string]string{"c.yaml": `version: 1
agents:
  a:
    grants: [search_documents, search_documents]
    preset: knowledge-reader
policies:
  - tool: lookup_user
    agent: managed-elsewhere
    mode: deny
`})
	l, err := loadFile(filepath.Join(dir, "c.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, w := range l.warnings {
		paths = append(paths, w.Path)
	}
	want := []string{"agents.a.grants[1]", "agents.a.preset", "policies[0].agent"}
	if strings.Join(paths, " ") != strings.Join(want, " ") {
		t.Fatalf("warnings at %v, want %v (%+v)", paths, want, l.warnings)
	}
}

func TestUnknownFieldsFailWithLineNumbers(t *testing.T) {
	dir := writeFiles(t, map[string]string{"conduit.yaml": `version: 1
agents:
  triage-bot:
    name: Triage bot
    grnats: [search_documents]
    grants: [search_documents]
policies:
  - tool: reset_password
    mode: hold
    tll_seconds: 900
source:
  repo: x
`})
	ps := loadProblems(t, filepath.Join(dir, "conduit.yaml"))
	typo := findProblem(t, ps, "agents.triage-bot.grnats")
	if typo.Line != 5 || typo.Col != 5 || !strings.Contains(typo.Detail, "Did you mean grants?") {
		t.Fatalf("grnats: %+v", typo)
	}
	ttl := findProblem(t, ps, "policies[0].tll_seconds")
	if ttl.Line != 10 || !strings.Contains(ttl.Detail, "Did you mean ttl_seconds?") {
		t.Fatalf("tll_seconds: %+v", ttl)
	}
	src := findProblem(t, ps, "source")
	if src.Line != 11 || !strings.Contains(src.Detail, "--source-repo") {
		t.Fatalf("source: %+v", src)
	}
	// Formatted the way editors and CI annotate: file:line:col: path: detail.
	if got := typo.format("conduit.yaml"); !strings.HasPrefix(got, "conduit.yaml:5:5: agents.triage-bot.grnats: ") {
		t.Fatalf("format: %s", got)
	}
}

func TestTypeErrorsSayWhatIsExpected(t *testing.T) {
	dir := writeFiles(t, map[string]string{"c.yaml": `version: 1
agents:
  a:
    grants: search_documents
    groups: it
    sample_people: maybe
    mcp_key:
      days: ninety
policies:
  tool: x
`})
	ps := loadProblems(t, filepath.Join(dir, "c.yaml"))
	for path, want := range map[string]string{
		"agents.a.grants":        "must be a list of names, like [search_documents, get_passage].",
		"agents.a.groups":        "must be a list of group names, like [it, support].",
		"agents.a.sample_people": "must be true or false",
		"agents.a.mcp_key.days":  "must be a whole number",
		"policies":               "must be a list of policies",
	} {
		p := findProblem(t, ps, path)
		if !strings.Contains(p.Detail, want) || p.Line == 0 {
			t.Errorf("%s: %+v, want %q with a line", path, p, want)
		}
	}
	// A value the decoder couldn't read is not also reported as missing.
	for _, p := range ps {
		if strings.Contains(p.Detail, "grants is required") {
			t.Errorf("reported twice: %+v", p)
		}
	}
}

func TestChecksMirrorTheGateway(t *testing.T) {
	cases := []struct {
		name, body, path, want string
	}{
		{"no version", "agents: {}\n", "version", "version is required"},
		{"version 2", "version: 2\n", "version", "not version 2"},
		{"bad key", "version: 1\nagents:\n  Triage_Bot: {grants: []}\n", "agents.Triage_Bot", "not an agent key"},
		{"empty agent", "version: 1\nagents:\n  a:\n", "agents.a", "is empty"},
		{"no grants or preset", "version: 1\nagents:\n  a: {name: A}\n", "agents.a.grants", "grants is required unless preset"},
		{"long name", "version: 1\nagents:\n  a: {name: " + strings.Repeat("x", 81) + ", grants: []}\n", "agents.a.name", "1 to 80 characters"},
		{"two-line name", "version: 1\nagents:\n  a:\n    name: \"a\\nb\"\n    grants: []\n", "agents.a.name", "on one line"},
		{"long description", "version: 1\nagents:\n  a: {description: " + strings.Repeat("x", 501) + ", grants: []}\n", "agents.a.description", "at most 500"},
		{"both descriptions", "version: 1\nagents:\n  a: {description: x, description_file: ./x.md, grants: []}\n", "agents.a.description_file", "not both"},
		{"bad tool", "version: 1\nagents:\n  a: {grants: [Search-Documents]}\n", "agents.a.grants[0]", "not a tool name"},
		{"empty preset", "version: 1\nagents:\n  a: {preset: \"\"}\n", "agents.a.preset", "preset is empty"},
		{"mcp key days", "version: 1\nagents:\n  a: {grants: [], mcp_key: {days: 400}}\n", "agents.a.mcp_key.days", "1 to 365 days"},
		{"policy without tool", "version: 1\npolicies:\n  - mode: hold\n", "policies[0].tool", "tool is required"},
		{"policy without mode", "version: 1\npolicies:\n  - tool: reset_password\n", "policies[0].mode", "mode is required"},
		{"policy bad mode", "version: 1\npolicies:\n  - {tool: reset_password, mode: block}\n", "policies[0].mode", "allow, hold or deny"},
		{"ttl on allow", "version: 1\npolicies:\n  - {tool: lookup_user, mode: allow, ttl_seconds: 900}\n", "policies[0]", "only apply to mode hold"},
		{"ttl too short", "version: 1\npolicies:\n  - {tool: reset_password, mode: hold, ttl_seconds: 59}\n", "policies[0].ttl_seconds", "between 60 and 2592000"},
		{"duplicate policy", "version: 1\npolicies:\n  - {tool: lookup_user, mode: allow}\n  - {tool: lookup_user, mode: deny}\n", "policies[1]", "policies[0] already sets lookup_user for every agent"},
		{"empty policy", "version: 1\npolicies:\n  -\n", "policies[0]", "is empty"},
		{"two documents", "version: 1\n---\nversion: 1\n", "", "more than one YAML document"},
		{"not a mapping", "- 1\n", "", "must be a mapping"},
		{"empty file", "", "", "the file is empty"},
		{"bad yaml", "version: 1\nagents:\n  a: [\n", "", "not valid YAML"},
		{"duplicate key", "version: 1\nagents:\n  a: {grants: []}\n  a: {grants: []}\n", "", "already defined"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeFiles(t, map[string]string{"c.yaml": tc.body})
			ps := loadProblems(t, filepath.Join(dir, "c.yaml"))
			for _, p := range ps {
				if p.Path == tc.path && strings.Contains(p.Detail, tc.want) {
					return
				}
			}
			t.Fatalf("want %q at %q, got %+v", tc.want, tc.path, ps)
		})
	}
}

func TestJSONFilesWork(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"conduit.json": "{\n\t\"version\": 1,\n\t\"agents\": {\"a\": {\"grants\": [\"search_documents\"]}},\n\t\"policies\": []\n}\n",
		"typo.json":    "{\n  \"version\": 1,\n  \"agents\": {\n    \"a\": {\"grants\": [], \"gorups\": [\"it\"]}\n  }\n}\n",
	})
	l, err := loadFile(filepath.Join(dir, "conduit.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := *l.manifest.Agents["a"].Grants; len(got) != 1 || got[0] != "search_documents" {
		t.Fatalf("grants: %v", got)
	}
	p := findProblem(t, loadProblems(t, filepath.Join(dir, "typo.json")), "agents.a.gorups")
	if p.Line != 4 || !strings.Contains(p.Detail, "Did you mean groups?") {
		t.Fatalf("gorups: %+v", p)
	}
}

func TestDescriptionFileMayNotEscape(t *testing.T) {
	outside := writeFiles(t, map[string]string{"secret.txt": "token"})
	dir := writeFiles(t, map[string]string{
		"repo/conduit.yaml": "",
		"repo/ok/desc.md":   "fine",
		"repo/big.md":       strings.Repeat("x", maxRefBytes+1),
		"repo/long.md":      strings.Repeat("x", 501),
	})
	repo := filepath.Join(dir, "repo")
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(repo, "link.md")); err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]string{
		"../secret.txt":         "points outside",
		"./ok/../../secret.txt": "points outside",
		"ok/../../repo/../x":    "points outside",
		"/etc/passwd":           "must be a path relative",
		"~/.ssh/id_ed25519":     "must be a path relative",
		"./missing.md":          "not found",
		"./ok":                  "is not a file",
		"./big.md":              "larger than 64 KiB",
		"./long.md":             "at most 500 characters",
		"":                      "is empty",
	}
	if runtime.GOOS != "windows" {
		cases["./link.md"] = "points outside"
	} else {
		cases[`C:\Windows\win.ini`] = "must be a path relative"
	}
	for ref, want := range cases {
		body := "version: 1\nagents:\n  a:\n    grants: []\n    description_file: " + strconvQuote(ref) + "\n"
		if err := os.WriteFile(filepath.Join(repo, "conduit.yaml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		p := findProblem(t, loadProblems(t, filepath.Join(repo, "conduit.yaml")), "agents.a.description_file")
		if !strings.Contains(p.Detail, want) || p.Line != 5 {
			t.Errorf("%q: %+v, want %q on line 5", ref, p, want)
		}
	}

	body := "version: 1\nagents:\n  a:\n    grants: []\n    description_file: ok/desc.md\n"
	if err := os.WriteFile(filepath.Join(repo, "conduit.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := loadFile(filepath.Join(repo, "conduit.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := *l.manifest.Agents["a"].Description; got != "fine" {
		t.Fatalf("description = %q", got)
	}
	if b, _ := json.Marshal(l.manifest); strings.Contains(string(b), "description_file") {
		t.Fatalf("description_file leaked into the manifest: %s", b)
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestLoadFileRefusesBigAndMissingFiles(t *testing.T) {
	dir := writeFiles(t, map[string]string{"big.yaml": "version: 1\n# " + strings.Repeat("x", maxFileBytes)})
	if p := loadProblems(t, filepath.Join(dir, "big.yaml")); !strings.Contains(p[0].Detail, "larger than 1 MiB") {
		t.Fatalf("big: %+v", p)
	}
	_, err := loadFile(filepath.Join(dir, "nope.yaml"))
	var ee *exitErr
	if !errors.As(err, &ee) || ee.code != exitUsage || !strings.Contains(ee.msg, "conduit export") {
		t.Fatalf("missing: %v", err)
	}
}
