package auth_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samanx10/conduit/gateway/internal/auth"
)

type fakeKeys struct {
	rec     auth.APIKeyRecord
	touches atomic.Int32
}

func (f *fakeKeys) APIKey(_ context.Context, id string) (auth.APIKeyRecord, error) {
	if id != f.rec.ID {
		return auth.APIKeyRecord{}, auth.ErrAPIKeyNotFound
	}
	return f.rec, nil
}

func (f *fakeKeys) TouchAPIKey(context.Context, string) error { f.touches.Add(1); return nil }

const keyID = "0b7c5d1e-2f3a-4b5c-8d9e-0f1a2b3c4d5e"

func newKey(t *testing.T, scope auth.APIKeyScope) (*fakeKeys, string) {
	t.Helper()
	token, secret, last4, err := auth.NewAPIKey(keyID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, "cdk_0b7c5d1e2f3a4b5c8d9e0f1a2b3c4d5e_") || !strings.HasSuffix(token, last4) || len(last4) != 4 {
		t.Fatalf("token shape: %s (%s)", token, last4)
	}
	hash := auth.HashAPIKeySecret(secret)
	if !strings.HasPrefix(hash, "$sha256$") {
		t.Fatalf("hash %q", hash)
	}
	return &fakeKeys{rec: auth.APIKeyRecord{ID: keyID, Tenant: "wor_1", Name: "ci", Scope: scope, SecretHash: hash, CreatedBy: "user_1"}}, token
}

// legacyKey is a key from before 00210, stored as argon2id.
func legacyKey(t *testing.T) (*fakeKeys, string) {
	t.Helper()
	token, secret, _, err := auth.NewAPIKey(keyID)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	return &fakeKeys{rec: auth.APIKeyRecord{ID: keyID, Tenant: "wor_1", Name: "ci", Scope: auth.ScopeAdmin, SecretHash: hash, CreatedBy: "user_1"}}, token
}

func TestAPIKeyRoundTrip(t *testing.T) {
	for scope, role := range map[auth.APIKeyScope]auth.Role{
		auth.ScopeRead: auth.RoleDemo, auth.ScopeWrite: auth.RoleMember, auth.ScopeAdmin: auth.RoleAdmin,
	} {
		keys, token := newKey(t, scope)
		p, err := auth.NewAPIKeyVerifier(keys).Verify(context.Background(), token)
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		if p.Kind != auth.KindAPIKey || p.Subject != "apikey:"+keyID || p.Role != role || p.Tenant != "wor_1" || p.Name != "ci" || p.KeyID != keyID ||
			p.CreatedBy != "user_1" || p.Person() != "user_1" {
			t.Fatalf("%s: principal %+v", scope, p)
		}
		if keys.touches.Load() != 1 {
			t.Fatalf("touches %d", keys.touches.Load())
		}
	}
}

func TestAPIKeyRefusals(t *testing.T) {
	keys, token := newKey(t, auth.ScopeAdmin)
	v := auth.NewAPIKeyVerifier(keys)
	ctx := context.Background()

	for name, bad := range map[string]string{
		"not a key":     "eyJhbGciOi.x.y",
		"short":         "cdk_abc",
		"no separator":  "cdk_" + strings.Repeat("a", 80),
		"bad hex":       "cdk_" + strings.Repeat("z", 32) + "_" + strings.Repeat("a", 43),
		"unknown id":    "cdk_" + strings.Repeat("a", 32) + "_" + token[len(token)-43:],
		"wrong secret":  token[:len(token)-43] + strings.Repeat("A", 43),
		"secret length": token + "x",
	} {
		if _, err := v.Verify(ctx, bad); err != auth.ErrInvalidToken {
			t.Errorf("%s: %v, want ErrInvalidToken", name, err)
		}
	}

	// Revocation and expiry apply at once, even with the check cached.
	if _, err := v.Verify(ctx, token); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	keys.rec.RevokedAt = &now
	if _, err := v.Verify(ctx, token); err != auth.ErrInvalidToken {
		t.Fatalf("revoked: %v", err)
	}
	keys.rec.RevokedAt = nil
	past := now.Add(-time.Second)
	keys.rec.ExpiresAt = &past
	if _, err := v.Verify(ctx, token); err != auth.ErrInvalidToken {
		t.Fatalf("expired: %v", err)
	}
	keys.rec.ExpiresAt = nil

	// A rotated hash (a different key under the same id) is checked afresh.
	other, otherToken := newKey(t, auth.ScopeAdmin)
	keys.rec.SecretHash = other.rec.SecretHash
	if _, err := v.Verify(ctx, token); err != auth.ErrInvalidToken {
		t.Fatalf("old secret against new hash: %v", err)
	}
	if _, err := v.Verify(ctx, otherToken); err != nil {
		t.Fatalf("new secret: %v", err)
	}
}

func TestParseAPIKey(t *testing.T) {
	token, secret, _, _ := auth.NewAPIKey(keyID)
	id, got, ok := auth.ParseAPIKey(token)
	if !ok || id != keyID || got != secret {
		t.Fatalf("parse: %q %q %v", id, got, ok)
	}
	if !auth.LooksLikeAPIKey(token) || auth.LooksLikeAPIKey("eyJ") {
		t.Fatal("LooksLikeAPIKey")
	}
	if _, _, _, err := auth.NewAPIKey("not-a-uuid"); err == nil {
		t.Fatal("NewAPIKey accepted a bad id")
	}
}

func TestLegacyArgonKeysStillWorkButCheckFewAtOnce(t *testing.T) {
	keys, token := legacyKey(t)
	v := auth.NewAPIKeyVerifier(keys)
	ctx := context.Background()
	if _, err := v.Verify(ctx, token); err != nil {
		t.Fatalf("legacy key: %v", err)
	}

	// Wrong secrets for a known id: never more than a few argon2id checks at
	// once, however many requests arrive together.
	var running, peak, calls atomic.Int32
	v.SetLegacyCheck(func(secret, hash string) bool {
		calls.Add(1)
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		running.Add(-1)
		return auth.CheckSecret(secret, hash)
	})
	bad := token[:len(token)-43] + strings.Repeat("B", 43)
	var wg sync.WaitGroup
	for range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := v.Verify(ctx, bad); err != auth.ErrInvalidToken {
				t.Errorf("wrong secret: %v", err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 40 || peak.Load() > 4 {
		t.Fatalf("%d checks, %d at once; want 40, at most 4", calls.Load(), peak.Load())
	}

	// A request that gives up while waiting for a slot is refused, not hashed.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	block := make(chan struct{})
	var entered atomic.Int32
	v.SetLegacyCheck(func(string, string) bool { entered.Add(1); <-block; return false })
	for range 4 {
		go func() { _, _ = v.Verify(ctx, bad) }()
	}
	for entered.Load() < 4 { // every slot taken
		time.Sleep(time.Millisecond)
	}
	if _, err := v.Verify(cancelled, bad); err != auth.ErrInvalidToken {
		t.Fatalf("cancelled: %v", err)
	}
	close(block)
}

func TestSHA256KeysNeverUseTheSlowCheck(t *testing.T) {
	keys, token := newKey(t, auth.ScopeAdmin)
	v := auth.NewAPIKeyVerifier(keys)
	v.SetLegacyCheck(func(string, string) bool { t.Fatal("argon2id check on a sha256 key"); return false })
	if _, err := v.Verify(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(context.Background(), token[:len(token)-43]+strings.Repeat("C", 43)); err != auth.ErrInvalidToken {
		t.Fatalf("wrong secret: %v", err)
	}
}

func TestAPIKeyFollowsItsCreatorsRole(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		scope   auth.APIKeyScope
		creator string
		want    auth.Role
		refused bool
	}{
		{auth.ScopeAdmin, "", auth.RoleAdmin, false}, // not a person (mint-dev-token), or no organization
		{auth.ScopeAdmin, "owner", auth.RoleAdmin, false},
		{auth.ScopeAdmin, "admin", auth.RoleAdmin, false},
		{auth.ScopeAdmin, "member,admin", auth.RoleAdmin, false},
		{auth.ScopeAdmin, "member", auth.RoleMember, false}, // demoted: the admin key acts as a member
		{auth.ScopeAdmin, "something-new", auth.RoleMember, false},
		{auth.ScopeWrite, "member", auth.RoleMember, false},
		{auth.ScopeRead, "member", auth.RoleDemo, false},
		{auth.ScopeAdmin, auth.CreatorNotMember, "", true}, // removed: every key of theirs stops working
		{auth.ScopeRead, auth.CreatorNotMember, "", true},
	} {
		keys, token := newKey(t, c.scope)
		keys.rec.CreatorRole = c.creator
		p, err := auth.NewAPIKeyVerifier(keys).Verify(ctx, token)
		if c.refused {
			if err != auth.ErrInvalidToken {
				t.Errorf("%s key, creator %q: %v, want refused", c.scope, c.creator, err)
			}
			continue
		}
		if err != nil || p.Role != c.want {
			t.Errorf("%s key, creator %q: role %q, %v; want %q", c.scope, c.creator, p.Role, err, c.want)
		}
	}
}
