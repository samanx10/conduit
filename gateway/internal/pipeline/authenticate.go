package pipeline

import (
	"context"
	"errors"
	"time"

	"github.com/samanx10/conduit/gateway/internal/auth"
	"github.com/samanx10/conduit/gateway/internal/store"
)

// Stage 1: authenticate.
//
// It runs at the HTTP edge, before MCP parses the body, because an
// unauthenticated request must get a 401, not a JSON-RPC result. /mcp is
// stateless, so every tool call is its own HTTP request and passes here on its
// own: signature, audience and expiry, then the agent row (exists, same
// tenant, not revoked). A revoked agent is refused on its very next call, even
// with an unexpired token. The edge's time is recorded under this stage.
//
// Two credentials are accepted (ADR-010): an agent token from /oauth/token,
// or an MCP key (cak_…) for clients that only send a static header. A key is
// looked up by its id, its secret compared in constant time, and its expiry,
// its own revocation and its agent's revocation checked on every request.

type TokenVerifier interface {
	Verify(token string) (auth.AgentClaims, error)
}

// AgentChecker reads what stage 1 needs about the agent a token names: still
// active in that tenant, and the document groups it reads as (stage 2).
type AgentChecker interface {
	AgentState(ctx context.Context, id, tenant string) (store.AgentAuth, error)
}

// KeyStore resolves an MCP key's row; store.ErrNotFound for none.
type KeyStore interface {
	MCPKeyAuth(ctx context.Context, id string) (store.MCPKeyAuth, error)
}

// Activity records that an agent was seen (agents.last_call_at and the key's
// last_used_at). It must not block: it is on every request's path.
type Activity interface {
	AgentSeen(agentID, keyID string)
}

type Authenticator struct {
	Tokens TokenVerifier
	Agents AgentChecker
	// Keys resolves MCP keys; nil refuses every key.
	Keys KeyStore
	// Seen is told about every authenticated request; nil records nothing.
	Seen Activity
	// Now is the clock for key expiry (nil: time.Now).
	Now func() time.Time
}

var (
	ErrUnauthenticated = errors.New("unauthenticated")
	ErrRevoked         = errors.New("agent revoked or unknown")
)

func (a Authenticator) Authenticate(ctx context.Context, token string) (*Agent, error) {
	var agent *Agent
	var err error
	if auth.IsMCPKey(token) {
		agent, err = a.authenticateKey(ctx, token)
	} else {
		agent, err = a.authenticateToken(ctx, token)
	}
	if err != nil {
		return nil, err
	}
	if a.Seen != nil {
		a.Seen.AgentSeen(agent.ID, agent.KeyID)
	}
	return agent, nil
}

func (a Authenticator) authenticateToken(ctx context.Context, token string) (*Agent, error) {
	claims, err := a.Tokens.Verify(token)
	if err != nil {
		return nil, ErrUnauthenticated
	}
	state, err := a.Agents.AgentState(ctx, claims.AgentID, claims.Tenant)
	if err != nil {
		return nil, err
	}
	if !state.Active {
		return nil, ErrRevoked
	}
	return &Agent{ID: claims.AgentID, Tenant: claims.Tenant, Groups: state.Groups}, nil
}

func (a Authenticator) authenticateKey(ctx context.Context, key string) (*Agent, error) {
	if a.Keys == nil {
		return nil, ErrUnauthenticated
	}
	id, secret, ok := auth.ParseMCPKey(key)
	if !ok {
		return nil, ErrUnauthenticated
	}
	rec, err := a.Keys.MCPKeyAuth(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		// Same work as a wrong secret, so key ids can't be probed by timing.
		_ = auth.CheckMCPKeySecret(secret, "")
		return nil, ErrUnauthenticated
	}
	if err != nil {
		return nil, err
	}
	if !auth.CheckMCPKeySecret(secret, rec.SecretHash) {
		return nil, ErrUnauthenticated
	}
	now := time.Now
	if a.Now != nil {
		now = a.Now
	}
	if rec.KeyRevoked || !now().Before(rec.ExpiresAt) {
		return nil, ErrUnauthenticated
	}
	if rec.AgentRevoked {
		return nil, ErrRevoked
	}
	return &Agent{ID: rec.AgentID, Tenant: rec.Tenant, Groups: rec.Groups, KeyID: rec.KeyID}, nil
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
