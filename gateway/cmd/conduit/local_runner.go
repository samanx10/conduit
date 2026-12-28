package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/samanx10/conduit/gateway/internal/runner"
	"github.com/samanx10/conduit/gateway/internal/upstream"
)

type localDefinition struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Dir     string            `json:"cwd,omitempty"`
}

type savedRunner struct {
	ID      string                     `json:"runner_id"`
	Gateway string                     `json:"gateway"`
	Agent   string                     `json:"agent_id"`
	Servers map[string]localDefinition `json:"servers"`
}

func readLocalRunners(e *env) (map[string]savedRunner, error) {
	dir, err := configDir(e)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "servers.json")
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]savedRunner{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) {
		return nil, failErr("%s must be a private file. Run: chmod 600 %s", path, path)
	}
	var runners map[string]savedRunner
	err = json.NewDecoder(io.LimitReader(f, runner.MaxListing)).Decode(&runners)
	if err == nil && runners == nil {
		err = errors.New("servers.json must contain an object")
	}
	return runners, err
}

func saveLocalRunner(e *env, name string, r savedRunner) error {
	all, err := readLocalRunners(e)
	if err != nil {
		return err
	}
	all[name] = r
	raw, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	dir, err := configDir(e)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, "servers.json"), append(raw, '\n'), 0o600)
}

type localRunner struct {
	config  savedRunner
	api     *client
	headers http.Header
	servers map[string]*localServer
	logs    io.Writer
}

type localServer struct {
	def      localDefinition
	notify   chan struct{}
	mu       sync.Mutex
	proc     *localProcess
	retryAt  time.Time
	failures int
	lastSync string
}

func newLocalRunner(p profile, r savedRunner, logs io.Writer) *localRunner {
	api := newAPI(p.Gateway, p.Key)
	api.http.Timeout = runner.PollFor + 5*time.Second
	out := &localRunner{config: r, api: api, logs: logs, headers: http.Header{"X-Conduit-Runner": {r.ID}}, servers: map[string]*localServer{}}
	for id, def := range r.Servers {
		out.servers[id] = &localServer{def: def, notify: make(chan struct{}, 1)}
	}
	return out
}

func (s *localServer) start(ctx context.Context) (*localProcess, error) {
	if s.proc != nil {
		return s.proc, nil
	}
	if time.Now().Before(s.retryAt) {
		return nil, errors.New("local server is restarting")
	}
	p, err := startLocal(ctx, s.def, func() {
		select {
		case s.notify <- struct{}{}:
		default:
		}
	})
	if err != nil {
		s.failed()
		return nil, err
	}
	s.proc = p
	return p, nil
}

func (s *localServer) failed() {
	if s.proc != nil {
		s.proc.stop()
		s.proc = nil
	}
	s.failures++
	s.retryAt = time.Now().Add(time.Second << min(s.failures-1, 5))
}

func localTools(ctx context.Context, p *localProcess) ([]*sdk.Tool, bool, error) {
	found := []*sdk.Tool{}
	seen := map[string]bool{}
	cursor := ""
	for range 20 {
		page, err := p.session.ListTools(ctx, &sdk.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, false, err
		}
		for _, item := range page.Tools {
			if len(found) >= 200 {
				return found, false, nil
			}
			if item != nil && !seen[item.Name] {
				found = append(found, item)
				seen[item.Name] = true
			}
		}
		if page.NextCursor == "" {
			return found, true, nil
		}
		if page.NextCursor == cursor {
			break
		}
		cursor = page.NextCursor
	}
	return found, false, nil
}

func (r *localRunner) sync(ctx context.Context, id string, force bool) error {
	server := r.servers[id]
	server.mu.Lock()
	defer server.mu.Unlock()
	p, err := server.start(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	list, complete, err := localTools(ctx, p)
	if err != nil {
		server.failed()
		return err
	}
	raw, err := localToolJSON(list, complete)
	if err != nil {
		return err
	}
	if !force && string(raw) == server.lastSync {
		return nil
	}
	err = r.api.call(ctx, http.MethodPost, "/v1/runner/sync/"+id, nil, raw, r.headers, nil)
	if err == nil {
		server.lastSync = string(raw)
		server.failures = 0
	}
	return err
}

func localToolJSON(list []*sdk.Tool, complete bool) (json.RawMessage, error) {
	body := struct {
		Tools    []*sdk.Tool `json:"tools"`
		Complete bool        `json:"complete"`
	}{list, complete}
	raw, err := json.Marshal(body)
	if len(raw) > runner.MaxListing {
		return nil, errors.New("local tool list exceeds 8 MiB")
	}
	return raw, err
}

func (r *localRunner) sendTools(ctx context.Context, id string, list []*sdk.Tool, complete bool) error {
	raw, err := localToolJSON(list, complete)
	if err != nil {
		return err
	}
	return r.api.call(ctx, http.MethodPost, "/v1/runner/sync/"+id, nil, raw, r.headers, nil)
}

func (r *localRunner) run(ctx context.Context, refresh func()) {
	var wg sync.WaitGroup
	ctx, cancel := context.WithCancel(ctx)
	defer func() { cancel(); wg.Wait() }()
	for id, server := range r.servers {
		wg.Go(func() {
			defer func() {
				server.mu.Lock()
				if server.proc != nil {
					server.proc.stop()
				}
				server.mu.Unlock()
			}()
			t := time.NewTicker(30 * time.Second)
			defer t.Stop()
			for {
				if err := r.sync(ctx, id, false); err != nil && ctx.Err() == nil {
					fmt.Fprintln(r.logs, "conduit mcp: could not sync a local server; retrying")
				} else if err == nil && refresh != nil {
					refresh()
				}
				select {
				case <-ctx.Done():
					return
				case <-server.notify:
				case <-t.C:
				}
			}
		})
	}
	slots := make(chan struct{}, 8)
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		var task runner.Task
		err := r.api.call(ctx, http.MethodPost, "/v1/runner/poll", nil, nil, r.headers, &task)
		if err != nil {
			<-slots
			var ae *apiError
			if errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusNotFound) {
				fmt.Fprintln(r.logs, "conduit mcp: local runner is no longer authorized. Run conduit init again.")
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		if !runner.ValidTaskID(task.ID) {
			<-slots
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			result := r.execute(ctx, task)
			report, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_ = r.api.call(report, http.MethodPost, "/v1/runner/results/"+task.ID, nil, result, r.headers, nil)
		})
	}
}

func (r *localRunner) execute(ctx context.Context, task runner.Task) runner.Result {
	server := r.servers[task.Server]
	if server == nil || task.Deadline.IsZero() || time.Until(task.Deadline) > time.Minute {
		return runner.Result{Failure: runner.Unavailable}
	}
	ctx, cancel := context.WithDeadline(ctx, task.Deadline)
	defer cancel()
	server.mu.Lock()
	defer server.mu.Unlock()
	if ctx.Err() != nil {
		return runner.Result{Failure: runner.Unavailable}
	}
	p, err := server.start(ctx)
	if err != nil {
		return runner.Result{Failure: runner.Unavailable}
	}
	list, _, err := localTools(ctx, p)
	if err != nil {
		server.failed()
		return runner.Result{Failure: runner.Unavailable}
	}
	valid := false
	for _, t := range list {
		if t.Name == task.Tool {
			hash, err := upstream.SpecHash(t)
			valid = err == nil && hash == task.Hash
			break
		}
	}
	if !valid {
		select {
		case server.notify <- struct{}{}:
		default:
		}
		return runner.Result{Failure: runner.Changed}
	}
	if ctx.Err() != nil {
		return runner.Result{Failure: runner.Unavailable}
	}
	result, err := p.session.CallTool(ctx, &sdk.CallToolParams{Name: task.Tool, Arguments: task.Args})
	if err != nil {
		server.failed()
		return runner.Result{Failure: runner.Unknown}
	}
	raw, err := json.Marshal(result)
	if err != nil || len(raw) > runner.MaxResult {
		return runner.Result{Failure: runner.Unknown}
	}
	return runner.Result{Output: raw}
}
