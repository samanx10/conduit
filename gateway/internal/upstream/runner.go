package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/runner"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/tools"
)

func (s *Service) RegisterRunnerServer(ctx context.Context, tenant, agent, runnerName, slug, name string, by adminlog.Actor) (runnerID, serverID string, err error) {
	if s.RunnerQueue == nil {
		return "", "", invalid("Local runners are unavailable.")
	}
	if !uuidPattern.MatchString(agent) || !slugPattern.MatchString(slug) {
		return "", "", invalid("Choose an agent and a valid short name for the local server.")
	}
	if name, err = cleanName(name); err != nil {
		return
	}
	if runnerName, err = cleanName(runnerName); err != nil {
		return
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var active bool
		err := tx.QueryRow(ctx, `SELECT true FROM agents WHERE id=$1::uuid AND tenant_id=$2 AND revoked_at IS NULL FOR SHARE`, agent, tenant).Scan(&active)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		// Serialize registrations for the same agent and profile.
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('conduit:runner:' || $1 || ':' || $2,0))`, agent, runnerName); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `
			SELECT id::text FROM runners WHERE tenant_id=$1 AND agent_id=$2::uuid AND name=$3 AND revoked_at IS NULL`,
			tenant, agent, runnerName).Scan(&runnerID)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `
				INSERT INTO runners (tenant_id,agent_id,name) VALUES ($1,$2::uuid,$3)
				ON CONFLICT DO NOTHING RETURNING id::text`, tenant, agent, runnerName).Scan(&runnerID)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return invalid("This local runner was revoked.")
		}
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `
			SELECT id::text FROM mcp_upstreams WHERE tenant_id=$1 AND slug=$2 AND runner_id=$3::uuid`,
			tenant, slug, runnerID).Scan(&serverID)
		if errors.Is(err, pgx.ErrNoRows) {
			serverID, err = s.insert(ctx, tx, tenant, slug, Spec{Name: name, Auth: SpecAuth{Kind: AuthNone}}, "", runnerID, by)
		}
		return err
	})
	return
}

func (s *Service) AuthorizeRunner(ctx context.Context, tenant, agent, id string, heartbeat bool) error {
	if !uuidPattern.MatchString(id) || s.RunnerQueue == nil {
		return store.ErrNotFound
	}
	q := `SELECT true FROM runners WHERE id=$1::uuid AND tenant_id=$2 AND agent_id=$3::uuid AND revoked_at IS NULL`
	if heartbeat {
		q = `UPDATE runners SET last_seen=now() WHERE id=$1::uuid AND tenant_id=$2 AND agent_id=$3::uuid AND revoked_at IS NULL RETURNING true`
	}
	var ok bool
	err := s.pool.QueryRow(ctx, q, id, tenant, agent).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}

// ClaimRunner records the claim before delivering it to the bridge. A queue
// entry recovered from Redis persistence cannot start a second execution.
func (s *Service) ClaimRunner(ctx context.Context, tenant, agent, id, taskID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO runner_claims (runner_id,task_id)
		SELECT r.id,$4 FROM runners r JOIN agents a ON a.id=r.agent_id
		WHERE r.id=$1::uuid AND r.tenant_id=$2 AND r.agent_id=$3::uuid AND r.revoked_at IS NULL AND a.revoked_at IS NULL
		ON CONFLICT DO NOTHING`, id, tenant, agent, taskID)
	return tag.RowsAffected() == 1, err
}

func (s *Service) SyncRunner(ctx context.Context, tenant, agent, runnerID, id string, defs []*sdk.Tool, complete bool) (Synced, error) {
	if !uuidPattern.MatchString(id) {
		return Synced{}, store.ErrNotFound
	}
	if err := s.AuthorizeRunner(ctx, tenant, agent, runnerID, false); err != nil {
		return Synced{}, err
	}
	if len(defs) > maxTools {
		return Synced{}, invalid("A runner can import at most 200 tools per server.")
	}
	found := listing{complete: complete, skipped: []Skipped{}}
	seen := map[string]bool{}
	for _, t := range defs {
		if t == nil || seen[t.Name] {
			return Synced{}, invalid("Local tools must have distinct names.")
		}
		seen[t.Name] = true
		sp, err := read(t)
		if err != nil {
			found.skipped = append(found.skipped, Skipped{Name: clip(cleanText(t.Name), 128), Reason: err.Error()})
			continue
		}
		found.specs = append(found.specs, sp)
	}
	out := Synced{Skipped: found.skipped}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var slug string
		err := tx.QueryRow(ctx, `
			UPDATE mcp_upstreams u SET status='ok', last_error=NULL, last_synced_at=now(),lease_until=NULL
			FROM runners r JOIN agents a ON a.id=r.agent_id
			WHERE u.tenant_id=$1 AND u.id=$2::uuid AND u.runner_id=$3::uuid AND r.id=u.runner_id
			  AND r.agent_id=$4::uuid AND r.revoked_at IS NULL AND a.revoked_at IS NULL
			RETURNING u.slug`, tenant, id, runnerID, agent).Scan(&slug)
		if errors.Is(err, pgx.ErrNoRows) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		return s.apply(ctx, tx, tenant, id, slug, found, &out)
	})
	if err == nil {
		s.changed(tenant)
	}
	return out, err
}

func (s *Service) syncRunnerNow(ctx context.Context, tenant, runnerID, id string) (Synced, error) {
	_, err := s.pool.Exec(ctx, `UPDATE mcp_upstreams SET lease_until=NULL WHERE tenant_id=$1 AND id=$2::uuid AND runner_id=$3::uuid`, tenant, id, runnerID)
	if err != nil {
		return Synced{}, err
	}
	return Synced{}, invalid("The bridge syncs local tools automatically. Restart the MCP client to sync now.")
}

// SpecHash is the current definition fingerprint, also checked on the bridge
// so a stale listing cannot run a changed local tool.
func SpecHash(t *sdk.Tool) (string, error) {
	sp, err := read(t)
	return sp.Hash, err
}

func (s *Service) runnerOnline(ctx context.Context, tenant, agent, id string) (bool, error) {
	if s.RunnerQueue == nil {
		return false, nil
	}
	var online bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM runners r JOIN agents a ON a.id=r.agent_id
		WHERE r.id=$1::uuid AND r.tenant_id=$2 AND r.agent_id=$3::uuid AND r.revoked_at IS NULL
		  AND a.revoked_at IS NULL AND r.last_seen > now() - make_interval(secs=>$4))`,
		id, tenant, agent, runner.OnlineFor.Seconds()).Scan(&online)
	return online, err
}

func (s *Service) CanApprove(ctx context.Context, tenant, agent, tool string) (bool, error) {
	var id *string
	err := s.pool.QueryRow(ctx, `SELECT u.runner_id::text FROM tools t JOIN mcp_upstreams u ON u.id=t.upstream_id
		WHERE t.tenant_id=$1 AND t.name=$2`, tenant, tool).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && id == nil) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	online, err := s.runnerOnline(ctx, tenant, agent, *id)
	if err != nil || !online {
		return online, err
	}
	check, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return s.RunnerQueue.Redis.Ping(check).Err() == nil, nil
}

func (s *Service) callRunner(ctx context.Context, tenant, id string, t store.Tool, args json.RawMessage) (*tools.MCPResult, error) {
	offline := &Error{Code: tools.CodeRunnerOffline, msg: "The local runner is offline or could not accept the call."}
	online, err := s.runnerOnline(ctx, tenant, tools.Caller(ctx), id)
	if err != nil {
		return nil, err
	}
	if !online {
		return nil, offline
	}
	ctx, cancel := context.WithTimeout(ctx, s.client.callTimeout)
	defer cancel()
	res, err := s.RunnerQueue.Dispatch(ctx, id, runner.Task{Server: t.UpstreamID, Tool: t.UpstreamName, Hash: t.LiveHash, Args: args})
	switch {
	case errors.Is(err, runner.ErrOffline), res.Failure == runner.Unavailable:
		return nil, offline
	case errors.Is(err, runner.ErrUnknown), res.Failure == runner.Unknown:
		return nil, &Error{Code: tools.CodeUpstreamTimeout, mayRun: true, msg: "The local runner lost the result after it may have run the call."}
	case err != nil:
		return nil, err
	case res.Failure == runner.Changed:
		return nil, &Error{Code: tools.CodeUpstreamProtocol, msg: "The local tool changed since the gateway last listed it."}
	}
	var wire sdk.CallToolResult
	if err := json.Unmarshal(res.Output, &wire); err != nil {
		return nil, &Error{Code: tools.CodeUpstreamProtocol, mayRun: true, msg: "The local runner sent an unreadable tool result."}
	}
	out, err := convert(&wire)
	if err != nil {
		return nil, &Error{Code: tools.CodeUpstreamProtocol, mayRun: true, msg: "The local runner sent an unsupported tool result."}
	}
	return out, nil
}
