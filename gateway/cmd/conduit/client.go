package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maxResponseBytes caps what the CLI reads from the gateway. An export of
// 100 agents and 500 policies is far below it.
const maxResponseBytes = 8 << 20

// client calls the gateway's config routes with an API key.
type client struct {
	base string
	key  string
	http *http.Client
}

// newClient checks the URL and key from the flags or the environment.
func newClient(e *env, r remoteFlags) (*client, error) {
	raw := r.url
	if raw == "" {
		raw = e.getenv("CONDUIT_API_URL")
	}
	key := r.key
	if key == "" {
		key = e.getenv("CONDUIT_API_KEY")
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, usageErr("set CONDUIT_API_URL (or --url) to the gateway, for example https://api.conduit.example or http://localhost:8001.")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, usageErr("%q is not a gateway URL: use http(s)://host[:port].", raw)
	}
	if u.User != nil {
		return nil, usageErr("put the API key in CONDUIT_API_KEY, not in the URL.")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, usageErr("set CONDUIT_API_KEY (or --key) to an API key from Settings > API keys: read for plan and export, admin for apply.")
	}
	if u.Scheme == "http" && !isLoopback(u.Hostname()) {
		fmt.Fprintf(e.stderr, "Warning: %s is plain http, so the API key crosses the network unencrypted. Use https outside a laptop.\n", u.Host)
	}
	return newAPI(u.String(), key), nil
}

// newAPI is a client for a checked gateway URL. An empty key sends none.
func newAPI(base, key string) *client {
	return &client{
		base: strings.TrimRight(base, "/"),
		key:  key,
		http: &http.Client{
			Timeout: 2 * time.Minute,
			// The key is a bearer token: never follow a redirect with it.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func isLoopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// apiError is a refusal from the gateway: {"code", "detail", "path"} plus
// "errors" (every problem in an invalid manifest) or "plan" (409 plan_stale).
type apiError struct {
	Status    int
	Code      string          `json:"code"`
	Detail    string          `json:"detail"`
	Path      string          `json:"path"`
	Errors    []apiProblem    `json:"errors"`
	Plan      json.RawMessage `json:"plan"`
	RequestID string          `json:"-"`
}

type apiProblem struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Path   string `json:"path"`
}

func (e *apiError) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("the gateway answered %d %s", e.Status, http.StatusText(e.Status))
	}
	return e.Detail
}

// call sends one request and decodes a 200 into out (raw JSON when out is
// *json.RawMessage). Anything else is an *apiError.
func (c *client) call(ctx context.Context, method, path string, query url.Values, body any, header http.Header, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return err
	}
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return failErr("could not reach the gateway at %s: %v. Check CONDUIT_API_URL and that the gateway is running.", c.base, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return failErr("reading the gateway's answer: %v", err)
	}
	if resp.StatusCode/100 != 2 {
		ae := &apiError{Status: resp.StatusCode, RequestID: resp.Header.Get("X-Request-Id")}
		_ = json.Unmarshal(raw, ae)
		return ae
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if rawOut, ok := out.(*json.RawMessage); ok {
		*rawOut = append((*rawOut)[:0], raw...)
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return failErr("the gateway at %s answered with something that is not Conduit's JSON. Is CONDUIT_API_URL the gateway (not the web app)?", c.base)
	}
	return nil
}

// whoami is GET /me: the key's workspace, for the confirmation prompt.
type whoami struct {
	Tenant *string `json:"tenant"`
	Role   string  `json:"role"`
	Kind   string  `json:"kind"`
}

func (c *client) whoami(ctx context.Context) (whoami, error) {
	var w whoami
	err := c.call(ctx, http.MethodGet, "/me", nil, nil, nil, &w)
	return w, err
}

func pruneQuery(prune bool) url.Values {
	if !prune {
		return nil
	}
	return url.Values{"prune": {"true"}}
}

// plan is POST /v1/config/plan.
func (c *client) plan(ctx context.Context, m *manifestDoc, prune bool) (*planDoc, json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.call(ctx, http.MethodPost, "/v1/config/plan", pruneQuery(prune), m, nil, &raw); err != nil {
		return nil, nil, err
	}
	p, err := decodePlan(raw)
	return p, raw, err
}

// apply is POST /v1/config/apply, pinned to planID with If-Match.
func (c *client) apply(ctx context.Context, m *manifestDoc, prune bool, planID string) (*planDoc, json.RawMessage, error) {
	h := http.Header{}
	if planID != "" {
		h.Set("If-Match", `"`+planID+`"`)
	}
	var raw json.RawMessage
	if err := c.call(ctx, http.MethodPost, "/v1/config/apply", pruneQuery(prune), m, h, &raw); err != nil {
		return nil, nil, err
	}
	p, err := decodePlan(raw)
	return p, raw, err
}

// serverDoc is what the CLI reads of a connected MCP server.
type serverDoc struct {
	ID         string  `json:"id"`
	Slug       string  `json:"slug"`
	AuthKind   string  `json:"auth_kind"`
	AuthHeader *string `json:"auth_header"`
	Status     string  `json:"status"`
	LastError  *string `json:"last_error"`
	Tools      int     `json:"tools"`
	NeedReview int     `json:"tools_need_review"`
}

// servers is GET /v1/upstreams.
func (c *client) servers(ctx context.Context) ([]serverDoc, error) {
	var out struct {
		Upstreams []serverDoc `json:"upstreams"`
	}
	err := c.call(ctx, http.MethodGet, "/v1/upstreams", nil, nil, nil, &out)
	return out.Upstreams, err
}

// setCredential is PATCH /v1/upstreams/{id} with a new header value; the
// gateway then reads the server's tools.
func (c *client) setCredential(ctx context.Context, id, header, value string) (serverDoc, error) {
	body := map[string]any{"auth": map[string]string{"kind": "header", "header": header, "value": value}}
	var out struct {
		Upstream serverDoc `json:"upstream"`
	}
	err := c.call(ctx, http.MethodPatch, "/v1/upstreams/"+url.PathEscape(id), nil, body, nil, &out)
	return out.Upstream, err
}

// export is GET /v1/config/export.
func (c *client) export(ctx context.Context) (json.RawMessage, error) {
	var raw json.RawMessage
	err := c.call(ctx, http.MethodGet, "/v1/config/export", nil, nil, nil, &raw)
	return raw, err
}

// planDoc is a plan or an apply result.
type planDoc struct {
	PlanID   string      `json:"plan_id"`
	Changes  []changeDoc `json:"changes"`
	Summary  summaryDoc  `json:"summary"`
	Warnings []string    `json:"warnings"`
	// PendingServers are servers whose tools the gateway hasn't read yet.
	PendingServers []string                   `json:"pending_servers"`
	Applied        bool                       `json:"applied"`
	Credentials    map[string]json.RawMessage `json:"credentials"`
}

type changeDoc struct {
	Kind   string     `json:"kind"`
	Key    string     `json:"key"`
	Action string     `json:"action"`
	ID     *string    `json:"id"`
	Fields []fieldDoc `json:"fields"`
	Notes  []string   `json:"notes"`
}

type fieldDoc struct {
	Field string `json:"field"`
	From  any    `json:"from"`
	To    any    `json:"to"`
}

type summaryDoc struct {
	Create int `json:"create"`
	Update int `json:"update"`
	Adopt  int `json:"adopt"`
	Delete int `json:"delete"`
	Noop   int `json:"noop"`
}

// changed is how many changes are not noops.
func (s summaryDoc) changed() int { return s.Create + s.Update + s.Adopt + s.Delete }

func decodePlan(raw []byte) (*planDoc, error) {
	p := &planDoc{}
	if err := json.Unmarshal(raw, p); err != nil || p.PlanID == "" {
		return nil, failErr("the gateway's answer is not a plan. Is CONDUIT_API_URL a Conduit gateway with config as code (Phase 10 or later)?")
	}
	return p, nil
}
