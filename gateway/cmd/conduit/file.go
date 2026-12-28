package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// maxFileBytes is the gateway's manifest limit: a bigger file could never
// apply, so it is refused before anything is sent.
const maxFileBytes = 1 << 20

// maxRefBytes caps a description_file. A description is at most 500
// characters; this only stops a wrong path from reading a large file.
const maxRefBytes = 64 << 10

// fileDoc is conduit.yaml as people write it: the manifest's shape
// (schemas/conduit.schema.json) plus description_file. The CLI fills source
// from git; the file can't set it.
type fileDoc struct {
	Version  *int                   `yaml:"version"`
	Servers  map[string]*fileServer `yaml:"servers"`
	Agents   map[string]*fileAgent  `yaml:"agents"`
	Policies []*filePolicy          `yaml:"policies"`
}

// fileAgent is one agent in the file, and in the manifest: nil fields are
// left out, so the gateway's defaults apply. Grants is a pointer because an
// empty list (grant nothing) is not the same as no list (use the preset).
type fileAgent struct {
	Name            *string     `yaml:"name,omitempty" json:"name,omitempty"`
	Description     *string     `yaml:"description,omitempty" json:"description,omitempty"`
	DescriptionFile *string     `yaml:"description_file,omitempty" json:"-"`
	Grants          *[]string   `yaml:"grants,omitempty" json:"grants,omitempty"`
	Preset          *string     `yaml:"preset,omitempty" json:"preset,omitempty"`
	Groups          []string    `yaml:"groups,omitempty" json:"groups,omitempty"`
	SamplePeople    *bool       `yaml:"sample_people,omitempty" json:"sample_people,omitempty"`
	MCPKey          *fileMCPKey `yaml:"mcp_key,omitempty" json:"mcp_key,omitempty"`
	// Adopt is the id of the dashboard agent this key takes over (export
	// writes it when dashboard agents share a name).
	Adopt *string `yaml:"adopt,omitempty" json:"adopt,omitempty"`
}

// fileMCPKey is mcp_key: also mint an MCP key when the agent is created.
type fileMCPKey struct {
	Days *int    `yaml:"days,omitempty" json:"days,omitempty"`
	Name *string `yaml:"name,omitempty" json:"name,omitempty"`
}

// filePolicy is one approval policy. Agent is left out for every agent.
type filePolicy struct {
	Tool            string  `yaml:"tool" json:"tool"`
	Agent           *string `yaml:"agent,omitempty" json:"agent,omitempty"`
	Mode            string  `yaml:"mode" json:"mode"`
	TTLSeconds      *int    `yaml:"ttl_seconds,omitempty" json:"ttl_seconds,omitempty"`
	RequireDistinct *bool   `yaml:"require_distinct_from_creator,omitempty" json:"require_distinct_from_creator,omitempty"`
}

// fileServer is one MCP server. It never holds the credential.
type fileServer struct {
	Name     *string   `yaml:"name,omitempty" json:"name,omitempty"`
	URL      string    `yaml:"url" json:"url"`
	Auth     *fileAuth `yaml:"auth,omitempty" json:"auth,omitempty"`
	ReadOnly *[]string `yaml:"read_only,omitempty" json:"read_only,omitempty"`
}

// fileAuth is which header carries the credential.
type fileAuth struct {
	Kind   string `yaml:"kind" json:"kind"`
	Header string `yaml:"header,omitempty" json:"header,omitempty"`
}

// manifestDoc is what the gateway reads (POST /v1/config/plan and apply).
type manifestDoc struct {
	Version  int                    `json:"version"`
	Source   *sourceDoc             `json:"source,omitempty"`
	Servers  map[string]*fileServer `json:"servers,omitempty"`
	Agents   map[string]*fileAgent  `json:"agents"`
	Policies []*filePolicy          `json:"policies"`
}

// problem is one thing wrong with a file, at a JSON path (the same path the
// gateway uses in its errors) and, when the file has it, a line and column.
type problem struct {
	Path      string
	Line, Col int
	Detail    string
}

func (p problem) format(file string) string {
	where := file
	if p.Line > 0 {
		where = fmt.Sprintf("%s:%d:%d", file, p.Line, p.Col)
	}
	if p.Path == "" {
		return where + ": " + p.Detail
	}
	return where + ": " + p.Path + ": " + p.Detail
}

// invalidFile is a file with problems: the command prints each one and exits 2.
type invalidFile struct {
	file     string
	problems []problem
}

func (e *invalidFile) Error() string {
	if len(e.problems) == 1 {
		return e.problems[0].format(e.file)
	}
	return fmt.Sprintf("%s has %d problems", e.file, len(e.problems))
}

// loaded is a config file read, checked and turned into a manifest.
type loaded struct {
	path     string // as given, for messages
	dir      string // the absolute directory references resolve against
	index    *nodeIndex
	doc      fileDoc
	manifest *manifestDoc
	warnings []problem
}

// loadFile reads path, decodes it strictly (an unknown field is an error with
// its line), checks it the way the gateway will, resolves description_file
// references and builds the manifest. Problems come back together as one
// *invalidFile.
func loadFile(path string) (*loaded, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, usageErr("%s: %s", path, err)
	}
	f, err := os.Open(abs)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, usageErr("%s not found. Pass the file with -f, or start one from a workspace with conduit export.", path)
	case err != nil:
		return nil, usageErr("%s", err)
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.IsDir() {
		return nil, usageErr("%s is a directory. Pass the config file with -f.", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, usageErr("%s", err)
	}
	l := &loaded{path: path, dir: filepath.Dir(abs)}
	fail := func(ps ...problem) (*loaded, error) { return nil, &invalidFile{file: path, problems: ps} }
	if len(raw) > maxFileBytes {
		return fail(problem{Detail: "the file is larger than 1 MiB, the gateway's limit for one manifest. Split the agents across files."})
	}
	if !utf8.Valid(raw) {
		return fail(problem{Detail: "the file is not UTF-8 text."})
	}

	root, p := parseNode(raw)
	if p != nil {
		return fail(*p)
	}
	l.index = indexNodes(root)

	// KnownFields: a typo (grnats) is an error with its line, not a field
	// silently left out. The decoder fills what it can and lists the rest.
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var typeProblems []problem
	if err := dec.Decode(&l.doc); err != nil {
		var te *yaml.TypeError
		if !errors.As(err, &te) {
			return fail(syntaxProblem(err))
		}
		typeProblems = l.index.typeProblems(te)
	}

	problems, warnings := checkDoc(&l.doc, l.index)
	if len(typeProblems) > 0 {
		// Report everything at once, but not a field twice: a value the
		// decoder couldn't read is also missing to the checks.
		problems = append(typeProblems, unrelated(problems, typeProblems)...)
	} else {
		problems = append(problems, l.resolveRefs()...)
	}
	if len(problems) > 0 {
		sortProblems(problems)
		return fail(problems...)
	}
	l.warnings = warnings
	l.manifest = l.toManifest()
	return l, nil
}

// unrelated is the problems not at or below a path in seen.
func unrelated(problems, seen []problem) []problem {
	var out []problem
	for _, p := range problems {
		related := false
		for _, s := range seen {
			if s.Path != "" && (p.Path == s.Path || strings.HasPrefix(p.Path, s.Path+".") || strings.HasPrefix(p.Path, s.Path+"[")) {
				related = true
				break
			}
		}
		if !related {
			out = append(out, p)
		}
	}
	return out
}

// parseNode parses raw as exactly one YAML document whose top level is a
// mapping. JSON is YAML, so a .json file goes through the same path and gets
// the same line numbers.
func parseNode(raw []byte) (*yaml.Node, *problem) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, &problem{Detail: "the file is empty. It needs at least version: 1."}
		}
		p := syntaxProblem(err)
		return nil, &p
	}
	var next yaml.Node
	switch err := dec.Decode(&next); {
	case errors.Is(err, io.EOF):
	case err != nil:
		p := syntaxProblem(err)
		return nil, &p
	default:
		return nil, &problem{Line: next.Line, Col: 1, Detail: "the file holds more than one YAML document (---). Keep one per file."}
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, &problem{Line: 1, Col: 1, Detail: "the file must be a mapping with version, agents and policies."}
	}
	return doc.Content[0], nil
}

var yamlLine = regexp.MustCompile(`^yaml: line (\d+): (.*)$`)

// syntaxProblem turns a YAML parser error into a problem with its line.
func syntaxProblem(err error) problem {
	msg := err.Error()
	if m := yamlLine.FindStringSubmatch(msg); m != nil {
		line, _ := strconv.Atoi(m[1])
		return problem{Line: line, Col: 1, Detail: "not valid YAML: " + m[2] + "."}
	}
	return problem{Detail: "not valid YAML: " + strings.TrimPrefix(msg, "yaml: ") + "."}
}

// nodeIndex finds where a JSON path is in the file, for line numbers on the
// CLI's own problems, on the YAML decoder's and on the gateway's.
type nodeIndex struct {
	keys   map[string]*yaml.Node // path -> the mapping key
	values map[string]*yaml.Node // path -> the value
}

func indexNodes(root *yaml.Node) *nodeIndex {
	ix := &nodeIndex{keys: map[string]*yaml.Node{}, values: map[string]*yaml.Node{}}
	var walk func(n *yaml.Node, path string)
	walk = func(n *yaml.Node, path string) {
		switch n.Kind {
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				k, v := n.Content[i], n.Content[i+1]
				p := joinPath(path, k.Value)
				ix.keys[p], ix.values[p] = k, v
				walk(v, p)
			}
		case yaml.SequenceNode:
			for i, c := range n.Content {
				p := fmt.Sprintf("%s[%d]", path, i)
				ix.values[p] = c
				walk(c, p)
			}
		}
	}
	walk(root, "")
	return ix
}

func joinPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// at is the problem at path, with the line of the nearest node the file has:
// the value itself, else its key, else the closest parent.
func (ix *nodeIndex) at(path, detail string) problem {
	p := problem{Path: path, Detail: detail}
	if ix == nil {
		return p
	}
	// A missing field is reported on its parent's key (the agent, the
	// policy), where it would be added.
	for q := path; q != ""; q = parentPath(q) {
		// description comes from description_file when the file uses one.
		for _, k := range []string{q, q + "_file"} {
			nodes := []*yaml.Node{ix.values[k], ix.keys[k]}
			if q != path {
				nodes[0], nodes[1] = nodes[1], nodes[0]
			}
			for _, n := range nodes {
				if n != nil {
					p.Line, p.Col = n.Line, n.Column
					return p
				}
			}
		}
	}
	return p
}

// key is the problem at path, placed on the key rather than its value (for
// an unknown or misplaced field).
func (ix *nodeIndex) key(path, detail string) problem {
	if ix != nil {
		if n := ix.keys[path]; n != nil {
			return problem{Path: path, Line: n.Line, Col: n.Column, Detail: detail}
		}
	}
	return ix.at(path, detail)
}

// parentPath drops the last segment: agents.a.grants[1] -> agents.a.grants -> agents.a.
func parentPath(p string) string {
	if strings.HasSuffix(p, "]") {
		if i := strings.LastIndexByte(p, '['); i > 0 {
			return p[:i]
		}
	}
	if i := strings.LastIndexByte(p, '.'); i > 0 {
		return p[:i]
	}
	return ""
}

var (
	unknownFieldMsg = regexp.MustCompile(`^line (\d+): field (\S+) not found in type (\S+)$`)
	typeMsg         = regexp.MustCompile("^line (\\d+): cannot unmarshal (!!\\w+)(?: `(.*)`)? into (\\S+)$")
)

// typeProblems turns the YAML decoder's errors into problems with JSON paths
// and plain wording: unknown fields name the nearest known one.
func (ix *nodeIndex) typeProblems(te *yaml.TypeError) []problem {
	var out []problem
	for _, msg := range te.Errors {
		if m := unknownFieldMsg.FindStringSubmatch(msg); m != nil {
			line, _ := strconv.Atoi(m[1])
			path := ix.keyAt(line, m[2])
			out = append(out, ix.key(path, unknownFieldDetail(m[2], m[3])))
			continue
		}
		if m := typeMsg.FindStringSubmatch(msg); m != nil {
			line, _ := strconv.Atoi(m[1])
			path := ix.valueAt(line, m[2], m[3])
			out = append(out, ix.at(path, typeDetail(m[2], m[3], m[4], path)))
			continue
		}
		line := 0
		if i := strings.Index(msg, ": "); strings.HasPrefix(msg, "line ") && i > 0 {
			line, _ = strconv.Atoi(msg[len("line "):i])
			msg = msg[i+2:]
		}
		out = append(out, problem{Line: line, Col: 1, Detail: msg + "."})
	}
	sortProblems(out)
	return out
}

// keyAt is the path of the mapping key named name on line.
func (ix *nodeIndex) keyAt(line int, name string) string {
	var found []string
	for p, n := range ix.keys {
		if n.Line == line && n.Value == name {
			found = append(found, p)
		}
	}
	sort.Strings(found)
	if len(found) == 0 {
		return name
	}
	return found[0]
}

// valueAt is the path of the value of type tag on line: the scalar whose
// text is value, or the outermost mapping or list starting there.
func (ix *nodeIndex) valueAt(line int, tag, value string) string {
	var exact, all []string
	for p, n := range ix.values {
		if n.Line != line {
			continue
		}
		all = append(all, p)
		switch {
		case tag == "!!map" && n.Kind == yaml.MappingNode, tag == "!!seq" && n.Kind == yaml.SequenceNode:
			exact = append(exact, p)
		case tag != "!!map" && tag != "!!seq" && n.Kind == yaml.ScalarNode && n.Value == value:
			exact = append(exact, p)
		}
	}
	collection := tag == "!!map" || tag == "!!seq"
	for _, list := range [][]string{exact, all} {
		if len(list) == 0 {
			continue
		}
		// A scalar the decoder was filling is the deepest match; a
		// collection it couldn't read is the outermost.
		sort.Slice(list, func(i, j int) bool {
			if len(list[i]) != len(list[j]) {
				return (len(list[i]) > len(list[j])) != collection
			}
			return list[i] < list[j]
		})
		return list[0]
	}
	return ""
}

// fieldsOf lists the YAML field names of the file's types, by the name the
// decoder's errors use (main.fileAgent).
var fieldsOf = func() map[string][]string {
	out := map[string][]string{}
	for _, v := range []any{fileDoc{}, fileServer{}, fileAuth{}, fileAgent{}, fileMCPKey{}, filePolicy{}} {
		t := reflect.TypeOf(v)
		var names []string
		for i := range t.NumField() {
			name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
			names = append(names, name)
		}
		out[t.String()] = names
	}
	return out
}()

func unknownFieldDetail(field, typ string) string {
	known := fieldsOf[typ]
	if field == "source" && typ == "main.fileDoc" {
		return `"source" is not a field here: the CLI fills it from git. Use --source-repo and --source-commit to set it, or --no-source to leave it out.`
	}
	hint := ""
	if near := closest(field, known); near != "" {
		hint = " Did you mean " + near + "?"
	}
	return fmt.Sprintf("%s is not a field here.%s Known fields: %s.", strconv.Quote(field), hint, strings.Join(known, ", "))
}

// typeDetail says what a value of the wrong type should have been. path is
// where it is, so a list's example fits the field (groups are not tools).
func typeDetail(tag, value, into, path string) string {
	got := strconv.Quote(clip(value, 40))
	switch strings.TrimPrefix(into, "*") {
	case "int":
		return "must be a whole number, not " + got + "."
	case "bool":
		return "must be true or false, not " + got + "."
	case "string":
		return "must be text, not a " + kindName(tag) + "."
	case "[]string":
		if strings.HasSuffix(path, ".groups") {
			return "must be a list of group names, like [it, support]."
		}
		return "must be a list of names, like [search_documents, get_passage]."
	case "main.fileServer":
		return "must be a mapping of the server's url, name, auth and read_only."
	case "main.fileAuth":
		return "must be a mapping, like {kind: header, header: Authorization}."
	case "map[string]*main.fileServer":
		return "must be a mapping of servers by short name."
	case "main.fileAgent":
		return "must be a mapping of the agent's fields (name, grants, groups ...)."
	case "main.fileMCPKey":
		return "must be a mapping, like {days: 90, name: CI}. Use {} for the defaults."
	case "main.filePolicy":
		return "must be a mapping with tool and mode."
	case "map[string]*main.fileAgent":
		return "must be a mapping of agents by key."
	case "[]*main.filePolicy":
		return "must be a list of policies."
	case "main.fileDoc":
		return "the file must be a mapping with version, agents and policies."
	}
	return fmt.Sprintf("can't read %s %s as %s.", kindName(tag), got, into)
}

func kindName(tag string) string {
	switch tag {
	case "!!map":
		return "mapping"
	case "!!seq":
		return "list"
	case "!!str":
		return "text"
	case "!!int", "!!float":
		return "number"
	case "!!bool":
		return "boolean"
	case "!!null":
		return "null"
	}
	return strings.TrimPrefix(tag, "!!")
}

func sortProblems(ps []problem) {
	sort.SliceStable(ps, func(i, j int) bool {
		a, b := ps[i], ps[j]
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Col < b.Col
	})
}

// resolveRefs reads every description_file into its agent's description.
func (l *loaded) resolveRefs() []problem {
	var out []problem
	for _, key := range sortedKeys(l.doc.Agents) {
		a := l.doc.Agents[key]
		if a == nil || a.DescriptionFile == nil {
			continue
		}
		path := "agents." + key + ".description_file"
		text, err := readRef(l.dir, *a.DescriptionFile)
		if err != nil {
			out = append(out, l.index.at(path, err.Error()))
			continue
		}
		if p := checkDescription(text); p != "" {
			out = append(out, l.index.at(path, "the file's text "+p))
			continue
		}
		a.Description = &text
	}
	return out
}

// readRef reads a file a config file points at. The path is relative to the
// config file's directory and may not leave it, also through a symlink: a
// file in a repository can't make CI read ~/.ssh or /etc.
func readRef(dir, ref string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		return "", errors.New("is empty. Give a path relative to this file, like ./descriptions/triage-bot.md.")
	}
	if filepath.IsAbs(ref) || strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, `\`) || strings.HasPrefix(ref, "~") || filepath.VolumeName(ref) != "" {
		return "", fmt.Errorf("%s must be a path relative to this file's directory, like ./descriptions/triage-bot.md.", strconv.Quote(ref))
	}
	escapes := fmt.Errorf("%s points outside this file's directory. Keep referenced files next to the config file or below it.", strconv.Quote(ref))
	full := filepath.Join(dir, filepath.FromSlash(ref))
	if !within(dir, full) {
		return "", escapes
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(full)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("%s not found (looked for %s).", strconv.Quote(ref), full)
	case err != nil:
		return "", fmt.Errorf("can't read %s: %v.", strconv.Quote(ref), err)
	}
	if !within(realDir, real) {
		return "", escapes
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", fmt.Errorf("can't read %s: %v.", strconv.Quote(ref), err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a file.", strconv.Quote(ref))
	}
	if info.Size() > maxRefBytes {
		return "", fmt.Errorf("%s is larger than 64 KiB; a description is at most 500 characters.", strconv.Quote(ref))
	}
	b, err := os.ReadFile(real)
	if err != nil {
		return "", fmt.Errorf("can't read %s: %v.", strconv.Quote(ref), err)
	}
	if !utf8.Valid(b) {
		return "", fmt.Errorf("%s is not UTF-8 text.", strconv.Quote(ref))
	}
	return strings.TrimSpace(strings.ReplaceAll(string(b), "\r\n", "\n")), nil
}

// within reports whether path is dir or below it.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// toManifest is the checked file as the gateway reads it.
func (l *loaded) toManifest() *manifestDoc {
	m := &manifestDoc{Version: 1, Servers: l.doc.Servers, Agents: map[string]*fileAgent{}, Policies: []*filePolicy{}}
	for key, a := range l.doc.Agents {
		copied := *a
		copied.DescriptionFile = nil
		m.Agents[key] = &copied
	}
	m.Policies = append(m.Policies, l.doc.Policies...)
	return m
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// closest is the name within two edits of key, or "" (grnats: grants).
func closest(key string, names []string) string {
	best, bestDist := "", 3
	for _, n := range names {
		if d := editDistance(key, n); d < bestDist {
			best, bestDist = n, d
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
