package server

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"mime"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
	"github.com/samanx10/conduit/gateway/internal/upstream"
)

// Governance is what the governed tool path needs. Tokens and MCP are nil when
// no agent signing key is configured: the admin API still works, but no agent
// can get a token and /mcp answers 503.
type Governance struct {
	RunnerAuth *pipeline.Authenticator
	Tokens     *auth.AgentTokens
	Key        *auth.AgentKey
	MCP        http.Handler
	Audit      *audit.Log
	Registry   *tools.TenantCatalog
	// Upstreams are workspaces' own MCP servers; nil when switched off.
	Upstreams *upstream.Service
	// Approvals holds high-risk calls; humans decide them on /v1/approvals.
	Approvals *approvals.Service

	// TokenLimiter meters /oauth/token per client IP and per client_id before
	// any secret is hashed (argon2id, 19 MiB each). Nil turns it off, for
	// tests that don't exercise it; the gateway always sets it.
	TokenLimiter ratelimit.Limiter
	TokenLimit   ratelimit.Limit // per client_id; zero means 10 a minute, burst 5
	// TokenIPLimit is per client IP and charged only by failed attempts
	// (invalid_client), so many agents behind one host don't starve each
	// other (audit CBE-15, XDX-12). Zero means 300 a minute, burst 60.
	TokenIPLimit ratelimit.Limit
	// TrustProxy takes the client IP from X-Forwarded-For (TRUST_PROXY=1).
	// Off by default: anyone can send that header.
	TrustProxy bool
	// HashSlots caps concurrent secret checks; 0 means 2*GOMAXPROCS.
	HashSlots int

	// Hasher hashes new client secrets and checks them (nil: argon2id only).
	Hasher *auth.SecretHasher
	// StaticMCP serves /mcp/key: /mcp without OAuth metadata, for MCP keys
	// (nil: /mcp/key answers 503 like /mcp without machine auth).
	StaticMCP http.Handler
	// Agents holds the onboarding settings (public URLs, caps, rotation).
	Agents AgentSettings
}

func (s *Server) SetGovernance(g *Governance) {
	s.gov = g
	s.upstreams = g.Upstreams
	n := g.HashSlots
	if n <= 0 {
		n = 2 * runtime.GOMAXPROCS(0)
	}
	s.hashSlots = make(chan struct{}, n)
}

// registerGovernance mounts the governed tool path and its admin surface.
//
// Two audiences, never mixed (ADR-004): /mcp accepts only agent tokens
// (aud=conduit, signed by the gateway's own key), and every /v1 route accepts
// only human tokens (aud=conduit-api, signed by the web app's key). Each side
// verifies against one key source and one audience, so a valid token of the
// other kind is simply invalid.
func (s *Server) registerGovernance(rt *router) {
	rt.public("POST /oauth/token", s.oauthToken)
	rt.public("GET /.well-known/jwks.json", s.agentJWKS)
	rt.public("/mcp", s.mcp)
	rt.public("/mcp/key", s.mcpStatic)

	rt.handle("GET /v1/agents", auth.RoleDemo, s.withTenant(s.listAgents))
	rt.handle("POST /v1/agents/{id}/revoke", auth.RoleAdmin, s.withTenant(s.revokeAgent))
	rt.handle("GET /v1/tools", auth.RoleDemo, s.withTenant(s.listTools))
	rt.handle("GET /v1/grants", auth.RoleDemo, s.withTenant(s.listGrants))
	rt.handle("POST /v1/grants", auth.RoleAdmin, s.withTenant(s.createGrant))
	rt.handle("DELETE /v1/grants", auth.RoleAdmin, s.withTenant(s.deleteGrant))
	rt.handle("GET /v1/audit", auth.RoleDemo, s.withTenant(s.listAudit))

	// Held calls: people decide, agents never can. These are human-only like
	// every /v1 route; the agent reads its own call's status over MCP with
	// get_call_status (ADR-006). Deciding needs admin (A3).
	rt.handle("GET /v1/approvals", auth.RoleDemo, s.withTenant(s.listApprovals))
	rt.handle("GET /v1/approvals/{id}", auth.RoleDemo, s.withTenant(s.getApproval))
	// A person can't approve their own agent's call (A3; routes_workspace.go).
	rt.handle("POST /v1/approvals/{id}/approve", auth.RoleAdmin, s.withTenant(s.guardSelfApproval(s.decideApproval(true))))
	rt.handle("POST /v1/approvals/{id}/reject", auth.RoleAdmin, s.withTenant(s.decideApproval(false)))

	// Phase 8 W2: presets, the one-shot create, rotation, MCP keys, test
	// connection and the sample directory (routes_agents.go), and the
	// discovery documents (routes_wellknown.go). Registered from here so
	// server.go needs no change.
	s.registerAgents(rt)
	s.registerWellKnown(rt)
}

func (s *Server) machineAuth() bool { return s.gov != nil && s.gov.Tokens != nil && s.gov.MCP != nil }

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	if !s.machineAuth() {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Machine auth is not configured (CONDUIT_AGENT_SIGNING_KEY)"))
		return
	}
	s.gov.MCP.ServeHTTP(w, r)
}

// mcpStatic is /mcp for MCP keys, with no OAuth discovery (ADR-010).
func (s *Server) mcpStatic(w http.ResponseWriter, r *http.Request) {
	if !s.machineAuth() || s.gov.StaticMCP == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Machine auth is not configured (CONDUIT_AGENT_SIGNING_KEY)"))
		return
	}
	s.gov.StaticMCP.ServeHTTP(w, r)
}

func (s *Server) agentJWKS(w http.ResponseWriter, _ *http.Request) {
	if !s.machineAuth() {
		writeJSON(w, http.StatusOK, map[string]any{"keys": []any{}})
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, s.gov.Key.PublicSet())
}

// oauthToken is the OAuth 2.0 client credentials grant (RFC 6749 §4.4).
// Credentials may come as HTTP Basic, a form body or a JSON body.
func (s *Server) oauthToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.machineAuth() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable"})
		return
	}
	// The body is at most 16 KiB; without this a client trickling it holds the
	// request for the server-wide read timeout. Unsupported writers are fine.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
	var grantType, clientID, secret string
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct == "application/json" {
		var body struct {
			GrantType    string `json:"grant_type"`
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		grantType, clientID, secret = body.GrantType, body.ClientID, body.ClientSecret
	} else {
		if err := r.ParseForm(); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		grantType, clientID, secret = r.PostForm.Get("grant_type"), r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id, sec, ok := r.BasicAuth(); ok {
		clientID, secret = id, sec
	}
	if grantType != "client_credentials" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
		return
	}
	if clientID == "" || secret == "" || len(clientID) > 200 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	// A check may cost an argon2id hash. Meter before hashing, then cap how
	// many run at once, so a flood can neither pin every core nor exhaust
	// memory. Unknown ids hash too (Burn), inside the cap: timing stays uniform.
	ip := clientIP(r, s.gov.TrustProxy)
	if !s.tokenRateOK(w, r, ip, clientID) {
		return
	}
	select {
	case s.hashSlots <- struct{}{}:
		defer func() { <-s.hashSlots }()
	default:
		w.Header().Set("Retry-After", "1")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "temporarily_unavailable", "error_description": "Too many token requests in flight"})
		return
	}

	invalid := func() {
		s.chargeTokenFailure(r, ip)
		w.Header().Set("WWW-Authenticate", `Basic realm="conduit"`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
	}
	cred, err := s.store.AgentByClientID(r.Context(), clientID)
	if errors.Is(err, store.ErrNotFound) {
		s.gov.Hasher.Burn(secret) // same cost as a wrong secret: no client-id enumeration by timing
		invalid()
		return
	}
	if err != nil {
		s.log.Error("oauth token lookup", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable"})
		return
	}
	ok, rehash := s.gov.Hasher.Check(secret, cred.SecretHash)
	if !ok && cred.PrevSecretHash != "" {
		// Inside a rotation's overlap the replaced secret still works; it
		// is never rehashed, it is about to expire.
		ok, _ = s.gov.Hasher.Check(secret, cred.PrevSecretHash)
		rehash = false
	}
	if !ok || cred.Revoked {
		invalid()
		return
	}
	token, err := s.gov.Tokens.Issue(cred.ID, cred.TenantID)
	if err != nil {
		s.log.Error("oauth token sign", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	var newHash, newAlg string
	if rehash {
		if newHash, newAlg, err = s.gov.Hasher.Hash(secret); err != nil {
			newHash = "" // keep the old hash; the next login tries again
		}
	}
	if err := s.store.TokenIssued(r.Context(), cred.ID, cred.LastTokenAt, cred.SecretHash, newHash, newAlg); err != nil {
		// The token is valid either way; last-seen and the rehash are best effort.
		s.log.Warn("record token issue", "error", err, "agent", cred.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_in":   int(s.gov.Tokens.TTL().Seconds()),
	})
}

// tokenRateOK applies the /oauth/token limits before any secret is checked:
// the per-IP failure limit (peeked, not charged: only invalid_client charges
// it) and the per-client_id limit (charged by every attempt). A limiter error
// fails closed, like stage 5 on /mcp.
func (s *Server) tokenRateOK(w http.ResponseWriter, r *http.Request, ip, clientID string) bool {
	if s.gov.TokenLimiter == nil {
		return true
	}
	refuse := func(res ratelimit.Result, err error) bool {
		if err != nil {
			s.log.Error("oauth rate limiter", "error", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable"})
			return true
		}
		if !res.Allowed {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(res.RetryAfter.Seconds())))))
			writeJSON(w, http.StatusTooManyRequests, map[string]string{
				"error": "temporarily_unavailable", "error_description": "Too many token requests; retry later"})
			return true
		}
		return false
	}
	if peeker, ok := s.gov.TokenLimiter.(ratelimit.Peeker); ok {
		if refuse(peeker.Peek(r.Context(), "oauth:ipfail:"+ip, s.tokenIPLimit())) {
			return false
		}
	}
	limit := s.gov.TokenLimit
	if limit.PerMinute <= 0 || limit.Burst <= 0 {
		limit = ratelimit.Limit{PerMinute: 10, Burst: 5}
	}
	return !refuse(s.gov.TokenLimiter.Allow(r.Context(), "oauth:client:"+clientID, limit))
}

func (s *Server) tokenIPLimit() ratelimit.Limit {
	if l := s.gov.TokenIPLimit; l.PerMinute > 0 && l.Burst > 0 {
		return l
	}
	return ratelimit.Limit{PerMinute: 300, Burst: 60}
}

// chargeTokenFailure counts one failed attempt against the client's IP. Only a
// limiter that can Peek meters per IP (Redis and Memory both can); with any
// other, the per-client limit still applies.
func (s *Server) chargeTokenFailure(r *http.Request, ip string) {
	if s.gov.TokenLimiter == nil {
		return
	}
	if _, ok := s.gov.TokenLimiter.(ratelimit.Peeker); !ok {
		return
	}
	if _, err := s.gov.TokenLimiter.Allow(context.WithoutCancel(r.Context()), "oauth:ipfail:"+ip, s.tokenIPLimit()); err != nil {
		s.log.Error("oauth rate limiter", "error", err)
	}
}

// clientIP is the TCP peer, or behind a trusted proxy the address that proxy
// appended last to X-Forwarded-For (earlier entries are client-supplied).
func clientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if vals := r.Header.Values("X-Forwarded-For"); len(vals) > 0 {
			parts := strings.Split(vals[len(vals)-1], ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// withTenant refuses a human with no workspace yet. Every governance query
// then takes the tenant from the token: a demo user, like anyone else, can
// only ever touch their own workspace's agents, grants and audit log.
func (s *Server) withTenant(next HumanHandler) HumanHandler {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if p.Tenant == "" {
			writeJSON(w, http.StatusForbidden, errorBody("Finish onboarding first: no workspace"))
			return
		}
		next(w, r, p)
	}
}

func (s *Server) internalError(w http.ResponseWriter, what string, err error, p auth.Principal) {
	s.log.Error(what, "error", err, "tenant", p.Tenant)
	writeJSON(w, http.StatusInternalServerError, errorBody("Could not "+what))
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	agents, err := s.store.Agents(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "list agents", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": agents})
}

func (s *Server) revokeAgent(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	agent, err := s.store.RevokeAgent(r.Context(), p.Tenant, r.PathValue("id"), actorOf(p))
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, errorBody("No such agent"))
		return
	}
	if err != nil {
		s.internalError(w, "revoke agent", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": agent})
}

func (s *Server) listTools(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	rows, err := s.store.Tools(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "list tools", err, p)
		return
	}
	// A registry row with no implementation is shown as unavailable rather
	// than hidden, so an admin can see why granting it does nothing.
	type toolView struct {
		store.Tool
		// Server is the MCP server a workspace tool came from, null for a built-in.
		Server        *string `json:"server"`
		EffectiveRisk string  `json:"effective_risk"`
		Available     bool    `json:"available"`
	}
	out := make([]toolView, 0, len(rows))
	for _, t := range rows {
		_, ok, err := s.lookupTool(r.Context(), p.Tenant, t.Name)
		if err != nil {
			s.internalError(w, "list tools", err, p)
			return
		}
		v := toolView{Tool: t, EffectiveRisk: t.EffectiveRisk(), Available: ok}
		if server, _, own := strings.Cut(t.Name, "__"); own {
			v.Server = &server
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"tools": out})
}

// lookupTool is what a tool name means in the workspace; not found when
// governance isn't wired.
func (s *Server) lookupTool(ctx context.Context, tenant, name string) (*tools.Entry, bool, error) {
	if s.gov == nil || s.gov.Registry == nil {
		return nil, false, nil
	}
	return s.gov.Registry.Lookup(ctx, tenant, name)
}

func (s *Server) listGrants(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	grants, err := s.store.Grants(r.Context(), p.Tenant, r.URL.Query().Get("agent_id"))
	if err != nil {
		s.internalError(w, "list grants", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": grants})
}

type grantBody struct {
	AgentID string `json:"agent_id"`
	Tool    string `json:"tool"`
}

func (s *Server) createGrant(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body grantBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil || body.AgentID == "" || body.Tool == "" {
		writeJSON(w, http.StatusBadRequest, errorBody("agent_id and tool are required"))
		return
	}
	grant, err := s.store.CreateGrant(r.Context(), p.Tenant, body.AgentID, body.Tool, actorOf(p))
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, errorBody("No such agent or tool"))
		return
	}
	if err != nil {
		s.internalError(w, "create grant", err, p)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"grant": grant})
}

func (s *Server) deleteGrant(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	agentID, tool := r.URL.Query().Get("agent_id"), r.URL.Query().Get("tool")
	if agentID == "" || tool == "" {
		writeJSON(w, http.StatusBadRequest, errorBody("agent_id and tool are required"))
		return
	}
	err := s.store.DeleteGrant(r.Context(), p.Tenant, agentID, tool, actorOf(p))
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, errorBody("No such grant"))
		return
	}
	if err != nil {
		s.internalError(w, "delete grant", err, p)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if s.gov == nil || s.gov.Audit == nil {
		writeJSON(w, http.StatusOK, map[string]any{"events": []any{}, "next_cursor": nil})
		return
	}
	// Filters (routes_oversight.go): agent, tool, decision, trace, call,
	// actor, since/until, cursor/after, limit, hide_system.
	f, ok := s.parseAuditFilter(w, r)
	if !ok {
		return
	}
	events, next, err := s.gov.Audit.List(r.Context(), p.Tenant, f)
	if err != nil {
		s.internalError(w, "list audit events", err, p)
		return
	}
	if events == nil {
		events = []audit.Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "next_cursor": nilIfEmpty(next)})
}
