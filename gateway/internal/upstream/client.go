// Package upstream connects a workspace's MCP servers: it lists their tools
// into the workspace's catalog and calls them for the pipeline.
//
// Three things here protect the workspace from a server and from the network:
//
//   - A call is sent at most once. Nothing repeats a tools/call whose bytes may
//     have left this machine, not even the MCP SDK, and a call that was sent and
//     not answered is reported as "may have run" (tools.CodedError).
//   - The server sees the tool's name, its arguments and a traceparent. It never
//     sees the agent's token or who is asking.
//   - What the server says is untrusted: its results lose every _meta, its
//     definitions wait for a person's review (sync.go), and its error texts go to
//     the log, not to the agent.
package upstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samanx10/conduit/gateway/internal/netguard"
	"github.com/samanx10/conduit/gateway/internal/obs"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

const (
	connectTimeout = 10 * time.Second
	// maxResponse is the most read from one HTTP response; maxResult the most
	// of it handed to the agent.
	maxResponse = 4 << 20
	maxResult   = 1 << 20
	// maxParallel is how many calls one server gets at once from this gateway,
	// and slotWait how long one waits for its turn.
	maxParallel = 16
	slotWait    = 2 * time.Second
	// A server that can't be reached breakAfter times in a row is left alone
	// for breakFor; then one call tries it.
	breakAfter = 5
	breakFor   = 30 * time.Second
	// idleSession is how long an unused session is kept.
	idleSession = 5 * time.Minute
)

// Target is where and how to reach one server.
type Target struct {
	OAuth    bool
	RunnerID string
	ID       string
	URL      string
	Header   string // empty: no credential
	Value    string
}

// key identifies the connection: a changed URL or credential is another one.
func (t Target) key() [32]byte {
	return sha256.Sum256([]byte(t.URL + "\x00" + t.Header + "\x00" + t.Value))
}

// Client holds this gateway's sessions with every server it has called.
type Client struct {
	https, http *http.Client
	version     string
	callTimeout time.Duration
	log         *slog.Logger

	mu    sync.Mutex
	conns map[string]*conn // by Target.ID
}

// NewClient dials what guard allows. Plain http reaches only the ranges the
// operator opened (or anything, in development).
func NewClient(guard netguard.Policy, version string, callTimeout time.Duration, log *slog.Logger) *Client {
	plain := guard
	plain.OnlyPrivate = true
	return &Client{https: guard.Client(maxParallel, 0), http: plain.Client(maxParallel, 0), version: version,
		callTimeout: callTimeout, log: log, conns: map[string]*conn{}}
}

// conn is one server as this gateway knows it.
type conn struct {
	target Target
	key    [32]byte
	slots  chan struct{}

	mu       sync.Mutex
	session  *sdk.ClientSession
	used     time.Time
	failures int
	retryAt  time.Time
}

// Error is a failed call or listing. Code and mayRun are what the pipeline
// goes by (tools.CodedError); the text is for the log and the audit row.
type Error struct {
	Code   string
	mayRun bool
	msg    string
}

func (e *Error) Error() string    { return e.msg }
func (e *Error) ToolCode() string { return e.Code }
func (e *Error) MayHaveRun() bool { return e.mayRun }

var _ tools.CodedError = (*Error)(nil)

func (c *Client) conn(t Target) *conn {
	key := t.key()
	c.mu.Lock()
	defer c.mu.Unlock()
	cn, ok := c.conns[t.ID]
	if !ok || cn.key != key {
		if ok {
			cn.drop(nil)
		}
		cn = &conn{target: t, key: key, slots: make(chan struct{}, maxParallel)}
		c.conns[t.ID] = cn
	}
	return cn
}

// Forget closes a server's session (it was deleted or disabled).
func (c *Client) Forget(id string) {
	c.mu.Lock()
	cn := c.conns[id]
	delete(c.conns, id)
	c.mu.Unlock()
	if cn != nil {
		cn.drop(nil)
	}
}

// CloseIdle closes sessions nobody has used for a while.
func (c *Client) CloseIdle() {
	c.mu.Lock()
	var idle []*conn
	for id, cn := range c.conns {
		cn.mu.Lock()
		if time.Since(cn.used) > idleSession && len(cn.slots) == 0 && time.Now().After(cn.retryAt) {
			idle = append(idle, cn)
			delete(c.conns, id)
		}
		cn.mu.Unlock()
	}
	c.mu.Unlock()
	for _, cn := range idle {
		cn.drop(nil)
	}
}

// drop closes the session. With only set, just that one: another call may
// have opened a new session meanwhile.
func (cn *conn) drop(only *sdk.ClientSession) {
	cn.mu.Lock()
	s := cn.session
	if s == nil || (only != nil && s != only) {
		cn.mu.Unlock()
		return
	}
	cn.session = nil
	cn.mu.Unlock()
	go func() { _ = s.Close() }() // says goodbye to the server, for up to 5 s
}

// acquire takes one of the server's slots.
func (cn *conn) acquire(ctx context.Context) error {
	t := time.NewTimer(slotWait)
	defer t.Stop()
	select {
	case cn.slots <- struct{}{}:
		return nil
	case <-t.C:
		return cn.fail(tools.CodeUpstreamUnavailable, false, errors.New("too many calls to this server at once"))
	case <-ctx.Done():
		return cn.fail(tools.CodeUpstreamUnavailable, false, ctx.Err())
	}
}

// admit is the circuit breaker: whether to try the server at all.
func (cn *conn) admit() error {
	cn.mu.Lock()
	defer cn.mu.Unlock()
	if cn.failures < breakAfter {
		return nil
	}
	if time.Now().Before(cn.retryAt) {
		return cn.fail(tools.CodeUpstreamUnavailable, false, errors.New("not tried: it failed several times in a row"))
	}
	// This call is the one that tries; the others keep waiting.
	cn.retryAt = time.Now().Add(breakFor)
	return nil
}

// reached records whether the server could be reached at all. A tool that
// fails is a server that answers.
func (cn *conn) reached(ok bool) {
	cn.mu.Lock()
	defer cn.mu.Unlock()
	if ok {
		cn.failures = 0
		return
	}
	if cn.failures++; cn.failures == breakAfter {
		obs.UpstreamCircuitOpened.Inc()
	}
	if cn.failures >= breakAfter {
		cn.retryAt = time.Now().Add(breakFor)
	}
}

// fail makes an Error whose text names the server's host and holds neither
// its full URL (some carry a key in the path) nor the credential.
func (cn *conn) fail(code string, mayRun bool, cause error) *Error {
	host := cn.target.URL
	if u, err := url.Parse(host); err == nil {
		host = u.Host
	}
	msg := strings.ReplaceAll(cause.Error(), cn.target.URL, host)
	if cn.target.Value != "" {
		msg = strings.ReplaceAll(msg, cn.target.Value, "[credential]")
	}
	return &Error{Code: code, mayRun: mayRun, msg: clip(code+" from "+host+": "+cleanText(msg), 400)}
}

// open returns the live session, or makes one.
func (c *Client) open(ctx context.Context, cn *conn) (*sdk.ClientSession, error) {
	cn.mu.Lock()
	s := cn.session
	cn.used = time.Now()
	cn.mu.Unlock()
	if s != nil {
		return s, nil
	}
	if err := cn.admit(); err != nil {
		return nil, err
	}
	base := c.https
	if strings.HasPrefix(strings.ToLower(cn.target.URL), "http:") {
		base = c.http
	}
	hc := *base
	hc.Transport = &transport{base: base.Transport, header: cn.target.Header, value: cn.target.Value}
	client := sdk.NewClient(&sdk.Implementation{Name: "conduit", Title: "Conduit gateway", Version: c.version},
		&sdk.ClientOptions{
			Capabilities: &sdk.ClientCapabilities{},
			// Left on, the SDK answers a server's request for more input by
			// sending the same tools/call again.
			MultiRoundTrip: &sdk.MultiRoundTripOptions{Disabled: true},
		})
	st := &exchange{}
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, exchangeKey{}, st), connectTimeout)
	defer cancel()
	s, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint: cn.target.URL, HTTPClient: &hc, DisableStandaloneSSE: true,
		MaxRetries:   -1, // 0 would mean the SDK's default of 5
		MaxEventSize: maxResponse,
	}, nil)
	if err != nil {
		switch status := st.status.Load(); {
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			cn.reached(true)
			return nil, cn.fail(tools.CodeUpstreamAuth, false, fmt.Errorf("HTTP %d while connecting", status))
		case status == 0 || status >= 500 || status == http.StatusTooManyRequests:
			cn.reached(false)
			return nil, cn.fail(tools.CodeUpstreamUnavailable, false, err)
		default:
			cn.reached(true)
			return nil, cn.fail(tools.CodeUpstreamProtocol, false, fmt.Errorf("not a Streamable HTTP MCP server (HTTP %d): %w", status, err))
		}
	}
	cn.reached(true)
	cn.mu.Lock()
	defer cn.mu.Unlock()
	if cn.session != nil { // another call connected first
		go func() { _ = s.Close() }()
		return cn.session, nil
	}
	cn.session = s
	return s, nil
}

// Call runs one tool, at most once.
func (c *Client) Call(ctx context.Context, t Target, tool string, args json.RawMessage) (*tools.MCPResult, error) {
	cn := c.conn(t)
	if err := cn.acquire(ctx); err != nil {
		return nil, err
	}
	defer func() { <-cn.slots }()
	ctx, cancel := context.WithTimeout(ctx, c.callTimeout)
	defer cancel()
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	for first := true; ; first = false {
		s, err := c.open(ctx, cn)
		if err != nil {
			return nil, err
		}
		st := &exchange{}
		res, err := s.CallTool(context.WithValue(ctx, exchangeKey{}, st), &sdk.CallToolParams{Name: tool, Arguments: args})
		if err == nil {
			cn.reached(true)
			out, err := convert(res)
			if err != nil {
				return nil, cn.fail(tools.CodeUpstreamProtocol, true, err)
			}
			return out, nil
		}
		// The server forgot the session, and says so instead of running the
		// call; or the session had already failed, and nothing was posted. Only
		// then may the call go out, once, on a new session.
		forgotten := errors.Is(err, sdk.ErrSessionMissing) && st.status.Load() == http.StatusNotFound
		stale := !st.posted.Load() && ctx.Err() == nil
		if forgotten || stale || errors.Is(err, sdk.ErrConnectionClosed) {
			// Any other failure leaves the session alone: more calls may be on it.
			cn.drop(s)
		}
		if first && (forgotten || stale) {
			continue
		}
		return nil, cn.classify(ctx, st, err)
	}
}

// classify says what a failed call means: which code, and whether the tool
// may have run.
func (cn *conn) classify(ctx context.Context, st *exchange, err error) *Error {
	status := int(st.status.Load())
	var wire *jsonrpc.Error
	switch {
	case !st.sent.Load():
		cn.reached(false)
		return cn.fail(tools.CodeUpstreamUnavailable, false, err)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return cn.fail(tools.CodeUpstreamAuth, false, fmt.Errorf("HTTP %d", status))
	case status == http.StatusTooManyRequests:
		return cn.fail(tools.CodeUpstreamUnavailable, false, errors.New("HTTP 429: the server is limiting Conduit's calls"))
	case errors.As(err, &wire) && refusedCodes[wire.Code], status >= 300 && status < 500:
		return cn.fail(tools.CodeUpstreamProtocol, false, err)
	case ctx.Err() != nil || status == 0:
		return cn.fail(tools.CodeUpstreamTimeout, true, err)
	default:
		return cn.fail(tools.CodeUpstreamProtocol, true, err)
	}
}

// refusedCodes are the JSON-RPC errors for a request that was never carried
// out: parse error, invalid request, no such method, invalid params (which is
// also MCP's answer for an unknown tool).
var refusedCodes = map[int64]bool{-32700: true, -32600: true, -32601: true, -32602: true}

// exchange is what happened on the wire during one call or connect.
type exchange struct {
	// posted: a tools/call went to the HTTP client. sent: its headers were
	// written, so from here on the server may have it.
	posted, sent atomic.Bool
	status       atomic.Int64
}

type exchangeKey struct{}

// errRepeat stops a second tools/call for the same call, whoever tries it.
var errRepeat = errors.New("refusing to send the same tool call twice")

// transport adds the credential, bounds what is read, and watches a call go
// out. The request's context carries the call's exchange.
type transport struct {
	base          http.RoundTripper
	header, value string
}

func (t *transport) RoundTrip(r *http.Request) (*http.Response, error) {
	st, _ := r.Context().Value(exchangeKey{}).(*exchange)
	call := st != nil && isToolCall(r)
	ctx := r.Context()
	if call {
		if !st.posted.CompareAndSwap(false, true) {
			return nil, errRepeat
		}
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { st.sent.Store(true) }})
	}
	r = r.Clone(ctx)
	if t.header != "" {
		r.Header.Set(t.header, t.value)
	}
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if st != nil && (call || !st.posted.Load()) {
		st.status.Store(int64(resp.StatusCode))
	}
	resp.Body = &capped{ReadCloser: resp.Body, left: maxResponse}
	return resp, nil
}

func isToolCall(r *http.Request) bool {
	if r.Method != http.MethodPost || r.GetBody == nil {
		return false
	}
	body, err := r.GetBody()
	if err != nil {
		return false
	}
	defer func() { _ = body.Close() }()
	var msg struct {
		Method string `json:"method"`
	}
	return json.NewDecoder(body).Decode(&msg) == nil && msg.Method == "tools/call"
}

// capped fails a response that is larger than Conduit will read.
type capped struct {
	io.ReadCloser
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, fmt.Errorf("the answer is larger than %d MiB", maxResponse>>20)
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.ReadCloser.Read(p)
	c.left -= int64(n)
	return n, err
}
