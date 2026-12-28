// Package adminlog records what people change in a workspace: agents, grants,
// tools, the model key, documents, members, API keys, policies, channels,
// config applies and the workspace itself (contract K2, audit finding CBE-07).
//
// Every change writes one admin_events row with Record, inside the same
// transaction as the change, so the two commit together or not at all. The
// table is append-only (migration 00110): a trigger refuses UPDATE, DELETE and
// TRUNCATE, and the gateway's role may only insert and read.
//
// It is not audit_events. That table is the log of agents' tool calls through
// the pipeline; this one is the log of people's admin actions.
package adminlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
)

// Actions (contract K2). The format is <noun>.<verb>; the table's CHECK
// enforces it, and Record refuses anything else before the round trip.
const (
	AgentCreate     = "agent.create"
	AgentRevoke     = "agent.revoke"
	AgentRotate     = "agent.rotate"
	AgentRename     = "agent.rename"
	AgentGroups     = "agent.groups"
	AgentMCPCreate  = "agent.mcp_key.create"
	AgentMCPRevoke  = "agent.mcp_key.revoke"
	GrantAdd        = "grant.add"
	GrantRemove     = "grant.remove"
	GrantBatch      = "grant.batch"
	ToolCreate      = "tool.create"
	ToolUpdate      = "tool.update"
	ToolDisable     = "tool.disable"
	ModelKeySet     = "model_key.set"
	ModelKeyClear   = "model_key.clear"
	DocumentDelete  = "document.delete"
	DocumentACL     = "document.acl"
	MemberInvite    = "member.invite"
	MemberRole      = "member.role"
	MemberRemove    = "member.remove"
	APIKeyCreate    = "apikey.create"
	APIKeyRevoke    = "apikey.revoke"
	CLILoginApprove = "cli.login.approve"
	CLILoginDeny    = "cli.login.deny"
	PolicySet       = "policy.set"
	ChannelCreate   = "channel.create"
	ChannelUpdate   = "channel.update"
	ChannelDelete   = "channel.delete"
	WorkspaceRename = "workspace.rename"
	WorkspaceDelete = "workspace.delete"

	// Written by the web app, which owns members, invitations and groups
	// (Better Auth's tables). Listed so readers know every action there is.
	MemberUninvite        = "member.uninvite"
	MemberJoin            = "member.join"
	MemberLeave           = "member.leave"
	GroupCreate           = "group.create"
	GroupDelete           = "group.delete"
	GroupMemberAdd        = "group.member_add"
	GroupMemberRemove     = "group.member_remove"
	WorkspaceCreate       = "workspace.create"
	WorkspaceTransfer     = "workspace.transfer"
	WorkspaceSelfApproval = "workspace.self_approval"

	// Oversight, sample data and embeddings (Phase 8 W2, W3, W5).
	AuditRetentionSet      = "audit_retention.set"
	SampleDataAdd          = "sample_data.add"
	SampleDataClear        = "sample_data.clear"
	EmbeddingSpaceSet      = "embedding.space_set"
	EmbeddingReembedCancel = "embedding.reembed_cancel"
	EmbeddingKeySet        = "embedding.key_set"
	EmbeddingKeyClear      = "embedding.key_clear"

	// Config as code (Phase 10, ADR-011). config.apply is one event per
	// apply that changed something, next to each resource's own events;
	// *.unmanage is "Stop managing in code".
	ConfigApply    = "config.apply"
	AgentUnmanage  = "agent.unmanage"
	PolicyUnmanage = "policy.unmanage"

	// MCP servers (Phase 11). A sync is not a person's change and writes none.
	UpstreamCreate = "upstream.create"
	UpstreamUpdate = "upstream.update"
	UpstreamDelete = "upstream.delete"
	ToolReview     = "tool.review"
)

// Target types.
const (
	TargetAgent     = "agent"
	TargetTool      = "tool"
	TargetModelKey  = "model_key"
	TargetDocument  = "document"
	TargetMember    = "member"
	TargetAPIKey    = "apikey"
	TargetPolicy    = "policy"
	TargetChannel   = "channel"
	TargetWorkspace = "workspace"
	TargetGroup     = "group"
	TargetEmbedding = "embedding"
	TargetUpstream  = "upstream"
)

// MaxDetailBytes caps an event's detail once encoded.
const MaxDetailBytes = 8 << 10

var (
	actionPattern = regexp.MustCompile(`^[a-z][a-z_]*(\.[a-z][a-z_]*)+$`)
	targetPattern = regexp.MustCompile(`^[a-z][a-z_]*$`)

	// ErrInvalidEvent is an event Record will not write. It is a programming
	// error, so the change it belongs to should fail with it.
	ErrInvalidEvent = errors.New("invalid admin event")
)

// Actor is who made a change: a user id from the human token (or
// "apikey:<id>", or a tool such as "seed-agent"), and a display name.
type Actor struct {
	ID   string
	Name string
}

// Event is one admin change.
type Event struct {
	Tenant     string
	Actor      string
	ActorName  string
	Action     string
	TargetType string
	TargetID   string
	// Detail says what changed: names, tools, providers. Never a secret.
	Detail map[string]any
}

// For builds an event made by a.
func (a Actor) For(tenant, action, targetType, targetID string, detail map[string]any) Event {
	return Event{Tenant: tenant, Actor: a.ID, ActorName: a.Name, Action: action,
		TargetType: targetType, TargetID: targetID, Detail: detail}
}

// Record writes ev in tx, the transaction that makes the change. It takes a
// pgx.Tx, not a pool, so a caller cannot write the row outside the change's
// transaction by accident.
func Record(ctx context.Context, tx pgx.Tx, ev Event) error {
	detail, err := ev.validate()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO admin_events (tenant_id, actor, actor_name, action, target_type, target_id, detail)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		ev.Tenant, ev.Actor, ev.ActorName, ev.Action, ev.TargetType, ev.TargetID, detail); err != nil {
		return fmt.Errorf("record admin event %s: %w", ev.Action, err)
	}
	return nil
}

func (ev Event) validate() ([]byte, error) {
	switch {
	case ev.Tenant == "":
		return nil, fmt.Errorf("%w: no tenant", ErrInvalidEvent)
	case ev.Actor == "":
		return nil, fmt.Errorf("%w: no actor", ErrInvalidEvent)
	case !actionPattern.MatchString(ev.Action):
		return nil, fmt.Errorf("%w: action %q is not <noun>.<verb>", ErrInvalidEvent, ev.Action)
	case !targetPattern.MatchString(ev.TargetType):
		return nil, fmt.Errorf("%w: target type %q", ErrInvalidEvent, ev.TargetType)
	}
	detail := ev.Detail
	if detail == nil {
		detail = map[string]any{}
	}
	b, err := json.Marshal(detail)
	if err != nil {
		return nil, fmt.Errorf("%w: detail: %w", ErrInvalidEvent, err)
	}
	if len(b) > MaxDetailBytes {
		return nil, fmt.Errorf("%w: detail is %d bytes, over %d", ErrInvalidEvent, len(b), MaxDetailBytes)
	}
	return b, nil
}

// Stored is a recorded event.
type Stored struct {
	ID         int64          `json:"id"`
	Actor      string         `json:"actor"`
	ActorName  string         `json:"actor_name"`
	Action     string         `json:"action"`
	TargetType string         `json:"target_type"`
	TargetID   string         `json:"target_id"`
	Detail     map[string]any `json:"detail"`
	CreatedAt  time.Time      `json:"created_at"`
}

// Querier is a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Recent returns a tenant's latest events, newest first (at most 200). The
// read API and its filters belong to the audit page (W3); this is the
// building block and what the tests read.
func Recent(ctx context.Context, q Querier, tenant string, limit int) ([]Stored, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	rows, err := q.Query(ctx, `
		SELECT id, actor, actor_name, action, target_type, target_id, detail, created_at
		FROM admin_events WHERE tenant_id = $1 ORDER BY id DESC LIMIT $2`, tenant, limit)
	if err != nil {
		return nil, fmt.Errorf("admin events: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Stored, error) {
		var e Stored
		err := row.Scan(&e.ID, &e.Actor, &e.ActorName, &e.Action, &e.TargetType, &e.TargetID, &e.Detail, &e.CreatedAt)
		return e, err
	})
}
