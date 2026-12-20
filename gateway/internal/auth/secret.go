package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Client secrets are stored as argon2id hashes (OWASP baseline parameters).
// The secret itself is 32 random bytes, shown once when the agent is created.

const (
	argonTime    = 2
	argonMemory  = 19 * 1024 // KiB
	argonThreads = 1
	argonKeyLen  = 32
)

// NewClientCredentials returns a public client id and a secret.
func NewClientCredentials() (clientID, secret string, err error) {
	id := make([]byte, 9)
	sec := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return "", "", err
	}
	if _, err := rand.Read(sec); err != nil {
		return "", "", err
	}
	return "agt_" + base64.RawURLEncoding.EncodeToString(id),
		"cs_" + base64.RawURLEncoding.EncodeToString(sec), nil
}

// HashSecret encodes as $argon2id$v=19$m=…,t=…,p=…$salt$hash.
func HashSecret(secret string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	sum := argon2.IDKey([]byte(secret), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(sum)), nil
}

var errBadHash = errors.New("malformed secret hash")

// CheckSecret compares in constant time. A malformed stored hash is a
// mismatch, not a pass.
func CheckSecret(secret, encoded string) bool {
	ok, err := checkSecret(secret, encoded)
	return err == nil && ok
}

func checkSecret(secret, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errBadHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errBadHash
	}
	var m uint32
	var t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false, errBadHash
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, errBadHash
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false, errBadHash
	}
	got := argon2.IDKey([]byte(secret), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// dummyHash is checked against when a client id is unknown, so a miss costs
// the same time as a wrong secret and client ids can't be enumerated by timing.
var dummyHash, _ = HashSecret("dummy-secret-for-timing")

// BurnSecretCheck spends one hash's worth of time.
func BurnSecretCheck(secret string) { _ = CheckSecret(secret, dummyHash) }
