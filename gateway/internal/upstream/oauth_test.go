package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/netguard"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

func TestOAuthBrowserBindingRefreshAndRevocation(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "oauth_upstream")
	runtimePool := testdb.Login(t, pool, "conduit_gateway")
	var current atomic.Value
	current.Store("")
	var refreshes, exchanges, registrations, revocations, notices atomic.Int32
	var revoked atomic.Bool
	var challenge atomic.Value
	var fake *httptest.Server
	fake = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		issuer := base + "/issuer"
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+base+`/resource", scope="tools:read"`)
			// Sync runs a real initialization attempt. The fake always refuses
			// anonymous requests, then returns a protocol error for OAuth.
			if r.Header.Get("Authorization") == "Bearer "+current.Load().(string) && current.Load().(string) != "" {
				w.WriteHeader(http.StatusBadRequest)
			} else {
				w.WriteHeader(http.StatusUnauthorized)
			}
		case "/resource":
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": base + "/mcp", "authorization_servers": []string{issuer}})
		case "/.well-known/oauth-authorization-server/issuer":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer": issuer, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token",
				"registration_endpoint": base + "/register", "revocation_endpoint": base + "/revoke",
				"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"},
				"token_endpoint_auth_methods_supported": []string{"none"}, "authorization_response_iss_parameter_supported": true,
			})
		case "/register":
			registrations.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"client_id":"fake-client","token_endpoint_auth_method":"none","redirect_uris":["https://conduit.example/oauth/upstream/callback"]}`)
		case "/token":
			_ = r.ParseForm()
			if r.Form.Get("resource") != base+"/mcp" || r.Form.Get("client_id") != "fake-client" {
				t.Error("token request missing resource or client binding")
			}
			switch r.Form.Get("grant_type") {
			case "authorization_code":
				exchanges.Add(1)
				if challenge.Load() != oauth2.S256ChallengeFromVerifier(r.Form.Get("code_verifier")) ||
					r.Form.Get("redirect_uri") != "https://conduit.example/oauth/upstream/callback" {
					t.Error("invalid code exchange")
				}
				current.Store("access-original")
				_, _ = io.WriteString(w, `{"access_token":"access-original","refresh_token":"refresh-original","expires_in":600,"token_type":"Bearer"}`)
			case "refresh_token":
				refreshes.Add(1)
				if revoked.Load() {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
					return
				}
				if r.Form.Get("refresh_token") != "refresh-original" {
					t.Error("incorrect refresh token")
				}
				time.Sleep(100 * time.Millisecond)
				current.Store("access-rotated")
				_, _ = io.WriteString(w, `{"access_token":"access-rotated","refresh_token":"refresh-rotated","expires_in":600,"token_type":"bearer"}`)
			}
		case "/revoke":
			revocations.Add(1)
			_ = r.ParseForm()
			if r.Form.Get("token") != "refresh-rotated" || r.Form.Get("token_type_hint") != "refresh_token" {
				t.Error("rotated grant was not revoked")
			}
		default:
			http.NotFound(w, r)
		}
	}))
	fake.Start()
	defer fake.Close()

	box, _ := secrets.FromEnv("", true)
	options := Options{Guard: netguard.Policy{AllowAll: true}, WebURL: "https://conduit.example", MaxServers: 10, CallTimeout: time.Second, Interval: time.Hour}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s, other := New(runtimePool, box, options, log), New(runtimePool, box, options, log)
	s.OAuthFailed = func(context.Context, pgx.Tx, string, string, string) error { notices.Add(1); return nil }
	other.OAuthFailed = s.OAuthFailed
	by := adminlog.Actor{ID: "owner"}
	resource := fake.URL + "/mcp"
	id, _, err := s.Add(ctx, tenant, Input{Slug: "oauth", Name: "OAuth", URL: resource, Auth: Auth{Kind: AuthOAuth}}, by)
	if err != nil {
		t.Fatal(err)
	}
	browser := strings.Repeat("b", 43)
	start := func() string {
		t.Helper()
		link, err := s.StartOAuth(ctx, tenant, id, by.ID, browser, "", "")
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(link)
		q := u.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("resource") != resource || q.Get("scope") != "tools:read" {
			t.Fatal(link)
		}
		challenge.Store(q.Get("code_challenge"))
		return q.Get("state")
	}
	issuer := fake.URL + "/issuer"
	state := start()
	if _, err = s.FinishOAuth(ctx, tenant, state, strings.Repeat("x", 43), "code", issuer, by); err == nil {
		t.Fatal("wrong browser accepted")
	}
	if _, err = s.FinishOAuth(ctx, tenant, state, browser, "code", issuer, adminlog.Actor{ID: "other"}); err == nil {
		t.Fatal("wrong user accepted")
	}
	if _, err = s.FinishOAuth(ctx, tenant, state, browser, "code", fake.URL+"/swapped", by); err == nil || exchanges.Load() != 0 {
		t.Fatal("wrong issuer code was redeemed")
	}
	if _, err = s.FinishOAuth(ctx, tenant, state, browser, "code", issuer, by); err == nil {
		t.Fatal("consumed state replay")
	}
	state = start()
	if got, err := s.FinishOAuth(ctx, tenant, state, browser, "code", issuer, by); err != nil || got != id {
		t.Fatalf("callback %s: %v", got, err)
	}
	if _, err = s.FinishOAuth(ctx, tenant, state, browser, "code", issuer, by); err == nil || exchanges.Load() != 1 {
		t.Fatal("accepted state replay")
	}
	if _, err = s.StartOAuth(ctx, tenant, id, by.ID, browser, "", ""); err != nil || registrations.Load() != 2 {
		t.Fatalf("persisted client registration not reused: %v", err)
	}
	expire := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE upstream_oauth SET expires_at=now()-interval '1 second' WHERE upstream_id=$1::uuid`, id); err != nil {
			t.Fatal(err)
		}
	}
	expire()
	var wg sync.WaitGroup
	for _, service := range []*Service{s, other} {
		wg.Go(func() {
			token, err := service.oauthAccess(ctx, tenant, id, resource)
			if err != nil || token != "access-rotated" {
				t.Errorf("refresh: %s %v", token, err)
			}
		})
	}
	wg.Wait()
	if refreshes.Load() != 1 {
		t.Fatalf("refreshes: %d", refreshes.Load())
	}
	expire()
	revoked.Store(true)
	for _, service := range []*Service{s, other} {
		if _, err := service.oauthAccess(ctx, tenant, id, resource); !errors.Is(err, oauthNeeded) {
			t.Fatalf("revoked access: %v", err)
		}
	}
	got, _, err := s.Get(ctx, tenant, id)
	if err != nil || got.Status != StatusAuthFailed || notices.Load() != 1 || refreshes.Load() != 2 {
		t.Fatalf("revoked grant %+v: %v", got, err)
	}
	if err = s.Delete(ctx, tenant, id, by); err != nil || revocations.Load() != 1 {
		t.Fatalf("delete did not revoke grant: %v", err)
	}
}

func TestOAuthDiscoveredURLsUseNetworkGuard(t *testing.T) {
	s := New(nil, nil, Options{}, slog.Default())
	for _, raw := range []string{"https://169.254.169.254/latest/meta-data", "https://127.0.0.1/token", "https://[::ffff:169.254.169.254]/", "javascript:alert(1)", "https://user@issuer.example/token", "http://issuer.example/token"} {
		if _, err := s.oauthURL(raw); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	guarded := New(nil, nil, Options{Guard: netguard.Policy{Private: nil}}, slog.Default())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := guarded.browserEndpoint(ctx, "https://localhost/token"); err == nil {
		t.Error("authorization DNS bypassed policy")
	}
}
