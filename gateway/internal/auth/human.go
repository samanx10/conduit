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

// Principal is a verified human caller.
type Principal struct {
	Subject string
	Role    string
	// Tenant is the workspace the token was minted for. It is empty until the
	// user finishes onboarding. Every tenant-scoped query reads it from here,
	// never from request arguments.
	Tenant string
	// Groups the user belongs to inside the tenant, from the optional
	// "groups" claim. Chunks with a non-empty ACL need an overlap. Absent
	// means no groups: only unrestricted documents are visible.
	Groups []string
}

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

	var role string
	if err := parsed.Get("role", &role); err != nil || role == "" {
		return Principal{}, ErrInvalidToken
	}
	sub, ok := parsed.Subject()
	if !ok || sub == "" {
		return Principal{}, ErrInvalidToken
	}

	// The tenant claim is null until onboarding names a workspace.
	var tenant string
	if err := parsed.Get(v.tenantClaim, &tenant); err != nil {
		tenant = ""
	}
	var groups []string
	var raw []any
	if err := parsed.Get("groups", &raw); err == nil {
		for _, g := range raw {
			if name, ok := g.(string); ok && name != "" {
				groups = append(groups, name)
			}
		}
	}
	return Principal{Subject: sub, Role: role, Tenant: tenant, Groups: groups}, nil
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
type RemoteKeySet struct {
	cache *jwk.Cache
	url   string

	// mu makes on-demand refreshes single-flight: callers that arrive during a
	// fetch wait for it and then reuse its result instead of fetching again.
	mu          sync.Mutex
	lastRefresh time.Time
}

func NewRemoteKeySet(ctx context.Context, url string) (*RemoteKeySet, error) {
	cache, err := jwk.NewCache(ctx, httprc.NewClient())
	if err != nil {
		return nil, err
	}
	if err := cache.Register(ctx, url, jwk.WithMinInterval(5*time.Minute)); err != nil {
		return nil, err
	}
	return &RemoteKeySet{cache: cache, url: url}, nil
}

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
