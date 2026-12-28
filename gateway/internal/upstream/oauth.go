package upstream

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

type oauthPending struct {
	oauthRegistration
	Verifier string
}

type oauthTokens struct {
	oauthRegistration
	Access, Refresh string
}

func oauthAAD(tenant, id, purpose string) []byte {
	return []byte(tenant + "|upstream_oauth|" + id + "|" + purpose)
}

func oauthHash(v string) []byte {
	sum := sha256.Sum256([]byte(v))
	return sum[:]
}

func (s *Service) oauthSeal(tenant, id, purpose string, v any) ([]byte, error) {
	if s.box == nil {
		return nil, ErrNoSecretsKey
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return s.box.Seal(raw, oauthAAD(tenant, id, purpose))
}

func (s *Service) oauthOpen(tenant, id, purpose string, sealed []byte, v any) error {
	if s.box == nil {
		return ErrNoSecretsKey
	}
	raw, err := s.box.Open(sealed, oauthAAD(tenant, id, purpose))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

func (s *Service) StartOAuth(ctx context.Context, tenant, id, user, browser, clientID, secret string) (string, error) {
	if s.box == nil || s.oauthRedirect == "" {
		return "", ErrNoSecretsKey
	}
	if !uuidPattern.MatchString(id) {
		return "", store.ErrNotFound
	}
	if len(browser) < 32 || len(browser) > 120 || len(clientID) > 2048 || len(secret) > 8192 ||
		strings.ContainsAny(clientID+secret, "\x00\r\n") || (secret != "" && clientID == "") {
		return "", invalid("The OAuth client details or browser session are invalid.")
	}
	var resource string
	err := s.pool.QueryRow(ctx, `SELECT url FROM mcp_upstreams WHERE tenant_id=$1 AND id=$2::uuid AND auth_kind='oauth'`, tenant, id).Scan(&resource)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", store.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	meta, scope, err := s.discoverOAuth(ctx, resource)
	if err != nil {
		return "", err
	}
	destination, err := s.browserEndpoint(ctx, meta.AuthorizationEndpoint)
	if err != nil {
		return "", invalid("The authorization URL is unsafe or unavailable.")
	}
	current := oauthRegistration{
		Issuer: meta.Issuer, Authorization: meta.AuthorizationEndpoint, Token: meta.TokenEndpoint, Revoke: meta.RevocationEndpoint,
		Resource: resource, Redirect: s.oauthRedirect, Scope: scope, RequireIssuer: meta.AuthorizationResponseIssParameterSupported,
	}
	if clientID != "" {
		current.ClientID, current.ClientSecret = clientID, secret
		current.AuthMethod = authMethod(secret, meta.TokenEndpointAuthMethodsSupported)
		if current.AuthMethod == "" {
			return "", invalid("The OAuth issuer does not accept this client authentication method.")
		}
	} else {
		var previous []byte
		err := s.pool.QueryRow(ctx, `SELECT sealed FROM upstream_oauth WHERE upstream_id=$1::uuid`, id).Scan(&previous)
		var saved oauthTokens
		if err == nil && s.oauthOpen(tenant, id, "credentials", previous, &saved) == nil &&
			saved.Issuer == current.Issuer && saved.Token == current.Token && saved.Redirect == current.Redirect &&
			saved.AuthMethod == authMethod(saved.ClientSecret, meta.TokenEndpointAuthMethodsSupported) {
			current.ClientID, current.ClientSecret, current.AuthMethod = saved.ClientID, saved.ClientSecret, saved.AuthMethod
		} else if err := s.registerOAuth(ctx, meta, &current); err != nil {
			return "", err
		}
	}
	current.RevokeMethod = authMethod(current.ClientSecret, meta.RevocationEndpointAuthMethodsSupported)
	stateBytes := make([]byte, 32)
	_, _ = rand.Read(stateBytes)
	state := base64.RawURLEncoding.EncodeToString(stateBytes)
	verifier := oauth2.GenerateVerifier()
	sealed, err := s.oauthSeal(tenant, id, "state", oauthPending{oauthRegistration: current, Verifier: verifier})
	if err != nil {
		return "", err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var bound string
		err := tx.QueryRow(ctx, `SELECT url FROM mcp_upstreams WHERE tenant_id=$1 AND id=$2::uuid AND auth_kind='oauth' FOR UPDATE`, tenant, id).Scan(&bound)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && resource != bound) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM upstream_oauth_states WHERE upstream_id=$1::uuid`, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO upstream_oauth_states (upstream_id,state_hash,browser_hash,user_id,sealed,expires_at)
			VALUES ($1::uuid,$2,$3,$4,$5,now()+interval '10 minutes')`, id, oauthHash(state), oauthHash(browser), user, sealed)
		return err
	})
	if err != nil {
		return "", err
	}
	q := destination.Query()
	q.Set("state", state)
	q.Set("client_id", current.ClientID)
	q.Set("redirect_uri", current.Redirect)
	q.Set("resource", resource)
	q.Set("response_type", "code")
	q.Set("code_challenge_method", "S256")
	q.Set("code_challenge", oauth2.S256ChallengeFromVerifier(verifier))
	if scope != "" {
		q.Set("scope", scope)
	}
	destination.RawQuery = q.Encode()
	return destination.String(), nil
}

func (s *Service) FinishOAuth(ctx context.Context, tenant, state, browser, code, issuer string, by adminlog.Actor) (string, error) {
	if len(state) != 43 || len(browser) < 32 || len(browser) > 120 || len(code) == 0 || len(code) > 8192 {
		return "", invalid("This OAuth sign-in is invalid or expired. Start again from Tools.")
	}
	stateHash, browserHash := oauthHash(state), oauthHash(browser)
	var id string
	err := s.pool.QueryRow(ctx, `
		SELECT u.id::text FROM upstream_oauth_states p JOIN mcp_upstreams u ON u.id=p.upstream_id
		WHERE u.tenant_id=$1 AND p.state_hash=$2 AND p.browser_hash=$3 AND p.user_id=$4 AND p.expires_at>now()`,
		tenant, stateHash, browserHash, by.ID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", invalid("This OAuth sign-in is invalid or expired. Start again from Tools.")
	}
	if err != nil {
		return "", err
	}
	// Once the code exchange starts, keep the transaction alive long enough
	// to save the response even if the browser closes.
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*oauthTimeout)
	defer cancel()
	var exchangeErr error
	err = pgx.BeginFunc(keep, s.pool, func(tx pgx.Tx) error {
		var resource string
		err := tx.QueryRow(keep, `SELECT url FROM mcp_upstreams WHERE tenant_id=$1 AND id=$2::uuid AND auth_kind='oauth' FOR UPDATE`, tenant, id).Scan(&resource)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		var sealed []byte
		err = tx.QueryRow(keep, `
			DELETE FROM upstream_oauth_states WHERE upstream_id=$1::uuid AND state_hash=$2 AND browser_hash=$3
			  AND user_id=$4 AND expires_at>now() RETURNING sealed`, id, stateHash, browserHash, by.ID).Scan(&sealed)
		if errors.Is(err, pgx.ErrNoRows) {
			return invalid("This OAuth sign-in is invalid or expired. Start again from Tools.")
		}
		if err != nil {
			return err
		}
		var pending oauthPending
		if err = s.oauthOpen(tenant, id, "state", sealed, &pending); err != nil {
			return err
		}
		if resource != pending.Resource || (issuer == "" && pending.RequireIssuer) || (issuer != "" && issuer != pending.Issuer) {
			exchangeErr = invalid("The OAuth issuer did not match the sign-in. Start again from Tools.")
			return nil
		}
		values := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {pending.Verifier}, "redirect_uri": {pending.Redirect}}
		token, err := s.oauthExchange(keep, pending.oauthRegistration, values)
		if err != nil {
			exchangeErr = invalid("The OAuth issuer did not complete sign-in. Try reconnecting from Tools.")
			return nil
		}
		if err = s.storeOAuth(keep, tx, tenant, id, token, pending.oauthRegistration, ""); err != nil {
			return err
		}
		if _, err = tx.Exec(keep, `
			UPDATE mcp_upstreams SET status='pending',last_error=NULL,next_sync_at=now(),lease_until=NULL,updated_at=clock_timestamp()
			WHERE id=$1::uuid`, id); err != nil {
			return err
		}
		return adminlog.Record(keep, tx, by.For(tenant, adminlog.UpstreamUpdate, adminlog.TargetUpstream, id,
			map[string]any{"changed": []string{"oauth_connection"}}))
	})
	if err != nil {
		return "", err
	}
	if exchangeErr != nil {
		return "", exchangeErr
	}
	s.client.Forget(id)
	s.changed(tenant)
	_, _ = s.SyncNow(ctx, tenant, id)
	return id, nil
}

type tokenReply struct {
	Access  string      `json:"access_token"`
	Refresh string      `json:"refresh_token"`
	Type    string      `json:"token_type"`
	Expiry  json.Number `json:"expires_in"`
	Scope   string
}

func (s *Service) oauthForm(ctx context.Context, endpoint, method, clientID, secret string, values url.Values) (*http.Response, error) {
	if _, err := s.oauthURL(endpoint); err != nil {
		return nil, err
	}
	switch method {
	case "none":
		values.Set("client_id", clientID)
	case "client_secret_post":
		values.Set("client_id", clientID)
		values.Set("client_secret", secret)
	case "client_secret_basic":
	default:
		return nil, errors.New("unsupported client authentication")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(values.Encode()))
	if err != nil {
		return nil, err
	}
	if method == "client_secret_basic" {
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(secret))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return s.oauthHTTP.Do(req)
}

func (s *Service) oauthExchange(ctx context.Context, r oauthRegistration, values url.Values) (tokenReply, error) {
	values.Set("resource", r.Resource)
	var t tokenReply
	res, err := s.oauthForm(ctx, r.Token, r.AuthMethod, r.ClientID, r.ClientSecret, values)
	if err != nil {
		return t, err
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return t, fmt.Errorf("OAuth token endpoint returned %d", res.StatusCode)
	}
	err = decodeOAuthJSON(res, &t)
	if err != nil || !strings.EqualFold(t.Type, "bearer") || len(t.Access) == 0 || len(t.Access) > 32<<10 || len(t.Refresh) > 32<<10 ||
		strings.ContainsAny(t.Scope, "\x00\r\n") || strings.IndexFunc(t.Access, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0 {
		return t, errors.New("invalid OAuth token response")
	}
	return t, nil
}

func (s *Service) storeOAuth(ctx context.Context, tx pgx.Tx, tenant, id string, t tokenReply, r oauthRegistration, refresh string) error {
	var expires *time.Time
	if seconds, err := t.Expiry.Int64(); err == nil && seconds > 0 {
		at := time.Now().Add(time.Duration(min(seconds, 31536000)) * time.Second)
		expires = &at
	}
	if t.Scope != "" {
		r.Scope = t.Scope
	}
	if t.Refresh == "" {
		t.Refresh = refresh
	}
	sealed, err := s.oauthSeal(tenant, id, "credentials", oauthTokens{oauthRegistration: r, Access: t.Access, Refresh: t.Refresh})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO upstream_oauth (upstream_id,sealed,expires_at,scopes) VALUES ($1::uuid,$2,$3,$4)
		ON CONFLICT (upstream_id) DO UPDATE SET sealed=excluded.sealed,expires_at=excluded.expires_at,scopes=excluded.scopes,failed=false`,
		id, sealed, expires, r.Scope)
	return err
}

var oauthNeeded = &Error{Code: tools.CodeUpstreamAuth, msg: "Reconnect this MCP server from Tools."}

func (s *Service) oauthAccess(ctx context.Context, tenant, id, resource string) (string, error) {
	var sealed []byte
	var expires *time.Time
	var failed bool
	err := s.pool.QueryRow(ctx, `SELECT sealed,expires_at,failed FROM upstream_oauth WHERE upstream_id=$1::uuid`, id).Scan(&sealed, &expires, &failed)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && failed) {
		return "", oauthNeeded
	}
	if err != nil {
		return "", err
	}
	if expires == nil || time.Until(*expires) > 30*time.Second {
		var tokens oauthTokens
		if s.oauthOpen(tenant, id, "credentials", sealed, &tokens) != nil || tokens.Resource != resource {
			return "", oauthNeeded
		}
		return tokens.Access, nil
	}
	return s.refreshOAuth(ctx, tenant, id, resource)
}

func (s *Service) refreshOAuth(ctx context.Context, tenant, id, resource string) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*oauthTimeout)
	defer cancel()
	var access string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockOAuthServer(ctx, tx, tenant, id); err != nil {
			return err
		}
		var sealed []byte
		var failed bool
		var expiry *time.Time
		err := tx.QueryRow(ctx, `SELECT sealed,expires_at,failed FROM upstream_oauth WHERE upstream_id=$1::uuid FOR UPDATE`, id).Scan(&sealed, &expiry, &failed)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && failed) {
			return oauthNeeded
		}
		if err != nil {
			return err
		}
		var old oauthTokens
		if s.oauthOpen(tenant, id, "credentials", sealed, &old) != nil || old.Resource != resource {
			return oauthNeeded
		}
		if expiry == nil || time.Until(*expiry) > 30*time.Second {
			access = old.Access
			return nil
		}
		if old.Refresh == "" {
			return s.failOAuth(ctx, tx, tenant, id)
		}
		res, err := s.oauthExchange(ctx, old.oauthRegistration, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {old.Refresh}})
		if err != nil {
			return s.failOAuth(ctx, tx, tenant, id)
		}
		access = res.Access
		return s.storeOAuth(ctx, tx, tenant, id, res, old.oauthRegistration, old.Refresh)
	})
	if err == nil && access == "" {
		err = oauthNeeded
	}
	return access, err
}

func lockOAuthServer(ctx context.Context, tx pgx.Tx, tenant, id string) error {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT true FROM mcp_upstreams WHERE tenant_id=$1 AND id=$2::uuid AND auth_kind='oauth' FOR UPDATE`, tenant, id).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return oauthNeeded
	}
	return err
}

func (s *Service) failOAuth(ctx context.Context, tx pgx.Tx, tenant, id string) error {
	tag, err := tx.Exec(ctx, `UPDATE upstream_oauth SET failed=true WHERE upstream_id=$1::uuid AND NOT failed`, id)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	var name string
	err = tx.QueryRow(ctx, `UPDATE mcp_upstreams SET status='auth_failed',last_error=$3,updated_at=clock_timestamp(),lease_until=NULL WHERE tenant_id=$1 AND id=$2::uuid RETURNING name`,
		tenant, id, oauthNeeded.msg).Scan(&name)
	if err != nil {
		return err
	}
	if s.OAuthFailed != nil {
		return s.OAuthFailed(ctx, tx, tenant, id, name)
	}
	return nil
}

func (s *Service) oauthRejected(ctx context.Context, tenant, id, token string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockOAuthServer(ctx, tx, tenant, id); err != nil {
			return err
		}
		var sealed []byte
		err := tx.QueryRow(ctx, `SELECT sealed FROM upstream_oauth WHERE upstream_id=$1::uuid AND NOT failed`, id).Scan(&sealed)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var current oauthTokens
		if err = s.oauthOpen(tenant, id, "credentials", sealed, &current); err != nil {
			return err
		}
		if current.Access != token {
			return nil
		}
		return s.failOAuth(ctx, tx, tenant, id)
	})
	if err != nil && !errors.Is(err, oauthNeeded) {
		s.log.Warn("could not record upstream authorization failure", "upstream", id)
	}
}

func (s *Service) revokeOAuth(ctx context.Context, tenant, id string, sealed []byte) {
	if len(sealed) == 0 {
		return
	}
	var t oauthTokens
	if s.oauthOpen(tenant, id, "credentials", sealed, &t) != nil || t.Revoke == "" || t.RevokeMethod == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oauthTimeout)
	defer cancel()
	token, hint := t.Access, "access_token"
	if t.Refresh != "" {
		token, hint = t.Refresh, "refresh_token"
	}
	res, err := s.oauthForm(ctx, t.Revoke, t.RevokeMethod, t.ClientID, t.ClientSecret, url.Values{"token": {token}, "token_type_hint": {hint}})
	if err != nil {
		s.log.Warn("upstream token revocation could not reach issuer", "upstream", id)
		return
	}
	_ = res.Body.Close()
	if res.StatusCode/100 != 2 {
		s.log.Warn("upstream token revocation refused", "upstream", id, "status", res.StatusCode)
	}
}

func (s *Service) recordOAuthReject(ctx context.Context, tenant, id string, target Target, err error) {
	var e *Error
	if target.OAuth && errors.As(err, &e) && e.Code == tools.CodeUpstreamAuth {
		s.oauthRejected(ctx, tenant, id, strings.TrimPrefix(target.Value, "Bearer "))
	}
}
