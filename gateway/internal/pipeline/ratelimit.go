package pipeline

import (
	"context"
	"fmt"
	"math"

	"github.com/samanx10/conduit/gateway/internal/ratelimit"
)

// Stage 5: rate limit, GCRA per tenant, agent and tool. If the limiter's store
// is down the call fails closed: an unmetered call is not a governed one.
type Limiter struct {
	Store ratelimit.Limiter
	Limit ratelimit.Limit
}

func (Limiter) Name() string { return "rate_limit" }

func (l Limiter) Run(ctx context.Context, call *Call) Decision {
	key := call.Scope.Tenant + ":" + call.Agent.ID + ":" + call.Tool
	res, err := l.Store.Allow(ctx, key, l.Limit)
	if err != nil {
		return Decision{Code: Error, Reason: "rate limiter unavailable", Err: err}
	}
	if !res.Allowed {
		return Decision{Code: RateLimited, Reason: fmt.Sprintf("retry after %ds", int(math.Ceil(res.RetryAfter.Seconds())))}
	}
	return Decision{}
}
