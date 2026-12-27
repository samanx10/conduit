package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
)

// palette colors output on a terminal, and only there: never in a pipe, a
// CI log file, with NO_COLOR set (no-color.org) or TERM=dumb.
type palette struct{ on bool }

func colorsFor(e *env, tty bool) palette {
	return palette{on: tty && e.getenv("NO_COLOR") == "" && e.getenv("TERM") != "dumb"}
}

func (c palette) wrap(code, s string) string {
	if !c.on || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (c palette) green(s string) string  { return c.wrap("32", s) }
func (c palette) yellow(s string) string { return c.wrap("33", s) }
func (c palette) cyan(s string) string   { return c.wrap("36", s) }
func (c palette) red(s string) string    { return c.wrap("31", s) }
func (c palette) bold(s string) string   { return c.wrap("1", s) }
func (c palette) dim(s string) string    { return c.wrap("2", s) }

// Plan symbols, as terraform has taught people to read them.
var symbols = map[string]string{"create": "+", "update": "~", "adopt": "<", "delete": "-"}

func (c palette) action(action, s string) string {
	switch action {
	case "create":
		return c.green(s)
	case "update":
		return c.yellow(s)
	case "adopt":
		return c.cyan(s)
	case "delete":
		return c.red(s)
	}
	return s
}

// writePlan prints a plan's changes (noops only in the count), its warnings
// and a one-line summary.
func writePlan(w io.Writer, c palette, p *planDoc, file string) {
	var shown []changeDoc
	for _, ch := range p.Changes {
		if ch.Action != "noop" {
			shown = append(shown, ch)
		}
	}
	if len(shown) == 0 {
		fmt.Fprintf(w, "%s The workspace matches %s.", c.green("No changes."), file)
		if p.Summary.Noop > 0 {
			fmt.Fprintf(w, " %s", c.dim(fmt.Sprintf("(%s checked)", plural(p.Summary.Noop, "resource"))))
		}
		fmt.Fprintln(w)
		writeWarnings(w, c, p.Warnings)
		return
	}

	fmt.Fprintf(w, "Conduit will make these changes (%s create, %s update, %s adopt, %s delete):\n\n",
		c.green("+"), c.yellow("~"), c.cyan("<"), c.red("-"))
	kindWidth := 0
	for _, ch := range shown {
		kindWidth = max(kindWidth, len(ch.Kind))
	}
	for _, ch := range shown {
		sym := symbols[ch.Action]
		line := fmt.Sprintf("  %s %-*s  %s", c.action(ch.Action, sym), kindWidth, ch.Kind, c.bold(ch.Key))
		if ch.Action == "adopt" {
			line += c.dim("  (from the dashboard)")
		}
		fmt.Fprintln(w, line)
		indent := strings.Repeat(" ", 4+kindWidth+2)
		fieldWidth := 0
		for _, f := range ch.Fields {
			fieldWidth = max(fieldWidth, len(f.Field))
		}
		for _, f := range ch.Fields {
			fmt.Fprintf(w, "%s%-*s  %s\n", indent, fieldWidth, f.Field, fieldValue(c, ch.Action, f))
		}
		for _, n := range ch.Notes {
			fmt.Fprintf(w, "%s%s\n", indent, c.dim("# "+n))
		}
		fmt.Fprintln(w)
	}
	writeWarnings(w, c, p.Warnings)
	if len(p.Warnings) > 0 {
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, summaryLine(c, "Plan:", p.Summary, false))
}

func writeWarnings(w io.Writer, c palette, warnings []string) {
	for _, msg := range warnings {
		fmt.Fprintf(w, "%s %s\n", c.yellow("Warning:"), msg)
	}
}

// summaryLine is "Plan: 1 to create, 2 to update, 0 to adopt, 0 to delete. 5 unchanged."
// or, applied, "Applied: 1 created, 2 updated, 0 adopted, 0 deleted. 5 unchanged."
func summaryLine(c palette, lead string, s summaryDoc, applied bool) string {
	parts := []struct {
		n          int
		verb, past string
		color      func(string) string
	}{
		{s.Create, "to create", "created", c.green},
		{s.Update, "to update", "updated", c.yellow},
		{s.Adopt, "to adopt", "adopted", c.cyan},
		{s.Delete, "to delete", "deleted", c.red},
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		word := p.verb
		if applied {
			word = p.past
		}
		text := fmt.Sprintf("%d %s", p.n, word)
		if p.n > 0 {
			text = p.color(text)
		}
		out = append(out, text)
	}
	line := c.bold(lead) + " " + strings.Join(out, ", ") + "."
	if s.Noop > 0 {
		line += " " + c.dim(fmt.Sprintf("%d unchanged.", s.Noop))
	}
	return line
}

// fieldValue is a field's new value for a create, "from -> to" otherwise,
// with what a list gains and loses.
func fieldValue(c palette, action string, f fieldDoc) string {
	if action == "create" {
		return c.green(formatValue(f.To))
	}
	out := c.red(formatValue(f.From)) + " -> " + c.green(formatValue(f.To))
	from, okFrom := stringList(f.From)
	to, okTo := stringList(f.To)
	if okFrom && okTo {
		var diff []string
		for _, s := range to {
			if !contains(from, s) {
				diff = append(diff, c.green("+"+s))
			}
		}
		for _, s := range from {
			if !contains(to, s) {
				diff = append(diff, c.red("-"+s))
			}
		}
		if len(diff) > 0 {
			out += "  " + c.dim("(") + strings.Join(diff, " ") + c.dim(")")
		}
	}
	return out
}

func stringList(v any) ([]string, bool) {
	if v == nil {
		return []string{}, true
	}
	items, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		s, ok := it.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// formatValue prints a JSON value the way the file would say it.
func formatValue(v any) string {
	switch t := v.(type) {
	case nil:
		return "none"
	case string:
		return strconv.Quote(clip(t, 120))
	case bool:
		return strconv.FormatBool(t)
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	case []any:
		parts := make([]string, len(t))
		for i, it := range t {
			if s, ok := it.(string); ok && s != "" && !strings.ContainsAny(s, ",[]\" ") {
				parts[i] = s
			} else {
				parts[i] = formatValue(it)
			}
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// plural is "1 agent", "2 agents", "2 policies".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	if strings.HasSuffix(word, "y") {
		return fmt.Sprintf("%d %sies", n, strings.TrimSuffix(word, "y"))
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// credential is one created agent's secrets in an apply response.
type credential struct {
	AgentID      string  `json:"agent_id"`
	ClientID     string  `json:"client_id"`
	ClientSecret string  `json:"client_secret"`
	MCPKey       *string `json:"mcp_key"`
}

// writeCredentials prints new agents' secrets once, in a block that stands
// out, to stderr: a log of stdout (plan output) never has them.
func writeCredentials(w io.Writer, c palette, creds map[string]json.RawMessage) {
	keys := sortedKeys(creds)
	fmt.Fprintf(w, "\n%s %s\n", c.yellow("┌─"), c.bold(fmt.Sprintf("Credentials for %s. Shown once, never again: store them now.", plural(len(keys), "new agent"))))
	bar := c.yellow("│")
	for _, key := range keys {
		var cr credential
		_ = json.Unmarshal(creds[key], &cr)
		fmt.Fprintf(w, "%s\n%s  %s\n", bar, bar, c.bold(key))
		rows := [][2]string{{"agent_id", cr.AgentID}, {"client_id", cr.ClientID}, {"client_secret", cr.ClientSecret}}
		if cr.MCPKey != nil {
			rows = append(rows, [2]string{"mcp_key", *cr.MCPKey})
		}
		for _, r := range rows {
			fmt.Fprintf(w, "%s    %-13s  %s\n", bar, r[0], r[1])
		}
	}
	fmt.Fprintf(w, "%s\n%s  %s\n%s\n\n", bar, bar,
		c.dim("--credentials-out FILE writes these to a file (mode 0600) with ready connect snippets instead."), c.yellow("└─"))
}

// reportAPIError prints a gateway refusal with the file's line numbers where
// it names a path, and returns how the command ends: 2 when the file is the
// problem, 1 otherwise.
func reportAPIError(e *env, err error, l *loaded, what string) error {
	var ae *apiError
	if !errors.As(err, &ae) {
		return err
	}
	c := colorsFor(e, e.stderrTTY)
	file := ""
	var ix *nodeIndex
	if l != nil {
		file, ix = l.path, l.index
	}
	ref := ""
	if ae.RequestID != "" {
		ref = " (request " + ae.RequestID + ")"
	}
	switch {
	case ae.Status == http.StatusBadRequest && l != nil:
		problems := ae.Errors
		if len(problems) == 0 {
			problems = []apiProblem{{Code: ae.Code, Detail: ae.Detail, Path: ae.Path}}
		}
		if len(problems) == 1 {
			fmt.Fprintf(e.stderr, "%s the gateway refused %s:\n", c.red("Error:"), file)
		} else {
			fmt.Fprintf(e.stderr, "%s the gateway refused %s with %d problems:\n", c.red("Error:"), file, len(problems))
		}
		placed := make([]problem, 0, len(problems))
		for _, p := range problems {
			placed = append(placed, ix.at(p.Path, p.Detail))
		}
		sortProblems(placed)
		for _, p := range placed {
			fmt.Fprintf(e.stderr, "  %s\n", p.format(file))
		}
		return silent(exitUsage)
	case ae.Status == http.StatusBadRequest, ae.Status == http.StatusRequestEntityTooLarge:
		return usageErr("%s", ae)
	case ae.Status == http.StatusUnauthorized:
		return failErr("the gateway refused the API key (%s). Check CONDUIT_API_KEY: keys are made in Settings > API keys, and expire or get revoked.", ae)
	case ae.Status == http.StatusForbidden:
		hint := ""
		if what == "apply" {
			hint = " Applying needs an admin API key; plan and export work with a read key."
		}
		return failErr("%s%s", strings.TrimSuffix(ae.Error(), ".")+".", hint)
	case ae.Status == http.StatusNotFound:
		return failErr("this gateway has no config-as-code routes (404). Is CONDUIT_API_URL the gateway (it serves /readyz), not the web app? It needs Conduit with Phase 10 or later.")
	case ae.Status == http.StatusConflict && ae.Path != "" && l != nil:
		fmt.Fprintf(e.stderr, "%s %s\n", c.red("Error:"), ix.at(ae.Path, ae.Detail).format(file))
		return silent(exitError)
	case ae.Status >= 500:
		return failErr("the gateway failed to %s (%d): %s%s", what, ae.Status, ae, ref)
	}
	return failErr("%s (%d)%s", ae, ae.Status, ref)
}
