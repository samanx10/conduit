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
	"regexp"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

type GrantLister interface {
	GrantedTools(ctx context.Context, tenant, agentID string) ([]string, error)
}

type Handler struct {
	auth     pipeline.Authenticator
	grants   GrantLister
	registry *tools.Registry
	pipe     *pipeline.Pipeline
	log      *slog.Logger
	inner    http.Handler
	version  string
}

func New(authn pipeline.Authenticator, grants GrantLister, registry *tools.Registry, pipe *pipeline.Pipeline, log *slog.Logger) *Handler {
	h := &Handler{auth: authn, grants: grants, registry: registry, pipe: pipe, log: log, version: "0.4.0"}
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
}

// ServeHTTP is stage 1 at the edge: no valid agent token, no MCP.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	token, ok := auth.BearerToken(r)
	if !ok {
		unauthorized(w)
		return
	}
	agent, err := h.auth.Authenticate(r.Context(), token)
	if err != nil {
		if errors.Is(err, pipeline.ErrUnauthenticated) || errors.Is(err, pipeline.ErrRevoked) {
			unauthorized(w)
			return
		}
		h.log.Error("mcp authenticate", "error", err)
		http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx := context.WithValue(r.Context(), edgeKey{}, edge{agent: agent, authUS: time.Since(start).Microseconds(), header: r.Header})
	r = r.WithContext(ctx)
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	h.inner.ServeHTTP(w, r)
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="conduit", error="invalid_token"`)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"detail":"Invalid agent token"}`))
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
		h.log.Error("mcp grants", "error", err, "agent", e.agent.ID)
		names = nil
	}
	names = append(names, h.registry.SystemNames()...)
	for _, name := range names {
		entry, ok := h.registry.Get(name)
		if !ok {
			continue
		}
		srv.AddTool(&sdk.Tool{
			Name:        entry.Name,
			Description: entry.Description,
			InputSchema: json.RawMessage(entry.InputSchema),
			Annotations: &sdk.ToolAnnotations{ReadOnlyHint: entry.Risk == "low"},
		}, unreachable)
	}
	srv.AddReceivingMiddleware(h.intercept(e))
	return srv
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
			return toResult(h.pipe.Run(ctx, call)), nil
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
//	 "call_id":"<uuid>","status":"pending","expires_at":"<RFC 3339>"}
func toResult(out pipeline.Outcome) *sdk.CallToolResult {
	meta := sdk.Meta{"conduit/decision": string(out.Code), "conduit/audit_id": out.AuditID}
	if out.Summarised {
		// A repeated refusal has no row of its own: audit_id is the first
		// refusal of its kind this minute, whose suppressed_count counts it.
		meta["conduit/audit_summarised"] = true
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
	switch {
	case out.Code == pipeline.Allowed: // the tool ran and found nothing
		code, message = codeNotFound, "not found"
	case out.Code == pipeline.Error:
		code, message = codeInternal, "the gateway could not complete this call"
	}
	payload := map[string]any{"code": code, "message": message, "audit_id": out.AuditID}
	if out.Code == pipeline.PendingApproval && out.Hold != nil {
		payload["call_id"] = out.Hold.CallID
		payload["status"] = "pending"
		payload["expires_at"] = out.Hold.ExpiresAt.UTC().Format(time.RFC3339)
		meta["conduit/call_id"] = out.Hold.CallID
	}
	body, _ := json.Marshal(payload)
	return &sdk.CallToolResult{
		Meta:              meta,
		IsError:           true,
		Content:           []sdk.Content{&sdk.TextContent{Text: string(body)}},
		StructuredContent: payload,
	}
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
