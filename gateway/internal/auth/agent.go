package auth

// Machine (agent) tokens. The gateway is their issuer: an agent trades its
// client credentials at POST /oauth/token for a short-lived Ed25519 JWT, and
// /mcp verifies it against the same key, published at /.well-known/jwks.json.
//
// The two token kinds never cross (ADR-004). Human tokens are signed by the web
// app's key with aud=conduit-api; agent tokens by this key with aud=conduit.
// Each verifier trusts exactly one key source and one audience, so a valid
// token of one kind is an invalid token to the other.

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	_ "crypto/sha256" // registers crypto.SHA256 for the thumbprint
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jws"
	"github.com/lestrrat-go/jwx/v3/jwt"
)

// AgentSubjectPrefix marks a machine subject: sub = "agent:<agents.id>".
const AgentSubjectPrefix = "agent:"

// AgentKey is the gateway's own signing key for agent tokens.
type AgentKey struct {
	priv jwk.Key
	pub  jwk.Key
	kid  string
}

// LoadAgentKey reads CONDUIT_AGENT_SIGNING_KEY: either a base64 (standard or
// URL alphabet) 32-byte Ed25519 seed, or a PEM PKCS#8 private key.
func LoadAgentKey(encoded string) (*AgentKey, error) {
	encoded = strings.TrimSpace(encoded)
	if strings.HasPrefix(encoded, "-----BEGIN") {
		block, _ := pem.Decode([]byte(encoded))
		if block == nil {
			return nil, errors.New("agent signing key: bad PEM")
		}
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("agent signing key: %w", err)
		}
		priv, ok := parsed.(ed25519.PrivateKey)
		if !ok {
			return nil, errors.New("agent signing key: PEM key is not Ed25519")
		}
		return newAgentKey(priv)
	}
	var seed []byte
	var err error
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if seed, err = enc.DecodeString(encoded); err == nil {
			break
		}
	}
	if err != nil {
		return nil, errors.New("agent signing key: not base64 or PEM")
	}
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("agent signing key: seed must be %d bytes, got %d", ed25519.SeedSize, len(seed))
	}
	return newAgentKey(ed25519.NewKeyFromSeed(seed))
}

// GenerateAgentKey makes a throwaway key. Only for dev, behind an explicit
// flag: tokens it signs stop verifying when the process restarts.
func GenerateAgentKey() (*AgentKey, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return newAgentKey(priv)
}

func newAgentKey(priv ed25519.PrivateKey) (*AgentKey, error) {
	pub, err := jwk.Import(priv.Public())
	if err != nil {
		return nil, err
	}
	// The kid is the key's RFC 7638 thumbprint, so a rotated key gets a new
	// kid without anyone having to pick one.
	thumb, err := pub.Thumbprint(crypto.SHA256)
	if err != nil {
		return nil, err
	}
	kid := hex.EncodeToString(thumb)[:16]
	privJWK, err := jwk.Import(priv)
	if err != nil {
		return nil, err
	}
	for _, k := range []jwk.Key{pub, privJWK} {
		if err := k.Set(jwk.KeyIDKey, kid); err != nil {
			return nil, err
		}
		if err := k.Set(jwk.AlgorithmKey, jwa.EdDSA()); err != nil {
			return nil, err
		}
	}
	if err := pub.Set(jwk.KeyUsageKey, "sig"); err != nil {
		return nil, err
	}
	return &AgentKey{priv: privJWK, pub: pub, kid: kid}, nil
}

func (k *AgentKey) KeyID() string { return k.kid }

// PublicSet is the JWKS served at /.well-known/jwks.json.
func (k *AgentKey) PublicSet() jwk.Set {
	set := jwk.NewSet()
	_ = set.AddKey(k.pub)
	return set
}

// AgentClaims is what a verified agent token says. Whether the agent still
// exists and is not revoked is a database question, asked by stage 1.
type AgentClaims struct {
	AgentID string
	Tenant  string
	Expiry  time.Time
}

type AgentTokens struct {
	key      *AgentKey
	issuer   string
	audience string
	ttl      time.Duration
	now      func() time.Time
}

func NewAgentTokens(key *AgentKey, issuer, audience string, ttl time.Duration) *AgentTokens {
	return &AgentTokens{key: key, issuer: issuer, audience: audience, ttl: ttl, now: time.Now}
}

func (a *AgentTokens) TTL() time.Duration { return a.ttl }

// Issue signs a token for one agent of one tenant.
func (a *AgentTokens) Issue(agentID, tenant string) (string, error) {
	now := a.now()
	jti := make([]byte, 12)
	if _, err := rand.Read(jti); err != nil {
		return "", err
	}
	tok, err := jwt.NewBuilder().
		Issuer(a.issuer).
		Audience([]string{a.audience}).
		Subject(AgentSubjectPrefix+agentID).
		IssuedAt(now).
		NotBefore(now).
		Expiration(now.Add(a.ttl)).
		JwtID(hex.EncodeToString(jti)).
		Claim("tenant", tenant).
		Build()
	if err != nil {
		return "", err
	}
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.EdDSA(), a.key.priv))
	if err != nil {
		return "", err
	}
	return string(signed), nil
}

// Verify checks an agent token: EdDSA only, our kid, our issuer, aud=conduit,
// every time claim present and valid, a machine subject and a tenant.
func (a *AgentTokens) Verify(token string) (AgentClaims, error) {
	msg, err := jws.Parse([]byte(token))
	if err != nil {
		return AgentClaims{}, ErrInvalidToken
	}
	sigs := msg.Signatures()
	if len(sigs) != 1 {
		return AgentClaims{}, ErrInvalidToken
	}
	headers := sigs[0].ProtectedHeaders()
	alg, ok := headers.Algorithm()
	if !ok || alg.String() != jwa.EdDSA().String() {
		return AgentClaims{}, ErrInvalidToken
	}
	if kid, ok := headers.KeyID(); !ok || kid != a.key.kid {
		return AgentClaims{}, ErrInvalidToken
	}

	parsed, err := jwt.Parse([]byte(token),
		jwt.WithKey(jwa.EdDSA(), a.key.pub),
		jwt.WithValidate(true),
		jwt.WithIssuer(a.issuer),
		jwt.WithAudience(a.audience),
		jwt.WithRequiredClaim("sub"),
		jwt.WithRequiredClaim("iss"),
		jwt.WithRequiredClaim("aud"),
		jwt.WithRequiredClaim("exp"),
		jwt.WithRequiredClaim("iat"),
		jwt.WithRequiredClaim("tenant"),
		jwt.WithAcceptableSkew(10*time.Second),
		jwt.WithClock(jwt.ClockFunc(a.now)),
	)
	if err != nil {
		return AgentClaims{}, ErrInvalidToken
	}
	sub, ok := parsed.Subject()
	if !ok || !strings.HasPrefix(sub, AgentSubjectPrefix) || len(sub) == len(AgentSubjectPrefix) {
		return AgentClaims{}, ErrInvalidToken
	}
	var tenant string
	if err := parsed.Get("tenant", &tenant); err != nil || tenant == "" {
		return AgentClaims{}, ErrInvalidToken
	}
	exp, _ := parsed.Expiration()
	return AgentClaims{AgentID: strings.TrimPrefix(sub, AgentSubjectPrefix), Tenant: tenant, Expiry: exp}, nil
}
