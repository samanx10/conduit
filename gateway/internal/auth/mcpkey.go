package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// MCP keys (ADR-010, assumption A10, audit CBE-02).
//
// Claude Code, Cursor and Claude Desktop (through mcp-remote) take a static
// Authorization header and cannot do the client credentials exchange, so a
// 10-minute agent token dies under them. An MCP key is a long-lived bearer
// credential for one agent that they can hold instead:
//
//	cak_<key id: 32 hex>_<secret: 43 base64url chars, 32 random bytes>
//
// It is accepted on /mcp only (the admin API takes human tokens only), and
// every request re-checks the key's expiry and revocation and its agent's
// revocation, so revoking either stops the very next call. Only SHA-256 of
// the secret is stored: the secret is 256 random bits, so a fast hash is
// enough, and checking it costs microseconds on every MCP request.

// MCPKeyPrefix starts every MCP key.
const MCPKeyPrefix = "cak_"

// MCPKey is a freshly minted key. Key is shown once; Hash is what is stored.
type MCPKey struct {
	ID    string // uuid, the agent_mcp_keys row id
	Key   string // cak_<id hex>_<secret>
	Hash  string // $sha256$<base64>
	Last4 string
}

// NewMCPKey mints a key with a random v4 uuid as its id.
func NewMCPKey() (MCPKey, error) {
	id := make([]byte, 16)
	sec := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return MCPKey{}, err
	}
	if _, err := rand.Read(sec); err != nil {
		return MCPKey{}, err
	}
	id[6] = (id[6] & 0x0f) | 0x40 // version 4
	id[8] = (id[8] & 0x3f) | 0x80 // RFC 4122 variant
	secret := base64.RawURLEncoding.EncodeToString(sec)
	key := MCPKeyPrefix + hex.EncodeToString(id) + "_" + secret
	return MCPKey{ID: uuidString(id), Key: key, Hash: HashMCPKeySecret(secret), Last4: key[len(key)-4:]}, nil
}

func uuidString(b []byte) string {
	h := hex.EncodeToString(b)
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}

// IsMCPKey reports whether a bearer credential is shaped like an MCP key
// (it may still be wrong). Agent tokens are JWTs and never start with cak_.
func IsMCPKey(token string) bool { return strings.HasPrefix(token, MCPKeyPrefix) }

// ParseMCPKey splits a key into its row id (uuid form) and secret.
func ParseMCPKey(key string) (id, secret string, ok bool) {
	rest, found := strings.CutPrefix(key, MCPKeyPrefix)
	if !found || len(rest) != 32+1+43 || rest[32] != '_' {
		return "", "", false
	}
	raw, err := hex.DecodeString(rest[:32])
	if err != nil {
		return "", "", false
	}
	secret = rest[33:]
	if b, err := base64.RawURLEncoding.DecodeString(secret); err != nil || len(b) != 32 {
		return "", "", false
	}
	return uuidString(raw), secret, true
}

// HashMCPKeySecret is the stored form of a key's secret.
func HashMCPKeySecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return "$sha256$" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// CheckMCPKeySecret compares in constant time.
func CheckMCPKeySecret(secret, stored string) bool {
	return subtle.ConstantTimeCompare([]byte(HashMCPKeySecret(secret)), []byte(stored)) == 1
}
