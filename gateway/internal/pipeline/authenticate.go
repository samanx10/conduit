package pipeline

import (
	"context"
	"errors"

	"github.com/samanx10/conduit/gateway/internal/auth"
)

// Stage 1: authenticate.
//
// It runs at the HTTP edge, before MCP parses the body, because an
// unauthenticated request must get a 401, not a JSON-RPC result. /mcp is
// stateless, so every tool call is its own HTTP request and passes here on its
// own: signature, audience and expiry, then the agent row (exists, same
// tenant, not revoked). A revoked agent is refused on its very next call, even
// with an unexpired token. The edge's time is recorded under this stage.

type TokenVerifier interface {
	Verify(token string) (auth.AgentClaims, error)
}

type AgentChecker interface {
	AgentActive(ctx context.Context, id, tenant string) (bool, error)
}

type Authenticator struct {
	Tokens TokenVerifier
	Agents AgentChecker
}

var (
	ErrUnauthenticated = errors.New("unauthenticated")
	ErrRevoked         = errors.New("agent revoked or unknown")
)

func (a Authenticator) Authenticate(ctx context.Context, token string) (*Agent, error) {
	claims, err := a.Tokens.Verify(token)
	if err != nil {
		return nil, ErrUnauthenticated
	}
	ok, err := a.Agents.AgentActive(ctx, claims.AgentID, claims.Tenant)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrRevoked
	}
	return &Agent{ID: claims.AgentID, Tenant: claims.Tenant}, nil
}

// Authenticate the stage only asserts the edge did its job: a call with no
// verified agent never gets further, whatever wiring mistake let it in.
type Authenticate struct{}

func (Authenticate) Name() string { return "authenticate" }

func (Authenticate) Run(_ context.Context, call *Call) Decision {
	if call.Agent == nil || call.Agent.ID == "" {
		return Decision{Code: Denied, Reason: "unauthenticated"}
	}
	return Decision{}
}
