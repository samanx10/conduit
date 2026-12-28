package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func testEnv(home string, vars map[string]string) (*env, *bytes.Buffer) {
	out := &bytes.Buffer{}
	return &env{
		stdin: strings.NewReader(""), stdout: out, stderr: out, now: time.Now,
		getenv: func(k string) string {
			if k == "HOME" {
				return home
			}
			return vars[k]
		},
	}, out
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Only the moved entries change: unknown fields, key order, indentation and
// other projects stay byte for byte.
func TestEditServersKeepsEverythingElse(t *testing.T) {
	entry := map[string]any{"command": "/bin/conduit", "args": []string{"mcp"}}
	for _, tc := range []struct {
		name, in, want string
		keys, remove   []string
	}{
		{
			name: "several projects",
			keys: []string{"projects", "/a", "mcpServers"}, remove: []string{"github"},
			in: `{
  "theme":   "dark",
  "projects": {
    "/a": {"history": [1,2], "mcpServers": {
      "github": {"type": "http", "url": "https://x/mcp"},
      "db": {"command": "pg", "custom":   true}
    }},
    "/b": {"mcpServers": {"github": {"url": "https://x/mcp"}}}
  }
}
`,
			want: `{
  "theme":   "dark",
  "projects": {
    "/a": {"history": [1,2], "mcpServers": {
      "db": {"command": "pg", "custom":   true},
      "conduit": {
        "args": [
          "mcp"
        ],
        "command": "/bin/conduit"
      }
    }},
    "/b": {"mcpServers": {"github": {"url": "https://x/mcp"}}}
  }
}
`,
		},
		{
			name: "one line",
			keys: []string{"mcpServers"}, remove: []string{"a"},
			in:   `{"mcpServers":{"a":{"url":"https://x"}},"z":1}`,
			want: `{"mcpServers":{"conduit": {"args":["mcp"],"command":"/bin/conduit"}},"z":1}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := editServers([]byte(tc.in), tc.keys, tc.remove, "conduit", entry)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

func TestDiscover(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	write(t, filepath.Join(cwd, ".mcp.json"), `{"mcpServers": {
  "shared": {"type": "http", "url": "${BASE:-https://mcp.example.com}/mcp"},
  "mine": {"command": "/usr/local/bin/conduit", "args": ["mcp", "--profile", "default"]},
  "conduit": {"command": "/usr/local/bin/conduit", "args": ["mcp"]}
}}`)
	write(t, filepath.Join(home, ".claude.json"), `{"mcpServers": {"pg": {"command": "postgres-mcp"}}}`)
	// A comment makes it unreadable: skipped, said so, never rewritten.
	write(t, filepath.Join(home, ".cursor", "mcp.json"), "{\n // mine\n \"mcpServers\": {}\n}")

	e, out := testEnv(home, nil)
	found, err := discover(e, cwd, initOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range found {
		state, _ := s.classify(false)
		got = append(got, s.name+"="+state)
	}
	// "mine" runs conduit under another name, so it is just a local server.
	want := []string{"shared=" + stateReady, "mine=" + stateLocal, "pg=" + stateLocal}
	if !slices.Equal(got, want) {
		t.Errorf("found %v, want %v", got, want)
	}
	if !strings.Contains(out.String(), "not valid JSON") {
		t.Errorf("the unreadable file was not reported: %s", out)
	}
	if _, err := discover(e, cwd, initOptions{client: "vim"}); err == nil {
		t.Error("an unknown --client was accepted")
	}
}

func TestClassifyAndExpand(t *testing.T) {
	for url, want := range map[string]string{
		"https://mcp.example.com/mcp":     stateReady,
		"http://localhost:3000/mcp":       stateLocalHTTP,
		"http://127.0.0.1/mcp":            stateLocalHTTP,
		"https://x.example.com/mcp?key=1": stateUnsupported,
		"https://u:p@x.example.com/mcp":   stateUnsupported,
		"":                                stateUnsupported,
	} {
		if got, _ := (server{url: url}).classify(false); got != want {
			t.Errorf("classify(%q) = %s, want %s", url, got, want)
		}
	}

	if got, _ := (server{url: "http://127.0.0.1/mcp"}).classify(true); got != stateReady {
		t.Errorf("a gateway on this machine reaches loopback, got %s", got)
	}

	getenv := func(k string) string { return map[string]string{"TOKEN": "t", "HOME": "/h"}[k] }
	none := func(name string) (string, error) { return "<" + name + ">", nil }
	for _, tc := range []struct{ client, in, want string }{
		{"claude-code", "${TOKEN} ${GONE:-d} ${GONE}", "t d <GONE>"},
		{"cursor", "${env:TOKEN} ${userHome} ${TOKEN}", "t /h ${TOKEN}"},
		{"claude-desktop", "${TOKEN}", "${TOKEN}"},
	} {
		got, err := (server{source: source{client: tc.client}}).expand(tc.in, getenv, none)
		if err != nil || got != tc.want {
			t.Errorf("%s: expand(%q) = %q, %v; want %q", tc.client, tc.in, got, err, tc.want)
		}
	}
}

// One server with two different tokens: only the first moves, so no token is
// thrown away. A variable that isn't set is asked for once.
func TestCredentials(t *testing.T) {
	e, out := testEnv(t.TempDir(), map[string]string{"A": "one"})
	e.stdinTTY = true
	e.stdin = iotest.OneByteReader(strings.NewReader("typed\n"))
	at := func(name, token string) server {
		return server{
			source: source{client: "claude-code", path: name}, name: name,
			url: "https://x.example.com", headers: map[string]string{"Authorization": token},
		}
	}
	plan, err := credentials(context.Background(), e, []server{at("a", "${A}"), at("b", "one"), at("c", "${B}"), at("d", "${B}")}, "/tmp")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 1 || len(plan[0].entries) != 2 || plan[0].auth.Value != "one" {
		t.Fatalf("plan = %+v", plan)
	}
	if strings.Count(out.String(), "B is not set") != 1 || strings.Contains(out.String(), "typed") {
		t.Errorf("output: %s", out)
	}
	for _, name := range []string{"c", "d"} {
		if !strings.Contains(out.String(), name+" stays") {
			t.Errorf("%s was not reported as staying: %s", name, out)
		}
	}
}

func TestProfilesArePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no permission bits")
	}
	home := t.TempDir()
	e, _ := testEnv(home, nil)
	p := profile{Gateway: "https://g", Key: "k", ExpiresAt: time.Now().Add(time.Hour)}
	if err := saveProfile(e, defaultProfile, p); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".config", "conduit", "profiles.json")
	for file, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %v", file, info.Mode().Perm(), err, want)
		}
	}
	if got, err := loadProfile(e, defaultProfile); err != nil || got.Key != "k" {
		t.Errorf("load = %+v, %v", got, err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := loadProfile(e, defaultProfile); err == nil {
		t.Error("a key others can read was accepted")
	}
}

func TestRewriteAndUndo(t *testing.T) {
	home := t.TempDir()
	e, out := testEnv(home, nil)
	path := filepath.Join(home, ".claude.json")
	original := `{"mcpServers": {"conduit": {"url": "https://theirs"}, "gh": {"url": "https://x", "headers": {"Authorization": "secret-token"}}}}`
	write(t, path, original)
	src := source{client: "claude-code", scope: "user", path: path, at: []string{"mcpServers"}}
	plan := []*move{{name: "gh", entries: []server{{source: src, name: "gh"}}}}

	if err := rewrite(e, "default", plan); err != nil {
		t.Fatal(err)
	}
	after := read(t, path)
	// The person's own "conduit" entry keeps its name.
	if strings.Contains(after, "secret-token") || !strings.Contains(after, `"conduit-gateway"`) || !strings.Contains(after, "https://theirs") {
		t.Errorf("rewritten: %s", after)
	}
	if strings.Contains(out.String(), "secret-token") {
		t.Errorf("a credential was printed: %s", out)
	}
	if err := undoInit(e); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); got != original {
		t.Errorf("undo left: %s", got)
	}

	// Undo leaves a file alone once someone else has changed it.
	if err := rewrite(e, "default", plan); err != nil {
		t.Fatal(err)
	}
	write(t, path, `{"mine": 1}`)
	if err := undoInit(e); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); got != `{"mine": 1}` {
		t.Errorf("undo overwrote a changed file: %s", got)
	}
}
