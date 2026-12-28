package main

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// The admin routes `conduit init` uses, all of them open to its sign-in.

type upstreamDoc struct {
	AuthKind      string  `json:"auth_kind"`
	ID            string  `json:"id"`
	Slug          string  `json:"slug"`
	URL           string  `json:"url"`
	HasCredential bool    `json:"has_credential"`
	Status        string  `json:"status"`
	LastError     *string `json:"last_error"`
}

type upstreamTool struct {
	Name         string `json:"name"`
	UpstreamName string `json:"upstream_name"`
	ReviewState  string `json:"review_state"`
	Risk         string `json:"risk"`
	ReadOnlyHint bool   `json:"read_only_hint"`
	SpecHash     string `json:"spec_hash"`
	InputSchema  struct {
		Required []string `json:"required"`
	} `json:"input_schema"`
}

type upstreamDetail struct {
	Upstream upstreamDoc    `json:"upstream"`
	Tools    []upstreamTool `json:"tools"`
}

type authDoc struct {
	Kind   string `json:"kind"`
	Header string `json:"header,omitempty"`
	Value  string `json:"value,omitempty"`
}

func (c *client) upstreams(ctx context.Context) ([]upstreamDoc, error) {
	var out struct {
		Upstreams []upstreamDoc `json:"upstreams"`
	}
	return out.Upstreams, c.call(ctx, http.MethodGet, "/v1/upstreams", nil, nil, nil, &out)
}

func (c *client) upstream(ctx context.Context, method, path string, body any) (upstreamDetail, error) {
	var out upstreamDetail
	return out, c.call(ctx, method, "/v1/upstreams"+path, nil, body, nil, &out)
}

type agentDoc struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Grants    []string   `json:"grants"`
	RevokedAt *time.Time `json:"revoked_at"`
}

type mcpKeyDoc struct {
	Key       string    `json:"key"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (c *client) agents(ctx context.Context) ([]agentDoc, error) {
	var out struct {
		Agents []agentDoc `json:"agents"`
	}
	return out.Agents, c.call(ctx, http.MethodGet, "/v1/agents", nil, nil, nil, &out)
}

func (c *client) createAgent(ctx context.Context, name string, grants []string) (agentDoc, mcpKeyDoc, error) {
	var out struct {
		Agent  agentDoc   `json:"agent"`
		MCPKey *mcpKeyDoc `json:"mcp_key"`
	}
	err := c.call(ctx, http.MethodPost, "/v1/agents", nil, map[string]any{
		"name": name, "description": "Made by conduit init", "grants": grants, "mcp_key": true, "sample_people": false,
	}, nil, &out)
	if err == nil && out.MCPKey == nil {
		err = failErr("the agent was made without a key. Run conduit init again.")
	}
	if err != nil {
		return agentDoc{}, mcpKeyDoc{}, err
	}
	return out.Agent, *out.MCPKey, nil
}

func (c *client) setGrants(ctx context.Context, agent string, tools []string) error {
	return c.call(ctx, http.MethodPut, "/v1/agents/"+url.PathEscape(agent)+"/grants", nil, map[string]any{"tools": tools}, nil, nil)
}

func (c *client) newMCPKey(ctx context.Context, agent string) (mcpKeyDoc, error) {
	var out struct {
		MCPKey mcpKeyDoc `json:"mcp_key"`
	}
	err := c.call(ctx, http.MethodPost, "/v1/agents/"+url.PathEscape(agent)+"/mcp-keys", nil,
		map[string]any{"name": "conduit init"}, nil, &out)
	return out.MCPKey, err
}
