package server

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/notify"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// Oversight (Phase 8, W3): the inbox at a glance, bulk reject and
// re-request, approval policies, notification channels, the admin change log,
// audit export, and audit retention.

// Oversight is what these routes need besides Governance.
type Oversight struct {
	Notify   *notify.Service
	Policies *approvals.Policies
	// ExportCap bounds one audit export (0: DefaultExportCap).
	ExportCap int
}

// DefaultExportCap is the most rows one audit export returns.
const DefaultExportCap = 100_000

// SetOversight wires the oversight routes. Without it they answer 503.
func (s *Server) SetOversight(o *Oversight) { s.ov = o }

func (s *Server) registerOversight(rt *router) {
	rt.handle("GET /v1/approvals/count", auth.RoleDemo, s.withTenant(s.approvalsCount))
	rt.handle("POST /v1/approvals/reject", auth.RoleAdmin, s.withTenant(s.rejectMany))
	rt.handle("POST /v1/approvals/{id}/rerequest", auth.RoleAdmin, s.withTenant(s.rerequestApproval))

	rt.handle("GET /v1/policies", auth.RoleDemo, s.withTenant(s.listPolicies))
	rt.handle("PUT /v1/policies", auth.RoleAdmin, s.withTenant(s.putPolicy))
	rt.handle("DELETE /v1/policies/{id}", auth.RoleAdmin, s.withTenant(s.deletePolicy))

	rt.handle("GET /v1/settings/notifications", auth.RoleDemo, s.withTenant(s.listChannels))
	rt.handle("POST /v1/settings/notifications", auth.RoleAdmin, s.withTenant(s.createChannel))
	rt.handle("PUT /v1/settings/notifications/{id}", auth.RoleAdmin, s.withTenant(s.updateChannel))
	rt.handle("DELETE /v1/settings/notifications/{id}", auth.RoleAdmin, s.withTenant(s.deleteChannel))
	rt.handle("POST /v1/settings/notifications/{id}/test", auth.RoleAdmin, s.withTenant(s.testChannel))
	rt.handle("GET /v1/settings/notifications/{id}/deliveries", auth.RoleDemo, s.withTenant(s.channelDeliveries))

	rt.handle("GET /v1/audit/admin", auth.RoleDemo, s.withTenant(s.listAdminEvents))
	// Export is a bulk read: members, not the shared demo sign-in.
	rt.handle("GET /v1/audit/export", auth.RoleMember, s.withTenant(s.exportAudit))

	rt.handle("GET /v1/settings/retention", auth.RoleDemo, s.withTenant(s.getRetention))
	// Retention deletes history: the owner decides.
	rt.handle("PUT /v1/settings/retention", auth.RoleOwner, s.withTenant(s.putRetention))
}

func (s *Server) oversightReady(w http.ResponseWriter) bool {
	if s.ov == nil || s.ov.Notify == nil || s.ov.Policies == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Oversight is not configured"))
		return false
	}
	return true
}

// oversightBodyLimit bounds policy, channel and retention bodies.
const oversightBodyLimit = 32 << 10

// ---- policies ----

func (s *Server) listPolicies(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	pols, err := s.ov.Policies.List(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "list policies", err, p)
		return
	}
	if pols == nil {
		pols = []approvals.Policy{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"policies": pols})
}

func (s *Server) putPolicy(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	var body struct {
		Tool            string  `json:"tool"`
		AgentID         *string `json:"agent_id"`
		Mode            string  `json:"mode"`
		TTLSeconds      *int    `json:"ttl_seconds"`
		RequireDistinct bool    `json:"require_distinct_from_creator"`
	}
	if !decodeBody(w, r, oversightBodyLimit, &body) {
		return
	}
	entry, ok, err := s.lookupTool(r.Context(), p.Tenant, body.Tool)
	if err != nil {
		s.internalError(w, "set policy", err, p)
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, errorBody("No such tool"))
		return
	}
	if entry.System {
		writeJSON(w, http.StatusBadRequest, errorBody(body.Tool+" is a system tool every agent has; it can't have a policy"))
		return
	}
	in := approvals.PolicyInput{Tool: body.Tool, Mode: body.Mode, TTLSeconds: body.TTLSeconds,
		RequireDistinct: body.RequireDistinct}
	if body.AgentID != nil {
		in.AgentID = *body.AgentID
	}
	pol, err := s.ov.Policies.Put(r.Context(), p.Tenant, in, actorOf(p))
	switch {
	case errors.Is(err, approvals.ErrBadPolicy):
		writeJSON(w, http.StatusBadRequest, errorBody(strings.TrimPrefix(err.Error(), approvals.ErrBadPolicy.Error()+": ")))
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorBody("No such agent"))
	case err != nil:
		s.internalError(w, "set policy", err, p)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"policy": pol})
	}
}

func (s *Server) deletePolicy(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	err := s.ov.Policies.Delete(r.Context(), p.Tenant, r.PathValue("id"), actorOf(p))
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorBody("No such policy"))
	case err != nil:
		s.internalError(w, "delete policy", err, p)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// ---- notification channels ----

func (s *Server) listChannels(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	chs, err := s.ov.Notify.Channels(r.Context(), p.Tenant)
	if err != nil {
		s.internalError(w, "list notification channels", err, p)
		return
	}
	if chs == nil {
		chs = []notify.Channel{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": chs, "events": notify.Events,
		"sealing": s.ov.Notify.SealingEnabled(), "slack_enabled": s.ov.Notify.SlackEnabled()})
}

func (s *Server) channelError(w http.ResponseWriter, what string, err error, p auth.Principal) {
	switch {
	case errors.Is(err, notify.ErrBadChannel):
		writeJSON(w, http.StatusBadRequest, errorBody(strings.TrimPrefix(err.Error(), notify.ErrBadChannel.Error()+": ")))
	case errors.Is(err, notify.ErrNoSecretsKey):
		writeJSON(w, http.StatusServiceUnavailable, errorBody(
			"Webhook and Slack channels need CONDUIT_SECRETS_KEY on the gateway to store their URL encrypted. Email works without it."))
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorBody("No such channel"))
	default:
		s.internalError(w, what, err, p)
	}
}

func (s *Server) createChannel(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	var body struct {
		Kind       string   `json:"kind"`
		Name       string   `json:"name"`
		URL        string   `json:"url"`
		Recipients []string `json:"recipients"`
		Events     []string `json:"events"`
	}
	if !decodeBody(w, r, oversightBodyLimit, &body) {
		return
	}
	ch, secret, err := s.ov.Notify.CreateChannel(r.Context(), p.Tenant, notify.ChannelInput{
		Kind: body.Kind, Name: body.Name, URL: body.URL, Recipients: body.Recipients, Events: body.Events}, actorOf(p))
	if err != nil {
		s.channelError(w, "create notification channel", err, p)
		return
	}
	out := map[string]any{"channel": ch}
	if secret != "" {
		// The signing secret leaves the gateway exactly once, in this response.
		out["signing_secret"] = secret
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) updateChannel(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	var body struct {
		Name       *string  `json:"name"`
		Events     []string `json:"events"`
		Recipients []string `json:"recipients"`
		Enabled    *bool    `json:"enabled"`
	}
	if !decodeBody(w, r, oversightBodyLimit, &body) {
		return
	}
	ch, err := s.ov.Notify.UpdateChannel(r.Context(), p.Tenant, r.PathValue("id"), notify.ChannelPatch{
		Name: body.Name, Events: body.Events, Recipients: body.Recipients, Enabled: body.Enabled}, actorOf(p))
	if err != nil {
		s.channelError(w, "update notification channel", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"channel": ch})
}

func (s *Server) deleteChannel(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	if err := s.ov.Notify.DeleteChannel(r.Context(), p.Tenant, r.PathValue("id"), actorOf(p)); err != nil {
		s.channelError(w, "delete notification channel", err, p)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) testChannel(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	d, err := s.ov.Notify.SendTest(r.Context(), p.Tenant, r.PathValue("id"), actorOf(p))
	if err != nil {
		s.channelError(w, "send a test notification", err, p)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"delivery": d})
}

func (s *Server) channelDeliveries(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !s.oversightReady(w) {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ds, err := s.ov.Notify.Deliveries(r.Context(), p.Tenant, r.PathValue("id"), limit)
	if err != nil {
		s.channelError(w, "list deliveries", err, p)
		return
	}
	if ds == nil {
		ds = []notify.Delivery{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"deliveries": ds})
}

// ---- audit: filters, admin changes, export ----

func parseTime(w http.ResponseWriter, q url.Values, key string) (*time.Time, bool) {
	v := q.Get(key)
	if v == "" {
		return nil, true
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody(key+" must be RFC 3339, e.g. 2026-12-23T10:00:00Z"))
		return nil, false
	}
	return &t, true
}

func parseID(w http.ResponseWriter, q url.Values, key string) (int64, bool) {
	v := q.Get(key)
	if v == "" {
		return 0, true
	}
	c, err := strconv.ParseInt(v, 10, 64)
	if err != nil || c <= 0 {
		writeJSON(w, http.StatusBadRequest, errorBody("Bad "+key))
		return 0, false
	}
	return c, true
}

// parseAuditFilter reads the tool-call log's filters, shared by the list,
// the live tail and the export: agent_id, tool, decision, trace_id, call_id,
// actor, since and until (RFC 3339), cursor and after (row ids), limit, and
// hide_system=1 to leave out the system tools' own rows.
func (s *Server) parseAuditFilter(w http.ResponseWriter, r *http.Request) (audit.Filter, bool) {
	q := r.URL.Query()
	f := audit.Filter{AgentID: q.Get("agent_id"), Tool: q.Get("tool"), Decision: q.Get("decision"),
		TraceID: q.Get("trace_id"), CallID: q.Get("call_id"), Actor: q.Get("actor")}
	var ok bool
	if f.Since, ok = parseTime(w, q, "since"); !ok {
		return f, false
	}
	if f.Until, ok = parseTime(w, q, "until"); !ok {
		return f, false
	}
	if f.Cursor, ok = parseID(w, q, "cursor"); !ok {
		return f, false
	}
	if f.After, ok = parseID(w, q, "after"); !ok {
		return f, false
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	if q.Get("hide_system") == "1" && s.gov != nil && s.gov.Registry != nil {
		f.ExcludeTools = s.gov.Registry.SystemNames()
	}
	return f, true
}

func (s *Server) listAdminEvents(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	q := r.URL.Query()
	f := audit.AdminFilter{Action: q.Get("action"), TargetType: q.Get("target_type"), TargetID: q.Get("target_id"),
		Actor: q.Get("actor")}
	var ok bool
	if f.Since, ok = parseTime(w, q, "since"); !ok {
		return
	}
	if f.Until, ok = parseTime(w, q, "until"); !ok {
		return
	}
	if f.Cursor, ok = parseID(w, q, "cursor"); !ok {
		return
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	events, next, err := audit.ListAdmin(r.Context(), s.store.Pool(), p.Tenant, f)
	if err != nil {
		s.internalError(w, "list admin changes", err, p)
		return
	}
	if events == nil {
		events = []adminlog.Stored{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events, "next_cursor": nilIfEmpty(next)})
}

var csvHeader = []string{"id", "created_at", "agent_id", "tool", "decision", "stage", "reason", "error", "trace_id",
	"call_id", "actor", "actor_name", "trace_url", "total_us", "suppressed_count", "repeat_count", "args"}

// csvCell keeps a spreadsheet from running a cell as a formula (CSV injection).
func csvCell(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

func deref(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// exportAudit streams the rows the same filters select, newest first, as CSV
// or NDJSON, up to the export cap. X-Conduit-Export-Rows says how many rows
// follow and X-Conduit-Export-Truncated whether the cap cut it short.
func (s *Server) exportAudit(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if s.gov == nil || s.gov.Audit == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("Audit is not configured"))
		return
	}
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "csv"
	}
	if format != "csv" && format != "ndjson" {
		writeJSON(w, http.StatusBadRequest, errorBody("format must be csv or ndjson"))
		return
	}
	f, ok := s.parseAuditFilter(w, r)
	if !ok {
		return
	}
	limit := DefaultExportCap
	if s.ov != nil && s.ov.ExportCap > 0 {
		limit = s.ov.ExportCap
	}
	total, err := s.gov.Audit.CountUpTo(r.Context(), p.Tenant, f, limit+1)
	if err != nil {
		s.internalError(w, "export audit", err, p)
		return
	}
	// An export can take longer than the server-wide write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Minute))
	name := "conduit-audit-" + time.Now().UTC().Format("20060102-150405") + "." + format
	h := w.Header()
	h.Set("Content-Disposition", `attachment; filename="`+name+`"`)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Conduit-Export-Rows", strconv.Itoa(min(total, limit)))
	h.Set("X-Conduit-Export-Truncated", strconv.FormatBool(total > limit))
	var (
		cw   *csv.Writer
		each func(audit.Event) error
	)
	if format == "csv" {
		h.Set("Content-Type", "text/csv; charset=utf-8")
		cw = csv.NewWriter(w)
		if err := cw.Write(csvHeader); err != nil {
			return
		}
		each = func(e audit.Event) error {
			row := []string{strconv.FormatInt(e.ID, 10), e.Created.UTC().Format(time.RFC3339Nano), e.AgentID, e.Tool,
				e.Decision, e.Stage, csvCell(deref(e.Reason)), csvCell(deref(e.Error)), csvCell(deref(e.TraceID)),
				deref(e.CallID), csvCell(deref(e.Actor)), csvCell(deref(e.ActorName)), csvCell(deref(e.TraceURL)),
				strconv.FormatInt(e.TotalUS, 10), strconv.FormatInt(e.SuppressedCount, 10),
				strconv.FormatInt(e.RepeatCount, 10), csvCell(string(e.Args))}
			return cw.Write(row)
		}
	} else {
		h.Set("Content-Type", "application/x-ndjson")
		enc := json.NewEncoder(w)
		each = func(e audit.Event) error { return enc.Encode(e) }
	}
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	sent := 0
	_, _, err = s.gov.Audit.Export(r.Context(), p.Tenant, f, limit, func(e audit.Event) error {
		if err := each(e); err != nil {
			return err
		}
		sent++
		if sent%1000 == 0 {
			if cw != nil {
				cw.Flush()
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		return nil
	})
	if cw != nil {
		cw.Flush()
	}
	if err != nil && !errors.Is(err, io.ErrClosedPipe) && r.Context().Err() == nil {
		// Headers are gone; the client sees a short body. Log it.
		s.log.Error("export audit", "error", err, "tenant", p.Tenant, "rows", sent)
	}
}

// ---- retention ----

func (s *Server) getRetention(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	info, err := audit.GetRetention(r.Context(), s.store.Pool(), p.Tenant)
	if err != nil {
		s.internalError(w, "read retention", err, p)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) putRetention(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var body struct {
		Days *int `json:"retention_days"`
	}
	if !decodeBody(w, r, oversightBodyLimit, &body) {
		return
	}
	err := audit.SetRetention(r.Context(), s.store.Pool(), p.Tenant, body.Days, actorOf(p))
	if errors.Is(err, audit.ErrBadRetention) {
		writeJSON(w, http.StatusBadRequest, errorBody("Keep audit rows for 7 to 3650 days, or forever (null)"))
		return
	}
	if err != nil {
		s.internalError(w, "set retention", err, p)
		return
	}
	s.getRetention(w, r, p)
}
