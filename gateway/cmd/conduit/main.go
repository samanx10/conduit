// Command conduit connects a developer's MCP clients to Conduit (init, mcp;
// Phase 11, C3, docs/CLI.md) and keeps a workspace's agents and approval
// policies in a file in your own repository (config as code, ADR-011).
//
//	conduit init | mcp | status | open
//	conduit validate [-f conduit.yaml]           check the file, offline
//	conduit plan     [-f conduit.yaml] [--prune] what applying would change
//	conduit apply    [-f conduit.yaml] [--prune] [--yes] [--credentials-out FILE]
//	conduit export   [-o conduit.yaml] [--force] the workspace as a file
//	conduit server set-credential NAME           give an MCP server its key
//	conduit version
//
// It reads conduit.yaml (or JSON), resolves description_file references
// relative to the file, and sends one JSON manifest to the gateway, which
// validates it again with the dashboard's own rules, plans and applies it in
// one transaction. The CLI never decides what changes: the server's plan is
// what it prints and what apply makes, pinned with If-Match.
//
// The gateway and key come from CONDUIT_API_URL and CONDUIT_API_KEY (--url
// and --key override them). Exit codes: 0 done or nothing to change, 1 an
// error, 2 bad usage or an invalid file, and 3 from plan --detailed-exitcode
// when there are changes. Guide: docs/CONFIG-AS-CODE.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
)

// Exit codes.
const (
	exitOK      = 0
	exitError   = 1
	exitUsage   = 2
	exitChanges = 3
)

// version is set at release time (-ldflags "-X main.version=v1.2.3"); a go
// install or a local build reports its module version and commit instead.
var version = "dev"

// defaultFile is read when -f is not given, from the working directory.
const defaultFile = "conduit.yaml"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, newEnv(os.Args[1:]))
	stop()
	os.Exit(code)
}

// env is everything a command touches outside itself, so tests can drive
// the whole CLI in process: arguments, streams, environment, terminals, git
// and the clock.
type env struct {
	args           []string
	stdin          io.Reader
	stdout, stderr io.Writer
	getenv         func(string) string
	// stdinTTY decides whether apply may ask; stdoutTTY and stderrTTY
	// whether each stream gets colors, and whether new agents' secrets may
	// be printed there.
	stdinTTY, stdoutTTY, stderrTTY bool
	git                            gitRunner
	now                            func() time.Time
}

func newEnv(args []string) *env {
	return &env{
		args: args, stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, getenv: os.Getenv,
		stdinTTY: isTerminal(os.Stdin), stdoutTTY: isTerminal(os.Stdout), stderrTTY: isTerminal(os.Stderr),
		git: execGit, now: time.Now,
	}
}

// exitErr is an error with the exit code it should end the command with.
type exitErr struct {
	code int
	msg  string
}

func (e *exitErr) Error() string { return e.msg }

func usageErr(format string, args ...any) error {
	return &exitErr{code: exitUsage, msg: fmt.Sprintf(format, args...)}
}

func failErr(format string, args ...any) error {
	return &exitErr{code: exitError, msg: fmt.Sprintf(format, args...)}
}

// silent ends a command with code when everything worth saying is printed.
type silent int

func (s silent) Error() string { return fmt.Sprintf("exit %d", int(s)) }

const usage = `conduit connects your MCP clients to Conduit and keeps a workspace in a file.

Usage:
  conduit init     [--dry-run] [--undo]             put your MCP servers behind Conduit
  conduit mcp      [--profile NAME]                 the MCP server your client starts
  conduit status   [--profile NAME]                 check this machine's setup
  conduit open     CALL_ID                          decide a held call in the browser
  conduit validate [-f conduit.yaml]                check the file without calling the gateway
  conduit plan     [-f conduit.yaml] [--prune]      show what apply would change
  conduit apply    [-f conduit.yaml] [--prune] [--yes] [--credentials-out FILE]
  conduit export   [-o conduit.yaml] [--force]      write the workspace as a file
  conduit server set-credential NAME [--from-env V]  give an MCP server its key (stdin)
  conduit version

Environment:
  CONDUIT_API_URL   the gateway, for example https://api.conduit.example (--url)
  CONDUIT_API_KEY   an API key from Settings > API keys: read for plan and export,
                    admin for apply (--key)
  NO_COLOR          turn colors off

Exit codes: 0 done or no changes, 1 error, 2 bad usage or invalid file,
3 plan --detailed-exitcode found changes.

Run conduit <command> -h for a command's flags.
Guides: docs/CLI.md (clients), docs/CONFIG-AS-CODE.md (workspace files).
`

// commands maps a command's name to what runs it.
var commands = map[string]func(context.Context, *env, []string) error{
	"validate": cmdValidate,
	"plan":     cmdPlan,
	"apply":    cmdApply,
	"export":   cmdExport,
	"server":   cmdServer,
	"init":     cmdInit,
	"mcp":      cmdMCP,
	"status":   cmdStatus,
	"open":     cmdOpen,
	"version":  cmdVersion,
}

// run is the CLI: it returns the exit code instead of exiting.
func run(ctx context.Context, e *env) int {
	if len(e.args) == 0 {
		fmt.Fprint(e.stderr, usage)
		return exitUsage
	}
	name, rest := e.args[0], e.args[1:]
	switch name {
	case "-h", "-help", "--help", "help":
		fmt.Fprint(e.stdout, usage)
		return exitOK
	case "-v", "-version", "--version":
		name = "version"
	}
	cmd, ok := commands[name]
	if !ok {
		fmt.Fprintf(e.stderr, "conduit: unknown command %q.\n\n%s", name, usage)
		return exitUsage
	}
	err := cmd(ctx, e, rest)
	var quiet silent
	var ee *exitErr
	switch {
	case err == nil:
		return exitOK
	case errors.As(err, &quiet):
		return int(quiet)
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case errors.As(err, &ee):
		fmt.Fprintf(e.stderr, "conduit %s: %s\n", name, ee.msg)
		return ee.code
	case ctx.Err() != nil:
		fmt.Fprintf(e.stderr, "conduit %s: interrupted.\n", name)
		return exitError
	default:
		fmt.Fprintf(e.stderr, "conduit %s: %s\n", name, err)
		return exitError
	}
}

// newFlags is a command's flag set: errors come back to run, -h prints the
// command's usage to stdout.
func newFlags(e *env, name, synopsis string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {
		fmt.Fprintf(e.stdout, "Usage: conduit %s\n\nFlags:\n", synopsis)
		fs.SetOutput(e.stdout)
		fs.PrintDefaults()
		fs.SetOutput(io.Discard)
	}
	return fs
}

// parseFlags parses args, refusing positional arguments: every command
// takes flags only, so a stray word is a mistake worth stopping on.
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err // Parse printed the usage already
		}
		return usageErr("%s. Run conduit %s -h for its flags.", strings.TrimSuffix(err.Error(), "."), fs.Name())
	}
	if fs.NArg() > 0 {
		return usageErr("unexpected argument %q. Run conduit %s -h for its flags.", fs.Arg(0), fs.Name())
	}
	return nil
}

// fileFlag registers -f and --file for the config file.
func fileFlag(fs *flag.FlagSet) *string {
	path := new(string)
	fs.StringVar(path, "f", defaultFile, "the config file (YAML or JSON)")
	fs.StringVar(path, "file", defaultFile, "the config file (same as -f)")
	return path
}

// remoteFlags are the gateway and key, falling back to the environment.
type remoteFlags struct{ url, key string }

func addRemoteFlags(fs *flag.FlagSet, r *remoteFlags) {
	fs.StringVar(&r.url, "url", "", "the gateway's URL (default $CONDUIT_API_URL)")
	fs.StringVar(&r.key, "key", "", "an API key (default $CONDUIT_API_KEY; the variable keeps it out of shell history)")
}

func cmdVersion(_ context.Context, e *env, args []string) error {
	fs := newFlags(e, "version", "version")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "conduit %s (%s, %s/%s)\n", buildVersion(), runtime.Version(), runtime.GOOS, runtime.GOARCH)
	return nil
}

// buildVersion is the release version, else the module version a go install
// recorded, else the commit a local build was made from.
func buildVersion() string {
	if version != "dev" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return version
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	rev, dirty := "", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	switch {
	case rev == "":
		return version
	case dirty:
		return "dev-" + rev + "-dirty"
	}
	return "dev-" + rev
}

// userAgent names the CLI and its version to the gateway's logs.
func userAgent() string { return "conduit-cli/" + buildVersion() }
