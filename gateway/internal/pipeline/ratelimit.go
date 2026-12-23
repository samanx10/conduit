package pipeline

import (
	"context"
	"fmt"
	"math"

	"github.com/samanx10/conduit/gateway/internal/ratelimit"
)

// Stage 5: rate limit, GCRA per tenant, agent and tool. If the limiter's store
// is down the call fails closed: an unmetered call is not a governed one.
//
// PerAgent is a second limit per tenant and agent, over every tool, checked
// right after tenant scope (AgentLimiter, before the grant stage). Refused
// calls are metered by it too, so a looping or stolen agent can't make
// unlimited grant and schema checks, or open unlimited audit windows. Zero
// leaves it out (unit tests); the gateway always sets it.
type Limiter struct {
	Store    ratelimit.Limiter
	Limit    ratelimit.Limit
	PerAgent ratelimit.Limit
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

// AgentLimiter is the per-agent limit, whatever the tool and whatever the
// call's outcome would have been. Its key has its own prefix, so it never
// shares a bucket with a per-tool key.
type AgentLimiter struct {
	Store ratelimit.Limiter
	Limit ratelimit.Limit
}

func (AgentLimiter) Name() string { return "agent_rate_limit" }

func (l AgentLimiter) Run(ctx context.Context, call *Call) Decision {
	res, err := l.Store.Allow(ctx, "agent:"+call.Scope.Tenant+":"+call.Agent.ID, l.Limit)
	if err != nil {
		return Decision{Code: Error, Reason: "rate limiter unavailable", Err: err}
	}
	if !res.Allowed {
		return Decision{Code: RateLimited,
			Reason: fmt.Sprintf("agent rate limit: retry after %ds", int(math.Ceil(res.RetryAfter.Seconds())))}
	}
	return Decision{}
}
