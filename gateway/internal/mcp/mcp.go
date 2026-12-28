// Package mcp is Conduit's MCP endpoint: Streamable HTTP on /mcp, built on the
// official Go SDK with a server per request (the pattern the Day 2 spike
// proved).
//
// Each request gets a server that holds only the tools this agent is granted,
// so tools/list is the grant table, plus the system tools every agent has
// (get_call_status, for polling its own held calls). Every tools/call, granted
// or not, is intercepted and sent through the eight-stage pipeline, so an
// ungranted call is a DENIED with an audit row, not an SDK "unknown tool".
//
// The endpoint is stateless: no session id, every request authenticates on its
// own. That is what makes revocation take effect on the next call.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/notify"
	"github.com/samanx10/conduit/gateway/internal/obs"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

// Version is what the server reports in initialize and /.well-known/conduit.
const Version = "0.8.0"

type GrantLister interface {
	GrantedTools(ctx context.Context, tenant, agentID string) ([]string, error)
}

type Handler struct {
	auth    pipeline.Authenticator
	grants  GrantLister
	catalog tools.Catalog
	pipe    *pipeline.Pipeline
	log     *slog.Logger
	inner   http.Handler
	version string
	// resourceMetadata is the RFC 9728 metadata URL sent in a 401's
	// WWW-Authenticate (SetResourceMetadata); empty sends none.
	resourceMetadata string
	webURL           string
}

// SetWebURL is the web app's public address, for the link on a held call.
func (h *Handler) SetWebURL(url string) { h.webURL = url }

// SetResourceMetadata makes every 401 on this handler point at the
// protected-resource metadata document (RFC 9728 section 5.1), so a client
// that supports OAuth can discover the token endpoint.
func (h *Handler) SetResourceMetadata(url string) { h.resourceMetadata = url }

// StaticKeys is the same MCP endpoint for clients configured with a static
// Authorization header (an MCP key): its 401s carry no resource_metadata.
// Some clients start an OAuth sign-in as soon as they find OAuth metadata for
// an endpoint and then never send the header they were given (Cursor, at the
// time of writing), so the gateway mounts this at /mcp/key, a path with no
// metadata document of its own (ADR-010).
func (h *Handler) StaticKeys() http.Handler { return staticKeys{h} }

type staticKeys struct{ h *Handler }

func (s staticKeys) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.h.serve(w, r, "") }

func New(authn pipeline.Authenticator, grants GrantLister, catalog tools.Catalog, pipe *pipeline.Pipeline, log *slog.Logger) *Handler {
	h := &Handler{auth: authn, grants: grants, catalog: catalog, pipe: pipe, log: log, version: Version}
	h.inner = sdk.NewStreamableHTTPHandler(h.serverFor, &sdk.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		Logger:       log,
	})
	return h
}

type edgeKey struct{}

type edge struct {
	agent  *pipeline.Agent
	authUS int64
	header http.Header
	// notes are the request's log attributes: the SDK runs tool calls on a
	// context of its own, so they travel here and are reattached.
	notes *obs.Notes
}

// ServeHTTP is stage 1 at the edge: no valid agent token or MCP key, no MCP.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.serve(w, r, h.resourceMetadata)
}

func (h *Handler) serve(w http.ResponseWriter, r *http.Request, metadata string) {
	start := time.Now()
	token, ok := auth.BearerToken(r)
	if !ok {
		unauthorized(w, metadata)
		return
	}
	agent, err := h.auth.Authenticate(r.Context(), token)
	if err != nil {
		if errors.Is(err, pipeline.ErrUnauthenticated) || errors.Is(err, pipeline.ErrRevoked) {
			unauthorized(w, metadata)
			return
		}
		h.log.ErrorContext(r.Context(), "mcp authenticate", "error", err)
		http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
		return
	}
	obs.Annotate(r.Context(), slog.String("tenant", agent.Tenant), slog.String("agent", agent.ID))
	ctx := context.WithValue(r.Context(), edgeKey{}, edge{
		agent: agent, authUS: time.Since(start).Microseconds(), header: r.Header, notes: obs.From(r.Context()),
	})
	r = r.WithContext(ctx)
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	h.inner.ServeHTTP(w, r)
}

func unauthorized(w http.ResponseWriter, metadata string) {
	challenge := `Bearer realm="conduit", error="invalid_token"`
	if metadata != "" {
		challenge += `, resource_metadata="` + metadata + `"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"detail":"Invalid agent token or MCP key"}`))
}

// unreachable is registered as every tool's handler so the SDK lists the tool;
// the middleware answers every tools/call before the SDK would call it.
func unreachable(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
	return nil, errors.New("tool handler reached outside the pipeline")
}

func (h *Handler) serverFor(r *http.Request) *sdk.Server {
	e, ok := r.Context().Value(edgeKey{}).(edge)
	if !ok {
		return nil
	}
	srv := sdk.NewServer(&sdk.Implementation{Name: "conduit", Title: "Conduit governed tool gateway", Version: h.version},
		&sdk.ServerOptions{Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{}}})

	names, err := h.grants.GrantedTools(r.Context(), e.agent.Tenant, e.agent.ID)
	if err != nil {
		// Fail closed: an agent whose grants can't be read sees no tools.
		h.log.ErrorContext(r.Context(), "mcp grants", "error", err, "agent", e.agent.ID)
		names = nil
	}
	names = append(names, h.catalog.SystemNames()...)
	for _, name := range names {
		entry, ok, err := h.catalog.Lookup(r.Context(), e.agent.Tenant, name)
		if err != nil {
			h.log.ErrorContext(r.Context(), "mcp tool lookup", "error", err, "agent", e.agent.ID, "tool", name)
		}
		if err != nil || !ok {
			continue
		}
		srv.AddTool(ToolSpec(entry), unreachable)
	}
	srv.AddReceivingMiddleware(h.intercept(e))
	return srv
}

// ApprovalNote ends the description of every high-risk tool, so a model knows
// before calling that the call will wait for a person (audit CBE-23).
const ApprovalNote = " (Requires human approval: the call is held and returns PENDING_APPROVAL with a call_id; poll get_call_status for the outcome.)"

// ToolSpec is how a tool appears in tools/list. Risk is said three ways, for
// clients that read any of them (contract K3, audit XDX-23):
//   - _meta "conduit/risk" (low|high) and "conduit/approval" (required|none)
//   - annotations: readOnlyHint for low risk, destructiveHint for high
//   - a sentence at the end of a high-risk tool's description
func ToolSpec(entry *tools.Entry) *sdk.Tool {
	high := entry.Risk == "high"
	approval, desc := "none", entry.Description
	ann := &sdk.ToolAnnotations{ReadOnlyHint: !high}
	if high {
		approval, desc = "required", desc+ApprovalNote
		destructive := true
		ann.DestructiveHint = &destructive
	}
	title := ""
	if entry.Title != nil {
		title = *entry.Title
	}
	return &sdk.Tool{
		Name:        entry.Name,
		Title:       title,
		Description: desc,
		InputSchema: json.RawMessage(entry.InputSchema),
		Annotations: ann,
		Meta:        sdk.Meta{"conduit/risk": entry.Risk, "conduit/approval": approval},
	}
}

func (h *Handler) intercept(e edge) sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			ctr, ok := req.(*sdk.CallToolRequest)
			if !ok || ctr.Params == nil {
				return next(ctx, method, req)
			}
			call := &pipeline.Call{
				Agent:   e.agent,
				AuthUS:  e.authUS,
				Tool:    ctr.Params.Name,
				Args:    ctr.Params.Arguments,
				TraceID: TraceID(ctr.Params.Meta, e.header),
			}
			e.notes.Add(slog.String("tool", call.Tool), slog.String("trace_id", call.TraceID))
			call.TraceURL, call.Caller, call.IdempotencyKey = CallerMeta(ctr.Params.Meta)
			return h.toResult(h.pipe.Run(obs.Attach(ctx, e.notes), call)), nil
		}
	}
}

// Result codes that are not pipeline decisions: what a model sees when an
// allowed call found nothing, or the gateway failed.
const (
	codeNotFound = "NOT_FOUND"
	codeInternal = "INTERNAL"
)

// toResult turns an outcome into what the model sees. A held call is a tool
// error (the action did not happen) with code PENDING_APPROVAL and the call_id
// to poll with get_call_status, in the body and in _meta:
//
//	{"code":"PENDING_APPROVAL","message":"held for human approval","audit_id":42,
//	 "call_id":"<uuid>","status":"pending","expires_at":"<RFC 3339>",
//	 "approval_url":"<web app>/app/approvals?call=<uuid>","next":"..."}
func (h *Handler) toResult(out pipeline.Outcome) *sdk.CallToolResult {
	meta := sdk.Meta{"conduit/decision": string(out.Code), "conduit/audit_id": out.AuditID}
	if out.Summarised {
		// A repeated refusal has no row of its own: audit_id is the first
		// refusal of its kind this minute, whose suppressed_count counts it.
		meta["conduit/audit_summarised"] = true
	}
	if r, ok := out.Result.(*tools.MCPResult); ok && out.Code == pipeline.Allowed && out.Err == nil {
		return passThrough(r, meta)
	}
	if out.Code == pipeline.Allowed && out.Err == nil {
		body, err := json.Marshal(out.Result)
		if err != nil {
			body = []byte(`null`)
		}
		return &sdk.CallToolResult{
			Meta:              meta,
			Content:           []sdk.Content{&sdk.TextContent{Text: string(body)}},
			StructuredContent: out.Result,
		}
	}

	code, message := string(out.Code), out.Reason
	var coded tools.CodedError
	switch {
	case out.Code == pipeline.Allowed: // the tool ran and found nothing
		code, message = codeNotFound, "not found"
	case out.Code == pipeline.Error && errors.As(out.Err, &coded):
		code, message = coded.ToolCode(), tools.CodeDetails[coded.ToolCode()]
	case out.Code == pipeline.Error:
		code, message = codeInternal, "the gateway could not complete this call"
	}
	payload := map[string]any{"code": code, "message": message, "audit_id": out.AuditID}
	if out.Code == pipeline.RateLimited && out.RetryAfter > 0 {
		ms := out.RetryAfter.Milliseconds()
		if ms < 1 {
			ms = 1
		}
		payload["retry_after_ms"] = ms
		meta["conduit/retry_after_ms"] = ms
	}
	if out.Code == pipeline.PendingApproval && out.Hold != nil {
		payload["call_id"] = out.Hold.CallID
		payload["status"] = out.Hold.Status
		if out.Hold.Status == "" {
			payload["status"] = "pending"
		}
		payload["expires_at"] = out.Hold.ExpiresAt.UTC().Format(time.RFC3339)
		meta["conduit/call_id"] = out.Hold.CallID
		if h.webURL != "" && payload["status"] == "pending" {
			payload["approval_url"] = notify.ApprovalURL(h.webURL, out.Hold.CallID, false)
			payload["next"] = "Ask the user to approve this at approval_url, then call get_call_status."
		}
	}
	body, _ := json.Marshal(payload)
	return &sdk.CallToolResult{
		Meta:              meta,
		IsError:           true,
		Content:           []sdk.Content{&sdk.TextContent{Text: string(body)}},
		StructuredContent: payload,
	}
}

// passThrough is an MCP server's own answer with Conduit's _meta on it.
func passThrough(r *tools.MCPResult, meta sdk.Meta) *sdk.CallToolResult {
	out := &sdk.CallToolResult{}
	b, err := json.Marshal(r)
	if err == nil {
		err = json.Unmarshal(b, out)
	}
	if err != nil {
		// The upstream client checked every block, so this is a bug here.
		out = &sdk.CallToolResult{IsError: true,
			Content: []sdk.Content{&sdk.TextContent{Text: `{"code":"` + tools.CodeUpstreamProtocol + `"}`}}}
	}
	// Everything in here is the server's own words. A client that reads
	// Conduit's codes out of a result must not read them out of this one.
	meta["conduit/upstream"] = true
	out.Meta = meta
	return out
}

// Limits on the caller's _meta (contract K3).
const (
	maxTraceURL       = 2048
	maxCallerBytes    = 1024
	maxCallerField    = 200
	maxIdempotencyKey = 200
)

var safeKey = regexp.MustCompile(`^[\x21-\x7e]{1,200}$`)

// CallerMeta reads the optional _meta fields a calling product sends
// (contract K3): trace_url, an http(s) link to its own view of the run;
// caller, {product, agent, version}; and idempotency_key. Anything that
// doesn't fit is dropped rather than stored: these are shown to the person
// deciding a held call, and never decide anything themselves.
func CallerMeta(meta sdk.Meta) (traceURL string, caller json.RawMessage, key string) {
	if v, ok := meta["trace_url"].(string); ok && len(v) <= maxTraceURL {
		if u, err := url.Parse(v); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" &&
			u.User == nil && !strings.ContainsAny(v, " \t\r\n<>\"") {
			traceURL = v
		}
	}
	if m, ok := meta["caller"].(map[string]any); ok {
		out := map[string]string{}
		for _, k := range []string{"product", "agent", "version"} {
			if v, ok := m[k].(string); ok {
				if v = strings.TrimSpace(v); v != "" && len(v) <= maxCallerField && !strings.ContainsAny(v, "\r\n") {
					out[k] = v
				}
			}
		}
		if len(out) > 0 {
			if b, err := json.Marshal(out); err == nil && len(b) <= maxCallerBytes {
				caller = b
			}
		}
	}
	if v, ok := meta["idempotency_key"].(string); ok && len(v) <= maxIdempotencyKey && safeKey.MatchString(v) {
		key = v
	}
	return traceURL, caller, key
}

var traceparent = regexp.MustCompile(`^[0-9a-f]{2}-([0-9a-f]{32})-[0-9a-f]{16}-[0-9a-f]{2}$`)
var safeTrace = regexp.MustCompile(`^[A-Za-z0-9._:\-]{1,128}$`)

// TraceID takes _meta.trace_id, else a W3C traceparent from _meta or the
// request header. Anything that doesn't look like an id is dropped rather than
// stored, so the audit log can't be used to smuggle text.
func TraceID(meta sdk.Meta, header http.Header) string {
	if v, ok := meta["trace_id"].(string); ok && safeTrace.MatchString(v) {
		return v
	}
	candidates := []string{}
	if v, ok := meta["traceparent"].(string); ok {
		candidates = append(candidates, v)
	}
	if header != nil {
		candidates = append(candidates, header.Get("traceparent"))
	}
	for _, c := range candidates {
		if m := traceparent.FindStringSubmatch(strings.TrimSpace(c)); m != nil {
			return m[1]
		}
	}
	return ""
}
