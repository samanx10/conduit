package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/connect"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// Agent onboarding (Phase 8 W2, contract K4): presets, the one-shot create
// with grants and connect details, rotation, rename and groups, grant sets,
// per-agent MCP keys, test connection and the sample directory.

// AgentSettings are the onboarding knobs (config.Agents).
type AgentSettings struct {
	PublicURL     string        // GATEWAY_PUBLIC_URL
	WebURL        string        // CONDUIT_WEB_URL
	RotateOverlap time.Duration // ROTATE_OVERLAP
	MaxAgents     int           // TENANT_MAX_AGENTS; 0 means no cap
	MCPKeyTTL     time.Duration // MCP_KEY_TTL
}

func (s *Server) agentSettings() AgentSettings {
	a := AgentSettings{PublicURL: "http://localhost:8001", WebURL: "http://localhost:3001", MCPKeyTTL: 90 * 24 * time.Hour}
	if s.gov == nil {
		return a
	}
	g := s.gov.Agents
	if g.PublicURL != "" {
		a.PublicURL = g.PublicURL
	}
	if g.WebURL != "" {
		a.WebURL = g.WebURL
	}
	if g.MCPKeyTTL > 0 {
		a.MCPKeyTTL = g.MCPKeyTTL
	}
	a.RotateOverlap, a.MaxAgents = g.RotateOverlap, g.MaxAgents
	return a
}

func (s *Server) connectURLs() connect.URLs {
	a := s.agentSettings()
	return connect.NewURLs(a.PublicURL, a.WebURL)
}

func (s *Server) registerAgents(rt *router) {
	rt.handle("GET /v1/presets", auth.RoleDemo, s.withTenant(s.listPresets))
	rt.handle("POST /v1/agents", auth.RoleAdmin, s.withTenant(s.createAgent))
	rt.handle("GET /v1/agents/{id}", auth.RoleDemo, s.withTenant(s.getAgent))
	rt.handle("PATCH /v1/agents/{id}", auth.RoleAdmin, s.withTenant(s.updateAgent))
	rt.handle("POST /v1/agents/{id}/rotate-secret", auth.RoleAdmin, s.withTenant(s.rotateSecret))
	rt.handle("PUT /v1/agents/{id}/grants", auth.RoleAdmin, s.withTenant(s.setGrants))
	rt.handle("POST /v1/grants/batch", auth.RoleAdmin, s.withTenant(s.batchGrants))
	rt.handle("GET /v1/agents/{id}/connect", auth.RoleDemo, s.withTenant(s.agentConnect))
	rt.handle("POST /v1/agents/{id}/test", auth.RoleAdmin, s.withTenant(s.testAgent))

	rt.handle("GET /v1/agents/{id}/mcp-keys", auth.RoleDemo, s.withTenant(s.listMCPKeys))
	rt.handle("POST /v1/agents/{id}/mcp-keys", auth.RoleAdmin, s.withTenant(s.createMCPKey))
	rt.handle("POST /v1/agents/{id}/mcp-keys/{key_id}/revoke", auth.RoleAdmin, s.withTenant(s.revokeMCPKey))

	rt.handle("GET /v1/sample-directory", auth.RoleDemo, s.withTenant(s.sampleDirectory))
	rt.handle("POST /v1/sample-directory", auth.RoleAdmin, s.withTenant(s.addSampleDirectory))
	rt.handle("DELETE /v1/sample-directory", auth.RoleAdmin, s.withTenant(s.clearSampleDirectory))
}

// presetView is a preset with each tool's risk and availability, so the web
// can show risk badges and say why a tool would be skipped.
type presetView struct {
	Preset
	Tools []presetTool `json:"tools"`
}

type presetTool struct {
	Name      string `json:"name"`
	Risk      string `json:"risk"`
	Available bool   `json:"available"`
}

func (s *Server) listPresets(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	rows, err := s.store.Tools(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "list presets", err, p)
		return
	}
	risk := map[string]string{}
	enabled := map[string]bool{}
	for _, t := range rows {
		risk[t.Name], enabled[t.Name] = t.Risk, t.Enabled
	}
	out := make([]presetView, 0, len(Presets))
	for _, pr := range Presets {
		v := presetView{Preset: pr, Tools: []presetTool{}}
		for _, name := range pr.Tools {
			_, implemented, err := s.lookupTool(r.Context(), p.Tenant, name)
			if err != nil {
				s.internalError(w, "list presets", err, p)
				return
			}
			v.Tools = append(v.Tools, presetTool{Name: name, Risk: risk[name], Available: implemented && enabled[name]})
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"presets": out})
}

var toolNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,62}$`)

// cleanName trims a name or description and refuses control characters.
func cleanText(v string, maxLen int, what string) (string, error) {
	v = strings.TrimSpace(v)
	if len([]rune(v)) > maxLen {
		return "", fmt.Errorf("%s must be at most %d characters", what, maxLen)
	}
	if strings.IndexFunc(v, func(r rune) bool { return unicode.IsControl(r) && r != '\n' }) >= 0 {
		return "", fmt.Errorf("%s can't contain control characters", what)
	}
	return v, nil
}

// cleanGroups dedupes and checks agent groups: at most auth.MaxGroups,
// non-empty, at most 200 characters, no control characters. They are matched
// against document ACLs exactly as people's groups claims are.
func cleanGroups(in []string) ([]string, error) {
	out := []string{}
	for _, g := range in {
		g = strings.TrimSpace(g)
		if g == "" || slices.Contains(out, g) {
			continue
		}
		if len(g) > 200 || strings.IndexFunc(g, unicode.IsControl) >= 0 {
			return nil, errors.New("Each group must be 1 to 200 characters with no control characters")
		}
		out = append(out, g)
	}
	if len(out) > auth.MaxGroups {
		return nil, fmt.Errorf("An agent can be in at most %d groups", auth.MaxGroups)
	}
	slices.Sort(out)
	return out, nil
}

func cleanTools(in []string) ([]string, error) {
	if len(in) > 100 {
		return nil, errors.New("At most 100 tools per request")
	}
	for _, t := range in {
		if !toolNamePattern.MatchString(t) {
			return nil, fmt.Errorf("%q is not a tool name", t)
		}
	}
	return in, nil
}

func decodeBody(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON with the documented fields: "+jsonProblem(err)))
		return false
	}
	return true
}

func jsonProblem(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, "json: "); i >= 0 {
		msg = msg[i+len("json: "):]
	}
	if len(msg) > 120 {
		msg = msg[:120]
	}
	return msg
}

// withHashSlot runs a secret hash inside the same cap as /oauth/token
// (audit CBE-16), waiting up to five seconds for a slot.
func (s *Server) withHashSlot(ctx context.Context, fn func() error) error {
	if s.hashSlots == nil {
		return fn()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	select {
	case s.hashSlots <- struct{}{}:
		defer func() { <-s.hashSlots }()
		return fn()
	case <-ctx.Done():
		return errBusy
	}
}

var errBusy = errors.New("too many secret checks in flight")

func (s *Server) newSecret(ctx context.Context) (clientID, secret, hash, alg string, err error) {
	if clientID, secret, err = auth.NewClientCredentials(); err != nil {
		return
	}
	var h *auth.SecretHasher
	if s.gov != nil {
		h = s.gov.Hasher
	}
	err = s.withHashSlot(ctx, func() error {
		var herr error
		hash, alg, herr = h.Hash(secret)
		return herr
	})
	return
}

type createAgentBody struct {
	Name         *string   `json:"name"`
	Preset       string    `json:"preset"`
	Grants       *[]string `json:"grants"`
	Groups       []string  `json:"groups"`
	Description  string    `json:"description"`
	SamplePeople *bool     `json:"sample_people"`
	// MCPKey also mints an MCP key, so the Claude Code, Cursor and Claude
	// Desktop snippets work straight away.
	MCPKey     bool   `json:"mcp_key"`
	MCPKeyDays *int   `json:"mcp_key_days"`
	MCPKeyName string `json:"mcp_key_name"`
}

// createAgent is POST /v1/agents (K4): the agent, its grants and an optional
// MCP key in one request, with everything needed to connect it.
//
//	{name?, preset?, grants?, groups?, description?, sample_people?, mcp_key?}
//	-> 201 {agent, client_secret, grants, mcp_key?, connect: {...urls, connection_string, snippets}}
//
// grants, when given, replaces the preset's tools. The name defaults to the
// preset's slug, with -2, -3 ... if an active agent already has it.
func (s *Server) createAgent(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body createAgentBody
	if !decodeBody(w, r, 16<<10, &body) {
		return
	}
	preset := Preset{Slug: "", Tools: []string{}}
	if body.Preset != "" {
		var ok bool
		if preset, ok = presetBySlug(body.Preset); !ok {
			writeJSON(w, http.StatusBadRequest, errorBody("Unknown preset "+fmt.Sprintf("%q", body.Preset)))
			return
		}
	}
	in := store.NewAgent{Preset: preset.Slug, MaxAgents: s.agentSettings().MaxAgents}
	if body.Name != nil {
		name, err := cleanText(*body.Name, 80, "Name")
		if err != nil || name == "" || strings.Contains(name, "\n") {
			writeJSON(w, http.StatusBadRequest, errorBody("Name must be 1 to 80 characters on one line"))
			return
		}
		in.Name = name
	} else {
		in.NameBase = preset.Slug
	}
	var err error
	if in.Description, err = cleanText(body.Description, 500, "Description"); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	if in.Groups, err = cleanGroups(body.Groups); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	in.Grants = preset.Tools
	if body.Grants != nil {
		in.Grants = *body.Grants
	}
	if in.Grants, err = cleanTools(in.Grants); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	in.SamplePeople = preset.SamplePeople
	if body.SamplePeople != nil {
		in.SamplePeople = *body.SamplePeople
	}
	keyTTL, ok := s.keyTTL(w, body.MCPKeyDays)
	if !ok {
		return
	}
	keyName := "Created with the agent"
	if body.MCPKeyName != "" {
		if keyName, err = cleanText(body.MCPKeyName, 80, "Key name"); err != nil || keyName == "" {
			writeJSON(w, http.StatusBadRequest, errorBody("Key name must be 1 to 80 characters"))
			return
		}
	}

	var secret string
	if in.ClientID, secret, in.SecretHash, in.SecretAlg, err = s.newSecret(r.Context()); err != nil {
		s.busyOr500(w, "create agent", err, p)
		return
	}
	agent, err := s.store.CreateAgentWith(r.Context(), p.Tenant, in, actorOf(p))
	if !s.agentWriteError(w, err, p, "create agent") {
		return
	}
	resp := map[string]any{"agent": agent, "client_secret": secret, "grants": agent.Grants}
	creds := connect.Credentials{ClientID: agent.ClientID, ClientSecret: secret}
	if body.MCPKey {
		key, row, err := s.mintMCPKey(r.Context(), p, agent.ID, keyName, keyTTL)
		if err != nil {
			// The agent exists; say so rather than fail the whole request.
			s.log.Error("mcp key with new agent", "error", err, "tenant", p.Tenant)
			resp["mcp_key_error"] = "The agent was created, but its MCP key was not. Create one from the agent's menu."
		} else {
			resp["mcp_key"] = mcpKeyResponse(row, key)
			creds.MCPKey = key
		}
	}
	resp["connect"] = connect.Build(s.connectURLs(), creds)
	// The secret and the key leave the gateway exactly once, in this response.
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) busyOr500(w http.ResponseWriter, what string, err error, p auth.Principal) {
	if errors.Is(err, errBusy) {
		w.Header().Set("Retry-After", "2")
		writeJSON(w, http.StatusServiceUnavailable, errorBody("The gateway is busy checking secrets. Try again in a moment."))
		return
	}
	s.internalError(w, what, err, p)
}

// agentWriteError maps a store error from an agent change; true means none.
func (s *Server) agentWriteError(w http.ResponseWriter, err error, p auth.Principal, what string) bool {
	var unknown store.UnknownToolError
	switch {
	case err == nil:
		return true
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorBody("No such agent"))
	case errors.Is(err, store.ErrAgentRevoked):
		writeJSON(w, http.StatusConflict, map[string]string{"detail": "This agent is revoked. Create a new one.", "code": "AGENT_REVOKED"})
	case errors.Is(err, store.ErrAgentLimit):
		writeJSON(w, http.StatusConflict, map[string]string{
			"detail": fmt.Sprintf("This workspace already has %d active agents, the most it can have. Revoke one first.", s.agentSettings().MaxAgents),
			"code":   "AGENT_LIMIT"})
	case errors.Is(err, store.ErrKeyLimit):
		writeJSON(w, http.StatusConflict, map[string]string{
			"detail": fmt.Sprintf("An agent can have at most %d active MCP keys. Revoke one first.", store.MaxMCPKeysPerAgent),
			"code":   "MCP_KEY_LIMIT"})
	case errors.As(err, &unknown):
		writeJSON(w, http.StatusBadRequest, map[string]string{"detail": "No tool named " + fmt.Sprintf("%q", unknown.Tool), "code": "UNKNOWN_TOOL"})
	default:
		s.internalError(w, what, err, p)
	}
	return false
}

type updateAgentBody struct {
	Name        *string   `json:"name"`
	Description *string   `json:"description"`
	Groups      *[]string `json:"groups"`
}

// updateAgent is PATCH /v1/agents/{id}: name, description and groups.
func (s *Server) updateAgent(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body updateAgentBody
	if !decodeBody(w, r, 16<<10, &body) {
		return
	}
	patch := store.AgentPatch{}
	if body.Name != nil {
		name, err := cleanText(*body.Name, 80, "Name")
		if err != nil || name == "" || strings.Contains(name, "\n") {
			writeJSON(w, http.StatusBadRequest, errorBody("Name must be 1 to 80 characters on one line"))
			return
		}
		patch.Name = &name
	}
	if body.Description != nil {
		desc, err := cleanText(*body.Description, 500, "Description")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		patch.Description = &desc
	}
	if body.Groups != nil {
		groups, err := cleanGroups(*body.Groups)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
			return
		}
		patch.Groups = &groups
	}
	agent, err := s.store.UpdateAgent(r.Context(), p.Tenant, r.PathValue("id"), patch, actorOf(p))
	if !s.agentWriteError(w, err, p, "update agent") {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": agent})
}

type rotateBody struct {
	// KeepOldSeconds overrides ROTATE_OVERLAP for this rotation (0 to 86400).
	KeepOldSeconds *int `json:"keep_old_seconds"`
}

// rotateSecret is POST /v1/agents/{id}/rotate-secret: a new secret, the same
// agent id, grants and MCP keys. The old secret keeps working for the
// overlap (ROTATE_OVERLAP, default 10 minutes) unless the body says otherwise.
func (s *Server) rotateSecret(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body rotateBody
	if r.ContentLength != 0 {
		if !decodeBody(w, r, 4<<10, &body) {
			return
		}
	}
	overlap := s.agentSettings().RotateOverlap
	if body.KeepOldSeconds != nil {
		if *body.KeepOldSeconds < 0 || *body.KeepOldSeconds > 86400 {
			writeJSON(w, http.StatusBadRequest, errorBody("keep_old_seconds must be 0 to 86400"))
			return
		}
		overlap = time.Duration(*body.KeepOldSeconds) * time.Second
	}
	_, secret, hash, alg, err := s.newSecret(r.Context())
	if err != nil {
		s.busyOr500(w, "rotate secret", err, p)
		return
	}
	agent, err := s.store.RotateSecret(r.Context(), p.Tenant, r.PathValue("id"), hash, alg, overlap, actorOf(p))
	if !s.agentWriteError(w, err, p, "rotate secret") {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"agent": agent, "client_secret": secret, "old_secret_valid_until": agent.OldSecretValidTo,
		"connect": connect.Build(s.connectURLs(), connect.Credentials{ClientID: agent.ClientID, ClientSecret: secret}),
	})
}

// setGrants is PUT /v1/agents/{id}/grants {tools: [...]}: the agent's grants
// become exactly that list.
func (s *Server) setGrants(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body struct {
		Tools []string `json:"tools"`
	}
	if !decodeBody(w, r, 16<<10, &body) {
		return
	}
	if body.Tools == nil {
		writeJSON(w, http.StatusBadRequest, errorBody("tools is required (an empty list removes every grant)"))
		return
	}
	tools, err := cleanTools(body.Tools)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	added, removed, err := s.store.SetGrants(r.Context(), p.Tenant, r.PathValue("id"), tools, actorOf(p))
	if !s.agentWriteError(w, err, p, "set grants") {
		return
	}
	grants, err := s.store.Grants(r.Context(), p.Tenant, r.PathValue("id"))
	if err != nil {
		s.internalError(w, "set grants", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": grants, "added": added, "removed": removed})
}

// batchGrants is POST /v1/grants/batch {changes: [{agent_id, tool, grant}]}:
// many cells of the Grants matrix at once, all or nothing.
func (s *Server) batchGrants(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body struct {
		Changes []store.GrantChange `json:"changes"`
	}
	if !decodeBody(w, r, 64<<10, &body) {
		return
	}
	if len(body.Changes) == 0 || len(body.Changes) > 500 {
		writeJSON(w, http.StatusBadRequest, errorBody("changes must hold 1 to 500 items"))
		return
	}
	for _, c := range body.Changes {
		if c.AgentID == "" || !toolNamePattern.MatchString(c.Tool) {
			writeJSON(w, http.StatusBadRequest, errorBody("Each change needs an agent_id and a tool name"))
			return
		}
	}
	diffs, err := s.store.BatchGrants(r.Context(), p.Tenant, body.Changes, actorOf(p))
	if !s.agentWriteError(w, err, p, "batch grants") {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"changed": diffs})
}

func (s *Server) agentOf(ctx context.Context, tenant, id string) (store.Agent, error) {
	agents, err := s.store.Agents(ctx, tenant)
	if err != nil {
		return store.Agent{}, err
	}
	for _, a := range agents {
		if a.ID == id {
			return a, nil
		}
	}
	return store.Agent{}, store.ErrNotFound
}

// getAgent is GET /v1/agents/{id}: one agent as GET /v1/agents lists it,
// with its marker and drift when a file manages it (ADR-011).
func (s *Server) getAgent(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	agent, err := s.agentOf(r.Context(), p.Tenant, r.PathValue("id"))
	if !s.agentWriteError(w, err, p, "read agent") {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": agent})
}

// agentConnect is GET /v1/agents/{id}/connect: the URLs and snippets with
// placeholders where the secret and key go (they are never stored).
func (s *Server) agentConnect(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	agent, err := s.agentOf(r.Context(), p.Tenant, r.PathValue("id"))
	if !s.agentWriteError(w, err, p, "read agent") {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"connect": connect.Build(s.connectURLs(), connect.Credentials{ClientID: agent.ClientID})})
}

// --- MCP keys ---

func (s *Server) keyTTL(w http.ResponseWriter, days *int) (time.Duration, bool) {
	ttl := s.agentSettings().MCPKeyTTL
	if days == nil {
		return ttl, true
	}
	if *days < 1 || *days > 365 {
		writeJSON(w, http.StatusBadRequest, errorBody("An MCP key lasts 1 to 365 days"))
		return 0, false
	}
	return time.Duration(*days) * 24 * time.Hour, true
}

func (s *Server) mintMCPKey(ctx context.Context, p auth.Principal, agentID, name string, ttl time.Duration) (string, store.MCPKey, error) {
	k, err := auth.NewMCPKey()
	if err != nil {
		return "", store.MCPKey{}, err
	}
	row, err := s.store.CreateMCPKey(ctx, p.Tenant, agentID, store.NewMCPKeyRow{
		ID: k.ID, Name: name, Hash: k.Hash, Last4: k.Last4, ExpiresAt: time.Now().Add(ttl),
	}, actorOf(p))
	return k.Key, row, err
}

func mcpKeyResponse(row store.MCPKey, key string) map[string]any {
	return map[string]any{"key": key, "id": row.ID, "name": row.Name, "last4": row.Last4,
		"expires_at": row.ExpiresAt, "created_at": row.CreatedAt}
}

func (s *Server) listMCPKeys(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	keys, err := s.store.MCPKeys(r.Context(), p.Tenant, r.PathValue("id"))
	if !s.agentWriteError(w, err, p, "list mcp keys") {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

// createMCPKey is POST /v1/agents/{id}/mcp-keys {name?, days?}: the key is in
// this response and nowhere else.
func (s *Server) createMCPKey(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body struct {
		Name string `json:"name"`
		Days *int   `json:"days"`
	}
	if r.ContentLength != 0 && !decodeBody(w, r, 4<<10, &body) {
		return
	}
	name := "MCP key"
	if body.Name != "" {
		var err error
		if name, err = cleanText(body.Name, 80, "Key name"); err != nil || name == "" {
			writeJSON(w, http.StatusBadRequest, errorBody("Key name must be 1 to 80 characters"))
			return
		}
	}
	ttl, ok := s.keyTTL(w, body.Days)
	if !ok {
		return
	}
	key, row, err := s.mintMCPKey(r.Context(), p, r.PathValue("id"), name, ttl)
	if !s.agentWriteError(w, err, p, "create mcp key") {
		return
	}
	agent, err := s.agentOf(r.Context(), p.Tenant, row.AgentID)
	if err != nil {
		s.internalError(w, "create mcp key", err, p)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{
		"mcp_key": mcpKeyResponse(row, key),
		"connect": connect.Build(s.connectURLs(), connect.Credentials{ClientID: agent.ClientID, MCPKey: key}),
	})
}

func (s *Server) revokeMCPKey(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	key, err := s.store.RevokeMCPKey(r.Context(), p.Tenant, r.PathValue("id"), r.PathValue("key_id"), actorOf(p))
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, errorBody("No such key"))
		return
	}
	if !s.agentWriteError(w, err, p, "revoke mcp key") {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": key})
}

// --- Test connection (audit CPR-24) ---

type testStep struct {
	Step   string `json:"step"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// testAgent is POST /v1/agents/{id}/test {client_secret?, search?}. It runs
// what a client would, inside the gateway: check the secret if one is given
// (the same check as /oauth/token), get a token, call tools/list through
// /mcp, and optionally one search_documents("hello") through the whole
// pipeline, audited under a trace id the response returns. Without a secret
// it checks everything but the secret, which the gateway can't recover.
func (s *Server) testAgent(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body struct {
		ClientSecret string `json:"client_secret"`
		Search       bool   `json:"search"`
	}
	if r.ContentLength != 0 && !decodeBody(w, r, 4<<10, &body) {
		return
	}
	if !s.machineAuth() {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Machine auth is not configured (CONDUIT_AGENT_SIGNING_KEY)"))
		return
	}
	agent, err := s.agentOf(r.Context(), p.Tenant, r.PathValue("id"))
	if !s.agentWriteError(w, err, p, "test agent") {
		return
	}
	result := map[string]any{"agent_id": agent.ID, "revoked": agent.RevokedAt != nil, "no_grants": len(agent.Grants) == 0,
		"tools": []string{}}
	steps := []testStep{}
	finish := func(ok bool) {
		result["ok"] = ok
		result["steps"] = steps
		writeJSON(w, http.StatusOK, result)
	}
	if agent.RevokedAt != nil {
		steps = append(steps, testStep{"agent", false, "This agent is revoked: every request it makes is refused."})
		finish(false)
		return
	}
	if body.ClientSecret != "" {
		var ok bool
		err := s.withHashSlot(r.Context(), func() error {
			cred, err := s.store.AgentByClientID(r.Context(), agent.ClientID)
			if err != nil {
				return err
			}
			ok, _ = s.gov.Hasher.Check(body.ClientSecret, cred.SecretHash)
			if !ok && cred.PrevSecretHash != "" {
				ok, _ = s.gov.Hasher.Check(body.ClientSecret, cred.PrevSecretHash)
			}
			return nil
		})
		if err != nil {
			s.busyOr500(w, "test agent", err, p)
			return
		}
		if !ok {
			steps = append(steps, testStep{"secret", false, "The client secret doesn't match this agent. Rotate it to get a new one."})
			finish(false)
			return
		}
		steps = append(steps, testStep{"secret", true, "The client secret is accepted."})
	}
	token, err := s.gov.Tokens.Issue(agent.ID, p.Tenant)
	if err != nil {
		s.internalError(w, "test agent", err, p)
		return
	}
	steps = append(steps, testStep{"token", true, "A token was issued."})

	listed, rpcErr, err := s.mcpCall(r.Context(), token, "tools/list", map[string]any{})
	if err != nil || rpcErr != "" {
		steps = append(steps, testStep{"tools_list", false, "tools/list failed: " + firstNonEmpty(rpcErr, errString(err))})
		finish(false)
		return
	}
	var list struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	_ = json.Unmarshal(listed, &list)
	names := []string{}
	for _, t := range list.Tools {
		names = append(names, t.Name)
	}
	result["tools"] = names
	detail := fmt.Sprintf("tools/list returned %d tools.", len(names))
	if len(agent.Grants) == 0 {
		detail += " No tools are granted, so it only has the system tools get_call_status and withdraw_call."
	}
	steps = append(steps, testStep{"tools_list", true, detail})

	if body.Search {
		if !slices.Contains(names, "search_documents") {
			steps = append(steps, testStep{"search", false, "search_documents is not granted, so there is nothing to search with."})
			finish(false)
			return
		}
		trace := "conduit-test-" + randomHex(8)
		res, rpcErr, err := s.mcpCall(r.Context(), token, "tools/call", map[string]any{
			"name": "search_documents", "arguments": map[string]any{"query": "hello", "limit": 1},
			"_meta": map[string]any{"trace_id": trace},
		})
		result["trace_id"] = trace
		result["audit_path"] = "/app/audit?trace_id=" + trace
		if err != nil || rpcErr != "" {
			steps = append(steps, testStep{"search", false, "The search call failed: " + firstNonEmpty(rpcErr, errString(err))})
			finish(false)
			return
		}
		var call struct {
			IsError bool           `json:"isError"`
			Meta    map[string]any `json:"_meta"`
		}
		_ = json.Unmarshal(res, &call)
		decision, _ := call.Meta["conduit/decision"].(string)
		if call.IsError && decision != "ALLOWED" {
			steps = append(steps, testStep{"search", false, "The search was refused: " + firstNonEmpty(decision, "unknown")})
			finish(false)
			return
		}
		steps = append(steps, testStep{"search", true, "search_documents ran through the pipeline and was audited."})
	}
	finish(true)
}

// mcpCall sends one JSON-RPC request to this gateway's own /mcp handler,
// in process, the way a client would over HTTP.
func (s *Server) mcpCall(ctx context.Context, token, method string, params any) (json.RawMessage, string, error) {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return nil, "", err
	}
	// An in-process call has no connection: drop the caller's local address,
	// or the SDK's DNS-rebinding guard compares it with this request's Host.
	ctx = context.WithValue(ctx, http.LocalAddrContextKey, nil)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	s.gov.MCP.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return nil, "", fmt.Errorf("HTTP %d", rec.Code)
	}
	var resp struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		return nil, "", fmt.Errorf("unreadable response: %w", err)
	}
	if resp.Error != nil {
		return nil, resp.Error.Message, nil
	}
	return resp.Result, "", nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// --- Sample directory (audit CPR-16) ---

func (s *Server) sampleDirectory(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	st, err := s.store.SampleDirectoryStatus(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "read sample directory", err, p)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) addSampleDirectory(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	st, err := s.store.SeedSampleDirectory(r.Context(), p.Tenant, actorOf(p))
	if err != nil {
		s.internalError(w, "add sample directory", err, p)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) clearSampleDirectory(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	n, err := s.store.ClearSampleDirectory(r.Context(), p.Tenant, actorOf(p))
	if err != nil {
		s.internalError(w, "remove sample directory", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": n})
}
