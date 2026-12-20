package auth_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"strings"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jwt"

	"github.com/samanx10/conduit/gateway/internal/auth"
)

const agentIssuer = "conduit-gateway"

func agentTokens(t *testing.T) (*auth.AgentTokens, *auth.AgentKey) {
	t.Helper()
	key, err := auth.GenerateAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	return auth.NewAgentTokens(key, agentIssuer, "conduit", 10*time.Minute), key
}

func TestAgentTokenRoundTrip(t *testing.T) {
	tokens, _ := agentTokens(t)
	tok, err := tokens.Issue("0b6c7f1e-0000-4000-8000-000000000001", "acme")
	if err != nil {
		t.Fatal(err)
	}
	claims, err := tokens.Verify(tok)
	if err != nil {
		t.Fatalf("own token rejected: %v", err)
	}
	if claims.AgentID != "0b6c7f1e-0000-4000-8000-000000000001" || claims.Tenant != "acme" {
		t.Fatalf("wrong claims: %+v", claims)
	}
}

// signAgent builds an agent-shaped token with overrides, signed by priv with kid.
func signAgent(t *testing.T, priv ed25519.PrivateKey, kid string, overrides map[string]any) string {
	t.Helper()
	now := time.Now()
	claims := map[string]any{
		"iss": agentIssuer, "aud": "conduit", "sub": "agent:abc", "tenant": "acme",
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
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
	key, err := jwk.Import(priv)
	if err != nil {
		t.Fatal(err)
	}
	_ = key.Set(jwk.KeyIDKey, kid)
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.EdDSA(), key))
	if err != nil {
		t.Fatal(err)
	}
	return string(signed)
}

func TestAgentTokenRefusals(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	_, _ = rand.Read(seed)
	key, err := auth.LoadAgentKey(base64.StdEncoding.EncodeToString(seed))
	if err != nil {
		t.Fatal(err)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	tokens := auth.NewAgentTokens(key, agentIssuer, "conduit", time.Minute)
	_, attacker, _ := ed25519.GenerateKey(rand.Reader)

	if _, err := tokens.Verify(signAgent(t, priv, key.KeyID(), nil)); err != nil {
		t.Fatalf("baseline token rejected: %v", err)
	}
	cases := map[string]string{
		"expired":               signAgent(t, priv, key.KeyID(), map[string]any{"exp": time.Now().Add(-time.Minute).Unix()}),
		"human audience":        signAgent(t, priv, key.KeyID(), map[string]any{"aud": "conduit-api"}),
		"wrong issuer":          signAgent(t, priv, key.KeyID(), map[string]any{"iss": "http://localhost:3001"}),
		"human subject":         signAgent(t, priv, key.KeyID(), map[string]any{"sub": "user_123"}),
		"empty agent id":        signAgent(t, priv, key.KeyID(), map[string]any{"sub": "agent:"}),
		"missing tenant":        signAgent(t, priv, key.KeyID(), map[string]any{"tenant": nil}),
		"empty tenant":          signAgent(t, priv, key.KeyID(), map[string]any{"tenant": ""}),
		"missing exp":           signAgent(t, priv, key.KeyID(), map[string]any{"exp": nil}),
		"missing iat":           signAgent(t, priv, key.KeyID(), map[string]any{"iat": nil}),
		"foreign key, our kid":  signAgent(t, attacker, key.KeyID(), nil),
		"unknown kid":           signAgent(t, priv, "other", nil),
		"garbage":               "not.a.token",
		"tampered payload":      tamper(signAgent(t, priv, key.KeyID(), nil), signAgent(t, priv, key.KeyID(), map[string]any{"tenant": "globex"})),
		"alg none":              unsigned(t),
		"HS256 with public key": hmacWithPublic(t, priv, key.KeyID()),
	}
	for name, tok := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := tokens.Verify(tok); err == nil {
				t.Fatalf("%s accepted", name)
			}
		})
	}
}

func tamper(valid, forged string) string {
	v, f := strings.Split(valid, "."), strings.Split(forged, ".")
	return v[0] + "." + f[1] + "." + v[2]
}

func unsigned(t *testing.T) string {
	tok, _ := jwt.NewBuilder().Issuer(agentIssuer).Audience([]string{"conduit"}).Subject("agent:abc").
		Claim("tenant", "acme").IssuedAt(time.Now()).Expiration(time.Now().Add(time.Minute)).Build()
	out, err := jwt.Sign(tok, jwt.WithInsecureNoSignature())
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// Key confusion: an HMAC token keyed with the public key bytes.
func hmacWithPublic(t *testing.T, priv ed25519.PrivateKey, kid string) string {
	tok, _ := jwt.NewBuilder().Issuer(agentIssuer).Audience([]string{"conduit"}).Subject("agent:abc").
		Claim("tenant", "acme").IssuedAt(time.Now()).Expiration(time.Now().Add(time.Minute)).Build()
	key, err := jwk.Import([]byte(priv.Public().(ed25519.PublicKey)))
	if err != nil {
		t.Fatal(err)
	}
	_ = key.Set(jwk.KeyIDKey, kid)
	out, err := jwt.Sign(tok, jwt.WithKey(jwa.HS256(), key))
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// A human token from the web app, even one claiming aud=conduit, is signed by
// a key the agent verifier does not trust.
func TestHumanTokenIsNotAnAgentToken(t *testing.T) {
	tokens, _ := agentTokens(t)
	human := newSigner(t)
	for _, aud := range []string{"conduit-api", "conduit"} {
		tok := human.token(t, map[string]any{"aud": aud, "iss": agentIssuer, "sub": "agent:abc"})
		if _, err := tokens.Verify(tok); err == nil {
			t.Fatalf("human-signed token with aud=%s accepted as an agent token", aud)
		}
	}
}

func TestLoadAgentKeyFormats(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	_, _ = rand.Read(seed)
	priv := ed25519.NewKeyFromSeed(seed)
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))

	fromSeed, err := auth.LoadAgentKey(base64.RawURLEncoding.EncodeToString(seed))
	if err != nil {
		t.Fatal(err)
	}
	fromPEM, err := auth.LoadAgentKey(pemKey)
	if err != nil {
		t.Fatal(err)
	}
	if fromSeed.KeyID() != fromPEM.KeyID() {
		t.Fatal("same key, different kid")
	}
	if fromSeed.PublicSet().Len() != 1 {
		t.Fatal("JWKS must publish exactly one key")
	}
	pub, _ := fromSeed.PublicSet().Key(0)
	var leaked ed25519.PrivateKey
	if err := jwk.Export(pub, &leaked); err == nil {
		t.Fatal("JWKS leaks the private key")
	}
	for _, bad := range []string{"", "short", base64.StdEncoding.EncodeToString([]byte("sixteen-bytes!!!"))} {
		if _, err := auth.LoadAgentKey(bad); err == nil {
			t.Fatalf("accepted bad key %q", bad)
		}
	}
}

func TestSecretHashing(t *testing.T) {
	id, secret, err := auth.NewClientCredentials()
	if err != nil || !strings.HasPrefix(id, "agt_") || !strings.HasPrefix(secret, "cs_") {
		t.Fatalf("bad credentials %q %q %v", id, secret, err)
	}
	hash, err := auth.HashSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(hash, secret) || !strings.HasPrefix(hash, "$argon2id$") {
		t.Fatalf("bad hash %q", hash)
	}
	if !auth.CheckSecret(secret, hash) {
		t.Fatal("right secret refused")
	}
	for _, wrong := range []string{"", secret + "x", strings.ToUpper(secret)} {
		if auth.CheckSecret(wrong, hash) {
			t.Fatalf("wrong secret %q accepted", wrong)
		}
	}
	if auth.CheckSecret(secret, "$argon2id$v=19$garbage") {
		t.Fatal("malformed hash accepted")
	}
}
