package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// prepare loads the file, prints its warnings and fills the source.
func prepare(ctx context.Context, e *env, path string, sf sourceFlags) (*loaded, error) {
	l, err := loadFile(path)
	if err != nil {
		return nil, reportFileError(e, err)
	}
	c := colorsFor(e, e.stderrTTY)
	for _, w := range l.warnings {
		fmt.Fprintf(e.stderr, "%s %s\n", c.yellow("Warning:"), w.format(l.path))
	}
	abs, _ := filepath.Abs(path)
	src, err := detectSource(ctx, e, abs, sf)
	if err != nil {
		return nil, err
	}
	l.manifest.Source = src
	return l, nil
}

// reportFileError prints every problem of an invalid file and ends with 2.
func reportFileError(e *env, err error) error {
	var inv *invalidFile
	if !errors.As(err, &inv) {
		return err
	}
	c := colorsFor(e, e.stderrTTY)
	for _, p := range inv.problems {
		fmt.Fprintf(e.stderr, "%s %s\n", c.red("Error:"), p.format(inv.file))
	}
	if n := len(inv.problems); n > 1 {
		fmt.Fprintf(e.stderr, "%s has %d problems.\n", inv.file, n)
	}
	return silent(exitUsage)
}

// printJSON writes a value, or raw JSON re-indented, to w.
func printJSON(w io.Writer, v any) error {
	var b []byte
	switch t := v.(type) {
	case json.RawMessage:
		var buf bytes.Buffer
		if err := json.Indent(&buf, t, "", "  "); err != nil {
			return err
		}
		b = buf.Bytes()
	default:
		var err error
		if b, err = json.MarshalIndent(v, "", "  "); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "%s\n", b)
	return err
}

func cmdValidate(ctx context.Context, e *env, args []string) error {
	fs := newFlags(e, "validate", "validate [-f conduit.yaml] [--json]")
	path := fileFlag(fs)
	asJSON := fs.Bool("json", false, "print the manifest plan and apply would send")
	var sf sourceFlags
	addSourceFlags(fs, &sf)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	l, err := prepare(ctx, e, *path, sf)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(e.stdout, l.manifest)
	}
	c := colorsFor(e, e.stdoutTTY)
	what := ""
	if n := len(l.manifest.Servers); n > 0 {
		what = plural(n, "server") + ", "
	}
	fmt.Fprintf(e.stdout, "%s %s: %s%s, %s. The gateway checks the tools, presets and agents it knows when you run conduit plan.\n",
		c.green("Valid:"), l.path, what, plural(len(l.manifest.Agents), "agent"), plural(len(l.manifest.Policies), "policy"))
	return nil
}

// planFlags are what plan and apply share.
type planFlags struct {
	path   *string
	remote remoteFlags
	source sourceFlags
	prune  bool
	json   bool
}

func addPlanFlags(fs *flag.FlagSet, p *planFlags) {
	fs.BoolVar(&p.prune, "prune", false, "also remove what the file manages but no longer lists (agents are revoked)")
	fs.BoolVar(&p.json, "json", false, "print the gateway's JSON response instead of text")
}

func cmdPlan(ctx context.Context, e *env, args []string) error {
	fs := newFlags(e, "plan", "plan [-f conduit.yaml] [--prune] [--detailed-exitcode] [--json]")
	var pf planFlags
	pf.path = fileFlag(fs)
	addRemoteFlags(fs, &pf.remote)
	addSourceFlags(fs, &pf.source)
	addPlanFlags(fs, &pf)
	detailed := fs.Bool("detailed-exitcode", false, "exit 3 when there are changes, 0 when there are none (a drift check)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	l, err := prepare(ctx, e, *pf.path, pf.source)
	if err != nil {
		return err
	}
	cl, err := newClient(e, pf.remote)
	if err != nil {
		return err
	}
	plan, raw, err := cl.plan(ctx, l.manifest, pf.prune)
	if err != nil {
		return reportAPIError(e, err, l, "plan")
	}
	if pf.json {
		if err := printJSON(e.stdout, raw); err != nil {
			return err
		}
	} else {
		writePlan(e.stdout, colorsFor(e, e.stdoutTTY), plan, l.path)
	}
	if *detailed && plan.Summary.changed() > 0 {
		return silent(exitChanges)
	}
	return nil
}

func cmdApply(ctx context.Context, e *env, args []string) error {
	fs := newFlags(e, "apply", "apply [-f conduit.yaml] [--prune] [--yes] [--credentials-out FILE] [--json]")
	var pf planFlags
	pf.path = fileFlag(fs)
	addRemoteFlags(fs, &pf.remote)
	addSourceFlags(fs, &pf.source)
	addPlanFlags(fs, &pf)
	yes := fs.Bool("yes", false, "apply without asking (CI); without it apply asks on a terminal and refuses otherwise")
	credsOut := fs.String("credentials-out", "", "write new agents' credentials to this file (JSON, mode 0600) instead of printing them")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if !*yes && !e.stdinTTY {
		return usageErr("stdin is not a terminal, so apply can't ask before changing the workspace. Review with conduit plan, then run conduit apply --yes.")
	}
	if *credsOut != "" {
		if err := checkCredentialsPath(*credsOut); err != nil {
			return err
		}
	}
	l, err := prepare(ctx, e, *pf.path, pf.source)
	if err != nil {
		return err
	}
	cl, err := newClient(e, pf.remote)
	if err != nil {
		return err
	}
	workspace, role := identify(ctx, cl)

	out := colorsFor(e, e.stdoutTTY)
	plan, raw, err := cl.plan(ctx, l.manifest, pf.prune)
	if err != nil {
		return reportAPIError(e, err, l, "plan")
	}
	if plan.Summary.changed() == 0 {
		// Nothing to apply, so apply is not called: a read key can run this
		// in CI, and nothing is written.
		if pf.json {
			return printJSON(e.stdout, withField(raw, "applied", false))
		}
		writePlan(e.stdout, out, plan, l.path)
		return nil
	}
	switch {
	case !pf.json:
		writePlan(e.stdout, out, plan, l.path)
	case !*yes:
		// --json keeps stdout for the response; the person asked still
		// sees what they are agreeing to.
		writePlan(e.stderr, colorsFor(e, e.stderrTTY), plan, l.path)
	}
	// Refuse what the gateway would refuse, or what would lose or leak a
	// secret, before anyone is asked to agree to it.
	if !mayApply(role) {
		return failErr("this API key's role is %s, so it can plan but not apply. Nothing was applied. Applying needs an admin API key; plan and export work with a read key.", role)
	}
	if err := checkCredentialsOut(e, agentCreates(plan), *credsOut, pf.json); err != nil {
		return err
	}

	if !*yes {
		n := plan.Summary.changed()
		changes := "changes"
		if n == 1 {
			changes = "change"
		}
		if !confirm(ctx, e, fmt.Sprintf("Apply %d %s to workspace %s?", n, changes, workspace)) {
			fmt.Fprintln(e.stderr, "Apply cancelled. Nothing changed.")
			return silent(exitError)
		}
	}

	if needsServersFirst(l.manifest, plan) {
		// Agents and read_only name tools the gateway only knows once it has
		// read the server, which it does when the server is applied.
		if plan, err = applyServers(ctx, e, cl, l, pf, *yes); err != nil {
			return err
		}
		if plan.Summary.changed() == 0 {
			if pf.json {
				return printJSON(e.stdout, map[string]any{"applied": true, "summary": plan.Summary, "changes": plan.Changes})
			}
			fmt.Fprintf(e.stdout, "%s\n", out.green("Applied."))
			return nil
		}
	}

	result, raw, err := cl.apply(ctx, l.manifest, pf.prune, plan.PlanID)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.Code == "plan_stale" {
			fmt.Fprintf(e.stderr, "%s the workspace changed since this plan was made, so nothing was applied. The plan now:\n\n",
				colorsFor(e, e.stderrTTY).red("Error:"))
			if fresh, err := decodePlan(ae.Plan); err == nil {
				writePlan(e.stderr, colorsFor(e, e.stderrTTY), fresh, l.path)
			}
			fmt.Fprintln(e.stderr, "\nReview it, then run conduit apply again.")
			return silent(exitError)
		}
		if ctx.Err() != nil {
			return failErr("interrupted while applying. The apply is one transaction: it either finished or changed nothing. Run conduit plan to see which.")
		}
		return reportAPIError(e, err, l, "apply")
	}

	// The credentials exist only in this response: keep them before
	// anything else can fail.
	var credsErr error
	wroteCreds := false
	if *credsOut != "" && len(result.Credentials) > 0 {
		if credsErr = writeCredentialsFile(*credsOut, result.Credentials); credsErr == nil {
			wroteCreds = true
		}
	}

	if pf.json {
		if *credsOut != "" {
			raw = withoutCredentials(raw)
		}
		if err := printJSON(e.stdout, raw); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(e.stdout, "%s\n", summaryLine(out, "Applied to workspace "+workspace+":", result.Summary, true))
	}

	errOut := colorsFor(e, e.stderrTTY)
	switch {
	case len(result.Credentials) == 0:
	case wroteCreds:
		fmt.Fprintf(e.stderr, "Wrote credentials for %s to %s (mode 0600). They are shown once: move them to a secret store and delete the file.\n",
			plural(len(result.Credentials), "new agent"), *credsOut)
	case credsErr != nil && !e.stderrTTY:
		// Not a terminal: most likely a CI log, which outlives the job.
		// Losing a secret is fixable (rotate it); publishing one is not.
		fmt.Fprintf(e.stderr, "%s the apply succeeded, but %s could not be written (%v), and the credentials are not printed to a log. Rotate the secrets of %s in the dashboard.\n",
			errOut.red("Error:"), *credsOut, credsErr, strings.Join(sortedKeys(result.Credentials), ", "))
		return silent(exitError)
	case credsErr != nil:
		fmt.Fprintf(e.stderr, "%s could not write %s: %v. The apply succeeded, so here they are instead:\n", errOut.red("Error:"), *credsOut, credsErr)
		writeCredentials(e.stderr, errOut, result.Credentials)
		return silent(exitError)
	case !pf.json:
		// A terminal: checkCredentialsOut refused anything else.
		writeCredentials(e.stderr, errOut, result.Credentials)
	}
	return nil
}

// confirm asks a yes or no question on stderr.
func confirm(ctx context.Context, e *env, question string) bool {
	fmt.Fprintf(e.stderr, "%s [y/N] ", question)
	switch strings.ToLower(strings.TrimSpace(readAnswer(ctx, e.stdin))) {
	case "y", "yes":
		return true
	}
	if ctx.Err() != nil {
		fmt.Fprintln(e.stderr)
	}
	return false
}

// needsServersFirst: the plan connects or moves a server.
func needsServersFirst(m *manifestDoc, p *planDoc) bool {
	if len(m.Servers) == 0 {
		return false
	}
	for _, c := range p.Changes {
		if c.Kind != "server" {
			continue
		}
		if c.Action == "create" {
			return true
		}
		for _, f := range c.Fields {
			if c.Action != "delete" && (f.Field == "url" || f.Field == "auth") {
				return true
			}
		}
	}
	return false
}

// applyServers applies the file's servers alone, then plans the whole file
// again, now that their tools are known, and asks before the rest.
func applyServers(ctx context.Context, e *env, cl *client, l *loaded, pf planFlags, yes bool) (*planDoc, error) {
	only := *l.manifest
	only.Agents, only.Policies = map[string]*fileAgent{}, []*filePolicy{}
	first, _, err := cl.plan(ctx, &only, false)
	if err != nil {
		return nil, reportAPIError(e, err, l, "plan")
	}
	if _, _, err := cl.apply(ctx, &only, false, first.PlanID); err != nil {
		return nil, reportAPIError(e, err, l, "apply")
	}
	fmt.Fprintln(e.stderr, "Connected the servers and read their tools.")
	plan, _, err := cl.plan(ctx, l.manifest, pf.prune)
	if err != nil {
		return nil, reportAPIError(e, err, l, "plan")
	}
	if plan.Summary.changed() > 0 {
		writePlan(e.stderr, colorsFor(e, e.stderrTTY), plan, l.path)
		if !yes && !confirm(ctx, e, "Apply the rest?") {
			fmt.Fprintln(e.stderr, "Stopped. The servers are connected; nothing else changed.")
			return nil, silent(exitError)
		}
	}
	return plan, nil
}

// readAnswer reads one line from stdin, or "" when the person presses Ctrl-C
// instead (the signal only cancels ctx, so a blocked read must not hold on).
func readAnswer(ctx context.Context, stdin io.Reader) string {
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(stdin).ReadString('\n')
		line <- s
	}()
	select {
	case s := <-line:
		return s
	case <-ctx.Done():
		return ""
	}
}

// identify is GET /me: the key's workspace for the prompt (or the gateway's
// host when /me can't say) and its role ("" when unknown).
func identify(ctx context.Context, cl *client) (workspace, role string) {
	w, err := cl.whoami(ctx)
	if err == nil {
		role = w.Role
		if w.Tenant != nil && *w.Tenant != "" {
			return *w.Tenant, role
		}
	}
	if u, err := url.Parse(cl.base); err == nil {
		return "at " + u.Host, role
	}
	return "at " + cl.base, role
}

// workspaceName is identify's workspace.
func workspaceName(ctx context.Context, cl *client) string {
	w, _ := identify(ctx, cl)
	return w
}

// mayApply reports whether a key with role can apply. An unknown role (/me
// failed) is left for the gateway to judge.
func mayApply(role string) bool {
	return role == "" || role == "admin" || role == "owner"
}

// agentCreates is how many agents a plan creates: each gets a secret.
func agentCreates(p *planDoc) int {
	n := 0
	for _, c := range p.Changes {
		if c.Kind == "agent" && c.Action == "create" {
			n++
		}
	}
	return n
}

// checkCredentialsOut refuses an apply that creates agents when their
// secrets, shown only once, would be lost or leak: printed where no person
// reads them (a CI job's log outlives the job; GitLab, Jenkins and the rest
// don't mask), or written over a credentials file an earlier apply left.
func checkCredentialsOut(e *env, creates int, path string, asJSON bool) error {
	if creates == 0 {
		return nil
	}
	agents := plural(creates, "agent")
	if path == "" {
		stream, tty := "stderr", e.stderrTTY
		if asJSON {
			stream, tty = "stdout", e.stdoutTTY
		}
		if !tty {
			return usageErr("this apply creates %s, whose secrets are shown only once, and %s is not a terminal, so they would end up in a log. Nothing was applied. Pass --credentials-out FILE to write them to a file only you can read.",
				agents, stream)
		}
		return nil
	}
	if _, err := os.Lstat(path); err == nil {
		return usageErr("--credentials-out %s already exists, and may hold secrets from an earlier apply that are never shown again. Nothing was applied. Move them to a secret store and delete the file, or give another name.",
			path)
	}
	return nil
}

// checkCredentialsPath refuses a credentials file that can't be written,
// before the apply makes secrets that would then be lost: it writes and
// removes a file in its directory, as the real write will.
func checkCredentialsPath(path string) error {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return usageErr("--credentials-out %s is a directory. Give a file name.", path)
	}
	dir := filepath.Dir(path)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return usageErr("--credentials-out %s: the directory %s does not exist.", path, dir)
	}
	probe, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.check")
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return usageErr("--credentials-out %s: can't write in %s (%v).", path, dir, err)
	}
	probe.Close()
	return os.Remove(probe.Name())
}

// writeCredentialsFile writes the credentials as JSON, readable by the owner
// only, replacing the file in one step so it is never half written or, for
// a moment, readable by others.
func writeCredentialsFile(path string, creds map[string]json.RawMessage) error {
	b, err := json.MarshalIndent(creds, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(b, '\n'), 0o600)
}

// writeFileAtomic writes data to a temporary file next to path with perm and
// renames it over path.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // a no-op after the rename
	if err := tmp.Chmod(perm); err != nil && !isWindows() {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// withoutCredentials drops "credentials" from an apply response, for --json
// with --credentials-out: the secrets went to the file only.
func withoutCredentials(raw json.RawMessage) json.RawMessage {
	return withField(raw, "credentials", nil)
}

// withField sets a top-level field of a JSON object, or drops it for nil.
func withField(raw json.RawMessage, name string, value any) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return raw
	}
	if value == nil {
		delete(m, name)
	} else {
		b, err := json.Marshal(value)
		if err != nil {
			return raw
		}
		m[name] = b
	}
	b, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return b
}
