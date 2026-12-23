package config

import (
	"testing"
	"time"
)

func TestEmbeddingsDefaults(t *testing.T) {
	for _, k := range []string{"EMBEDDER_URL", "EMBED_QUERY_TIMEOUT", "EMBED_BYOK_TIMEOUT", "EMBED_CACHE_SIZE", "RETRIEVAL_EF_SEARCH", "ALLOW_BYOK_EMBEDDINGS"} {
		t.Setenv(k, "")
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := Embeddings{QueryTimeout: 250 * time.Millisecond, BYOKTimeout: 2 * time.Second, CacheSize: 10000, EFSearch: 100, AllowBYOK: true}
	if c.Embeddings != want {
		t.Fatalf("got %+v, want %+v", c.Embeddings, want)
	}
	t.Setenv("EMBEDDER_URL", "http://embedder:8090/")
	t.Setenv("ALLOW_BYOK_EMBEDDINGS", "false")
	t.Setenv("EMBED_CACHE_SIZE", "0")
	if c, err = Load(); err != nil || c.Embeddings.EmbedderURL != "http://embedder:8090" || c.Embeddings.AllowBYOK || c.Embeddings.CacheSize != 0 {
		t.Fatalf("got %+v, %v", c.Embeddings, err)
	}
}

func TestEmbeddingsRejectsBadValues(t *testing.T) {
	for k, v := range map[string]string{
		"EMBEDDER_URL":          "embedder:8090",
		"EMBED_QUERY_TIMEOUT":   "0s",
		"EMBED_BYOK_TIMEOUT":    "soon",
		"EMBED_CACHE_SIZE":      "-1",
		"RETRIEVAL_EF_SEARCH":   "5000",
		"ALLOW_BYOK_EMBEDDINGS": "maybe",
	} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := Load(); err == nil {
				t.Fatalf("%s=%s accepted", k, v)
			}
		})
	}
}
