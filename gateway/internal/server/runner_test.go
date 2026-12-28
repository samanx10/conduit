package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/samanx10/conduit/gateway/internal/runner"
	"github.com/samanx10/conduit/gateway/internal/server"
	"github.com/samanx10/conduit/gateway/internal/testmcp"
)

func TestLocalRunnerPipeline(t *testing.T) {
	raw := os.Getenv("REDIS_URL")
	if raw == "" {
		t.Skip("REDIS_URL not set")
	}
	opts, err := redis.ParseURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	first := redis.NewClient(opts)
	second := redis.NewClient(opts)
	t.Cleanup(func() { _ = first.Close(); _ = second.Close() })
	if err := first.Ping(t.Context()).Err(); err != nil {
		t.Fatal(err)
	}
	start := func(rdb *redis.Client) *env {
		e := newEnvWith(t, generous, time.Hour, func(g *server.Governance) {
			g.Upstreams.RunnerQueue = &runner.Queue{Redis: rdb}
			g.Approvals.CheckAvailable = g.Upstreams.CanApprove
		})
		e.realServers.Store(true)
		return e
	}
	e, worker := start(first), start(second)
	admin := e.admin(e.tenantA)
	agent := e.createAgent(e.tenantA)
	other := e.createAgent(e.tenantB)
	key := mintKey(t, e, admin, agent.id)["key"].(string)
	wrong := mintKey(t, e, e.admin(e.tenantB), other.id)["key"].(string)
	status, registered := e.do(http.MethodPost, "/v1/runners", admin, map[string]string{
		"agent_id": agent.id, "runner_name": "laptop", "slug": "local", "name": "Local tools",
	})
	if status != http.StatusOK {
		t.Fatalf("register runner: %d %v", status, registered)
	}
	id, upstream := registered["runner_id"].(string), registered["server_id"].(string)
	post := func(ctx context.Context, path, token string, body any, out any) int {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Error(err)
			return 0
		}
		var input io.Reader
		if body != nil {
			input = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, worker.url+path, input)
		if err != nil {
			t.Error(err)
			return 0
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Conduit-Runner", id)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			if ctx.Err() == nil {
				t.Error(err)
			}
			return 0
		}
		defer res.Body.Close()
		if out != nil && res.StatusCode == 200 {
			if err := json.NewDecoder(res.Body).Decode(out); err != nil {
				t.Error(err)
			}
		}
		return res.StatusCode
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if status := post(ctx, "/v1/runner/poll", wrong, nil, nil); status != http.StatusNotFound {
		t.Fatalf("cross-agent poll: %d", status)
	}
	if status := post(ctx, "/v1/runner/sync/"+upstream, key, map[string]any{
		"tools": []any{testmcp.Def("run", "Runs a local task.", false)}, "complete": true,
	}, nil); status != 200 {
		t.Fatalf("runner sync: %d", status)
	}
	status, out := e.do(http.MethodPost, "/v1/grants", admin, map[string]string{"agent_id": agent.id, "tool": "local__run"})
	if status != http.StatusCreated {
		t.Fatalf("grant: %d %v", status, out)
	}
	cs := e.session(e.agentToken(agent))
	held := func() string {
		t.Helper()
		code, body := callTool(t, cs, "local__run", map[string]any{"q": "test"}, "")
		if code != "PENDING_APPROVAL" {
			t.Fatalf("hold: %s %v", code, body)
		}
		return "/v1/approvals/" + body["call_id"].(string) + "/approve"
	}
	path := held()
	if status, b := e.do("POST", path, admin, nil); status != 409 || b["code"] != "RUNNER_OFFLINE" {
		t.Fatalf("offline approval: %d %v", status, b)
	}
	poll := func() <-chan runner.Task {
		t.Helper()
		tasks := make(chan runner.Task, 1)
		go func() {
			defer close(tasks)
			var task runner.Task
			if status := post(ctx, "/v1/runner/poll", key, nil, &task); status == 200 {
				tasks <- task
			}
		}()
		for !t.Failed() {
			var online bool
			if err := e.st.Pool().QueryRow(ctx, `SELECT last_seen IS NOT NULL FROM runners WHERE id=$1::uuid`, id).Scan(&online); err != nil {
				t.Fatal(err)
			}
			if online {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		return tasks
	}
	run := func(path string, returnResult bool) map[string]any {
		t.Helper()
		tasks := poll()
		type response struct {
			status int
			body   map[string]any
		}
		done := make(chan response, 1)
		go func() { status, body := e.do("POST", path, admin, nil); done <- response{status, body} }()
		task := <-tasks
		if task.Server != upstream || task.Tool != "run" || !runner.ValidTaskID(task.ID) || len(task.Hash) != 64 {
			t.Fatalf("dispatch %+v", task)
		}
		resultPath := "/v1/runner/results/" + task.ID
		result := runner.Result{Output: json.RawMessage(`{"content":[{"type":"text","text":"ran locally"}]}`)}
		if status := post(ctx, resultPath, wrong, result, nil); status != http.StatusNotFound {
			t.Fatalf("cross-agent result: %d", status)
		}
		if returnResult {
			if status := post(ctx, resultPath, key, result, nil); status != 204 {
				t.Fatalf("result status: %d", status)
			}
			if status := post(ctx, resultPath, key, result, nil); status != 409 {
				t.Fatalf("duplicate result status: %d", status)
			}
		}
		got := <-done
		if got.status != 200 {
			t.Fatalf("approval %d %v", got.status, got.body)
		}
		return got.body
	}
	body := run(path, true)
	if !bytes.Contains([]byte(mustJSON(body)), []byte("ran locally")) {
		t.Fatalf("approved result: %v", body)
	}
	body = run(held(), false)
	if !bytes.Contains([]byte(mustJSON(body)), []byte("execution_unknown")) {
		t.Fatalf("missing result did not settle as unknown: %v", body)
	}
	pollCtx, end := context.WithTimeout(ctx, 300*time.Millisecond)
	defer end()
	task, err := worker.servers.RunnerQueue.Poll(pollCtx, id)
	if err != nil || task != nil {
		t.Fatalf("task was redelivered: %+v (%v)", task, err)
	}
}
