package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// schemaURL is what editors with the YAML language server read to offer
// completion and help on conduit.yaml.
const schemaURL = "https://raw.githubusercontent.com/samanx10/conduit/main/schemas/conduit.schema.json"

// schemaComment is the first line of every file export writes.
const schemaComment = "# yaml-language-server: $schema=" + schemaURL

func isWindows() bool { return runtime.GOOS == "windows" }

func cmdExport(ctx context.Context, e *env, args []string) error {
	fs := newFlags(e, "export", "export [-o conduit.yaml] [--force] [--json]")
	out := new(string)
	fs.StringVar(out, "o", defaultFile, "where to write the file; - for stdout")
	fs.StringVar(out, "output", defaultFile, "same as -o")
	force := fs.Bool("force", false, "overwrite the file if it exists")
	asJSON := fs.Bool("json", false, "print the gateway's manifest as JSON instead of writing YAML")
	var remote remoteFlags
	addRemoteFlags(fs, &remote)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	toStdout := *out == "-"
	if !toStdout && !*asJSON && !*force {
		if _, err := os.Lstat(*out); err == nil {
			return usageErr("%s already exists. Pass --force to overwrite it, or -o to write somewhere else.", *out)
		}
	}
	cl, err := newClient(e, remote)
	if err != nil {
		return err
	}
	raw, err := cl.export(ctx)
	if err != nil {
		return reportAPIError(e, err, nil, "export")
	}
	if *asJSON {
		return printJSON(e.stdout, raw)
	}
	doc, err := decodeExport(raw)
	if err != nil {
		return err
	}
	workspace := workspaceName(ctx, cl)
	header := []string{
		schemaComment,
		fmt.Sprintf("# Exported from workspace %s on %s by conduit export.", strings.TrimPrefix(workspace, "at "), e.now().UTC().Format("2006-01-02")),
		exportAdvice,
	}
	text, err := exportYAML(doc, header)
	if err != nil {
		return err
	}
	if toStdout {
		_, err := e.stdout.Write(text)
		return err
	}
	if err := writeFileAtomic(*out, text, 0o644); err != nil {
		return failErr("writing %s: %v", *out, err)
	}
	c := colorsFor(e, e.stdoutTTY)
	counts := plural(len(doc.Agents), "agent") + " and " + plural(len(doc.Policies), "policy")
	if n := len(doc.Servers); n > 0 {
		counts = plural(n, "server") + ", " + counts
	}
	fmt.Fprintf(e.stdout, "%s %s: %s from workspace %s.\n", c.green("Wrote"), *out, counts, strings.TrimPrefix(workspace, "at "))
	fmt.Fprintf(e.stdout, "Next: conduit plan -f %s. It shows adopt for what the dashboard made or changed, and no other change.\n", *out)
	return nil
}

// exportAdvice is the export's last header line: what to do with it (the
// dashboard's export writes the same line).
const exportAdvice = "# Review it, then run conduit plan: it shows adopt for what the dashboard made or changed, and no other change."

// exportDoc is GET /v1/config/export.
type exportDoc struct {
	Version  int                    `json:"version"`
	Servers  map[string]*fileServer `json:"servers"`
	Agents   map[string]*fileAgent  `json:"agents"`
	Policies []*filePolicy          `json:"policies"`
}

// decodeExport reads the gateway's manifest strictly: a field this CLI
// doesn't know would be dropped from the file, and the next apply would
// change it back.
func decodeExport(raw []byte) (*exportDoc, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	doc := &exportDoc{}
	if err := dec.Decode(doc); err != nil {
		return nil, failErr("this gateway exports something this CLI doesn't know (%v). Update the CLI.", err)
	}
	if doc.Version != 1 {
		return nil, failErr("the gateway exported manifest version %d; this CLI writes version 1. Update the CLI.", doc.Version)
	}
	return doc, nil
}

// exportYAML writes the file people keep: header comments, then version,
// agents by key and policies, lists of names on one line, a blank line
// between agents.
func exportYAML(doc *exportDoc, header []string) ([]byte, error) {
	root := mapping()
	add(root, "version", intNode(1))

	if len(doc.Servers) > 0 {
		add(root, "servers", serversNode(doc.Servers))
	}

	agents := mapping()
	for _, key := range sortedKeys(doc.Agents) {
		a := doc.Agents[key]
		if a == nil {
			continue
		}
		node := mapping()
		// adopt first: it says which dashboard agent this key is.
		if a.Adopt != nil {
			add(node, "adopt", str(*a.Adopt))
		}
		if a.Name != nil {
			add(node, "name", str(*a.Name))
		}
		if a.Description != nil && *a.Description != "" {
			add(node, "description", str(*a.Description))
		}
		grants := []string{}
		if a.Grants != nil {
			grants = *a.Grants
		}
		add(node, "grants", flowList(grants))
		if len(a.Groups) > 0 {
			add(node, "groups", flowList(a.Groups))
		}
		add(agents, key, node)
	}
	if len(agents.Content) == 0 {
		agents.Style = yaml.FlowStyle
	}
	add(root, "agents", agents)

	policies := &yaml.Node{Kind: yaml.SequenceNode}
	for _, p := range doc.Policies {
		node := mapping()
		add(node, "tool", str(p.Tool))
		if p.Agent != nil {
			add(node, "agent", str(*p.Agent))
		}
		add(node, "mode", str(p.Mode))
		if p.TTLSeconds != nil {
			add(node, "ttl_seconds", intNode(*p.TTLSeconds))
		}
		if p.RequireDistinct != nil && *p.RequireDistinct {
			add(node, "require_distinct_from_creator", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
		}
		policies.Content = append(policies.Content, node)
	}
	if len(policies.Content) == 0 {
		policies.Style = yaml.FlowStyle
	}
	add(root, "policies", policies)

	var buf bytes.Buffer
	for _, line := range header {
		buf.WriteString(line + "\n")
	}
	var body bytes.Buffer
	enc := yaml.NewEncoder(&body)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	buf.Write(spaceOut(body.Bytes()))
	return buf.Bytes(), nil
}

func serversNode(servers map[string]*fileServer) *yaml.Node {
	out := mapping()
	for _, key := range sortedKeys(servers) {
		s := servers[key]
		if s == nil {
			continue
		}
		node := mapping()
		if s.Name != nil {
			add(node, "name", str(*s.Name))
		}
		add(node, "url", str(s.URL))
		if s.Auth != nil {
			auth := mapping()
			auth.Style = yaml.FlowStyle
			add(auth, "kind", str(s.Auth.Kind))
			if s.Auth.Header != "" {
				add(auth, "header", str(s.Auth.Header))
			}
			add(node, "auth", auth)
		}
		if s.ReadOnly != nil {
			add(node, "read_only", flowList(*s.ReadOnly))
		}
		add(out, key, node)
	}
	return out
}

var (
	topKey   = regexp.MustCompile(`^[a-z_]+:`)
	agentKey = regexp.MustCompile(`^  [a-z0-9][a-z0-9-]*:`)
)

// spaceOut adds a blank line before each top-level key after the first and
// between agents, so a file of many agents reads as blocks.
func spaceOut(b []byte) []byte {
	lines := strings.SplitAfter(string(b), "\n")
	var out strings.Builder
	section, agents := "", 0
	for i, line := range lines {
		if topKey.MatchString(line) {
			section = strings.SplitN(line, ":", 2)[0]
			if i > 0 {
				out.WriteString("\n")
			}
		} else if (section == "agents" || section == "servers") && agentKey.MatchString(line) {
			if agents > 0 && !strings.HasSuffix(out.String(), ":\n\n") && !topKey.MatchString(lines[i-1]) {
				out.WriteString("\n")
			}
			agents++
		}
		out.WriteString(line)
	}
	return []byte(out.String())
}

func mapping() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode} }

func add(m *yaml.Node, key string, value *yaml.Node) {
	m.Content = append(m.Content, str(key), value)
}

// str is a string node: the encoder quotes it when it would read as
// something else (true, 123, null), and writes a multi-line one as a block.
func str(s string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
	if strings.Contains(s, "\n") {
		n.Style = yaml.LiteralStyle
	}
	return n
}

func intNode(v int) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(v)}
}

func flowList(items []string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	for _, it := range items {
		n.Content = append(n.Content, str(it))
	}
	return n
}
