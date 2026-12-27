// Package auth verifies the identities that reach the gateway.
//
// Human tokens are minted by the web app (Better Auth's JWT plugin) and
// verified here against its JWKS. Only claims from a token whose signature,
// issuer, audience and expiry all check out are trusted: nothing from the
// request body, a query string or an unverified header is used for identity.
//
// Machine (agent) tokens are a different audience, issued by the gateway from
// its own key, and are never accepted by this verifier. Keeping the two apart
// is what stops an agent from reaching a human-only endpoint such as approvals.
package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lestrrat-go/httprc/v3"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jws"
	"github.com/lestrrat-go/jwx/v3/jwt"
)

// Asymmetric algorithms only. An HMAC alg would let anyone holding the public
// JWKS mint tokens (key confusion), and "none" needs no key at all.
var allowedAlgs = map[string]bool{"EdDSA": true, "ES256": true, "RS256": true, "PS256": true}

var (
	// ErrInvalidToken covers every caller-side failure: bad signature, expired,
	// wrong issuer or audience, unknown kid, malformed. The caller gets 401 and
	// no detail, because the difference is useful to an attacker and to nobody else.
	ErrInvalidToken = errors.New("invalid token")
	// ErrKeysUnavailable means the key set could not be fetched: our problem, 503.
	ErrKeysUnavailable = errors.New("key set unavailable")
)

// KeySource hands back the current public keys. The production implementation
// caches and refreshes over HTTP; tests inject a static set.
type KeySource interface {
	Keys(ctx context.Context) (jwk.Set, error)
}

type HumanVerifier struct {
	keys        KeySource
	issuer      string
	audience    string
	tenantClaim string
}

func NewHumanVerifier(keys KeySource, issuer, audience, tenantClaim string) *HumanVerifier {
	return &HumanVerifier{keys: keys, issuer: issuer, audience: audience, tenantClaim: tenantClaim}
}

// Ready reports whether the web app's signing keys are loaded (/readyz):
// without them no person's token verifies.
func (v *HumanVerifier) Ready(ctx context.Context) error {
	set, err := v.keys.Keys(ctx)
	if err != nil {
		return err
	}
	if set == nil || set.Len() == 0 {
		return errEmptyKeySet
	}
	return nil
}

var errEmptyKeySet = errors.New("the key set is empty")

func (v *HumanVerifier) Verify(ctx context.Context, token string) (Principal, error) {
	// Check the algorithm before verification: jwt.Parse picks its verifier from
	// the key set, but rejecting the header up front keeps "we only accept these
	// four algorithms" one readable line instead of a property of the key set.
	msg, err := jws.Parse([]byte(token))
	if err != nil {
		return Principal{}, ErrInvalidToken
	}
	sigs := msg.Signatures()
	if len(sigs) != 1 {
		return Principal{}, ErrInvalidToken
	}
	alg, ok := sigs[0].ProtectedHeaders().Algorithm()
	if !ok || !allowedAlgs[alg.String()] {
		return Principal{}, ErrInvalidToken
	}

	set, err := v.keys.Keys(ctx)
	if err != nil {
		return Principal{}, fmt.Errorf("%w: %w", ErrKeysUnavailable, err)
	}
	// A kid we have never seen usually means the web app rotated its signing
	// key since our last fetch. Refetch once instead of refusing every user
	// until the background refresh comes round. A known kid with a bad
	// signature is a forgery, not a rotation, so it never triggers a fetch.
	if kid, ok := sigs[0].ProtectedHeaders().KeyID(); ok && kid != "" {
		if _, known := set.LookupKeyID(kid); !known {
			if r, ok := v.keys.(Refresher); ok {
				if fresh, err := r.Refresh(ctx); err == nil {
					set = fresh
				}
			}
		}
	}

	parsed, err := jwt.Parse([]byte(token),
		jwt.WithKeySet(set),
		jwt.WithValidate(true),
		jwt.WithIssuer(v.issuer),
		jwt.WithAudience(v.audience),
		jwt.WithRequiredClaim("sub"),
		jwt.WithRequiredClaim("iss"),
		jwt.WithRequiredClaim("aud"),
		jwt.WithRequiredClaim("exp"),
		jwt.WithRequiredClaim("iat"),
		jwt.WithAcceptableSkew(10*time.Second),
	)
	if err != nil {
		return Principal{}, ErrInvalidToken
	}

	// Missing or "user" (tokens from before roles existed) is a member; an
	// unknown role, or a role that is not a string, is refused.
	rawRole, err := claimString(parsed, "role")
	if err != nil {
		return Principal{}, ErrInvalidToken
	}
	role, ok := ParseRole(rawRole)
	if !ok {
		return Principal{}, ErrInvalidToken
	}
	sub, hasSub := parsed.Subject()
	if !hasSub || sub == "" {
		return Principal{}, ErrInvalidToken
	}

	// The tenant claim is null until onboarding names a workspace.
	var tenant string
	if err := parsed.Get(v.tenantClaim, &tenant); err != nil {
		tenant = ""
	}
	// Display only: a malformed name or email is dropped, not fatal.
	name, _ := claimString(parsed, "name")
	email, _ := claimString(parsed, "email")
	return Principal{
		Kind: KindHuman, Subject: sub, Role: role, Tenant: tenant,
		Groups: groupsClaim(parsed), Name: clip(name), Email: clip(email),
		AdminCount: adminsClaim(parsed),
	}, nil
}

// adminsClaim reads the optional "admins" claim: a whole number of owners and
// admins in the workspace. Anything else (absent, null, negative, a string)
// is 0, unknown.
func adminsClaim(t jwt.Token) int {
	if !t.Has("admins") {
		return 0
	}
	var raw any
	if err := t.Get("admins", &raw); err != nil {
		return 0
	}
	n, ok := raw.(float64)
	if !ok || n < 1 || n > 1e6 || n != float64(int(n)) {
		return 0
	}
	return int(n)
}

// claimString reads an optional string claim. Absent or null is "", nil; a
// value of another type is an error.
func claimString(t jwt.Token, name string) (string, error) {
	if !t.Has(name) {
		return "", nil
	}
	var raw any
	if err := t.Get(name, &raw); err != nil {
		return "", err
	}
	switch v := raw.(type) {
	case nil:
		return "", nil
	case string:
		return v, nil
	}
	return "", fmt.Errorf("claim %s is not a string", name)
}

// groupsClaim reads the optional "groups" claim: non-empty strings, without
// duplicates, at most MaxGroups of them.
func groupsClaim(t jwt.Token) []string {
	var raw []any
	if err := t.Get("groups", &raw); err != nil {
		return nil
	}
	var groups []string
	seen := map[string]bool{}
	for _, g := range raw {
		name, ok := g.(string)
		if !ok || name == "" || len(name) > maxClaimLen || seen[name] {
			continue
		}
		seen[name] = true
		groups = append(groups, name)
		if len(groups) == MaxGroups {
			break
		}
	}
	return groups
}

// BearerToken pulls the credential out of an Authorization header.
func BearerToken(r *http.Request) (string, bool) {
	header := r.Header.Get("Authorization")
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "bearer") || strings.TrimSpace(token) == "" {
		return "", false
	}
	return strings.TrimSpace(token), true
}

// Refresher is a KeySource that can refetch its keys on demand, used when a
// token names a kid the cached set doesn't have.
type Refresher interface {
	Refresh(ctx context.Context) (jwk.Set, error)
}

// refreshEvery caps on-demand refetches. Anyone can send a token with a made-up
// kid, so without a cap each one would cost a request to the web app.
const refreshEvery = 30 * time.Second

// RemoteKeySet caches the web app's JWKS and refreshes it in the background,
// so a key rotation does not need a redeploy and every request does not need a fetch.
//
// It never holds up the gateway's start: the web app may be down, or on
// another host, when the gateway starts, and nothing an agent does needs its
// keys. Until the first fetch succeeds, Keys returns an error (people's
// requests get 503, never an unverified pass) and a background loop retries
// with backoff, from firstFetchRetry up to firstFetchMaxRetry. /readyz stays
// 200 meanwhile, so a wrong AUTH_JWKS_URL doesn't fail a deploy's health
// check: after firstFetchStuck each failure is logged as an error that names
// the URL.
type RemoteKeySet struct {
	cache *jwk.Cache
	url   string
	log   *slog.Logger

	// mu makes on-demand refreshes single-flight: callers that arrive during a
	// fetch wait for it and then reuse its result instead of fetching again.
	mu          sync.Mutex
	lastRefresh time.Time
}

// Backoff of the first fetch, how long one fetch may take, and how long the
// keys may stay missing before that is an error rather than a warning (a web
// app that starts slowly is normal; five minutes is a wrong URL or a broken
// web app). Variables so tests can shorten them.
var (
	firstFetchRetry    = time.Second
	firstFetchMaxRetry = 30 * time.Second
	fetchTimeout       = 10 * time.Second
	firstFetchStuck    = 5 * time.Minute
)

// NewRemoteKeySet registers url and returns at once, fetching the keys in
// the background until they load. It fails only on a URL the cache can't take.
func NewRemoteKeySet(ctx context.Context, url string, log *slog.Logger) (*RemoteKeySet, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	cache, err := jwk.NewCache(ctx, httprc.NewClient(httprc.WithHTTPClient(&http.Client{Timeout: fetchTimeout})))
	if err != nil {
		return nil, err
	}
	if err := cache.Register(ctx, url, jwk.WithMinInterval(5*time.Minute), jwk.WithWaitReady(false)); err != nil {
		return nil, err
	}
	r := &RemoteKeySet{cache: cache, url: url, log: log}
	go r.firstFetch(ctx)
	return r, nil
}

// firstFetch fetches until the keys load or ctx ends. After that the cache's
// own schedule refreshes them, and an unknown kid refetches (Refresh).
func (r *RemoteKeySet) firstFetch(ctx context.Context) {
	wait := firstFetchRetry
	started := time.Now()
	for attempt := 1; ; attempt++ {
		if r.loaded(ctx) {
			r.log.Info("web app signing keys loaded", "attempts", attempt)
			return
		}
		fetchCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
		_, err := r.cache.Refresh(fetchCtx, r.url)
		cancel()
		if err == nil && r.loaded(ctx) {
			r.log.Info("web app signing keys loaded", "attempts", attempt)
			return
		}
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			// The web app answered with a key set that has no keys.
			err = errEmptyKeySet
		}
		if missing := time.Since(started); missing >= firstFetchStuck {
			r.log.Error("web app signing keys still unavailable: every person's request answers 503. Check AUTH_JWKS_URL and that the web app serves its keys there",
				"url", r.url, "error", err, "attempt", attempt, "missing_for", missing.Round(time.Second).String(), "retry_in", wait.String())
		} else {
			r.log.Warn("web app signing keys unavailable: people's requests answer 503 until they load; agents are not affected",
				"url", r.url, "error", err, "attempt", attempt, "retry_in", wait.String())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, firstFetchMaxRetry)
	}
}

// loaded reports whether the cache holds a key set.
func (r *RemoteKeySet) loaded(ctx context.Context) bool {
	set, err := r.cache.Lookup(ctx, r.url)
	return err == nil && set != nil && set.Len() > 0
}

// Keys is the cached set, or an error until the first fetch has succeeded.
func (r *RemoteKeySet) Keys(ctx context.Context) (jwk.Set, error) {
	return r.cache.Lookup(ctx, r.url)
}

// Refresh refetches the JWKS, at most once per refreshEvery. Inside that
// window it returns the cached set.
func (r *RemoteKeySet) Refresh(ctx context.Context) (jwk.Set, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Since(r.lastRefresh) < refreshEvery {
		return r.cache.Lookup(ctx, r.url)
	}
	r.lastRefresh = time.Now()
	return r.cache.Refresh(ctx, r.url)
}

// StaticKeySet is a fixed set of keys (tests, and any future pinned key).
type StaticKeySet struct{ Set jwk.Set }

func (s StaticKeySet) Keys(context.Context) (jwk.Set, error) { return s.Set, nil }
