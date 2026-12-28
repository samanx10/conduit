package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/connect"
	"github.com/samanx10/conduit/gateway/internal/manifest"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/upstream"
)

// Config as code (Phase 10, ADR-011): plan, apply and export a workspace's
// MCP servers, agents and approval policies as one manifest, and stop managing a resource
// in code. The CLI (gateway/cmd/conduit) turns conduit.yaml into the
// manifest; the gateway never sees YAML.
//
//	POST /v1/config/plan[?prune=true]   manifest -> plan
//	POST /v1/config/apply[?prune=true]  manifest -> plan + applied + credentials (If-Match: <plan_id>)
//	GET  /v1/config/export              -> manifest
//	DELETE /v1/agents/{id}/managed, DELETE /v1/policies/{id}/managed
//
// Errors are {"code", "detail", "path"}, plus "errors" (every problem in an
// invalid manifest) or "plan" (the fresh plan, for 409 plan_stale).

func (s *Server) registerConfig(rt *router) {
	// Planning and exporting only read: read API keys (a CI drift check) and
	// the demo sign-in may. Applying changes agents and policies: admin.
	rt.handle("POST /v1/config/plan", auth.RoleDemo, s.withTenant(s.configPlan))
	rt.handle("POST /v1/config/apply", auth.RoleAdmin, s.withTenant(s.configApply))
	rt.handle("GET /v1/config/export", auth.RoleDemo, s.withTenant(s.configExport))
	rt.handle("DELETE /v1/agents/{id}/managed", auth.RoleAdmin, s.withTenant(s.unmanageAgent))
	rt.handle("DELETE /v1/policies/{id}/managed", auth.RoleAdmin, s.withTenant(s.unmanagePolicy))
}

// manifestRules are the dashboard's own checks and this gateway's tools: a
// file is valid exactly when the same changes made in the dashboard would be.
func (s *Server) manifestRules(ctx context.Context, tenant string) (manifest.Rules, error) {
	rows, err := s.store.Tools(ctx, tenant)
	if err != nil {
		return manifest.Rules{}, err
	}
	tools := map[string]manifest.Tool{}
	for _, t := range rows {
		entry, ok, err := s.lookupTool(ctx, tenant, t.Name)
		if err != nil {
			return manifest.Rules{}, err
		}
		tools[t.Name] = manifest.Tool{Policy: ok && !entry.System}
	}
	if s.gov != nil && s.gov.Registry != nil {
		for _, name := range s.gov.Registry.SystemNames() {
			tools[name] = manifest.Tool{System: true}
		}
	}
	a := s.agentSettings()
	var servers *manifest.ServerRules
	if s.upstreams != nil {
		list, err := s.upstreams.List(ctx, tenant)
		if err != nil {
			return manifest.Rules{}, err
		}
		imported := map[string]bool{}
		for _, srv := range list {
			imported[srv.Slug] = srv.Tools > 0
		}
		servers = &manifest.ServerRules{Check: s.upstreams.CheckSpec, Imported: imported, Max: s.upstreams.Max()}
	}
	return manifest.Rules{
		Servers:   servers,
		CleanText: cleanText, CleanGroups: cleanGroups, CleanTools: cleanTools,
		Preset: func(slug string) ([]string, bool) {
			p, ok := presetBySlug(slug)
			return p.Tools, ok
		},
		Tools: tools, MaxAgents: a.MaxAgents, MCPKeyTTL: a.MCPKeyTTL,
	}, nil
}

func (s *Server) applier() *manifest.Applier {
	return &manifest.Applier{Store: s.store, Policies: s.ov.Policies, Servers: s.upstreams, NewSecret: s.newSecret}
}

// configProblem writes one config-as-code error.
func configProblem(w http.ResponseWriter, status int, code, path, detail string) {
	writeJSON(w, status, map[string]string{"code": code, "detail": detail, "path": path})
}

// configError maps an error from the manifest package: its own refusals as
// they are, a busy hasher as 503, anything else as 500.
func (s *Server) configError(w http.ResponseWriter, err error, p auth.Principal, what string) {
	var me *manifest.Error
	if errors.As(err, &me) {
		writeJSON(w, me.Status, me.Body())
		return
	}
	s.busyOr500(w, what, err, p)
}

// readManifest reads the body (at most 1 MiB), the prune flag and the rules,
// and decodes the manifest. False means it has answered.
func (s *Server) readManifest(w http.ResponseWriter, r *http.Request, p auth.Principal) (*manifest.Desired, manifest.Rules, bool, bool) {
	prune := false
	if v := r.URL.Query().Get("prune"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			configProblem(w, http.StatusBadRequest, "invalid_query", "prune", "prune must be true or false.")
			return nil, manifest.Rules{}, false, false
		}
		prune = b
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, manifest.MaxBytes))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		configProblem(w, http.StatusRequestEntityTooLarge, "manifest_too_large", "",
			"The manifest is larger than 1 MiB. Split the workspace's agents across files and apply them one at a time.")
		return nil, manifest.Rules{}, false, false
	case err != nil:
		configProblem(w, http.StatusBadRequest, "invalid_json", "", "Could not read the request body.")
		return nil, manifest.Rules{}, false, false
	}
	rules, err := s.manifestRules(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "read the tool registry", err, p)
		return nil, manifest.Rules{}, false, false
	}
	d, err := manifest.Decode(body, rules)
	if err != nil {
		s.configError(w, err, p, "read the manifest")
		return nil, manifest.Rules{}, false, false
	}
	return d, rules, prune, true
}

// configPlan is POST /v1/config/plan: what applying the manifest would do,
// and a plan_id to apply exactly that. Reads only.
func (s *Server) configPlan(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	d, rules, prune, ok := s.readManifest(w, r, p)
	if !ok {
		return
	}
	plan, err := s.applier().Plan(r.Context(), p.Tenant, d, prune, rules)
	if err != nil {
		s.configError(w, err, p, "plan the manifest")
		return
	}
	hideURLs(plan, p)
	writeJSON(w, http.StatusOK, plan)
}

// applyResponse is the plan as applied, with each change's id, and the new
// agents' credentials: shown here once, never stored, logged or audited.
type applyResponse struct {
	*manifest.Plan
	Applied     bool           `json:"applied"`
	Credentials map[string]any `json:"credentials"`
}

// configApply is POST /v1/config/apply: the plan, made in one transaction.
// With If-Match: <plan_id> it is refused (409 plan_stale, with the new plan)
// when the workspace moved since that plan was made.
func (s *Server) configApply(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	d, rules, prune, ok := s.readManifest(w, r, p)
	if !ok {
		return
	}
	res, err := s.applier().Apply(r.Context(), p.Tenant, d, manifest.Options{
		Prune: prune, IfMatch: ifMatch(r), By: actorOf(p), Rules: rules,
	})
	if err != nil {
		s.configError(w, err, p, "apply the manifest")
		return
	}
	s.afterApply(r.Context(), p, res)
	urls := s.connectURLs()
	creds := map[string]any{}
	for _, c := range res.Created {
		var key any
		if c.MCPKey != "" {
			key = c.MCPKey
		}
		creds[c.Key] = map[string]any{
			"agent_id": c.AgentID, "client_id": c.ClientID, "client_secret": c.ClientSecret, "mcp_key": key,
			"connect": connect.Build(urls, connect.Credentials{ClientID: c.ClientID, ClientSecret: c.ClientSecret, MCPKey: c.MCPKey}),
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, applyResponse{Plan: res.Plan, Applied: true, Credentials: creds})
}

// afterApply is the network part of an apply: read the servers it connected
// or changed, so their tools are there for whatever comes next.
func (s *Server) afterApply(ctx context.Context, p auth.Principal, res *manifest.Result) {
	ctx = context.WithoutCancel(ctx)
	for _, gone := range res.Removed {
		s.upstreams.AfterDelete(ctx, p.Tenant, gone)
	}
	var wg sync.WaitGroup
	for _, id := range res.Sync {
		wg.Go(func() {
			// A server that can't be read says why in its status.
			_, err := s.upstreams.SyncNow(ctx, p.Tenant, id)
			s.logSync(err, p)
		})
	}
	wg.Wait()
}

// hideURLs applies shown's rule to a plan: people who can't change a server
// don't see the URL it has now.
func hideURLs(plan *manifest.Plan, p auth.Principal) {
	if seesServerURLs(p) {
		return
	}
	for _, c := range plan.Changes {
		for i := range c.Fields {
			if c.Kind == manifest.KindServer && c.Fields[i].Field == "url" && c.Fields[i].From != nil {
				c.Fields[i].From = "(hidden)"
			}
		}
	}
}

// seesServerURLs: admins, and API keys, which exist to run config as code.
func seesServerURLs(p auth.Principal) bool {
	return p.Role.AtLeast(auth.RoleAdmin) || p.Kind == auth.KindAPIKey
}

// ifMatch is the plan_id in If-Match, quoted or not ("" when absent).
func ifMatch(r *http.Request) string {
	v := strings.TrimSpace(r.Header.Get("If-Match"))
	v = strings.TrimPrefix(v, "W/")
	return strings.Trim(v, `"`)
}

// configExport is GET /v1/config/export: the workspace as a manifest, to
// start a file from what the dashboard made. No secrets.
func (s *Server) configExport(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	agents, err := s.store.ActiveAgents(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "export the workspace", err, p)
		return
	}
	pols, err := s.ov.Policies.List(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "export the workspace", err, p)
		return
	}
	var servers []upstream.Current
	if s.upstreams != nil && seesServerURLs(p) {
		if servers, err = s.upstreams.CurrentIn(r.Context(), s.store.Pool(), p.Tenant); err != nil {
			s.internalError(w, "export the workspace", err, p)
			return
		}
	}
	writeJSON(w, http.StatusOK, manifest.Export(manifest.State{Servers: servers, Agents: agents, Policies: pols}))
}

// unmanageAgent is DELETE /v1/agents/{id}/managed ("Stop managing in code"):
// the dashboard owns the agent again. Audited as agent.unmanage.
func (s *Server) unmanageAgent(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	agent, err := s.store.UnmanageAgent(r.Context(), p.Tenant, r.PathValue("id"), actorOf(p))
	switch {
	case errors.Is(err, store.ErrNotManaged):
		configProblem(w, http.StatusConflict, "not_managed", "", "This agent is not managed in code.")
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorBody("No such agent"))
	case err != nil:
		s.internalError(w, "stop managing the agent in code", err, p)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"agent": agent})
	}
}

// unmanagePolicy is DELETE /v1/policies/{id}/managed. Audited as policy.unmanage.
func (s *Server) unmanagePolicy(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	pol, err := s.ov.Policies.Unmanage(r.Context(), p.Tenant, r.PathValue("id"), actorOf(p))
	switch {
	case errors.Is(err, store.ErrNotManaged):
		configProblem(w, http.StatusConflict, "not_managed", "", "This policy is not managed in code.")
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorBody("No such policy"))
	case err != nil:
		s.internalError(w, "stop managing the policy in code", err, p)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"policy": pol})
	}
}
