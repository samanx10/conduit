package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// `conduit mcp` is a stdio MCP server a client starts. It forwards to the
// gateway with the profile's MCP key and holds no policy of its own. Its one
// addition: a held call waits for the person for a while, so an approval that
// comes quickly reads as an ordinary result.

const (
	defaultWait   = 45 * time.Second
	statusEvery   = 3 * time.Second
	toolsEvery    = 60 * time.Second
	heldCode      = "PENDING_APPROVAL"
	statusTool    = "get_call_status"
	maxEventBytes = 4 << 20
)

type bridge struct {
	remote *sdk.ClientSession
	server *sdk.Server
	wait   time.Duration
	every  time.Duration // how often a held call is asked about

	mu    sync.Mutex
	tools map[string]string // name -> definition, as last listed
}

type bearer struct{ key string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.key)
	r.Header.Set("User-Agent", userAgent())
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && res.StatusCode == http.StatusUnauthorized {
		_ = res.Body.Close()
		return nil, errBadKey
	}
	return res, err
}

var errBadKey = errors.New("the gateway doesn't accept this profile's key (expired or revoked). Run: conduit init")

// connectGateway opens an MCP session with the gateway as the profile's agent.
func connectGateway(ctx context.Context, p profile) (*sdk.ClientSession, error) {
	client := sdk.NewClient(&sdk.Implementation{Name: "conduit-cli", Version: buildVersion()}, nil)
	s, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:             strings.TrimRight(p.Gateway, "/") + "/mcp/key",
		DisableStandaloneSSE: true,
		MaxEventSize:         maxEventBytes,
		HTTPClient: &http.Client{
			Transport: bearer{p.Key},
			// The key is a bearer token: never follow a redirect with it.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil)
	if errors.Is(err, errBadKey) {
		return nil, errBadKey
	}
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", p.Gateway, err)
	}
	return s, nil
}

func newBridge(remote *sdk.ClientSession, wait time.Duration) *bridge {
	return &bridge{
		remote: remote, wait: wait, every: statusEvery, tools: map[string]string{},
		server: sdk.NewServer(&sdk.Implementation{Name: "conduit", Title: "Conduit", Version: buildVersion()},
			&sdk.ServerOptions{Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{ListChanged: true}}}),
	}
}

// refresh mirrors the gateway's tool list. The server tells the client when it
// changes.
func (b *bridge) refresh(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	listed := map[string]*sdk.Tool{}
	for t, err := range b.remote.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("list tools: %w", err)
		}
		listed[t.Name] = t
	}
	var gone []string
	for name := range b.tools {
		if listed[name] == nil {
			gone = append(gone, name)
			delete(b.tools, name)
		}
	}
	if len(gone) > 0 {
		b.server.RemoveTools(gone...)
	}
	for name, t := range listed {
		def, err := json.Marshal(t)
		if err != nil {
			return err
		}
		if b.tools[name] != string(def) {
			b.server.AddTool(t, b.call)
			b.tools[name] = string(def)
		}
	}
	return nil
}

func (b *bridge) call(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	params := &sdk.CallToolParams{Name: req.Params.Name, Arguments: req.Params.Arguments, Meta: req.Params.Meta}
	res, err := b.remote.CallTool(ctx, params)
	if err != nil {
		return nil, err
	}
	id := heldCall(res)
	if id == "" || b.wait <= 0 {
		return res, nil
	}
	return b.await(ctx, req, id, res)
}

// heldCall is the call id of a held result, "" for any other. A server's own
// result can say anything, so its codes are never read.
func heldCall(res *sdk.CallToolResult) string {
	if !res.IsError || res.Meta["conduit/upstream"] == true {
		return ""
	}
	body, _ := res.StructuredContent.(map[string]any)
	if body["code"] != heldCode {
		return ""
	}
	id, _ := body["call_id"].(string)
	return id
}

type callStatus struct {
	Status   string          `json:"status"`
	Final    bool            `json:"final"`
	Executed bool            `json:"executed"`
	Result   json.RawMessage `json:"result"`
	Error    *string         `json:"error"`
}

// await asks about a held call until it is settled or the wait is over, and
// then answers with held, which tells the model where the person decides.
func (b *bridge) await(ctx context.Context, req *sdk.CallToolRequest, id string, held *sdk.CallToolResult) (*sdk.CallToolResult, error) {
	timeout := time.NewTimer(b.wait)
	defer timeout.Stop()
	tick := time.NewTicker(b.every)
	defer tick.Stop()
	token := req.Params.GetProgressToken()
	for n := 1.0; ; n++ {
		if token != nil {
			_ = req.Session.NotifyProgress(ctx, &sdk.ProgressNotificationParams{
				ProgressToken: token, Progress: n, Message: "Waiting for a person to approve this call in Conduit"})
		}
		select {
		case <-ctx.Done():
			// The client stopped waiting. The call stays for the person.
			return nil, ctx.Err()
		case <-timeout.C:
			return held, nil
		case <-tick.C:
		}
		res, err := b.remote.CallTool(ctx, &sdk.CallToolParams{Name: statusTool, Arguments: map[string]any{"call_id": id}})
		if err != nil || res.IsError {
			continue // ask again; the hold is still the honest answer
		}
		var st callStatus
		raw, err := json.Marshal(res.StructuredContent)
		if err != nil || json.Unmarshal(raw, &st) != nil || !st.Final {
			continue
		}
		return settled(req.Params.Name, st, res), nil
	}
}

// settled is a decided call as if it had answered directly. status is the
// gateway's own get_call_status result, returned for anything but a success.
func settled(tool string, st callStatus, status *sdk.CallToolResult) *sdk.CallToolResult {
	if st.Status != "approved" || !st.Executed || st.Error != nil || len(st.Result) == 0 {
		status.IsError = true
		return status
	}
	// A workspace server's tool stored the MCP result itself.
	if strings.Contains(tool, "__") {
		var out sdk.CallToolResult
		if json.Unmarshal(st.Result, &out) == nil && out.Content != nil {
			out.Meta = sdk.Meta{"conduit/upstream": true}
			return &out
		}
	}
	var structured any
	if json.Unmarshal(st.Result, &structured) != nil {
		return status
	}
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(st.Result)}}, StructuredContent: structured}
}

// serve answers the client on in and out until it hangs up.
func (b *bridge) serve(ctx context.Context, in io.ReadCloser, out io.WriteCloser, logs io.Writer) error {
	if err := b.refresh(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(toolsEvery):
			}
			if err := b.refresh(ctx); err != nil && ctx.Err() == nil {
				fmt.Fprintf(logs, "conduit mcp: %v\n", err)
			}
		}
	}()
	err := b.server.Run(ctx, &sdk.IOTransport{Reader: in, Writer: out})
	if errors.Is(err, io.EOF) || errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func cmdMCP(ctx context.Context, e *env, args []string) error {
	fs := newFlags(e, "mcp", "mcp [--profile NAME] [--wait 45s]")
	name := fs.String("profile", defaultProfile, "the profile conduit init wrote")
	wait := fs.Duration("wait", defaultWait, "how long a held call waits for a person; 0 turns waiting off")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	p, err := loadProfile(e, *name)
	if err != nil {
		return err
	}
	remote, err := connectGateway(ctx, p)
	if err != nil {
		return err
	}
	defer remote.Close() //nolint:errcheck // the process is ending
	b := newBridge(remote, *wait)
	runners, err := readLocalRunners(e)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	var finished chan struct{}
	if r := runners[*name]; r.ID != "" && r.Gateway == p.Gateway && r.Agent == p.AgentID {
		local := newLocalRunner(p, r, e.stderr)
		finished = make(chan struct{})
		go func() {
			defer close(finished)
			local.run(ctx, func() { _ = b.refresh(ctx) })
		}()
	}
	defer func() {
		cancel()
		if finished != nil {
			<-finished
		}
	}()
	// Only protocol messages go to stdout.
	return b.serve(ctx, io.NopCloser(e.stdin), nopWriteCloser{e.stdout}, e.stderr)
}
