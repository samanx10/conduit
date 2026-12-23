// Package ratelimit is stage 5's store: GCRA per agent and tool.
//
// Production uses Redis (one round trip, shared by every gateway instance).
// Memory implements the same interface for unit tests only: it is per process,
// so two instances behind a load balancer would each allow the full rate.
package ratelimit

import (
	"context"
	"sync"
	"time"

	"github.com/go-redis/redis_rate/v10"
	"github.com/redis/go-redis/v9"

	"github.com/samanx10/conduit/gateway/internal/obs"
)

// Limit is a sustained rate plus a burst allowance: PerMinute events per
// Period, which is one minute when zero (uploads use an hour).
type Limit struct {
	PerMinute int
	Burst     int
	Period    time.Duration
}

func (l Limit) period() time.Duration {
	if l.Period <= 0 {
		return time.Minute
	}
	return l.Period
}

type Result struct {
	Allowed    bool
	RetryAfter time.Duration
	// Remaining is how many more events the key may have right now.
	Remaining int
}

type Limiter interface {
	Allow(ctx context.Context, key string, limit Limit) (Result, error)
}

// Peeker reports what a key has left without spending any of it: the
// uploads page shows the hour's remaining uploads before the first one, and
// /oauth/token checks the per-IP limit that only failed attempts charge
// (audit CBE-15). With nothing left, RetryAfter says when the next one is.
type Peeker interface {
	Peek(ctx context.Context, key string, limit Limit) (Result, error)
}

type Redis struct{ limiter *redis_rate.Limiter }

func NewRedis(client *redis.Client) *Redis { return &Redis{limiter: redis_rate.NewLimiter(client)} }

func (r *Redis) Allow(ctx context.Context, key string, limit Limit) (Result, error) {
	res, err := r.limiter.Allow(ctx, "conduit:rl:"+key, redis_rate.Limit{Rate: limit.PerMinute, Burst: limit.Burst, Period: limit.period()})
	if err != nil {
		obs.DependencyErrors.Inc("redis", "error")
		return Result{}, err
	}
	return Result{Allowed: res.Allowed > 0, RetryAfter: res.RetryAfter, Remaining: res.Remaining}, nil
}

// Peek is AllowN with a cost of zero, which reads the GCRA state and spends
// nothing.
func (r *Redis) Peek(ctx context.Context, key string, limit Limit) (Result, error) {
	res, err := r.limiter.AllowN(ctx, "conduit:rl:"+key, redis_rate.Limit{Rate: limit.PerMinute, Burst: limit.Burst, Period: limit.period()}, 0)
	if err != nil {
		return Result{}, err
	}
	if res.Remaining >= 1 {
		return Result{Allowed: true, Remaining: res.Remaining}, nil
	}
	// A zero-cost request is never refused, so redis_rate reports no
	// retry time: the next event is one emission interval away at most.
	retry := res.RetryAfter
	if retry <= 0 {
		retry = limit.period() / time.Duration(max(limit.PerMinute, 1))
	}
	return Result{RetryAfter: retry}, nil
}

// Memory is GCRA in a map, for tests. Same algorithm as redis_rate: a "theoretical
// arrival time" per key that each allowed call pushes one emission interval forward.
type Memory struct {
	mu  sync.Mutex
	tat map[string]time.Time
	now func() time.Time
}

func NewMemory() *Memory { return &Memory{tat: map[string]time.Time{}, now: time.Now} }

func (m *Memory) Allow(_ context.Context, key string, limit Limit) (Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	interval := limit.period() / time.Duration(max(limit.PerMinute, 1))
	tolerance := interval * time.Duration(max(limit.Burst, 1))
	tat := m.tat[key]
	if tat.Before(now) {
		tat = now
	}
	next := tat.Add(interval)
	if allowAt := next.Add(-tolerance); allowAt.After(now) {
		return Result{Allowed: false, RetryAfter: allowAt.Sub(now)}, nil
	}
	m.tat[key] = next
	return Result{Allowed: true, Remaining: int(now.Add(tolerance).Sub(next) / interval)}, nil
}

// Peek reports the key's remaining allowance without spending it.
func (m *Memory) Peek(_ context.Context, key string, limit Limit) (Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	interval := limit.period() / time.Duration(max(limit.PerMinute, 1))
	tolerance := interval * time.Duration(max(limit.Burst, 1))
	tat := m.tat[key]
	if tat.Before(now) {
		tat = now
	}
	remaining := max(int(now.Add(tolerance).Sub(tat)/interval), 0)
	if remaining > 0 {
		return Result{Allowed: true, Remaining: remaining}, nil
	}
	return Result{RetryAfter: max(tat.Add(interval).Add(-tolerance).Sub(now), time.Nanosecond)}, nil
}
