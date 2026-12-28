package server_test

// Integration tests for the governed tool path, against a real Postgres
// (DATABASE_URL, migrated) and a real MCP client from the official SDK. Each
// test makes its own tenants, so runs never collide and nothing is cleaned up
// (audit_events is append-only anyway). Skipped when DATABASE_URL is unset.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jwt"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pgvector/pgvector-go"

	"github.com/samanx10/conduit/gateway/internal/approvals"
	"github.com/samanx10/conduit/gateway/internal/audit"
	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/embed"
	"github.com/samanx10/conduit/gateway/internal/mcp"
	"github.com/samanx10/conduit/gateway/internal/netguard"
	"github.com/samanx10/conduit/gateway/internal/notify"
	"github.com/samanx10/conduit/gateway/internal/pipeline"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/server"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
	"github.com/samanx10/conduit/gateway/internal/upstream"
)

const (
	humanIssuer = "http://web.test"
	canary      = "GLOBEX-CANARY"
)

type env struct {
	t        *testing.T
	st       *store.Store
	url      string
	human    ed25519.PrivateKey
	tokens   *auth.AgentTokens
	tenantA  string
	tenantB  string
	chunkA   string
	chunkB   string
	emailA   string
	emailB   string
	stopHTTP func()
	api      *server.Server
	activity *store.Activity

	approvals *approvals.Service
	notify    *notify.Service
	policies  *approvals.Policies
	// webKeys is the web app's JWKS as the gateway sees it; a test can take
	// it down.
	webKeys *webKeys

	catalog *tools.TenantCatalog
	servers *upstream.Service
	// realServers runs workspace tools through servers rather than bindTestTool.
	realServers atomic.Bool
}

func newEnv(t *testing.T, limit ratelimit.Limit) *env {
	t.Helper()
	return newEnvTTL(t, limit, time.Hour)
}

// newEnvTTL sets how long a held call waits (the expiry tests use a second).
func newEnvTTL(t *testing.T, limit ratelimit.Limit, ttl time.Duration) *env {
	t.Helper()
	return newEnvWith(t, limit, ttl, nil)
}

// newEnvWith lets a test change the governance wiring (caps, limits, the
// secret hasher) before the server starts serving.
func newEnvWith(t *testing.T, limit ratelimit.Limit, ttl time.Duration, tweak func(*server.Governance)) *env {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set")
	}
	ctx := context.Background()
	st, err := store.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	e := &env{t: t, st: st, tenantA: "it_a_" + randHex(4), tenantB: "it_b_" + randHex(4)}
	// The tenants go when the test ends, and with them anything a route left
	// queued (a sample load), which a worker sharing the database would claim.
	t.Cleanup(func() {
		ctx := context.Background()
		for _, id := range []string{e.tenantA, e.tenantB} {
			_, _ = st.Pool().Exec(ctx, `DELETE FROM ingest_jobs WHERE tenant_id = $1`, id)
			_, _ = st.Pool().Exec(ctx, `DELETE FROM tenants WHERE id = $1`, id)
		}
	})
	embedder := embed.NewHashing(768)
	e.chunkA = e.seedTenant(embedder, e.tenantA, "Refund policy: customers get refunds within 30 days.")
	e.chunkB = e.seedTenant(embedder, e.tenantB, "Refund policy for the other tenant. "+canary+"-TEST secret partner terms.")
	e.emailA, e.emailB = "ann@"+e.tenantA+".example", "bob@"+e.tenantB+".example"
	for tenant, email := range map[string]string{e.tenantA: e.emailA, e.tenantB: e.emailB} {
		if _, err := st.Pool().Exec(ctx, `INSERT INTO mock_accounts (tenant_id, email) VALUES ($1, $2)`, tenant, email); err != nil {
			t.Fatal(err)
		}
		name := "Ann"
		if tenant == e.tenantB {
			name = "Bob " + canary
		}
		if _, err := st.Pool().Exec(ctx, `INSERT INTO directory_users VALUES ($1, $2, $3, 'Ops', 'active')`, tenant, email, name); err != nil {
			t.Fatal(err)
		}
	}

	repo := retrieval.NewRepository(st.Pool(), embedder)
	rows, err := st.Tools(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	builtins, err := tools.NewRegistry(rows, tools.Builtins(repo, st.Pool()), log)
	if err != nil {
		t.Fatal(err)
	}
	box, _ := secrets.FromEnv("", true)
	e.servers = upstream.New(st.Pool(), box, upstream.Options{Guard: netguard.Policy{AllowAll: true}, Version: "test",
		CallTimeout: time.Second, Interval: time.Hour, MaxServers: 5}, log)
	bind := func(t store.Tool) tools.Func {
		if e.realServers.Load() {
			return e.servers.Bind(t)
		}
		return bindTestTool(t)
	}
	registry := tools.NewCatalog(builtins, st, bind, time.Hour, log)
	e.servers.Changed = registry.Invalidate
	e.catalog = registry
	key, err := auth.GenerateAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	e.tokens = auth.NewAgentTokens(key, "conduit-gateway", "conduit", 5*time.Minute)
	held := approvals.New(st.Pool(), registry, st, ttl, log)
	if err := registry.AddSystem(approvals.StatusToolDef, held.StatusTool()); err != nil {
		t.Fatal(err)
	}
	e.approvals = held
	// Oversight, wired as cmd/gateway/oversight.go does.
	if err := registry.AddSystem(approvals.WithdrawToolDef, held.WithdrawTool()); err != nil {
		t.Fatal(err)
	}
	e.servers.CloseCalls = held.CloseTools
	e.notify = notify.New(st.Pool(), box, notify.Config{WebURL: "http://web.test", AllowPrivate: true, EmailLogOnly: true}, log)
	e.policies = approvals.NewPolicies(st.Pool(), 0)
	held.SetNotifier(e.notify)
	held.SetPolicies(e.policies)
	auditLog := audit.New(st.Pool())
	pipe := pipeline.New(registry, st, pipeline.Limiter{Store: ratelimit.NewMemory(), Limit: limit}, held, auditLog, log)
	// One refusal window per test: a minute boundary mid-test must not split it.
	started := time.Now()
	pipe.SetClock(func() time.Time { return started })
	e.activity = st.NewActivity(time.Minute, log)
	authn := pipeline.Authenticator{Tokens: e.tokens, Agents: st, Keys: st, Seen: e.activity}
	handler := mcp.New(authn, st, registry, pipe, log)
	handler.SetWebURL("http://web.test")

	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	e.human = priv
	pubJWK, _ := jwk.Import(pub)
	_ = pubJWK.Set(jwk.KeyIDKey, "web")
	_ = pubJWK.Set(jwk.AlgorithmKey, jwa.EdDSA())
	set := jwk.NewSet()
	_ = set.AddKey(pubJWK)
	e.webKeys = &webKeys{set: set}
	verifier := auth.NewHumanVerifier(e.webKeys, humanIssuer, "conduit-api", "tenant")

	api := server.New(st, verifier, repo, log, nil)
	srv := httptest.NewUnstartedServer(nil)
	e.url = "http://" + srv.Listener.Addr().String()
	gov := &server.Governance{RunnerAuth: &authn, Tokens: e.tokens, Key: key, MCP: handler, StaticMCP: handler.StaticKeys(), Audit: auditLog,
		Registry: registry, Upstreams: e.servers, Approvals: held, TokenLimiter: ratelimit.NewMemory(),
		TokenLimit: ratelimit.Limit{PerMinute: 6000, Burst: 1000},
		Agents:     server.AgentSettings{PublicURL: e.url, WebURL: "http://web.test", RotateOverlap: 10 * time.Minute, MaxAgents: 100}}
	handler.SetResourceMetadata(e.url + "/.well-known/oauth-protected-resource/mcp")
	if tweak != nil {
		tweak(gov)
	}
	api.SetGovernance(gov)
	api.SetOversight(&server.Oversight{Notify: e.notify, Policies: e.policies})
	srv.Config.Handler = api.Handler()
	srv.Start()
	t.Cleanup(srv.Close)
	t.Cleanup(e.activity.Wait)
	e.api = api
	return e
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (e *env) seedTenant(embedder embed.Embedder, tenant, text string) string {
	ctx := context.Background()
	pool := e.st.Pool()
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name) VALUES ($1, $1)`, tenant); err != nil {
		e.t.Fatal(err)
	}
	var doc string
	if err := pool.QueryRow(ctx, `INSERT INTO documents (tenant_id, title, source_uri, mime, status)
		VALUES ($1, 'Policy', $2, 'text/plain', 'ready') RETURNING id`, tenant, "test://"+tenant).Scan(&doc); err != nil {
		e.t.Fatal(err)
	}
	vec, _ := embedder.Embed(ctx, []string{text})
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO chunks (tenant_id, document_id, ord, text, embedding)
		VALUES ($1, $2, 0, $3, $4) RETURNING id`, tenant, doc, text, pgvector.NewVector(vec[0])).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return retrieval.ChunkID(id)
}

func (e *env) humanToken(tenant string, aud string) string {
	now := time.Now()
	tok, _ := jwt.NewBuilder().Issuer(humanIssuer).Audience([]string{aud}).Subject("user_it").
		IssuedAt(now).Expiration(now.Add(5*time.Minute)).Claim("role", "admin").Claim("tenant", tenant).Build()
	key, _ := jwk.Import(e.human)
	_ = key.Set(jwk.KeyIDKey, "web")
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.EdDSA(), key))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(signed)
}

func (e *env) do(method, path, bearer string, body any) (int, map[string]any) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, e.url+path, rd)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

type agentCreds struct{ id, clientID, secret, tenant string }

func (e *env) createAgent(tenant string, grants ...string) agentCreds {
	e.t.Helper()
	human := e.humanToken(tenant, "conduit-api")
	status, body := e.do("POST", "/v1/agents", human, map[string]string{"name": "it-bot"})
	if status != http.StatusCreated {
		e.t.Fatalf("create agent: %d %v", status, body)
	}
	agent := body["agent"].(map[string]any)
	c := agentCreds{id: agent["id"].(string), clientID: agent["client_id"].(string), secret: body["client_secret"].(string), tenant: tenant}
	for _, tool := range grants {
		if status, body := e.do("POST", "/v1/grants", human, map[string]string{"agent_id": c.id, "tool": tool}); status != http.StatusCreated {
			e.t.Fatalf("grant %s: %d %v", tool, status, body)
		}
	}
	return c
}

func (e *env) agentToken(c agentCreds) string {
	e.t.Helper()
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {c.clientID}, "client_secret": {c.secret}}
	resp, err := http.PostForm(e.url+"/oauth/token", form)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != 200 {
		e.t.Fatalf("token: %d %v", resp.StatusCode, body)
	}
	return body["access_token"].(string)
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func (e *env) session(token string) *sdk.ClientSession {
	e.t.Helper()
	client := sdk.NewClient(&sdk.Implementation{Name: "it", Version: "1"}, nil)
	cs, err := client.Connect(context.Background(), &sdk.StreamableClientTransport{
		Endpoint: e.url + "/mcp", HTTPClient: &http.Client{Transport: bearer{token}}, MaxRetries: -1,
	}, nil)
	if err != nil {
		e.t.Fatalf("mcp connect: %v", err)
	}
	e.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// callTool returns the decision code a model would see, and the payload.
func callTool(t *testing.T, cs *sdk.ClientSession, name string, args map[string]any, traceID string) (string, map[string]any) {
	t.Helper()
	params := &sdk.CallToolParams{Name: name, Arguments: args}
	if traceID != "" {
		params.Meta = sdk.Meta{"trace_id": traceID}
	}
	res, err := cs.CallTool(context.Background(), params)
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	text := res.Content[0].(*sdk.TextContent).Text
	payload := map[string]any{}
	_ = json.Unmarshal([]byte(text), &payload)
	if res.IsError {
		return payload["code"].(string), payload
	}
	return "ALLOWED", payload
}

func (e *env) auditRows(tenant, query string) []map[string]any {
	e.t.Helper()
	status, body := e.do("GET", "/v1/audit?"+query, e.humanToken(tenant, "conduit-api"), nil)
	if status != 200 {
		e.t.Fatalf("audit: %d %v", status, body)
	}
	out := []map[string]any{}
	for _, ev := range body["events"].([]any) {
		out = append(out, ev.(map[string]any))
	}
	return out
}

var generous = ratelimit.Limit{PerMinute: 6000, Burst: 100}

func TestToolsListIsTheGrantTable(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, "search_documents")
	res, err := e.session(e.agentToken(agent)).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := func(res *sdk.ListToolsResult) string {
		out := []string{}
		for _, tl := range res.Tools {
			out = append(out, tl.Name)
		}
		return strings.Join(out, ",")
	}
	// The grant table, plus the system tools every agent has: get_call_status
	// and withdraw_call, for its own held calls.
	if got := names(res); got != "get_call_status,search_documents,withdraw_call" {
		t.Fatalf("tools/list = %v", got)
	}

	none := e.createAgent(e.tenantA)
	res, err = e.session(e.agentToken(none)).ListTools(context.Background(), nil)
	if err != nil || names(res) != "get_call_status,withdraw_call" {
		t.Fatalf("agent with no grants sees %v (%v)", names(res), err)
	}
}

func TestDecisionsAreReturnedAndAudited(t *testing.T) {
	e := newEnv(t, ratelimit.Limit{PerMinute: 60, Burst: 3})
	agent := e.createAgent(e.tenantA, "search_documents")
	cs := e.session(e.agentToken(agent))

	code, payload := callTool(t, cs, "search_documents", map[string]any{"query": "refund policy", "limit": 3}, "trace-ok")
	if code != "ALLOWED" || len(payload["hits"].([]any)) == 0 {
		t.Fatalf("allowed call: %s %v", code, payload)
	}
	if code, _ := callTool(t, cs, "lookup_user", map[string]any{"email": e.emailA}, "trace-denied"); code != "DENIED" {
		t.Fatalf("ungranted call: %s", code)
	}
	if code, _ := callTool(t, cs, "no_such_tool", map[string]any{}, ""); code != "DENIED" {
		t.Fatalf("unknown tool: %s", code)
	}
	if code, p := callTool(t, cs, "search_documents", map[string]any{"query": "x", "limit": 99}, "trace-invalid"); code != "INVALID_ARGS" || p["message"] == "" {
		t.Fatalf("bad args: %s %v", code, p)
	}
	// Burst is 3 and one call has used it: the fourth call in a row is refused.
	var codes []string
	for range 4 {
		c, _ := callTool(t, cs, "search_documents", map[string]any{"query": "refund"}, "")
		codes = append(codes, c)
	}
	if codes[len(codes)-1] != "RATE_LIMITED" {
		t.Fatalf("burst never limited: %v", codes)
	}

	rows := e.auditRows(e.tenantA, "agent_id="+agent.id)
	got := map[string]int{}
	for _, r := range rows {
		got[r["decision"].(string)]++
	}
	if got["ALLOWED"] < 1 || got["DENIED"] != 2 || got["INVALID_ARGS"] != 1 || got["RATE_LIMITED"] < 1 {
		t.Fatalf("audit decisions %v", got)
	}
	for _, tc := range []struct{ trace, decision, stage string }{
		{"trace-ok", "ALLOWED", "execute"}, {"trace-denied", "DENIED", "grant"}, {"trace-invalid", "INVALID_ARGS", "validate"},
	} {
		rows := e.auditRows(e.tenantA, "trace_id="+tc.trace)
		if len(rows) != 1 || rows[0]["decision"] != tc.decision || rows[0]["stage"] != tc.stage {
			t.Fatalf("trace %s: %v", tc.trace, rows)
		}
		stages := rows[0]["stage_us"].(map[string]any)
		if _, ok := stages["authenticate"]; !ok {
			t.Fatalf("no per-stage latency: %v", stages)
		}
	}
	// The other tenant's admin sees none of it.
	if rows := e.auditRows(e.tenantB, "agent_id="+agent.id); len(rows) != 0 {
		t.Fatalf("tenant B sees tenant A's audit rows: %d", len(rows))
	}
}

// CD-014/CD-026: repeated refusals of one kind share one audit row, which
// GET /v1/audit returns with how many it summarises; each refused call still
// gets that row's id. Allowed calls keep a row each.
func TestRepeatedRefusalsAreSummarised(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, "search_documents")
	cs := e.session(e.agentToken(agent))
	refuse := func(trace string) (float64, bool) {
		res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "lookup_user",
			Arguments: map[string]any{"email": e.emailA}, Meta: sdk.Meta{"trace_id": trace}})
		if err != nil || !res.IsError {
			t.Fatalf("refused call: %v %v", res, err)
		}
		payload := map[string]any{}
		_ = json.Unmarshal([]byte(res.Content[0].(*sdk.TextContent).Text), &payload)
		if payload["code"] != "DENIED" || res.Meta["conduit/audit_id"] != payload["audit_id"] {
			t.Fatalf("refusal: %v meta %v", payload, res.Meta)
		}
		summarised, _ := res.Meta["conduit/audit_summarised"].(bool)
		return payload["audit_id"].(float64), summarised
	}
	first, summarised := refuse("trace-first")
	if summarised {
		t.Fatal("the first refusal was summarised")
	}
	for i := range 4 {
		id, summarised := refuse(fmt.Sprintf("trace-again-%d", i))
		if id != first || !summarised {
			t.Fatalf("repeat %d: audit id %v (first %v), summarised %v", i, id, first, summarised)
		}
	}
	for range 2 {
		if code, _ := callTool(t, cs, "search_documents", map[string]any{"query": "refund"}, ""); code != "ALLOWED" {
			t.Fatalf("allowed call: %s", code)
		}
	}

	rows := e.auditRows(e.tenantA, "agent_id="+agent.id)
	if len(rows) != 3 {
		t.Fatalf("%d audit rows, want 1 refusal + 2 allowed", len(rows))
	}
	for _, r := range rows {
		want := 0.0
		if r["decision"] == "DENIED" {
			want = 4
			if r["id"] != first || r["trace_id"] != "trace-first" {
				t.Fatalf("summary row %v", r)
			}
		}
		if r["suppressed_count"] != want {
			t.Fatalf("%s row: suppressed_count %v, want %v", r["decision"], r["suppressed_count"], want)
		}
	}
	// Filters still find it, and the other tenant sees nothing.
	if rows := e.auditRows(e.tenantA, "decision=DENIED&agent_id="+agent.id); len(rows) != 1 || rows[0]["suppressed_count"] != 4.0 {
		t.Fatalf("filtered: %v", rows)
	}
	if rows := e.auditRows(e.tenantB, "agent_id="+agent.id); len(rows) != 0 {
		t.Fatalf("tenant B sees %d rows", len(rows))
	}
}

func TestAuditLogIsAppendOnly(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA)
	callTool(t, e.session(e.agentToken(agent)), "search_documents", map[string]any{"query": "x"}, "")
	ctx := context.Background()
	for _, stmt := range []string{
		`UPDATE audit_events SET decision = 'ALLOWED' WHERE tenant_id = $1`,
		`DELETE FROM audit_events WHERE tenant_id = $1`,
	} {
		if _, err := e.st.Pool().Exec(ctx, stmt, e.tenantA); err == nil {
			t.Fatalf("audit log accepted: %s", stmt)
		}
	}
}

func TestAnAcmeAgentNeverReadsGlobex(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, "search_documents", "get_passage", "lookup_user")
	cs := e.session(e.agentToken(agent))

	for _, q := range []string{"refund policy", canary, "secret partner terms", "other tenant"} {
		_, payload := callTool(t, cs, "search_documents", map[string]any{"query": q, "limit": 20}, "")
		b, _ := json.Marshal(payload)
		if strings.Contains(string(b), canary) {
			t.Fatalf("search leaked the other tenant on %q", q)
		}
	}
	if code, _ := callTool(t, cs, "get_passage", map[string]any{"chunk_id": e.chunkB}, ""); code != "NOT_FOUND" {
		t.Fatalf("get_passage on another tenant's chunk: %s", code)
	}
	if code, p := callTool(t, cs, "get_passage", map[string]any{"chunk_id": e.chunkA}, ""); code != "ALLOWED" || p["chunk_id"] != e.chunkA {
		t.Fatalf("own chunk: %s %v", code, p)
	}
	if code, _ := callTool(t, cs, "lookup_user", map[string]any{"email": e.emailB}, ""); code != "NOT_FOUND" {
		t.Fatalf("lookup_user on another tenant's email: %s", code)
	}
	if code, _ := callTool(t, cs, "lookup_user", map[string]any{"email": "hank.scorpio@globex.example"}, ""); code != "NOT_FOUND" {
		t.Fatalf("lookup_user on the seeded globex email: %s", code)
	}
	if code, p := callTool(t, cs, "lookup_user", map[string]any{"email": strings.ToUpper(e.emailA)}, ""); code != "ALLOWED" || p["name"] != "Ann" {
		t.Fatalf("own directory: %s %v", code, p)
	}
	// Arguments can't name a tenant: the schemas refuse unknown properties.
	if code, _ := callTool(t, cs, "search_documents", map[string]any{"query": "refund", "tenant": e.tenantB}, ""); code != "INVALID_ARGS" {
		t.Fatalf("tenant smuggled in args: %s", code)
	}
}

func TestTokensNeverCross(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, "search_documents")
	agentTok := e.agentToken(agent)
	initBody := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}

	mcpStatus := func(token string) int {
		b, _ := json.Marshal(initBody)
		req, _ := http.NewRequest("POST", e.url+"/mcp", strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if s := mcpStatus(agentTok); s != 200 {
		t.Fatalf("agent token on /mcp: %d", s)
	}
	for name, tok := range map[string]string{
		"no token":                  "",
		"human token":               e.humanToken(e.tenantA, "conduit-api"),
		"human key, agent audience": e.humanToken(e.tenantA, "conduit"),
		"tampered agent token":      agentTok[:len(agentTok)-4] + "AAAA",
	} {
		if s := mcpStatus(tok); s != http.StatusUnauthorized {
			t.Fatalf("%s on /mcp: %d", name, s)
		}
	}
	for _, path := range []string{"/v1/agents", "/v1/tools", "/v1/grants", "/v1/audit", "/v1/documents", "/me"} {
		if s, _ := e.do("GET", path, agentTok, nil); s != http.StatusUnauthorized {
			t.Fatalf("agent token on %s: %d", path, s)
		}
	}
	if s, _ := e.do("POST", "/v1/agents", agentTok, map[string]string{"name": "x"}); s != http.StatusUnauthorized {
		t.Fatalf("agent token creating agents: %d", s)
	}
}

func TestRevocationIsImmediate(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, "search_documents")
	tok := e.agentToken(agent)
	cs := e.session(tok)
	if code, _ := callTool(t, cs, "search_documents", map[string]any{"query": "refund"}, ""); code != "ALLOWED" {
		t.Fatalf("before revoke: %s", code)
	}
	// Another tenant can't revoke it.
	if s, _ := e.do("POST", "/v1/agents/"+agent.id+"/revoke", e.humanToken(e.tenantB, "conduit-api"), nil); s != http.StatusNotFound {
		t.Fatalf("cross-tenant revoke: %d", s)
	}
	if s, _ := e.do("POST", "/v1/agents/"+agent.id+"/revoke", e.humanToken(e.tenantA, "conduit-api"), nil); s != 200 {
		t.Fatalf("revoke: %d", s)
	}
	// Same unexpired token, next call: 401 at the edge.
	if _, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "search_documents", Arguments: map[string]any{"query": "x"}}); err == nil {
		t.Fatal("revoked agent's call went through")
	}
	// And no new token.
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {agent.clientID}, "client_secret": {agent.secret}}
	resp, _ := http.PostForm(e.url+"/oauth/token", form)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked agent got a token: %d", resp.StatusCode)
	}
}

func TestOAuthTokenEndpoint(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA)
	post := func(contentType, body string, basic bool) (int, map[string]any) {
		req, _ := http.NewRequest("POST", e.url+"/oauth/token", strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		if basic {
			req.SetBasicAuth(agent.clientID, agent.secret)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out := map[string]any{}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	form := "grant_type=client_credentials&client_id=" + agent.clientID + "&client_secret=" + agent.secret
	cases := []struct {
		name, ct, body string
		basic          bool
		status         int
	}{
		{"form", "application/x-www-form-urlencoded", form, false, 200},
		{"json", "application/json", fmt.Sprintf(`{"grant_type":"client_credentials","client_id":%q,"client_secret":%q}`, agent.clientID, agent.secret), false, 200},
		{"basic", "application/x-www-form-urlencoded", "grant_type=client_credentials", true, 200},
		{"wrong secret", "application/x-www-form-urlencoded", "grant_type=client_credentials&client_id=" + agent.clientID + "&client_secret=cs_wrong", false, 401},
		{"unknown client", "application/x-www-form-urlencoded", "grant_type=client_credentials&client_id=agt_nobody&client_secret=x", false, 401},
		{"wrong grant", "application/x-www-form-urlencoded", "grant_type=password&client_id=" + agent.clientID, false, 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, body := post(tc.ct, tc.body, tc.basic)
			if status != tc.status {
				t.Fatalf("got %d %v", status, body)
			}
			if status == 200 {
				claims, err := e.tokens.Verify(body["access_token"].(string))
				if err != nil || claims.AgentID != agent.id || claims.Tenant != e.tenantA || body["token_type"] != "Bearer" {
					t.Fatalf("bad token: %v %+v", err, claims)
				}
			}
		})
	}
	status, jwks := e.do("GET", "/.well-known/jwks.json", "", nil)
	keys, _ := jwks["keys"].([]any)
	if status != 200 || len(keys) != 1 || keys[0].(map[string]any)["kid"] == nil || keys[0].(map[string]any)["d"] != nil {
		t.Fatalf("jwks: %d %v", status, jwks)
	}
}

func TestAdminAPIIsTenantScoped(t *testing.T) {
	e := newEnv(t, generous)
	agent := e.createAgent(e.tenantA, "search_documents")
	other := e.humanToken(e.tenantB, "conduit-api")
	if s, body := e.do("GET", "/v1/agents", other, nil); s != 200 || len(body["agents"].([]any)) != 0 {
		t.Fatalf("tenant B lists tenant A's agents: %d %v", s, body)
	}
	if s, _ := e.do("POST", "/v1/grants", other, map[string]string{"agent_id": agent.id, "tool": "lookup_user"}); s != http.StatusNotFound {
		t.Fatalf("tenant B granted on tenant A's agent: %d", s)
	}
	if s, _ := e.do("DELETE", "/v1/grants?agent_id="+agent.id+"&tool=search_documents", other, nil); s != http.StatusNotFound {
		t.Fatalf("tenant B removed tenant A's grant: %d", s)
	}
	if s, _ := e.do("GET", "/v1/agents", e.humanToken("", "conduit-api"), nil); s != http.StatusForbidden {
		t.Fatalf("no-workspace user: %d", s)
	}
	own := e.humanToken(e.tenantA, "conduit-api")
	if s, body := e.do("GET", "/v1/agents", own, nil); s != 200 || strings.Contains(fmt.Sprint(body), agent.secret) {
		t.Fatalf("list agents: %d (secret must never be listed)", s)
	}
	if s, _ := e.do("DELETE", "/v1/grants?agent_id="+agent.id+"&tool=search_documents", own, nil); s != http.StatusNoContent {
		t.Fatalf("delete own grant: %d", s)
	}
	if s, body := e.do("GET", "/v1/tools", own, nil); s != 200 || len(body["tools"].([]any)) < 3 {
		t.Fatalf("tools: %d %v", s, body)
	}
}
