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

// Peek never charges, and agrees with Allow about the next event.
func TestPeekDoesNotCharge(t *testing.T) {
	limiters := map[string]interface {
		ratelimit.Limiter
		ratelimit.Peeker
	}{"memory": ratelimit.NewMemory()}
	if url := os.Getenv("REDIS_URL"); url != "" {
		opts, err := redis.ParseURL(url)
		if err != nil {
			t.Fatal(err)
		}
		client := redis.NewClient(opts)
		defer client.Close()
		limiters["redis"] = ratelimit.NewRedis(client)
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	limit := ratelimit.Limit{PerMinute: 60, Burst: 2}
	ctx := context.Background()
	for name, m := range limiters {
		t.Run(name, func(t *testing.T) {
			key := "peek:" + hex.EncodeToString(b) + name
			for range 5 {
				if res, err := m.Peek(ctx, key, limit); err != nil || !res.Allowed {
					t.Fatalf("peek refused a fresh key: %+v %v", res, err)
				}
			}
			for i := range 2 {
				if res, _ := m.Allow(ctx, key, limit); !res.Allowed {
					t.Fatalf("allow %d refused", i)
				}
			}
			res, _ := m.Peek(ctx, key, limit)
			if res.Allowed || res.RetryAfter <= 0 {
				t.Fatalf("peek after the burst: %+v", res)
			}
			if res, _ := m.Allow(ctx, key, limit); res.Allowed {
				t.Fatal("peek and allow disagree")
			}
		})
	}
}

// Peek reports what is left without spending it; Allow reports what is left
// after it. Both limiters, the Redis one when REDIS_URL is set.
func TestLimiterRemainingAndPeek(t *testing.T) {
	limiters := map[string]ratelimit.Limiter{"memory": ratelimit.NewMemory()}
	if url := os.Getenv("REDIS_URL"); url != "" {
		opts, err := redis.ParseURL(url)
		if err != nil {
			t.Fatal(err)
		}
		client := redis.NewClient(opts)
		defer client.Close()
		limiters["redis"] = ratelimit.NewRedis(client)
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	key := "test:peek:" + hex.EncodeToString(b)
	limit := ratelimit.Limit{PerMinute: 3, Burst: 3, Period: time.Hour}
	ctx := context.Background()
	for name, limiter := range limiters {
		t.Run(name, func(t *testing.T) {
			peeker := limiter.(ratelimit.Peeker)
			k := key + name
			for range 2 {
				if res, err := peeker.Peek(ctx, k, limit); err != nil || res.Remaining != 3 {
					t.Fatalf("peek before any call: %d left (%v), want 3", res.Remaining, err)
				}
			}
			for want := 2; want >= 0; want-- {
				res, _ := limiter.Allow(ctx, k, limit)
				if !res.Allowed || res.Remaining != want {
					t.Fatalf("allow: allowed %v, %d left, want %d", res.Allowed, res.Remaining, want)
				}
			}
			if res, _ := peeker.Peek(ctx, k, limit); res.Remaining != 0 || res.Allowed {
				t.Fatalf("peek when spent: %+v", res)
			}
			if res, _ := limiter.Allow(ctx, k, limit); res.Allowed {
				t.Fatal("a peek must not have given anything back")
			}
			if res, _ := peeker.Peek(ctx, k+"other", limit); res.Remaining != 3 {
				t.Fatalf("another key: %d", res.Remaining)
			}
		})
	}
}
