// Package testmcp is an MCP server for tests that can misbehave: drop a call
// after receiving it, stall, forget its session, page for ever, lie.
package testmcp

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

// Tool is a listed tool; Raw replaces its whole definition when set.
type Tool map[string]any

// Reply is how the server answers a tools/call.
type Reply struct {
	Result string // the JSON-RPC result, as JSON
	Error  string // or the error object
	Status int    // or a bare HTTP status
	Drop   bool   // or nothing: the connection closes after the call arrived
	Wait   time.Duration
}

type Server struct {
	*httptest.Server
	t testing.TB

	mu sync.Mutex
	// Auth, when set, is the only Authorization accepted.
	auth     string
	tools    []Tool
	pageSize int
	endless  bool
	listFail int // HTTP status for tools/list
	replies  map[string]Reply
	calls    []Call
	session  int
	connects int
}

// Call is one tools/call that reached the server.
type Call struct {
	Name    string
	Args    string
	Body    string
	Headers http.Header
}

// Text is a plain text result.
func Text(s string) Reply {
	b, _ := json.Marshal(s)
	return Reply{Result: `{"content":[{"type":"text","text":` + string(b) + `}]}`}
}

// Def is a well-formed tool definition.
func Def(name, description string, readOnly bool) Tool {
	return Tool{"name": name, "description": description, "inputSchema": map[string]any{"type": "object"},
		"annotations": map[string]any{"readOnlyHint": readOnly}}
}

func New(t testing.TB, tools ...Tool) *Server {
	s := &Server{t: t, tools: tools, replies: map[string]Reply{}, session: 1}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func (s *Server) set(f func()) { s.mu.Lock(); defer s.mu.Unlock(); f() }

func (s *Server) RequireAuth(v string)   { s.set(func() { s.auth = v }) }
func (s *Server) SetTools(tools ...Tool) { s.set(func() { s.tools = tools }) }
func (s *Server) Page(size int, endless bool) {
	s.set(func() { s.pageSize, s.endless = size, endless })
}
func (s *Server) FailList(status int)     { s.set(func() { s.listFail = status }) }
func (s *Server) On(tool string, r Reply) { s.set(func() { s.replies[tool] = r }) }

// ForgetSession makes the server answer 404 to the session it gave out.
func (s *Server) ForgetSession() { s.set(func() { s.session++ }) }

// Calls are the tools/calls that arrived, whatever became of them.
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call(nil), s.calls...)
}

// Connects counts initialize requests.
func (s *Server) Connects() int { s.mu.Lock(); defer s.mu.Unlock(); return s.connects }

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
			Cursor    string          `json:"cursor"`
		} `json:"params"`
	}
	_ = json.Unmarshal(body, &msg)
	s.mu.Lock()
	auth, session := s.auth, strconv.Itoa(s.session)
	s.mu.Unlock()
	if auth != "" && r.Header.Get("Authorization") != auth {
		http.Error(w, "who are you", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	reply := func(field, value string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(msg.ID)+`,"`+field+`":`+value+`}`)
	}
	if msg.Method == "initialize" {
		s.set(func() { s.connects++ })
		w.Header().Set("Mcp-Session-Id", session)
		reply("result", `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"fake","version":"1"}}`)
		return
	}
	if got := r.Header.Get("Mcp-Session-Id"); got != "" && got != session {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	switch msg.Method {
	case "tools/list":
		s.list(w, msg.Params.Cursor, reply)
	case "tools/call":
		s.mu.Lock()
		s.calls = append(s.calls, Call{Name: msg.Params.Name, Args: string(msg.Params.Arguments), Body: string(body), Headers: r.Header.Clone()})
		a, ok := s.replies[msg.Params.Name]
		s.mu.Unlock()
		if !ok {
			a = Text("ran " + msg.Params.Name)
		}
		if a.Wait > 0 {
			select {
			case <-time.After(a.Wait):
			case <-r.Context().Done():
				return
			}
		}
		switch {
		case a.Drop:
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		case a.Status != 0:
			http.Error(w, "no", a.Status)
		case a.Error != "":
			reply("error", a.Error)
		default:
			reply("result", a.Result)
		}
	default:
		if len(msg.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		reply("error", `{"code":-32601,"message":"method not found"}`)
	}
}

func (s *Server) list(w http.ResponseWriter, cursor string, reply func(string, string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listFail != 0 {
		http.Error(w, "no", s.listFail)
		return
	}
	from, _ := strconv.Atoi(cursor)
	to := len(s.tools)
	if s.pageSize > 0 {
		to = min(to, from+s.pageSize)
	}
	page := map[string]any{"tools": append([]Tool{}, s.tools[min(from, to):to]...)}
	switch {
	case s.endless:
		page["nextCursor"] = "0"
	case to < len(s.tools):
		page["nextCursor"] = strconv.Itoa(to)
	}
	b, _ := json.Marshal(page)
	reply("result", string(b))
}
