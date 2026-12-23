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
}

type Limiter interface {
	Allow(ctx context.Context, key string, limit Limit) (Result, error)
}

type Redis struct{ limiter *redis_rate.Limiter }

func NewRedis(client *redis.Client) *Redis { return &Redis{limiter: redis_rate.NewLimiter(client)} }

func (r *Redis) Allow(ctx context.Context, key string, limit Limit) (Result, error) {
	res, err := r.limiter.Allow(ctx, "conduit:rl:"+key, redis_rate.Limit{Rate: limit.PerMinute, Burst: limit.Burst, Period: limit.period()})
	if err != nil {
		return Result{}, err
	}
	return Result{Allowed: res.Allowed > 0, RetryAfter: res.RetryAfter}, nil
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
	return Result{Allowed: true}, nil
}
