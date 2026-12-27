package main

import (
	"context"
	"flag"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// sourceDoc is the manifest's source: where the file came from, stored on
// every resource it manages so the dashboard can link back. Every field is
// optional and at most 200 characters.
type sourceDoc struct {
	Repo   string `json:"repo,omitempty"`
	Path   string `json:"path,omitempty"`
	Commit string `json:"commit,omitempty"`
	Dirty  *bool  `json:"dirty,omitempty"`
}

const maxSourceLen = 200

// sourceFlags override or turn off what git and CI say.
type sourceFlags struct {
	repo, commit string
	none         bool
}

func addSourceFlags(fs *flag.FlagSet, s *sourceFlags) {
	fs.StringVar(&s.repo, "source-repo", "", "the repository recorded on what the file manages (default: from git or GITHUB_REPOSITORY)")
	fs.StringVar(&s.commit, "source-commit", "", "the commit recorded (default: from git or GITHUB_SHA)")
	fs.BoolVar(&s.none, "no-source", false, "send no source")
}

// gitRunner runs git in dir and returns its trimmed output.
type gitRunner func(ctx context.Context, dir string, args ...string) (string, error)

func execGit(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	// Never prompt for anything, never page.
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_PAGER=cat", "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// detectSource fills the manifest's source for the file at abs: the flags
// first, then GitHub Actions' variables, then git. Without git or CI it is
// nil; nothing here is ever an error except a malformed flag.
func detectSource(ctx context.Context, e *env, abs string, f sourceFlags) (*sourceDoc, error) {
	if f.none {
		return nil, nil
	}
	if f.commit != "" && !commitPattern.MatchString(f.commit) {
		return nil, usageErr("--source-commit %q is not a commit: 7 to 40 lowercase hex characters.", f.commit)
	}
	if f.repo != "" && !plainText(f.repo) {
		return nil, usageErr("--source-repo must be at most %d characters on one line.", maxSourceLen)
	}
	src := &sourceDoc{}
	dir := filepath.Dir(abs)

	// Git, when the file is in a work tree and git is installed.
	if top, err := e.git(ctx, dir, "rev-parse", "--show-toplevel"); err == nil && top != "" {
		if rel, err := filepath.Rel(top, abs); err == nil && within(top, abs) {
			src.Path = filepath.ToSlash(rel)
		} else if real, err := filepath.EvalSymlinks(abs); err == nil {
			// macOS: /var is /private/var, so compare the resolved paths too.
			if rel, err := filepath.Rel(top, real); err == nil && within(top, real) {
				src.Path = filepath.ToSlash(rel)
			}
		}
		if remote, err := e.git(ctx, dir, "config", "--get", "remote.origin.url"); err == nil {
			src.Repo = repoFromRemote(remote)
		}
		if head, err := e.git(ctx, dir, "rev-parse", "HEAD"); err == nil && commitPattern.MatchString(head) {
			src.Commit = head
		}
		// Dirty: uncommitted changes to the file or anything next to it,
		// which is everything it can reference.
		if status, err := e.git(ctx, dir, "status", "--porcelain", "--", "."); err == nil {
			dirty := status != ""
			src.Dirty = &dirty
		}
	}

	// GitHub Actions says what it checked out, even without git history.
	if repo := e.getenv("GITHUB_REPOSITORY"); repo != "" {
		host := "github.com"
		if u, err := url.Parse(e.getenv("GITHUB_SERVER_URL")); err == nil && u.Host != "" {
			host = u.Host
		}
		src.Repo = host + "/" + repo
		if sha := strings.ToLower(e.getenv("GITHUB_SHA")); commitPattern.MatchString(sha) {
			src.Commit = sha
		}
		if src.Path == "" {
			if ws := e.getenv("GITHUB_WORKSPACE"); ws != "" && within(ws, abs) {
				if rel, err := filepath.Rel(ws, abs); err == nil {
					src.Path = filepath.ToSlash(rel)
				}
			}
		}
	}

	if f.repo != "" {
		src.Repo = f.repo
	}
	if f.commit != "" {
		src.Commit = f.commit
	}
	if src.Path == "" {
		// Outside a repository the file's name is enough: a local absolute
		// path would put a home directory on every resource.
		src.Path = filepath.Base(abs)
	}
	src.Repo = clipSource(src.Repo)
	src.Path = clipSource(src.Path)
	return src, nil
}

var scpLike = regexp.MustCompile(`^(?:[^@/\s]+@)?([A-Za-z0-9.-]+):([^/\\].*)$`)

// repoFromRemote turns a git remote into host/owner/name, dropping the user,
// any password or token, the query and .git:
//
//	https://x-access-token:ghs_abc@github.com/acme/agents.git -> github.com/acme/agents
//	git@github.com:acme/agents.git                            -> github.com/acme/agents
//
// A local path or file:// remote gives "" (it would only name a directory).
func repoFromRemote(remote string) string {
	remote = strings.TrimSpace(remote)
	var host, path string
	if u, err := url.Parse(remote); err == nil && u.Scheme != "" && u.Host != "" {
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "ssh", "git", "git+ssh", "ssh+git":
		default:
			return ""
		}
		host, path = u.Hostname(), u.Path
		if port := u.Port(); port != "" && u.Scheme != "ssh" {
			host += ":" + port
		}
	} else if m := scpLike.FindStringSubmatch(remote); m != nil && !strings.Contains(remote, "://") {
		host, path = m[1], m[2]
	} else {
		return ""
	}
	path = strings.Trim(path, "/")
	path = strings.TrimSuffix(path, ".git")
	if host == "" || path == "" {
		return ""
	}
	out := strings.ToLower(host) + "/" + path
	if !plainText(out) {
		return ""
	}
	return out
}

// plainText is a source field the gateway accepts: one line, ≤ 200 characters.
func plainText(s string) bool {
	return len([]rune(s)) <= maxSourceLen && strings.IndexFunc(s, unicode.IsControl) < 0
}

// clipSource keeps a detected value within the gateway's limit (a flag that
// is too long is refused instead).
func clipSource(s string) string {
	if strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return ""
	}
	if r := []rune(s); len(r) > maxSourceLen {
		return string(r[:maxSourceLen])
	}
	return s
}
