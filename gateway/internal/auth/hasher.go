package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Client secret hashing with an optional server pepper (ADR-010, audit CBE-17).
//
// A client secret is 32 random bytes, so a slow password hash buys nothing
// against guessing: there is nothing to guess. What argon2id does cost is 19
// MiB and tens of milliseconds on every token refresh. With a pepper
// (CONDUIT_SECRET_PEPPER) new secrets are stored as HMAC-SHA256(pepper,
// secret) instead, and an argon2id hash is replaced on the agent's next
// successful token request. A database leak alone then reveals nothing that
// can be checked offline, because the pepper lives outside the database.
//
// Encodings, both self-describing:
//
//	$argon2id$v=19$m=…,t=…,p=…$salt$hash
//	$hmac-sha256$p=<pepper id>$<mac>
//
// The pepper id is the first 8 bytes of SHA-256(pepper), hex: a hash made
// with a different pepper is a mismatch, never a pass.

const (
	AlgArgon2id   = "argon2id"
	AlgHMACSHA256 = "hmac-sha256"
)

// SecretHasher hashes and checks client secrets. The zero value (and a nil
// pointer) uses argon2id only.
type SecretHasher struct {
	pepper   []byte
	pepperID string
}

// NewSecretHasher takes CONDUIT_SECRET_PEPPER: empty for argon2id only, or
// base64 (standard or URL alphabet) of at least 32 bytes.
func NewSecretHasher(pepper string) (*SecretHasher, error) {
	pepper = strings.TrimSpace(pepper)
	if pepper == "" {
		return &SecretHasher{}, nil
	}
	var raw []byte
	var err error
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if raw, err = enc.DecodeString(pepper); err == nil {
			break
		}
	}
	if err != nil {
		return nil, errors.New("CONDUIT_SECRET_PEPPER: not base64")
	}
	if len(raw) < 32 {
		return nil, fmt.Errorf("CONDUIT_SECRET_PEPPER: need at least 32 bytes, got %d", len(raw))
	}
	sum := sha256.Sum256(raw)
	return &SecretHasher{pepper: raw, pepperID: hex.EncodeToString(sum[:8])}, nil
}

// Peppered reports whether new secrets are stored as HMAC-SHA256.
func (h *SecretHasher) Peppered() bool { return h != nil && len(h.pepper) > 0 }

// Hash returns the stored form of a new secret and its algorithm.
func (h *SecretHasher) Hash(secret string) (encoded, alg string, err error) {
	if h.Peppered() {
		return h.hmac(secret), AlgHMACSHA256, nil
	}
	encoded, err = HashSecret(secret)
	return encoded, AlgArgon2id, err
}

func (h *SecretHasher) hmac(secret string) string {
	mac := hmac.New(sha256.New, h.pepper)
	mac.Write([]byte(secret))
	return "$" + AlgHMACSHA256 + "$p=" + h.pepperID + "$" + base64.RawStdEncoding.EncodeToString(mac.Sum(nil))
}

// Check compares secret with a stored hash in constant time. rehash is true
// when the secret matched an argon2id hash and a pepper is configured: the
// caller should store Hash(secret) in its place.
func (h *SecretHasher) Check(secret, encoded string) (ok, rehash bool) {
	if strings.HasPrefix(encoded, "$"+AlgHMACSHA256+"$") {
		if !h.Peppered() {
			return false, false
		}
		want := h.hmac(secret)
		return subtle.ConstantTimeCompare([]byte(want), []byte(encoded)) == 1, false
	}
	ok = CheckSecret(secret, encoded)
	return ok, ok && h.Peppered()
}

// Burn spends what checking one secret costs, for an unknown client id.
// With a pepper that is an HMAC; an agent whose hash is still argon2id costs
// more until its next login rehashes it (ADR-010 notes this).
func (h *SecretHasher) Burn(secret string) {
	if h.Peppered() {
		_ = h.hmac(secret)
		return
	}
	BurnSecretCheck(secret)
}

// AlgOf names the algorithm of a stored hash.
func AlgOf(encoded string) string {
	if strings.HasPrefix(encoded, "$"+AlgHMACSHA256+"$") {
		return AlgHMACSHA256
	}
	return AlgArgon2id
}
