package server

import (
	"errors"
	"net/http"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/runner"
	"github.com/samanx10/conduit/gateway/internal/store"
)

func (s *Server) registerRunner(rt *router) {
	rt.handle("POST /v1/runners", auth.RoleAdmin, s.withTenant(s.withUpstreams(s.registerLocalServer)))
	rt.public("POST /v1/runner/poll", s.withRunner(s.pollRunner))
	rt.public("POST /v1/runner/results/{id}", s.withRunner(s.resultRunner))
	rt.public("POST /v1/runner/sync/{id}", s.withRunner(s.syncRunner))
}

func (s *Server) registerLocalServer(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var in struct {
		Agent      string `json:"agent_id"`
		Runner     string `json:"runner_name"`
		Slug, Name string
	}
	if !decodeBody(w, r, 8<<10, &in) {
		return
	}
	id, server, err := s.upstreams.RegisterRunnerServer(r.Context(), p.Tenant, in.Agent, in.Runner, in.Slug, in.Name, actorOf(p))
	if err != nil {
		s.upstreamError(w, "register the local server", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"runner_id": id, "server_id": server})
}

type runnerHandler func(http.ResponseWriter, *http.Request, *pipeline.Agent, string)

func (s *Server) withRunner(next runnerHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.upstreams == nil || s.upstreams.RunnerQueue == nil || s.gov == nil || s.gov.RunnerAuth == nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("Local runners are unavailable."))
			return
		}
		token, ok := auth.BearerToken(r)
		if !ok || !auth.IsMCPKey(token) {
			unauthorized(w, "Use this runner's MCP key.")
			return
		}
		// Secret verification is intentionally expensive. Share the gateway's
		// existing authentication concurrency limit.
		select {
		case s.hashSlots <- struct{}{}:
		default:
			writeJSON(w, http.StatusTooManyRequests, errorBody("Too many authentication requests."))
			return
		}
		agent, err := s.gov.RunnerAuth.Authenticate(r.Context(), token)
		<-s.hashSlots
		if err != nil {
			unauthorized(w, "Invalid MCP key.")
			return
		}
		closed, err := s.workspaceClosed(r.Context(), agent.Tenant)
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("Could not check the workspace."))
			return
		}
		id := r.Header.Get("X-Conduit-Runner")
		heartbeat := r.URL.Path == "/v1/runner/poll"
		if closed {
			writeJSON(w, http.StatusNotFound, errorBody("No such runner."))
			return
		}
		err = s.upstreams.AuthorizeRunner(r.Context(), agent.Tenant, agent.ID, id, heartbeat)
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, errorBody("No such runner."))
			return
		}
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("Could not check the runner."))
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next(w, r, agent, id)
	}
}

func (s *Server) pollRunner(w http.ResponseWriter, r *http.Request, a *pipeline.Agent, id string) {
	task, err := s.upstreams.RunnerQueue.Poll(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Runner queue unavailable."))
		return
	}
	if task == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	claimed, err := s.upstreams.ClaimRunner(r.Context(), a.Tenant, a.ID, id, task.ID)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Could not record the runner claim."))
		return
	}
	if !claimed {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) resultRunner(w http.ResponseWriter, r *http.Request, _ *pipeline.Agent, id string) {
	taskID := r.PathValue("id")
	if !runner.ValidTaskID(taskID) {
		writeJSON(w, http.StatusNotFound, errorBody("No such runner claim."))
		return
	}
	var result runner.Result
	if !decodeBody(w, r, runner.MaxResult+1024, &result) {
		return
	}
	switch {
	case result.Failure == "" && len(result.Output) > 0 && len(result.Output) <= runner.MaxResult:
	case len(result.Output) == 0 && (result.Failure == runner.Unavailable || result.Failure == runner.Changed || result.Failure == runner.Unknown):
	default:
		writeJSON(w, http.StatusBadRequest, errorBody("Invalid runner result."))
		return
	}
	err := s.upstreams.RunnerQueue.Complete(r.Context(), id, taskID, result)
	if errors.Is(err, runner.ErrNoClaim) {
		writeJSON(w, http.StatusConflict, errorBody("This runner claim is no longer active."))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Runner queue unavailable."))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) syncRunner(w http.ResponseWriter, r *http.Request, a *pipeline.Agent, id string) {
	var in struct {
		Tools    []*sdk.Tool
		Complete bool
	}
	if !decodeBody(w, r, runner.MaxListing, &in) {
		return
	}
	out, err := s.upstreams.SyncRunner(r.Context(), a.Tenant, a.ID, id, r.PathValue("id"), in.Tools, in.Complete)
	if err != nil {
		s.upstreamError(w, "sync the local server", err, auth.Principal{Tenant: a.Tenant, Subject: a.ID})
		return
	}
	writeJSON(w, http.StatusOK, out)
}
