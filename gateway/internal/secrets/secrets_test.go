package secrets

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"testing"
)

func newBox(t *testing.T) *Box {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	b, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealOpenRoundTrip(t *testing.T) {
	b := newBox(t)
	plain := []byte("sk-ant-test-1234567890")
	sealed, err := b.Seal(plain, []byte("acme"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, plain) {
		t.Fatal("ciphertext contains the plaintext")
	}
	got, err := b.Open(sealed, []byte("acme"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("got %q", got)
	}
	again, _ := b.Seal(plain, []byte("acme"))
	if bytes.Equal(again, sealed) {
		t.Fatal("two seals of the same key produced the same bytes: nonce reuse")
	}
}

func TestOpenFailures(t *testing.T) {
	b := newBox(t)
	sealed, _ := b.Seal([]byte("secret"), []byte("acme"))
	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 1

	cases := []struct {
		name   string
		box    *Box
		sealed []byte
		aad    string
	}{
		{"other tenant", b, sealed, "globex"},
		{"tampered", b, tampered, "acme"},
		{"other key", newBox(t), sealed, "acme"},
		{"truncated", b, sealed[:5], "acme"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.box.Open(tc.sealed, []byte(tc.aad)); !errors.Is(err, ErrOpen) {
				t.Fatalf("want ErrOpen, got %v", err)
			}
		})
	}
}

func TestFromEnv(t *testing.T) {
	if b, err := FromEnv("", false); b != nil || err != nil {
		t.Fatalf("no key and no dev flag must disable BYOK, got %v %v", b, err)
	}
	b, err := FromEnv("", true)
	if err != nil || b == nil || !b.Insecure {
		t.Fatalf("dev flag must give the insecure dev box, got %v %v", b, err)
	}
	if _, err := FromEnv("not base64!", false); err == nil {
		t.Fatal("want an error for a malformed key")
	}
	if _, err := FromEnv(base64.StdEncoding.EncodeToString([]byte("short")), false); err == nil {
		t.Fatal("want an error for a short key")
	}
	k := base64.StdEncoding.EncodeToString(make([]byte, 32))
	if b, err := FromEnv(k, false); err != nil || b == nil || b.Insecure {
		t.Fatalf("got %v %v", b, err)
	}
}
