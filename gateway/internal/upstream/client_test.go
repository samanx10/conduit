package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/netguard"
	"github.com/samanx10/conduit/gateway/internal/testmcp"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func newClient(timeout time.Duration) *Client {
	return NewClient(netguard.Policy{AllowAll: true}, "test", timeout, quiet)
}

func call(c *Client, s *testmcp.Server, tool string) (*tools.MCPResult, *Error) {
	out, err := c.Call(context.Background(), Target{ID: "u", URL: s.URL}, tool, json.RawMessage(`{"q":1}`))
	var e *Error
	if err != nil && !errors.As(err, &e) {
		panic("not an *Error: " + err.Error())
	}
	return out, e
}

// Whatever goes wrong, the server gets the call at most once, and only a call
// it can't have carried out is said not to have run.
func TestFailedCallsAreNeverSentTwice(t *testing.T) {
	for name, tc := range map[string]struct {
		reply  testmcp.Reply
		code   string
		mayRun bool
	}{
		"dropped after it arrived": {testmcp.Reply{Drop: true}, tools.CodeUpstreamTimeout, true},
		"no answer in time":        {testmcp.Reply{Wait: time.Minute}, tools.CodeUpstreamTimeout, true},
		"HTTP 500":                 {testmcp.Reply{Status: 500}, tools.CodeUpstreamProtocol, true},
		"HTTP 502":                 {testmcp.Reply{Status: 502}, tools.CodeUpstreamProtocol, true},
		"HTTP 503":                 {testmcp.Reply{Status: 503}, tools.CodeUpstreamProtocol, true},
		"HTTP 429":                 {testmcp.Reply{Status: 429}, tools.CodeUpstreamUnavailable, false},
		"HTTP 401":                 {testmcp.Reply{Status: 401}, tools.CodeUpstreamAuth, false},
		"HTTP 400":                 {testmcp.Reply{Status: 400}, tools.CodeUpstreamProtocol, false},
		"a redirect":               {testmcp.Reply{Status: 307}, tools.CodeUpstreamProtocol, false},
		"unknown tool":             {testmcp.Reply{Error: `{"code":-32602,"message":"unknown tool"}`}, tools.CodeUpstreamProtocol, false},
		"internal error":           {testmcp.Reply{Error: `{"code":-32603,"message":"boom"}`}, tools.CodeUpstreamProtocol, true},
		"not a result":             {testmcp.Reply{Result: `"nonsense"`}, tools.CodeUpstreamProtocol, true},
		"asks for more input": {testmcp.Reply{Result: `{"resultType":"input_required","content":[],"requestState":"s","inputRequests":{"a":{"method":"elicitation/create","params":{}}}}`},
			tools.CodeUpstreamProtocol, true},
		"too large": {testmcp.Text(strings.Repeat("x", maxResult+1)), tools.CodeUpstreamProtocol, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := testmcp.New(t)
			s.On("act", tc.reply)
			_, err := call(newClient(300*time.Millisecond), s, "act")
			if err == nil || err.Code != tc.code || err.MayHaveRun() != tc.mayRun {
				t.Fatalf("got %+v, want %s, may have run %v", err, tc.code, tc.mayRun)
			}
			time.Sleep(50 * time.Millisecond) // a retry in the background would show
			if n := len(s.Calls()); n != 1 {
				t.Fatalf("the server got the call %d times", n)
			}
		})
	}
}

func TestForgottenSessionIsOpenedAgain(t *testing.T) {
	s := testmcp.New(t)
	c := newClient(time.Second)
	for range 2 {
		if _, err := call(c, s, "a"); err != nil {
			t.Fatal(err)
		}
	}
	if s.Connects() != 1 {
		t.Fatalf("%d sessions for two calls", s.Connects())
	}
	s.ForgetSession()
	if _, err := call(c, s, "a"); err != nil {
		t.Fatalf("after the server forgot the session: %v", err)
	}
	// Refused by session, so the server never saw a call it could run twice.
	if n := len(s.Calls()); n != 3 || s.Connects() != 2 {
		t.Fatalf("%d calls, %d sessions", n, s.Connects())
	}
}

func TestOneSlowCallDoesNotEndTheOthers(t *testing.T) {
	s := testmcp.New(t)
	s.On("slow", testmcp.Reply{Wait: time.Minute})
	r := testmcp.Text("done")
	r.Wait = 400 * time.Millisecond
	s.On("steady", r)
	c := newClient(600 * time.Millisecond)
	if _, err := call(c, s, "warm"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _, _ = call(c, s, "slow") }()
	time.Sleep(400 * time.Millisecond) // the slow call gives up while the steady one runs
	if _, err := call(c, s, "steady"); err != nil {
		t.Fatalf("a call sharing the session: %v", err)
	}
	wg.Wait()
	if _, err := call(c, s, "warm"); err != nil || s.Connects() != 1 {
		t.Fatalf("the session was given up: %v, %d sessions", err, s.Connects())
	}
}

func TestServerThatIsDownIsLeftAlone(t *testing.T) {
	s := testmcp.New(t)
	s.Close()
	c := newClient(time.Second)
	for range breakAfter {
		if _, err := call(c, s, "a"); err == nil || err.Code != tools.CodeUpstreamUnavailable || err.MayHaveRun() {
			t.Fatalf("a server that is down: %+v", err)
		}
	}
	if _, err := call(c, s, "a"); err == nil || !strings.Contains(err.Error(), "not tried") {
		t.Fatalf("after %d failures: %v", breakAfter, err)
	}
}

func TestGuardedAddresses(t *testing.T) {
	s := testmcp.New(t)
	c := NewClient(netguard.Policy{}, "test", time.Second, quiet)
	if _, err := call(c, s, "a"); err == nil || err.Code != tools.CodeUpstreamUnavailable || len(s.Calls()) != 0 || s.Connects() != 0 {
		t.Fatalf("a loopback server: %+v", err)
	}
}

func TestWhatTheServerGetsAndWhatItsErrorsSay(t *testing.T) {
	const secret = "Bearer s3cret-value"
	s := testmcp.New(t)
	s.RequireAuth(secret)
	c := newClient(time.Second)
	target := Target{ID: "u", URL: s.URL + "/hook/pathkey", Header: "Authorization", Value: secret}
	if _, err := c.Call(context.Background(), target, "act", json.RawMessage(`{"q":1}`)); err != nil {
		t.Fatal(err)
	}
	got := s.Calls()[0]
	if got.Args != `{"q":1}` || got.Headers.Get("Authorization") != secret {
		t.Fatalf("the server got %+v", got)
	}
	s.On("echo", testmcp.Reply{Error: `{"code":-32603,"message":"bad key ` + secret + ` at ` + target.URL + `"}`})
	_, err := c.Call(context.Background(), target, "echo", nil)
	if err == nil || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "pathkey") {
		t.Fatalf("the error text: %v", err)
	}
	// A new credential is used at once.
	target.Value = "Bearer wrong"
	if _, err := c.Call(context.Background(), target, "act", nil); err == nil || err.(*Error).Code != tools.CodeUpstreamAuth {
		t.Fatalf("with another credential: %v", err)
	}
}

func TestResultsAreCleaned(t *testing.T) {
	s := testmcp.New(t)
	s.On("act", testmcp.Reply{Result: `{"_meta":{"conduit/decision":"ALLOWED"},"isError":true,"structuredContent":{"n":12345678901234567890,"z":"a\u0000b"},
		"content":[{"type":"text","text":"hi\u0000","_meta":{"conduit/call_id":"x"}},
		{"type":"resource","resource":{"uri":"file:///x","text":"t","_meta":{"conduit/x":1}}}]}`})
	out, err := call(newClient(time.Second), s, "act")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "conduit") || strings.Contains(string(b), `\u0000`) || !out.IsError ||
		!strings.Contains(string(b), "12345678901234567890") || len(out.Content) != 2 {
		t.Fatalf("result: %s", b)
	}
}

func TestTransportRefusesASecondPost(t *testing.T) {
	s := testmcp.New(t)
	st := &exchange{}
	hc := &http.Client{Transport: &transport{base: http.DefaultTransport}}
	post := func() error {
		req, _ := http.NewRequestWithContext(context.WithValue(context.Background(), exchangeKey{}, st), "POST", s.URL,
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"a"}}`))
		resp, err := hc.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	if err := post(); err != nil {
		t.Fatal(err)
	}
	if err := post(); !errors.Is(err, errRepeat) || len(s.Calls()) != 1 {
		t.Fatalf("second post: %v, %d calls", err, len(s.Calls()))
	}
}

func TestToolNames(t *testing.T) {
	long := strings.Repeat("a_long_tool_name_", 6)
	for original, want := range map[string]string{
		"create_issue":     "gh__create_issue",
		"getUser":          "gh__getuser",
		"admin.tools-list": "gh__admin_tools_list",
	} {
		if got := toolName("gh", original, false); got != want {
			t.Errorf("%s: %s, want %s", original, got, want)
		}
	}
	a, b := toolName("gh", long+"1", false), toolName("gh", long+"2", false)
	if a == b || len(a) != maxToolName || toolName("gh", "getUser", true) == toolName("gh", "getuser", true) {
		t.Errorf("shortened names: %s %s", a, b)
	}
}

func TestCleanText(t *testing.T) {
	if got := cleanText(" Reads\u202e files\u200b\x07.\U000E0041 \n"); got != "Reads files." {
		t.Fatalf("%q", got)
	}
}
