// Package secrets encrypts tenant secrets (BYOK provider keys) at rest.
//
// AES-256-GCM with a random 96-bit nonce per seal, stored as nonce||ciphertext.
// The tenant id is bound in as additional data, so a ciphertext copied into
// another tenant's row fails to open instead of decrypting to a usable key.
// The gateway key comes from CONDUIT_SECRETS_KEY; it never touches the
// database, so a database dump alone does not reveal a tenant's key.
package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
)

var ErrOpen = errors.New("secret could not be decrypted")

type Box struct {
	aead cipher.AEAD
	// Insecure is true when the box runs on the built-in development key.
	Insecure bool
}

// devKeyMaterial is a public, fixed key for local development only. Anything
// sealed with it is effectively plaintext, which is why using it needs an
// explicit flag and is logged at startup.
const devKeyMaterial = "conduit-insecure-development-key-do-not-use-in-production"

// FromEnv builds the box from a base64 32-byte key. With an empty key it
// returns the insecure development box when dev is true, and (nil, nil)
// otherwise: BYOK is then disabled rather than silently insecure.
func FromEnv(encodedKey string, dev bool) (*Box, error) {
	if encodedKey == "" {
		if !dev {
			return nil, nil
		}
		sum := sha256.Sum256([]byte(devKeyMaterial))
		b, err := New(sum[:])
		if err != nil {
			return nil, err
		}
		b.Insecure = true
		return b, nil
	}
	key, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil {
		return nil, fmt.Errorf("CONDUIT_SECRETS_KEY is not base64: %w", err)
	}
	return New(key)
}

func New(key []byte) (*Box, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("secrets key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal encrypts plaintext bound to aad (the tenant id).
func (b *Box) Seal(plaintext, aad []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, plaintext, aad), nil
}

// Open decrypts a Seal output. A wrong key, wrong aad or tampered bytes all
// return ErrOpen.
func (b *Box) Open(sealed, aad []byte) ([]byte, error) {
	n := b.aead.NonceSize()
	if len(sealed) < n+b.aead.Overhead() {
		return nil, ErrOpen
	}
	out, err := b.aead.Open(nil, sealed[:n], sealed[n:], aad)
	if err != nil {
		return nil, ErrOpen
	}
	return out, nil
}
