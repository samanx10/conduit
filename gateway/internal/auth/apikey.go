package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"
)

// Admin API keys (Phase 8 W1 item 7, audit CPR-15): workspace-scoped bearer
// credentials for scripts and CI, so automation doesn't need a browser
// session. A key looks like
//
//	cdk_<32 hex: the key's id>_<43 base64url: the secret>
//
// Only a hash of the secret is stored (migration 00110): SHA-256 for keys
// made since 00210 (the secret is 256 random bits, so a slow hash adds
// nothing but a way to make the gateway burn memory), argon2id for older
// ones. A key is a third kind of caller on the /v1 API (KindAPIKey), whose
// role comes from its scope: read = read-only (RoleDemo), write = RoleMember,
// admin = RoleAdmin, never more than its creator's current role in the
// workspace (a demoted admin's admin key acts as a member; a removed member's
// keys stop working). It is never accepted on /mcp, which takes agent tokens
// only, and it can never act as an owner.

// APIKeyPrefix starts every admin API key.
const APIKeyPrefix = "cdk_"

// APIKeyScope is what a key may do.
type APIKeyScope string

const (
	ScopeRead  APIKeyScope = "read"
	ScopeWrite APIKeyScope = "write"
	ScopeAdmin APIKeyScope = "admin"
)

// Valid is true for read, write and admin.
func (s APIKeyScope) Valid() bool { return s == ScopeRead || s == ScopeWrite || s == ScopeAdmin }

// Role is the least role a key's scope stands for. Read keys get RoleDemo:
// every read route, no write route.
func (s APIKeyScope) Role() Role {
	switch s {
	case ScopeAdmin:
		return RoleAdmin
	case ScopeWrite:
		return RoleMember
	}
	return RoleDemo
}

// NewAPIKeyID makes a random (version 4) UUID for a new key's row. The token
// carries it, so it exists before the row does.
func NewAPIKeyID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}

// NewAPIKey makes a key for the row id (a UUID): the full token to show once,
// the secret part to hash, and its last four characters for lists.
func NewAPIKey(id string) (token, secret, last4 string, err error) {
	compact := strings.ReplaceAll(id, "-", "")
	if len(compact) != 32 {
		return "", "", "", errors.New("api key id must be a uuid")
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", "", err
	}
	secret = base64.RawURLEncoding.EncodeToString(b)
	return APIKeyPrefix + compact + "_" + secret, secret, secret[len(secret)-4:], nil
}

// ParseAPIKey splits a token into the row id (canonical UUID form) and the
// secret. ok is false for anything that isn't shaped like a key.
func ParseAPIKey(token string) (id, secret string, ok bool) {
	rest, found := strings.CutPrefix(token, APIKeyPrefix)
	if !found || len(rest) < 34 || rest[32] != '_' {
		return "", "", false
	}
	hexID, secret := rest[:32], rest[33:]
	if _, err := hex.DecodeString(hexID); err != nil || len(secret) != 43 {
		return "", "", false
	}
	if _, err := base64.RawURLEncoding.DecodeString(secret); err != nil {
		return "", "", false
	}
	id = strings.ToLower(hexID[0:8] + "-" + hexID[8:12] + "-" + hexID[12:16] + "-" + hexID[16:20] + "-" + hexID[20:])
	return id, secret, true
}

// apiKeyHashPrefix marks the SHA-256 form of a key's stored secret.
const apiKeyHashPrefix = "$sha256$"

// HashAPIKeySecret is the stored form of a new key's secret.
func HashAPIKeySecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return apiKeyHashPrefix + base64.RawStdEncoding.EncodeToString(sum[:])
}

// LooksLikeAPIKey is true when a bearer credential should be checked as an
// admin API key rather than as a JWT.
func LooksLikeAPIKey(token string) bool { return strings.HasPrefix(token, APIKeyPrefix) }

// APIKeyRecord is a stored key, as the verifier needs it.
type APIKeyRecord struct {
	ID         string
	Tenant     string
	Name       string
	Scope      APIKeyScope
	SecretHash string
	CreatedBy  string
	// CreatorRole is the creator's role in the workspace now, from Better
	// Auth's member table: "owner", "admin", "member" (or a comma-separated
	// list of them), CreatorNotMember when they have left or been removed,
	// and "" when it doesn't apply (the creator is not a person, such as
	// mint-dev-token, or the workspace has no Better Auth organization).
	CreatorRole string
	CLI         bool
	ExpiresAt   *time.Time
	RevokedAt   *time.Time
}

// CreatorNotMember is APIKeyRecord.CreatorRole for a creator who is no longer
// in the workspace.
const CreatorNotMember = "none"

// creatorCap is the most a key's creator may do now: ok is false when they
// are no longer a member. An unknown role caps at member, failing closed.
func creatorCap(role string) (Role, bool) {
	switch role {
	case "":
		return RoleAdmin, true // keys never act as owners anyway
	case CreatorNotMember:
		return "", false
	}
	best := RoleMember
	for _, r := range strings.Split(role, ",") {
		switch Role(strings.TrimSpace(strings.ToLower(r))) {
		case RoleOwner, RoleAdmin:
			best = RoleAdmin
		}
	}
	return best, true
}

// ErrAPIKeyNotFound is returned by an APIKeyStore for an unknown id.
var ErrAPIKeyNotFound = errors.New("api key not found")

// APIKeyStore reads keys and notes their use (gateway/internal/store).
type APIKeyStore interface {
	APIKey(ctx context.Context, id string) (APIKeyRecord, error)
	// TouchAPIKey records a use, at most about once a minute per key.
	TouchAPIKey(ctx context.Context, id string) error
}

// APIKeyVerifier checks admin API keys. The row is read on every request, so
// a revoked or expired key, or a creator who was demoted or removed, takes
// effect at once. SHA-256 hashes are checked directly. A legacy argon2id
// check (19 MiB, tens of milliseconds) is cached for a minute on success,
// keyed by the stored hash, and at most legacySlots run at once, so requests
// with a known key id and random secrets can't exhaust memory.
type APIKeyVerifier struct {
	keys APIKeyStore
	now  func() time.Time
	// check is the argon2id comparison (CheckSecret; tests count calls).
	check func(secret, hash string) bool
	slots chan struct{}

	mu       sync.Mutex
	verified map[string]verifiedKey
}

// legacySlots caps concurrent argon2id checks of API keys.
const legacySlots = 4

type verifiedKey struct {
	hash   string   // the stored hash this secret was checked against
	digest [32]byte // sha256 of the secret
	until  time.Time
}

const (
	apiKeyCacheTTL = time.Minute
	apiKeyCacheMax = 1024
)

func NewAPIKeyVerifier(keys APIKeyStore) *APIKeyVerifier {
	return &APIKeyVerifier{
		keys: keys, now: time.Now, check: CheckSecret,
		slots: make(chan struct{}, legacySlots), verified: map[string]verifiedKey{},
	}
}

// Verify returns the key's principal, or ErrInvalidToken for a malformed,
// unknown, wrong, revoked or expired key (the caller can't tell which).
func (v *APIKeyVerifier) Verify(ctx context.Context, token string) (Principal, error) {
	id, secret, ok := ParseAPIKey(token)
	if !ok {
		return Principal{}, ErrInvalidToken
	}
	rec, err := v.keys.APIKey(ctx, id)
	if errors.Is(err, ErrAPIKeyNotFound) {
		return Principal{}, ErrInvalidToken
	}
	if err != nil {
		return Principal{}, err
	}
	now := v.now()
	if rec.RevokedAt != nil || (rec.ExpiresAt != nil && !now.Before(*rec.ExpiresAt)) || !rec.Scope.Valid() || rec.Tenant == "" {
		return Principal{}, ErrInvalidToken
	}
	if !v.secretMatches(ctx, id, secret, rec.SecretHash, now) {
		return Principal{}, ErrInvalidToken
	}
	limit, member := creatorCap(rec.CreatorRole)
	if !member {
		return Principal{}, ErrInvalidToken
	}
	role := rec.Scope.Role()
	if !limit.AtLeast(role) {
		role = limit
	}
	_ = v.keys.TouchAPIKey(ctx, id) // best effort: a missed touch only ages "last used"
	return Principal{
		Kind:      KindAPIKey,
		Subject:   "apikey:" + id,
		Role:      role,
		Tenant:    rec.Tenant,
		Name:      clip(rec.Name),
		KeyID:     id,
		CreatedBy: rec.CreatedBy,
		CLIKey:    rec.CLI,
	}, nil
}

func (v *APIKeyVerifier) secretMatches(ctx context.Context, id, secret, hash string, now time.Time) bool {
	digest := sha256.Sum256([]byte(secret))
	if strings.HasPrefix(hash, apiKeyHashPrefix) {
		want := apiKeyHashPrefix + base64.RawStdEncoding.EncodeToString(digest[:])
		return subtle.ConstantTimeCompare([]byte(want), []byte(hash)) == 1
	}
	v.mu.Lock()
	cached, hit := v.verified[id]
	v.mu.Unlock()
	if hit && cached.hash == hash && now.Before(cached.until) && subtle.ConstantTimeCompare(cached.digest[:], digest[:]) == 1 {
		return true
	}
	select {
	case v.slots <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	ok := v.check(secret, hash)
	<-v.slots
	if !ok {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.verified) >= apiKeyCacheMax {
		for k, e := range v.verified {
			if !now.Before(e.until) || len(v.verified) >= apiKeyCacheMax {
				delete(v.verified, k)
			}
			if len(v.verified) < apiKeyCacheMax/2 {
				break
			}
		}
	}
	v.verified[id] = verifiedKey{hash: hash, digest: digest, until: now.Add(apiKeyCacheTTL)}
	return true
}

// SetClock replaces the verifier's clock (tests).
func (v *APIKeyVerifier) SetClock(now func() time.Time) { v.now = now }

// SetLegacyCheck replaces the argon2id comparison (tests).
func (v *APIKeyVerifier) SetLegacyCheck(check func(secret, hash string) bool) { v.check = check }
