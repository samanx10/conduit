package server

import (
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
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

// Governance is what the governed tool path needs. Tokens and MCP are nil when
// no agent signing key is configured: the admin API still works, but no agent
// can get a token and /mcp answers 503.
type Governance struct {
	Tokens   *auth.AgentTokens
	Key      *auth.AgentKey
	MCP      http.Handler
	Audit    *audit.Log
	Registry *tools.Registry
	// Approvals holds high-risk calls; humans decide them on /v1/approvals.
	Approvals *approvals.Service

	// TokenLimiter meters /oauth/token per client IP and per client_id before
	// any secret is hashed (argon2id, 19 MiB each). Nil turns it off, for
	// tests that don't exercise it; the gateway always sets it.
	TokenLimiter ratelimit.Limiter
	TokenLimit   ratelimit.Limit // zero means 10 a minute, burst 5
	// TrustProxy takes the client IP from X-Forwarded-For (TRUST_PROXY=1).
	// Off by default: anyone can send that header.
	TrustProxy bool
	// HashSlots caps concurrent secret checks; 0 means 2*GOMAXPROCS.
	HashSlots int
}

func (s *Server) SetGovernance(g *Governance) {
	s.gov = g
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
func (s *Server) registerGovernance(mux *http.ServeMux) {
	mux.HandleFunc("POST /oauth/token", s.oauthToken)
	mux.HandleFunc("GET /.well-known/jwks.json", s.agentJWKS)
	mux.HandleFunc("/mcp", s.mcp)

	mux.HandleFunc("GET /v1/agents", s.requireHuman(s.withTenant(s.listAgents)))
	mux.HandleFunc("POST /v1/agents", s.requireHuman(s.requireMember(s.withTenant(s.createAgent))))
	mux.HandleFunc("POST /v1/agents/{id}/revoke", s.requireHuman(s.requireMember(s.withTenant(s.revokeAgent))))
	mux.HandleFunc("GET /v1/tools", s.requireHuman(s.withTenant(s.listTools)))
	mux.HandleFunc("GET /v1/grants", s.requireHuman(s.withTenant(s.listGrants)))
	mux.HandleFunc("POST /v1/grants", s.requireHuman(s.requireMember(s.withTenant(s.createGrant))))
	mux.HandleFunc("DELETE /v1/grants", s.requireHuman(s.requireMember(s.withTenant(s.deleteGrant))))
	mux.HandleFunc("GET /v1/audit", s.requireHuman(s.withTenant(s.listAudit)))

	// Held calls: people decide, agents never can. These are human-only like
	// every /v1 route; the agent reads its own call's status over MCP with
	// get_call_status (ADR-006).
	mux.HandleFunc("GET /v1/approvals", s.requireHuman(s.withTenant(s.listApprovals)))
	mux.HandleFunc("GET /v1/approvals/{id}", s.requireHuman(s.withTenant(s.getApproval)))
	mux.HandleFunc("POST /v1/approvals/{id}/approve", s.requireHuman(s.requireMember(s.withTenant(s.decideApproval(true)))))
	mux.HandleFunc("POST /v1/approvals/{id}/reject", s.requireHuman(s.requireMember(s.withTenant(s.decideApproval(false)))))
}

func (s *Server) machineAuth() bool { return s.gov != nil && s.gov.Tokens != nil && s.gov.MCP != nil }

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	if !s.machineAuth() {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Machine auth is not configured (CONDUIT_AGENT_SIGNING_KEY)"))
		return
	}
	s.gov.MCP.ServeHTTP(w, r)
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
	// Each check costs an argon2id hash. Meter before hashing, then cap how many
	// run at once, so a flood can neither pin every core nor exhaust memory.
	// Unknown ids hash too (BurnSecretCheck), inside the cap: timing stays uniform.
	if !s.tokenRateOK(w, r, clientID) {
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
		w.Header().Set("WWW-Authenticate", `Basic realm="conduit"`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
	}
	cred, err := s.store.AgentByClientID(r.Context(), clientID)
	if errors.Is(err, store.ErrNotFound) {
		auth.BurnSecretCheck(secret) // same cost as a wrong secret: no client-id enumeration by timing
		invalid()
		return
	}
	if err != nil {
		s.log.Error("oauth token lookup", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable"})
		return
	}
	if !auth.CheckSecret(secret, cred.SecretHash) || cred.Revoked {
		invalid()
		return
	}
	token, err := s.gov.Tokens.Issue(cred.ID, cred.TenantID)
	if err != nil {
		s.log.Error("oauth token sign", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_in":   int(s.gov.Tokens.TTL().Seconds()),
	})
}

// tokenRateOK applies the per-IP and per-client_id limits for /oauth/token.
// A limiter error fails closed, like stage 5 on /mcp.
func (s *Server) tokenRateOK(w http.ResponseWriter, r *http.Request, clientID string) bool {
	if s.gov.TokenLimiter == nil {
		return true
	}
	limit := s.gov.TokenLimit
	if limit.PerMinute <= 0 || limit.Burst <= 0 {
		limit = ratelimit.Limit{PerMinute: 10, Burst: 5}
	}
	for _, key := range []string{"oauth:ip:" + clientIP(r, s.gov.TrustProxy), "oauth:client:" + clientID} {
		res, err := s.gov.TokenLimiter.Allow(r.Context(), key, limit)
		if err != nil {
			s.log.Error("oauth rate limiter", "error", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable"})
			return false
		}
		if !res.Allowed {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(res.RetryAfter.Seconds())))))
			writeJSON(w, http.StatusTooManyRequests, map[string]string{
				"error": "temporarily_unavailable", "error_description": "Too many token requests; retry later"})
			return false
		}
	}
	return true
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
func (s *Server) withTenant(next func(http.ResponseWriter, *http.Request, auth.Principal)) func(http.ResponseWriter, *http.Request, auth.Principal) {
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

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON"))
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || len(name) > 80 {
		writeJSON(w, http.StatusBadRequest, errorBody("Name must be 1 to 80 characters"))
		return
	}
	clientID, secret, err := auth.NewClientCredentials()
	if err != nil {
		s.internalError(w, "create agent", err, p)
		return
	}
	hash, err := auth.HashSecret(secret)
	if err != nil {
		s.internalError(w, "create agent", err, p)
		return
	}
	agent, err := s.store.CreateAgent(r.Context(), p.Tenant, name, clientID, hash, p.Subject)
	if err != nil {
		s.internalError(w, "create agent", err, p)
		return
	}
	// The secret leaves the gateway exactly once, in this response.
	writeJSON(w, http.StatusCreated, map[string]any{"agent": agent, "client_secret": secret})
}

func (s *Server) revokeAgent(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	agent, err := s.store.RevokeAgent(r.Context(), p.Tenant, r.PathValue("id"))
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
	rows, err := s.store.Tools(r.Context())
	if err != nil {
		s.internalError(w, "list tools", err, p)
		return
	}
	// A registry row with no implementation is shown as unavailable rather
	// than hidden, so an admin can see why granting it does nothing.
	type toolView struct {
		store.Tool
		Available bool `json:"available"`
	}
	out := make([]toolView, 0, len(rows))
	for _, t := range rows {
		_, ok := s.registryHas(t.Name)
		out = append(out, toolView{Tool: t, Available: ok})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tools": out})
}

func (s *Server) registryHas(name string) (*tools.Entry, bool) {
	if s.gov == nil || s.gov.Registry == nil {
		return nil, false
	}
	return s.gov.Registry.Get(name)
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
	grant, err := s.store.CreateGrant(r.Context(), p.Tenant, body.AgentID, body.Tool, p.Subject)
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
	err := s.store.DeleteGrant(r.Context(), p.Tenant, agentID, tool)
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
	q := r.URL.Query()
	f := audit.Filter{AgentID: q.Get("agent_id"), Tool: q.Get("tool"), Decision: q.Get("decision"), TraceID: q.Get("trace_id"),
		CallID: q.Get("call_id")}
	for key, dst := range map[string]**time.Time{"since": &f.Since, "until": &f.Until} {
		if v := q.Get(key); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, errorBody(key+" must be RFC 3339"))
				return
			}
			*dst = &t
		}
	}
	if v := q.Get("cursor"); v != "" {
		c, err := strconv.ParseInt(v, 10, 64)
		if err != nil || c <= 0 {
			writeJSON(w, http.StatusBadRequest, errorBody("Bad cursor"))
			return
		}
		f.Cursor = c
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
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
