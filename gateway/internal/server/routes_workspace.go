package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// The workspace itself (Phase 8 W1 items 5-7): the Overview's live counts,
// the usage meter, its settings, the owner's Delete workspace and admin API
// keys. Closed workspaces are refused on every human route (requireOpen).

// WorkspaceDeps are limits the usage meter reports. Zero means no cap.
type WorkspaceDeps struct {
	// MaxAgents is TENANT_MAX_AGENTS (W2 enforces it on create).
	MaxAgents int
	// UploadPerHour is the per-person upload rate (UPLOAD_RATE_PER_HOUR).
	UploadPerHour int
}

// WithWorkspace sets the limits GET /v1/workspace/usage reports.
func (s *Server) WithWorkspace(d WorkspaceDeps) *Server {
	s.ws = d
	return s
}

func (s *Server) registerWorkspace(rt *router) {
	rt.handle("GET /v1/workspace/overview", auth.RoleDemo, s.withTenant(s.workspaceOverview))
	rt.handle("GET /v1/workspace/usage", auth.RoleDemo, s.withTenant(s.workspaceUsage))
	rt.handle("GET /v1/workspace/settings", auth.RoleDemo, s.withTenant(s.getWorkspaceSettings))
	rt.handle("PUT /v1/workspace/settings", auth.RoleAdmin, s.withTenant(s.putWorkspaceSettings))
	rt.handle("DELETE /v1/workspace", auth.RoleOwner, s.withTenant(s.deleteWorkspace))

	rt.handle("GET /v1/settings/api-keys", auth.RoleAdmin, s.withTenant(s.humanOnly(s.listAPIKeys)))
	rt.handle("POST /v1/settings/api-keys", auth.RoleAdmin, s.withTenant(s.humanOnly(s.createAPIKey)))
	rt.handle("POST /v1/settings/api-keys/{id}/revoke", auth.RoleAdmin, s.withTenant(s.humanOnly(s.revokeAPIKey)))
}

// CodeWorkspaceClosed is the `code` of a 403 for a deleted workspace.
const CodeWorkspaceClosed = "WORKSPACE_CLOSED"

// CodeSelfApproval is the `code` of a 409 when someone approves a call made
// by an agent they created (assumption A3).
const CodeSelfApproval = "SELF_APPROVAL"

// humanOnly refuses admin API keys: a key can't mint, list or revoke keys,
// so a leaked key can't make itself permanent.
func (s *Server) humanOnly(next HumanHandler) HumanHandler {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if p.Kind == auth.KindAPIKey {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"detail": "API keys can't manage API keys. Sign in to the web app.", "code": CodeForbiddenRole,
				"role": string(p.Role), "required_role": string(auth.RoleAdmin),
			})
			return
		}
		next(w, r, p)
	}
}

// closedCache remembers which workspaces are closed. Closing is permanent, so
// a closed answer is kept for good; an open one is rechecked after openTTL.
type closedCache struct {
	mu      sync.Mutex
	entries map[string]closedEntry
}

type closedEntry struct {
	closed bool
	at     time.Time
}

const openTTL = 15 * time.Second

func (c *closedCache) get(tenant string, now time.Time) (closed, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, hit := c.entries[tenant]
	if !hit || (!e.closed && now.Sub(e.at) > openTTL) {
		return false, false
	}
	return e.closed, true
}

func (c *closedCache) set(tenant string, closed bool, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil || len(c.entries) > 10_000 {
		c.entries = map[string]closedEntry{}
	}
	c.entries[tenant] = closedEntry{closed: closed, at: now}
}

// requireOpen refuses every human route for a workspace its owner deleted:
// 403 WORKSPACE_CLOSED. A database error fails open for reads of the cache
// only; with no cached answer it is a 503, so a closed workspace is never
// served because Postgres blinked.
func (s *Server) requireOpen(next HumanHandler) HumanHandler {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if p.Tenant == "" || s.store == nil {
			next(w, r, p)
			return
		}
		closed, err := s.workspaceClosed(r.Context(), p.Tenant)
		if err != nil {
			s.log.Error("workspace state", "error", err, "tenant", p.Tenant)
			writeJSON(w, http.StatusServiceUnavailable, errorBody("Could not check the workspace"))
			return
		}
		if closed {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"detail": "This workspace was deleted by its owner.", "code": CodeWorkspaceClosed,
			})
			return
		}
		next(w, r, p)
	}
}

func (s *Server) workspaceClosed(ctx context.Context, tenant string) (bool, error) {
	now := time.Now()
	if closed, ok := s.closed.get(tenant, now); ok {
		return closed, nil
	}
	closed, err := s.store.WorkspaceClosed(ctx, tenant)
	if err != nil {
		return false, err
	}
	s.closed.set(tenant, closed, now)
	return closed, nil
}

func (s *Server) workspaceOverview(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	o, err := s.store.WorkspaceOverview(r.Context(), p.Tenant, p.Groups)
	if err != nil {
		s.internalError(w, "read the overview", err, p)
		return
	}
	writeJSON(w, http.StatusOK, o)
}

type capped struct {
	Used int64 `json:"used"`
	// Cap is nil when there is no limit.
	Cap *int64 `json:"cap"`
}

func capOf(n int64) *int64 {
	if n <= 0 {
		return nil
	}
	return &n
}

func (s *Server) workspaceUsage(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	u, err := s.store.WorkspaceUsage(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "read usage", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"documents": capped{Used: int64(u.Documents), Cap: capOf(int64(s.rt.Quota.MaxDocuments))},
		"bytes":     capped{Used: u.Bytes, Cap: capOf(s.rt.Quota.MaxBytes)},
		"agents":    capped{Used: int64(u.Agents), Cap: capOf(int64(s.ws.MaxAgents))},
		// The upload rate is per person; this counts the workspace's uploads.
		"uploads_last_hour":    u.UploadsLastHour,
		"upload_rate_per_hour": capOf(int64(s.ws.UploadPerHour)),
		"max_upload_bytes":     capOf(s.rt.MaxUploadBytes),
	})
}

func (s *Server) getWorkspaceSettings(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	ws, err := s.store.WorkspaceSettings(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "read workspace settings", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": ws})
}

func (s *Server) putWorkspaceSettings(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body struct {
		AllowSelfApproval *bool `json:"allow_self_approval"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.AllowSelfApproval == nil {
		writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON: {\"allow_self_approval\": true|false}"))
		return
	}
	ws, err := s.store.SetAllowSelfApproval(r.Context(), p.Tenant, *body.AllowSelfApproval, actorOf(p))
	if err != nil {
		s.internalError(w, "save workspace settings", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": ws})
}

// deleteWorkspace is the owner's Delete workspace. The body must name the
// workspace id, so a stray DELETE can't close one.
func (s *Server) deleteWorkspace(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body struct {
		Confirm string `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil || body.Confirm != p.Tenant {
		writeJSON(w, http.StatusBadRequest, errorBody("Confirm with the workspace id: {\"confirm\": \"<workspace id>\"}"))
		return
	}
	closed, err := s.store.CloseWorkspace(r.Context(), p.Tenant, actorOf(p))
	if errors.Is(err, store.ErrClosed) {
		writeJSON(w, http.StatusForbidden, map[string]string{"detail": "This workspace was deleted by its owner.", "code": CodeWorkspaceClosed})
		return
	}
	if err != nil {
		s.internalError(w, "delete the workspace", err, p)
		return
	}
	s.closed.set(p.Tenant, true, time.Now())
	s.log.Info("workspace closed", "tenant", p.Tenant, "by", p.Subject,
		"agents_revoked", closed.AgentsRevoked, "documents_deleted", closed.Documents)
	writeJSON(w, http.StatusOK, map[string]any{"closed": closed})
}

// guardSelfApproval enforces assumption A3 on approve: a person can't approve
// a call made by an agent they created, unless they are the workspace's only
// owner or admin (the token's admins claim is 1) or the workspace allows it.
// An unknown admin count (older tokens) is treated as sole, so nobody is
// locked out of their own single-person workspace. Rejecting is always
// allowed: it can only stop a call.
//
// An admin API key acts for the person who made it (Principal.Person), and an
// agent a key made counts as made by the key's creator (store.AgentCreatorSQL),
// so a key can't approve its creator's agents' calls, nor calls of an agent it
// made itself: a person always decides. Keys get no sole-admin exception; that
// person can approve in the web app.
func (s *Server) guardSelfApproval(next HumanHandler) HumanHandler {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		err := s.checkApprovalCreator(r.Context(), p, r.PathValue("id"))
		if err == nil {
			next(w, r, p)
			return
		}
		if !errors.Is(err, approvals.ErrSelfApproval) {
			s.internalError(w, "check who created the agent", err, p)
			return
		}
		detail := "You created the agent that made this call, so another admin has to approve it. You can still reject it."
		if p.Kind == auth.KindAPIKey {
			detail = "This API key was made by the person who created the agent that made this call, so another admin has to approve it. The key can still reject it."
		}
		writeJSON(w, http.StatusConflict, map[string]string{"detail": detail, "code": CodeSelfApproval})
	}
}

func (s *Server) checkApprovalCreator(ctx context.Context, p auth.Principal, id string) error {
	person := p.Person()
	if s.store == nil || (p.Kind == auth.KindHuman && p.AdminCount <= 1) {
		return nil
	}
	creator, err := s.store.ApprovalAgentCreator(ctx, p.Tenant, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && person != "" && creator != person) {
		return nil
	}
	if err != nil {
		return err
	}
	ws, err := s.store.WorkspaceSettings(ctx, p.Tenant)
	if err != nil || ws.AllowSelfApproval {
		return err
	}
	return approvals.ErrSelfApproval
}

// --- Admin API keys -------------------------------------------------------

func (s *Server) listAPIKeys(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	keys, err := s.store.APIKeys(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "list API keys", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"api_keys": keys})
}

const maxAPIKeyDays = 365

func (s *Server) createAPIKey(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body struct {
		Name          string `json:"name"`
		Scope         string `json:"scope"`
		ExpiresInDays *int   `json:"expires_in_days"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, errorBody("Body must be JSON"))
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || len(name) > 80 {
		writeJSON(w, http.StatusBadRequest, errorBody("Name must be 1 to 80 characters"))
		return
	}
	scope := auth.APIKeyScope(body.Scope)
	if !scope.Valid() {
		writeJSON(w, http.StatusBadRequest, errorBody("scope must be read, write or admin"))
		return
	}
	var expires *time.Time
	if body.ExpiresInDays != nil {
		d := *body.ExpiresInDays
		if d < 1 || d > maxAPIKeyDays {
			writeJSON(w, http.StatusBadRequest, errorBody("expires_in_days must be 1 to 365 (leave it out for no expiry)"))
			return
		}
		t := time.Now().Add(time.Duration(d) * 24 * time.Hour)
		expires = &t
	}
	id, err := auth.NewAPIKeyID()
	if err != nil {
		s.internalError(w, "create API key", err, p)
		return
	}
	token, secret, last4, err := auth.NewAPIKey(id)
	if err != nil {
		s.internalError(w, "create API key", err, p)
		return
	}
	hash := auth.HashAPIKeySecret(secret)
	key, err := s.store.CreateAPIKey(r.Context(), p.Tenant, id, name, string(scope), hash, last4, expires, actorOf(p))
	if errors.Is(err, store.ErrConflict) {
		writeJSON(w, http.StatusConflict, errorBody("This workspace already has 50 API keys. Revoke one first."))
		return
	}
	if err != nil {
		s.internalError(w, "create API key", err, p)
		return
	}
	// The only time the key is sent: the gateway keeps a hash.
	writeJSON(w, http.StatusCreated, map[string]any{"api_key": key, "key": token})
}

func (s *Server) revokeAPIKey(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	key, err := s.store.RevokeAPIKey(r.Context(), p.Tenant, r.PathValue("id"), actorOf(p))
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, errorBody("No such API key"))
		return
	}
	if err != nil {
		s.internalError(w, "revoke API key", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"api_key": key})
}
