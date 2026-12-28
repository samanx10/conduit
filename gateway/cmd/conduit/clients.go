package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// The MCP clients `conduit init` reads. Their config is read, never run.

// source is one object of MCP servers inside a client's config file.
type source struct {
	client string // claude-code, cursor or claude-desktop
	scope  string // how the person knows it: project, local or user
	path   string
	at     []string // the keys leading to the object of servers
	shared bool     // a project file that usually goes into git
}

func (s source) label() string { return s.client + " (" + s.scope + ") " + s.path }

// sources are the places each client keeps servers for the directory cwd.
func sources(e *env, cwd string) ([]source, error) {
	home, err := homeDir(e)
	if err != nil {
		return nil, err
	}
	desktop := filepath.Join(home, ".config", "Claude")
	switch runtime.GOOS {
	case "darwin":
		desktop = filepath.Join(home, "Library", "Application Support", "Claude")
	case "windows":
		desktop = filepath.Join(e.getenv("APPDATA"), "Claude")
	}
	claude := filepath.Join(home, ".claude.json")
	return []source{
		{"claude-code", "project", filepath.Join(cwd, ".mcp.json"), []string{"mcpServers"}, true},
		{"claude-code", "local", claude, []string{"projects", cwd, "mcpServers"}, false},
		{"claude-code", "user", claude, []string{"mcpServers"}, false},
		{"cursor", "project", filepath.Join(cwd, ".cursor", "mcp.json"), []string{"mcpServers"}, true},
		{"cursor", "user", filepath.Join(home, ".cursor", "mcp.json"), []string{"mcpServers"}, false},
		{"claude-desktop", "user", filepath.Join(desktop, "claude_desktop_config.json"), []string{"mcpServers"}, false},
	}, nil
}

// server is one entry of a source.
type server struct {
	source           source
	name             string
	url              string // with variables still in it
	headers          map[string]string
	command          string
	dir              string
	environment      map[string]string
	unsupportedLocal bool
	oauth            bool
	args             []string
	kind             string // the entry's "type"
}

// readSource lists a source's servers. A missing file or object is none.
func readSource(s source) ([]server, error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	obj, err := findObject(raw, s.at)
	if err != nil || obj == nil {
		return nil, err
	}
	var out []server
	for _, m := range obj.members {
		var entry struct {
			Type     string            `json:"type"`
			URL      string            `json:"url"`
			Command  string            `json:"command"`
			Args     []string          `json:"args"`
			Headers  map[string]string `json:"headers"`
			Env      map[string]string `json:"env"`
			CWD      string            `json:"cwd"`
			Disabled bool              `json:"disabled"`
		}
		if json.Unmarshal(m.value, &entry) != nil || entry.Disabled {
			continue // not a server entry; left where it is
		}
		unsupported := false
		if entry.Command != "" {
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(m.value, &fields)
			for key := range fields {
				switch key {
				case "command", "args", "env", "cwd", "type", "disabled":
				default:
					unsupported = true
				}
			}
		}
		out = append(out, server{source: s, name: m.key, url: entry.URL, headers: entry.Headers, command: entry.Command, args: entry.Args, kind: entry.Type, dir: entry.CWD, environment: entry.Env, unsupportedLocal: unsupported})
	}
	return out, nil
}

// ours is an entry init wrote itself.
func (s server) ours() bool {
	return (s.name == "conduit" || s.name == "conduit-gateway") &&
		strings.Contains(filepath.Base(s.command), "conduit") && len(s.args) > 0 && s.args[0] == "mcp"
}

var variable = regexp.MustCompile(`\$\{([^}]*)\}`)

// expand fills the variables in v the way the entry's client does. Unset ones
// are asked for with value, which may return "".
func (s server) expand(v string, getenv func(string) string, value func(name string) (string, error)) (string, error) {
	var failed error
	out := variable.ReplaceAllStringFunc(v, func(match string) string {
		name := match[2 : len(match)-1]
		fallback, hasFallback := "", false
		switch s.source.client {
		case "claude-code": // ${VAR} and ${VAR:-default}
			name, fallback, hasFallback = strings.Cut(name, ":-")
		case "cursor": // ${env:VAR} and ${userHome}
			if name == "userHome" {
				return getenv("HOME")
			}
			rest, ok := strings.CutPrefix(name, "env:")
			if !ok {
				return match
			}
			name = rest
		default:
			return match
		}
		if got := getenv(name); got != "" {
			return got
		}
		if hasFallback {
			return fallback
		}
		got, err := value(name)
		if err != nil {
			failed = err
		}
		return got
	})
	return out, failed
}

// Why an entry stays where it is.
const (
	stateReady       = "ready"
	stateLocal       = "runs on this machine"
	stateLocalHTTP   = "loopback HTTP server stays on this machine"
	stateSignIn      = "needs sign-in"
	stateUnsupported = "not supported yet"
)

// classify says whether an entry can move, from the file alone. A ready entry
// with no header may still turn out to need sign-in. A loopback server can move
// only when the gateway is on this machine too.
func (s server) classify(localGateway bool) (state, why string) {
	switch {
	case s.unsupportedLocal:
		return stateUnsupported, "its stdio options cannot be preserved"
	case s.command != "" && (s.kind == "" || s.kind == "stdio") && s.url == "":
		return stateLocal, ""
	case s.command != "" || s.kind == "stdio":
		return stateUnsupported, "invalid stdio definition"
	case s.url == "":
		return stateUnsupported, "it has no URL"
	case s.kind == "sse":
		return stateUnsupported, "it uses the old HTTP+SSE transport"
	case len(s.headers) > 1:
		return stateUnsupported, "it sends more than one header"
	}
	// Variables are filled in later; what matters here is the address.
	u, err := url.Parse(variable.ReplaceAllString(s.url, "x"))
	switch {
	case err != nil:
		return stateUnsupported, "its URL can't be read"
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return stateUnsupported, "its URL holds a user or a query"
	case !localGateway && (isLoopback(u.Hostname()) || net.ParseIP(u.Hostname()).IsUnspecified()):
		return stateLocalHTTP, ""
	}
	return stateReady, ""
}

// --- Editing a config without rewriting it ----------------------------------

// object is a JSON object's place in a file, so members can be taken out and
// put in while every other byte stays as it was.
type object struct {
	open, close int // offsets of { and }
	members     []member
}

type member struct {
	key        string
	start, end int // from the key's quote to the end of the value
	value      json.RawMessage
}

// findObject is the object under keys, nil when a key is missing.
func findObject(raw []byte, keys []string) (*object, error) {
	if !json.Valid(raw) {
		return nil, errors.New("it is not valid JSON (comments aren't supported), so it was left alone")
	}
	base := 0
	doc := raw
	for {
		obj, err := parseObject(doc)
		if err != nil || obj == nil {
			return nil, err
		}
		if len(keys) == 0 {
			obj.open += base
			obj.close += base
			for i := range obj.members {
				obj.members[i].start += base
				obj.members[i].end += base
			}
			return obj, nil
		}
		i := slices.IndexFunc(obj.members, func(m member) bool { return m.key == keys[0] })
		if i < 0 {
			return nil, nil
		}
		base += obj.members[i].end - len(obj.members[i].value)
		doc, keys = obj.members[i].value, keys[1:]
	}
}

func parseObject(doc []byte) (*object, error) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok != json.Delim('{') {
		return nil, nil
	}
	obj := &object{open: int(dec.InputOffset()) - 1}
	for dec.More() {
		before := int(dec.InputOffset())
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		start := before + bytes.IndexByte(doc[before:], '"')
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		obj.members = append(obj.members, member{key: key.(string), start: start, end: int(dec.InputOffset()), value: value})
	}
	if _, err := dec.Token(); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	obj.close = int(dec.InputOffset()) - 1
	return obj, nil
}

// editServers takes the named members out of the object under keys and puts
// add in as name, keeping every other byte of the file.
func editServers(raw []byte, keys []string, remove []string, name string, add any) ([]byte, error) {
	obj, err := findObject(raw, keys)
	if err != nil {
		return nil, err
	}
	if obj == nil || len(obj.members) == 0 {
		return nil, fmt.Errorf("%s is no longer there", strings.Join(keys, "."))
	}
	// The space before the first member and after the last one is the file's
	// own layout, used again around what is left.
	lead := string(raw[obj.open+1 : obj.members[0].start])
	trail := string(raw[obj.members[len(obj.members)-1].end:obj.close])
	var kept []string
	for _, m := range obj.members {
		if m.key != name && !slices.Contains(remove, m.key) {
			kept = append(kept, string(raw[m.start:m.end]))
		}
	}
	var value []byte
	if i := strings.LastIndexByte(lead, '\n'); i >= 0 {
		indent := lead[i+1:]
		step := "  "
		if strings.HasPrefix(indent, "\t") {
			step = "\t"
		}
		value, err = json.MarshalIndent(add, indent, step)
	} else {
		value, err = json.Marshal(add)
	}
	if err != nil {
		return nil, err
	}
	key, err := json.Marshal(name)
	if err != nil {
		return nil, err
	}
	kept = append(kept, string(key)+": "+string(value))
	var out bytes.Buffer
	out.Write(raw[:obj.open+1])
	out.WriteString(lead + strings.Join(kept, ","+lead) + trail)
	out.Write(raw[obj.close:])
	if !json.Valid(out.Bytes()) {
		return nil, errors.New("editing it would not give valid JSON, so it was left alone")
	}
	return out.Bytes(), nil
}
