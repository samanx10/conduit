package answer

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/secrets"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

func box(t *testing.T) *secrets.Box {
	t.Helper()
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	b, err := secrets.New(k)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const plainKey = "sk-ant-api03-SECRET-abcd1234WXYZ"

var user1 = adminlog.Actor{ID: "user_1", Name: "Ann"}

func TestKeyStoreRoundTripAndMasking(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "keys_test")
	ks := NewKeyStore(pool, box(t))

	info, err := ks.Get(ctx, tenant)
	if err != nil || info.Configured || !info.Enabled {
		t.Fatalf("fresh tenant: %+v %v", info, err)
	}
	if m, err := ks.ModelFor(ctx, tenant); m != nil || err != nil {
		t.Fatalf("no key means the fake: %v %v", m, err)
	}

	info, err = ks.Put(ctx, tenant, user1, KeyInput{Provider: ProviderAnthropic, APIKey: "  " + plainKey + " "})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Configured || info.Last4 != "WXYZ" || info.Model != DefaultAnthropicModel || info.Provider != "anthropic" {
		t.Fatalf("info %+v", info)
	}
	raw, _ := json.Marshal(info)
	if strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "api_key") {
		t.Fatalf("GET body would leak the key: %s", raw)
	}

	// At rest the key is sealed, not stored.
	var sealed []byte
	if err := pool.QueryRow(ctx, `SELECT key_sealed FROM tenant_model_keys WHERE tenant_id = $1`, tenant).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sealed), "SECRET") {
		t.Fatal("key stored in plaintext")
	}

	m, err := ks.ModelFor(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	a, ok := m.(Anthropic)
	if !ok || a.APIKey != plainKey || a.Model != DefaultAnthropicModel {
		t.Fatalf("model %+v", m)
	}

	// A different gateway key can't open it, and that is an error, not a
	// silent fall back to the fake.
	other := NewKeyStore(pool, box(t))
	if _, err := other.ModelFor(ctx, tenant); !errors.Is(err, secrets.ErrOpen) {
		t.Fatalf("want ErrOpen, got %v", err)
	}

	// Moving the sealed row to another tenant doesn't make it usable there.
	thief := testdb.Tenant(t, pool, "keys_thief")
	if _, err := pool.Exec(ctx, `
		INSERT INTO tenant_model_keys (tenant_id, provider, model, key_sealed, key_last4, updated_by)
		SELECT $2, provider, model, key_sealed, key_last4, 'x' FROM tenant_model_keys WHERE tenant_id = $1`, tenant, thief); err != nil {
		t.Fatal(err)
	}
	if _, err := ks.ModelFor(ctx, thief); !errors.Is(err, secrets.ErrOpen) {
		t.Fatalf("copied row must not decrypt for another tenant, got %v", err)
	}

	if err := ks.Delete(ctx, tenant, user1); err != nil {
		t.Fatal(err)
	}
	if info, _ := ks.Get(ctx, tenant); info.Configured {
		t.Fatal("key still configured after delete")
	}
	// Clearing nothing is not a change.
	if err := ks.Delete(ctx, tenant, user1); err != nil {
		t.Fatal(err)
	}

	// Each change left one admin event, and none carries the key.
	events, err := adminlog.Recent(ctx, pool, tenant, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Action != adminlog.ModelKeyClear || events[1].Action != adminlog.ModelKeySet {
		t.Fatalf("admin events %+v", events)
	}
	set := events[1]
	if set.Actor != "user_1" || set.ActorName != "Ann" || set.Detail["provider"] != "anthropic" || set.Detail["key_last4"] != "WXYZ" {
		t.Fatalf("model_key.set %+v", set)
	}
	raw, _ = json.Marshal(events)
	if strings.Contains(string(raw), "SECRET") {
		t.Fatalf("admin event leaks the key: %s", raw)
	}
}

func TestKeyStoreValidation(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "keys_valid")
	ks := NewKeyStore(pool, box(t))

	cases := []struct {
		name string
		in   KeyInput
		ok   bool
	}{
		{"unknown provider", KeyInput{Provider: "mistral", APIKey: plainKey}, false},
		{"gemini default model", KeyInput{Provider: "gemini", APIKey: plainKey}, true},
		{"gemini with base url", KeyInput{Provider: "gemini", APIKey: plainKey, BaseURL: "https://evil.example"}, false},
		{"gemini model with a path", KeyInput{Provider: "gemini", APIKey: plainKey, Model: "../../v1/files"}, false},
		{"gemini custom model", KeyInput{Provider: "gemini", APIKey: plainKey, Model: "gemini-3.5-flash-lite"}, true},
		{"short key", KeyInput{Provider: "anthropic", APIKey: "abc"}, false},
		{"anthropic with base url", KeyInput{Provider: "anthropic", APIKey: plainKey, BaseURL: "https://evil.example"}, false},
		{"openai http base url", KeyInput{Provider: "openai", APIKey: plainKey, BaseURL: "http://127.0.0.1:9999/v1"}, false},
		{"openai creds in url", KeyInput{Provider: "openai", APIKey: plainKey, BaseURL: "https://u:p@llm.example/v1"}, false},
		{"openai relative url", KeyInput{Provider: "openai", APIKey: plainKey, BaseURL: "/v1"}, false},
		{"openai default url", KeyInput{Provider: "openai", APIKey: plainKey}, true},
		{"openai custom https", KeyInput{Provider: "openai", APIKey: plainKey, BaseURL: "https://llm.internal.example/v1", Model: "local-model"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ks.Put(ctx, tenant, user1, tc.in)
			var bad ErrInvalidKey
			if tc.ok && err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if !tc.ok && !errors.As(err, &bad) {
				t.Fatalf("want ErrInvalidKey, got %v", err)
			}
		})
	}

	ks.AllowHTTP = true
	if _, err := ks.Put(ctx, tenant, user1, KeyInput{Provider: "openai", APIKey: plainKey, BaseURL: "http://127.0.0.1:9999/v1"}); err != nil {
		t.Fatalf("dev mode should allow http: %v", err)
	}

	disabled := NewKeyStore(pool, nil)
	if _, err := disabled.Put(ctx, tenant, user1, KeyInput{Provider: "anthropic", APIKey: plainKey}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("want ErrDisabled, got %v", err)
	}
	if m, err := disabled.ModelFor(ctx, tenant); m != nil || err != nil {
		t.Fatal("without a secrets key every tenant gets the fake")
	}
}

func TestKeyStoreGemini(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "keys_gemini")
	ks := NewKeyStore(pool, box(t))

	info, err := ks.Put(ctx, tenant, user1, KeyInput{Provider: ProviderGemini, APIKey: "AIzaSy-test-key-GEM1"})
	if err != nil {
		t.Fatal(err)
	}
	if info.Provider != "gemini" || info.Model != DefaultGeminiModel || info.Last4 != "GEM1" || info.BaseURL != nil {
		t.Fatalf("info %+v", info)
	}
	m, err := ks.ModelFor(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	g, ok := m.(Gemini)
	if !ok || g.APIKey != "AIzaSy-test-key-GEM1" || g.BaseURL != DefaultGeminiBaseURL || g.Model != DefaultGeminiModel {
		t.Fatalf("model %+v", m)
	}
}
