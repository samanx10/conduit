package ratelimit_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/samanx10/conduit/gateway/internal/ratelimit"
)

// The Redis limiter against a real Redis (REDIS_URL), same burst contract as
// the in-memory one the unit tests use.
func TestRedisLimiterBurst(t *testing.T) {
	url := os.Getenv("REDIS_URL")
	if url == "" {
		t.Skip("REDIS_URL not set")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(opts)
	defer client.Close()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	key := "test:" + hex.EncodeToString(b)

	for name, limiter := range map[string]ratelimit.Limiter{"redis": ratelimit.NewRedis(client), "memory": ratelimit.NewMemory()} {
		t.Run(name, func(t *testing.T) {
			allowed := 0
			for range 6 {
				res, err := limiter.Allow(context.Background(), key+name, ratelimit.Limit{PerMinute: 60, Burst: 3})
				if err != nil {
					t.Fatal(err)
				}
				if res.Allowed {
					allowed++
				} else if res.RetryAfter <= 0 {
					t.Fatal("refused without a retry-after")
				}
			}
			if allowed != 3 {
				t.Fatalf("allowed %d of 6 with burst 3", allowed)
			}
		})
	}
}

// An hourly limit (uploads): after the burst, the wait is one emission
// interval of the hour, not of a minute.
func TestMemoryLimiterHourlyPeriod(t *testing.T) {
	limiter := ratelimit.NewMemory()
	limit := ratelimit.Limit{PerMinute: 30, Burst: 2, Period: time.Hour}
	for i := range 2 {
		if res, _ := limiter.Allow(context.Background(), "u", limit); !res.Allowed {
			t.Fatalf("call %d refused inside the burst", i+1)
		}
	}
	res, _ := limiter.Allow(context.Background(), "u", limit)
	if res.Allowed {
		t.Fatal("third call allowed past a burst of 2")
	}
	if res.RetryAfter < time.Minute || res.RetryAfter > 2*time.Minute {
		t.Fatalf("retry after %s, want about 2m (an hour / 30)", res.RetryAfter)
	}
}
