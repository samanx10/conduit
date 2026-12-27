package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepoFromRemoteStripsCredentials(t *testing.T) {
	for remote, want := range map[string]string{
		"https://github.com/acme/agents.git":                           "github.com/acme/agents",
		"https://x-access-token:ghs_secret@github.com/acme/agents.git": "github.com/acme/agents",
		"https://oauth2:glpat-secret@gitlab.example.com/acme/agents":   "gitlab.example.com/acme/agents",
		"https://user@github.com/acme/agents/?token=secret#frag":       "github.com/acme/agents",
		"http://git.internal:8080/acme/agents.git":                     "git.internal:8080/acme/agents",
		"git@github.com:acme/agents.git":                               "github.com/acme/agents",
		"github.com:acme/agents":                                       "github.com/acme/agents",
		"ssh://git@GitHub.com:22/acme/agents.git":                      "github.com/acme/agents",
		"git://example.com/acme/agents":                                "example.com/acme/agents",
		"/Users/someone/src/agents":                                    "",
		"file:///Users/someone/src/agents":                             "",
		"C:/src/agents":                                                "",
		"":                                                             "",
	} {
		if got := repoFromRemote(remote); got != want {
			t.Errorf("repoFromRemote(%q) = %q, want %q", remote, got, want)
		}
		if got := repoFromRemote(remote); strings.Contains(got, "secret") {
			t.Errorf("leaked a credential: %q", got)
		}
	}
}

// fakeGit answers git commands from a table; anything else fails like git
// outside a repository.
func fakeGit(answers map[string]string) gitRunner {
	return func(_ context.Context, _ string, args ...string) (string, error) {
		if out, ok := answers[strings.Join(args, " ")]; ok {
			return out, nil
		}
		return "", errors.New("fatal: not a git repository")
	}
}

func TestDetectSource(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "infra", "conduit.yaml")
	repo := fakeGit(map[string]string{
		"rev-parse --show-toplevel":      root,
		"config --get remote.origin.url": "https://x-access-token:ghs_secret@github.com/acme/agents.git",
		"rev-parse HEAD":                 "4f2c1ab9d3e8c1a2b3c4d5e6f708192a3b4c5d6e",
		"status --porcelain -- .":        " M conduit.yaml",
	})
	cases := []struct {
		name  string
		git   gitRunner
		env   map[string]string
		flags sourceFlags
		want  sourceDoc
	}{
		{"git", repo, nil, sourceFlags{},
			sourceDoc{Repo: "github.com/acme/agents", Path: "infra/conduit.yaml", Commit: "4f2c1ab9d3e8c1a2b3c4d5e6f708192a3b4c5d6e", Dirty: ptrTo(true)}},
		{"github actions without git", fakeGit(nil), map[string]string{
			"GITHUB_REPOSITORY": "acme/agents", "GITHUB_SHA": "ABCDEF1234567890ABCDEF1234567890ABCDEF12",
			"GITHUB_SERVER_URL": "https://github.example.com", "GITHUB_WORKSPACE": root,
		}, sourceFlags{}, sourceDoc{Repo: "github.example.com/acme/agents", Path: "infra/conduit.yaml", Commit: "abcdef1234567890abcdef1234567890abcdef12"}},
		{"flags win", repo, map[string]string{"GITHUB_REPOSITORY": "acme/other"}, sourceFlags{repo: "example.com/x", commit: "1234567"},
			sourceDoc{Repo: "example.com/x", Path: "infra/conduit.yaml", Commit: "1234567", Dirty: ptrTo(true)}},
		{"no git, no CI", fakeGit(nil), nil, sourceFlags{}, sourceDoc{Path: "conduit.yaml"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := &env{git: tc.git, getenv: func(k string) string { return tc.env[k] }}
			got, err := detectSource(context.Background(), e, file, tc.flags)
			if err != nil {
				t.Fatal(err)
			}
			if got.Repo != tc.want.Repo || got.Path != tc.want.Path || got.Commit != tc.want.Commit ||
				(got.Dirty == nil) != (tc.want.Dirty == nil) || (got.Dirty != nil && *got.Dirty != *tc.want.Dirty) {
				t.Fatalf("got %+v (dirty %v), want %+v", *got, got.Dirty, tc.want)
			}
		})
	}

	e := &env{git: repo, getenv: func(string) string { return "" }}
	if got, _ := detectSource(context.Background(), e, file, sourceFlags{none: true}); got != nil {
		t.Fatalf("--no-source: %+v", got)
	}
	_, err := detectSource(context.Background(), e, file, sourceFlags{commit: "main"})
	var ee *exitErr
	if !errors.As(err, &ee) || ee.code != exitUsage {
		t.Fatalf("--source-commit main: %v", err)
	}
	_, err = detectSource(context.Background(), e, file, sourceFlags{repo: strings.Repeat("x", 201)})
	if !errors.As(err, &ee) || ee.code != exitUsage {
		t.Fatalf("long --source-repo: %v", err)
	}
}

func ptrTo[T any](v T) *T { return &v }
