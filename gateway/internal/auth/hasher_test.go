package auth_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/auth"
)

func pepper(b byte) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = b
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func TestSecretHasherWithoutPepperIsArgon2id(t *testing.T) {
	h, err := auth.NewSecretHasher("")
	if err != nil {
		t.Fatal(err)
	}
	enc, alg, err := h.Hash("cs_secret")
	if err != nil || alg != auth.AlgArgon2id || !strings.HasPrefix(enc, "$argon2id$") {
		t.Fatalf("hash = %q %q %v", enc, alg, err)
	}
	if ok, rehash := h.Check("cs_secret", enc); !ok || rehash {
		t.Fatalf("check = %v rehash %v", ok, rehash)
	}
	if ok, _ := h.Check("cs_wrong", enc); ok {
		t.Fatal("wrong secret passed")
	}
}

func TestSecretHasherPepperAndRehash(t *testing.T) {
	h, err := auth.NewSecretHasher(pepper(7))
	if err != nil {
		t.Fatal(err)
	}
	enc, alg, err := h.Hash("cs_secret")
	if err != nil || alg != auth.AlgHMACSHA256 || !strings.HasPrefix(enc, "$hmac-sha256$p=") {
		t.Fatalf("hash = %q %q %v", enc, alg, err)
	}
	if auth.AlgOf(enc) != auth.AlgHMACSHA256 {
		t.Fatal("AlgOf")
	}
	if ok, rehash := h.Check("cs_secret", enc); !ok || rehash {
		t.Fatalf("hmac check = %v rehash %v", ok, rehash)
	}
	if ok, _ := h.Check("cs_wrong", enc); ok {
		t.Fatal("wrong secret passed hmac")
	}

	// An argon2id hash from before the pepper still verifies, and asks to be rehashed.
	old, _ := auth.HashSecret("cs_old")
	if ok, rehash := h.Check("cs_old", old); !ok || !rehash {
		t.Fatalf("argon2 under pepper = %v rehash %v", ok, rehash)
	}
	if ok, rehash := h.Check("cs_nope", old); ok || rehash {
		t.Fatal("a wrong secret must not ask for a rehash")
	}

	// Another pepper, or none, never accepts the hash.
	other, _ := auth.NewSecretHasher(pepper(8))
	if ok, _ := other.Check("cs_secret", enc); ok {
		t.Fatal("hash made with another pepper passed")
	}
	none, _ := auth.NewSecretHasher("")
	if ok, _ := none.Check("cs_secret", enc); ok {
		t.Fatal("hmac hash passed without a pepper")
	}
	var nilHasher *auth.SecretHasher
	if nilHasher.Peppered() {
		t.Fatal("nil hasher peppered")
	}
}

func TestSecretHasherRefusesWeakPepper(t *testing.T) {
	for _, p := range []string{"not base64 !!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := auth.NewSecretHasher(p); err == nil {
			t.Fatalf("pepper %q accepted", p)
		}
	}
}

func TestMCPKeyRoundTrip(t *testing.T) {
	k, err := auth.NewMCPKey()
	if err != nil {
		t.Fatal(err)
	}
	if !auth.IsMCPKey(k.Key) || len(k.Key) != 4+32+1+43 || k.Last4 != k.Key[len(k.Key)-4:] {
		t.Fatalf("key shape %q", k.Key)
	}
	id, secret, ok := auth.ParseMCPKey(k.Key)
	if !ok || id != k.ID || len(id) != 36 || id[14] != '4' {
		t.Fatalf("parse = %q %v (want %q)", id, ok, k.ID)
	}
	if !auth.CheckMCPKeySecret(secret, k.Hash) {
		t.Fatal("own secret refused")
	}
	if auth.CheckMCPKeySecret(secret+"x", k.Hash) || strings.Contains(k.Hash, secret) {
		t.Fatal("hash check or storage is wrong")
	}
	for _, bad := range []string{"", "cak_", k.Key + "x", strings.Replace(k.Key, "cak_", "cdk_", 1),
		k.Key[:36] + "-" + k.Key[37:], "cak_" + strings.Repeat("z", 32) + k.Key[36:]} {
		if _, _, ok := auth.ParseMCPKey(bad); ok {
			t.Fatalf("parsed %q", bad)
		}
	}
	if auth.IsMCPKey("eyJhbGciOi") {
		t.Fatal("a JWT is not a key")
	}
}
