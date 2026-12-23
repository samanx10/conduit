package auth_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jws"
	"github.com/lestrrat-go/jwx/v3/jwt"

	"github.com/samanx10/conduit/gateway/internal/auth"
)

// Ported from the FastAPI service this replaced (api/tests/test_me.py, spike
// D1-01): a valid token yields a principal, and every way of tampering with one
// is refused. The web app's JWKS is stood in for by a static key set.

const (
	issuer   = "http://localhost:3001"
	audience = "conduit-api"
	claim    = "tenant"
)

type signer struct {
	priv ed25519.PrivateKey
	set  jwk.Set
}

func newSigner(t *testing.T) signer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := jwk.Import(pub)
	if err != nil {
		t.Fatal(err)
	}
	if err := key.Set(jwk.KeyIDKey, "test"); err != nil {
		t.Fatal(err)
	}
	if err := key.Set(jwk.AlgorithmKey, jwa.EdDSA()); err != nil {
		t.Fatal(err)
	}
	set := jwk.NewSet()
	if err := set.AddKey(key); err != nil {
		t.Fatal(err)
	}
	return signer{priv: priv, set: set}
}

// token builds a valid token, then applies overrides. A nil value drops a claim.
func (s signer) token(t *testing.T, overrides map[string]any) string {
	t.Helper()
	now := time.Now()
	claims := map[string]any{
		"sub":  "user_123",
		"iss":  issuer,
		"aud":  audience,
		"iat":  now.Unix(),
		"exp":  now.Add(15 * time.Minute).Unix(),
		"role": "user",
		claim:  "acme",
	}
	for k, v := range overrides {
		if v == nil {
			delete(claims, k)
			continue
		}
		claims[k] = v
	}

	b := jwt.NewBuilder()
	for k, v := range claims {
		b = b.Claim(k, v)
	}
	tok, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	key, err := jwk.Import(s.priv)
	if err != nil {
		t.Fatal(err)
	}
	if err := key.Set(jwk.KeyIDKey, "test"); err != nil {
		t.Fatal(err)
	}
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.EdDSA(), key))
	if err != nil {
		t.Fatal(err)
	}
	return string(signed)
}

func verifier(s signer) *auth.HumanVerifier {
	return auth.NewHumanVerifier(auth.StaticKeySet{Set: s.set}, issuer, audience, claim)
}

func TestValidTokenReturnsPrincipal(t *testing.T) {
	s := newSigner(t)
	p, err := verifier(s).Verify(context.Background(), s.token(t, nil))
	if err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	if p.Subject != "user_123" || p.Role != auth.RoleMember || p.Tenant != "acme" || p.Kind != auth.KindHuman {
		t.Fatalf("wrong principal: %+v", p)
	}
}

// Contract K1: role, groups, name and email. Tokens minted before roles
// existed have no role (or "user"): those are members.
func TestWorkspaceClaims(t *testing.T) {
	s := newSigner(t)
	v := verifier(s)
	for name, tc := range map[string]struct {
		overrides map[string]any
		want      auth.Role
	}{
		"owner":        {map[string]any{"role": "owner"}, auth.RoleOwner},
		"admin":        {map[string]any{"role": "admin"}, auth.RoleAdmin},
		"member":       {map[string]any{"role": "member"}, auth.RoleMember},
		"demo":         {map[string]any{"role": "demo"}, auth.RoleDemo},
		"legacy user":  {map[string]any{"role": "user"}, auth.RoleMember},
		"missing role": {map[string]any{"role": nil}, auth.RoleMember},
		"empty role":   {map[string]any{"role": ""}, auth.RoleMember},
		"upper case":   {map[string]any{"role": "Admin"}, auth.RoleAdmin},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := v.Verify(context.Background(), s.token(t, tc.overrides))
			if err != nil {
				t.Fatalf("rejected: %v", err)
			}
			if p.Role != tc.want {
				t.Fatalf("role %q, want %q", p.Role, tc.want)
			}
		})
	}

	groups := []any{"hr", "finance", "hr", "", 7}
	for i := range 30 {
		groups = append(groups, fmt.Sprintf("team-%02d", i))
	}
	p, err := v.Verify(context.Background(), s.token(t, map[string]any{
		"role": "admin", "name": "  Ann Admin ", "email": "ann@acme.example", "groups": groups,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "Ann Admin" || p.Email != "ann@acme.example" || p.DisplayName() != "Ann Admin" {
		t.Fatalf("name/email: %+v", p)
	}
	// Duplicates, empty and non-string entries dropped, then capped at 20.
	if len(p.Groups) != auth.MaxGroups || p.Groups[0] != "hr" || p.Groups[1] != "finance" || p.Groups[2] != "team-00" {
		t.Fatalf("groups: %v", p.Groups)
	}

	old, err := v.Verify(context.Background(), s.token(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if old.Name != "" || old.Email != "" || old.Groups != nil || old.DisplayName() != "user_123" {
		t.Fatalf("old token: %+v", old)
	}
}

func TestRoleOrder(t *testing.T) {
	for i, have := range auth.Roles {
		for j, need := range auth.Roles {
			if got, want := have.AtLeast(need), i >= j; got != want {
				t.Errorf("%s.AtLeast(%s) = %v, want %v", have, need, got, want)
			}
		}
	}
	if auth.Role("root").AtLeast(auth.RoleDemo) || auth.RoleOwner.AtLeast(auth.Role("root")) {
		t.Fatal("an unknown role must pass nothing")
	}
}

// A user who hasn't finished onboarding has no workspace yet. That is allowed
// at the door; every tenant-scoped read then fails closed on the empty tenant.
func TestTokenWithoutTenant(t *testing.T) {
	s := newSigner(t)
	p, err := verifier(s).Verify(context.Background(), s.token(t, map[string]any{claim: nil, "role": "demo"}))
	if err != nil {
		t.Fatalf("rejected: %v", err)
	}
	if p.Tenant != "" || p.Role != "demo" {
		t.Fatalf("wrong principal: %+v", p)
	}
}

func TestTamperedPayloadIsRejected(t *testing.T) {
	s := newSigner(t)
	valid := s.token(t, nil)
	forged := s.token(t, map[string]any{"role": "admin"})

	// Same signature, somebody else's payload.
	parts := func(tok string) []string {
		out := []string{}
		start := 0
		for i, c := range tok {
			if c == '.' {
				out = append(out, tok[start:i])
				start = i + 1
			}
		}
		return append(out, tok[start:])
	}
	v, f := parts(valid), parts(forged)
	swapped := v[0] + "." + f[1] + "." + v[2]
	if _, err := verifier(s).Verify(context.Background(), swapped); err == nil {
		t.Fatal("tampered payload accepted")
	}
}

func TestTokenSignedByAnotherKeyIsRejected(t *testing.T) {
	trusted, attacker := newSigner(t), newSigner(t)
	// The attacker's own key set is not the one the gateway trusts.
	if _, err := verifier(trusted).Verify(context.Background(), attacker.token(t, nil)); err == nil {
		t.Fatal("foreign signature accepted")
	}
}

func TestInvalidClaimsAreRejected(t *testing.T) {
	s := newSigner(t)
	cases := map[string]map[string]any{
		"expired":         {"exp": time.Now().Add(-time.Minute).Unix()},
		"wrong audience":  {"aud": "tracebase-api"},
		"wrong issuer":    {"iss": "https://evil.example"},
		"unknown role":    {"role": "superuser"},
		"role not string": {"role": 3},
		"missing exp":     {"exp": nil},
		"missing iat":     {"iat": nil},
		"missing subject": {"sub": nil},
	}
	for name, overrides := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := verifier(s).Verify(context.Background(), s.token(t, overrides)); err == nil {
				t.Fatalf("%s accepted", name)
			}
		})
	}
}

// An agent's token (aud=conduit) must never open a human endpoint, even though
// it is a perfectly valid signed token. Audience is the boundary.
func TestAgentAudienceIsRejectedOnHumanEndpoints(t *testing.T) {
	s := newSigner(t)
	agentToken := s.token(t, map[string]any{"aud": "conduit", "sub": "agent:triage-bot"})
	if _, err := verifier(s).Verify(context.Background(), agentToken); err == nil {
		t.Fatal("agent token accepted by the human verifier")
	}
}

func TestUnsignedTokenIsRejected(t *testing.T) {
	s := newSigner(t)
	tok, err := jwt.NewBuilder().
		Claim("sub", "user_123").Claim("iss", issuer).Claim("aud", audience).
		Claim("role", "admin").Claim("iat", time.Now().Unix()).
		Claim("exp", time.Now().Add(time.Hour).Unix()).
		Build()
	if err != nil {
		t.Fatal(err)
	}
	unsigned, err := jwt.Sign(tok, jwt.WithInsecureNoSignature())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier(s).Verify(context.Background(), string(unsigned)); err == nil {
		t.Fatal("alg=none accepted")
	}
}

// Key confusion: the public key from the JWKS used as an HMAC secret.
func TestSymmetricAlgorithmIsRejected(t *testing.T) {
	s := newSigner(t)
	pub, _ := s.set.Key(0)
	var raw ed25519.PublicKey
	if err := jwk.Export(pub, &raw); err != nil {
		t.Fatal(err)
	}
	hmacKey, err := jwk.Import([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := hmacKey.Set(jwk.KeyIDKey, "test"); err != nil {
		t.Fatal(err)
	}
	signed, err := jws.Sign([]byte(`{"sub":"user_123","role":"admin"}`), jws.WithKey(jwa.HS256(), hmacKey))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier(s).Verify(context.Background(), string(signed)); err == nil {
		t.Fatal("HS256 accepted")
	}
}

func TestGarbageIsRejected(t *testing.T) {
	s := newSigner(t)
	for _, tok := range []string{"", "not-a-jwt", "a.b.c", "....."} {
		if _, err := verifier(s).Verify(context.Background(), tok); err == nil {
			t.Fatalf("%q accepted", tok)
		}
	}
}

// The optional groups claim feeds the ACL filter. Absent or malformed means
// no groups, which can only make fewer documents visible, never more.
func TestGroupsClaim(t *testing.T) {
	s := newSigner(t)
	cases := []struct {
		name  string
		value any
		want  int
	}{
		{"present", []string{"hr", "security"}, 2},
		{"absent", nil, 0},
		{"wrong type", "hr", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := verifier(s).Verify(context.Background(), s.token(t, map[string]any{"groups": tc.value}))
			if err != nil {
				t.Fatalf("rejected: %v", err)
			}
			if len(p.Groups) != tc.want {
				t.Fatalf("groups %v, want %d", p.Groups, tc.want)
			}
		})
	}
}

// refreshingKeys starts with a stale set and serves the current one on Refresh,
// the way RemoteKeySet behaves right after the web app rotates its key.
type refreshingKeys struct {
	stale, fresh jwk.Set
	refreshes    int
}

func (k *refreshingKeys) Keys(context.Context) (jwk.Set, error) { return k.stale, nil }

func (k *refreshingKeys) Refresh(context.Context) (jwk.Set, error) {
	k.refreshes++
	return k.fresh, nil
}

func TestUnknownKidRefreshesKeysOnce(t *testing.T) {
	s := newSigner(t)
	keys := &refreshingKeys{stale: jwk.NewSet(), fresh: s.set}
	v := auth.NewHumanVerifier(keys, issuer, audience, claim)
	if _, err := v.Verify(context.Background(), s.token(t, nil)); err != nil {
		t.Fatalf("token signed by the rotated key refused: %v", err)
	}
	if keys.refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1", keys.refreshes)
	}
}

func TestKnownKidWithBadSignatureDoesNotRefresh(t *testing.T) {
	trusted, attacker := newSigner(t), newSigner(t)
	keys := &refreshingKeys{stale: trusted.set, fresh: trusted.set}
	v := auth.NewHumanVerifier(keys, issuer, audience, claim)
	if _, err := v.Verify(context.Background(), attacker.token(t, nil)); err == nil {
		t.Fatal("foreign signature accepted")
	}
	if keys.refreshes != 0 {
		t.Fatalf("refreshes = %d, want 0 (kid is known)", keys.refreshes)
	}
}

// The "admins" claim feeds the self-approval guard: a whole number, else 0
// (unknown). A malformed value never fails the token.
func TestAdminsClaim(t *testing.T) {
	s := newSigner(t)
	v := verifier(s)
	for name, tc := range map[string]struct {
		value any
		want  int
	}{
		"two":      {2, 2},
		"one":      {1, 1},
		"absent":   {nil, 0},
		"zero":     {0, 0},
		"negative": {-3, 0},
		"fraction": {1.5, 0},
		"string":   {"2", 0},
		"huge":     {1e9, 0},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := v.Verify(context.Background(), s.token(t, map[string]any{"role": "admin", "admins": tc.value}))
			if err != nil {
				t.Fatalf("rejected: %v", err)
			}
			if p.AdminCount != tc.want {
				t.Fatalf("AdminCount %d, want %d", p.AdminCount, tc.want)
			}
		})
	}
}
