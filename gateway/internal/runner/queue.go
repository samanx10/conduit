// Package runner carries authorized calls between gateways and local bridges.
package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	OnlineFor  = 40 * time.Second
	PollFor    = 25 * time.Second
	MaxResult  = 1 << 20
	MaxListing = 8 << 20
)

type Task struct {
	ID       string          `json:"id"`
	Server   string          `json:"server_id"`
	Tool     string          `json:"tool"`
	Hash     string          `json:"spec_hash"`
	Args     json.RawMessage `json:"args"`
	Deadline time.Time       `json:"deadline"`
}

type Result struct {
	Output  json.RawMessage `json:"output,omitempty"`
	Failure string          `json:"failure,omitempty"`
}

const (
	Unavailable = "unavailable"
	Changed     = "changed"
	Unknown     = "unknown"
)

var (
	ErrOffline = errors.New("runner dispatch failed before delivery")
	ErrUnknown = errors.New("runner may have carried out the call")
	ErrNoClaim = errors.New("no active runner claim")
)

type Queue struct{ Redis *redis.Client }

func ValidTaskID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 32 && strings.ToLower(id) == id && err == nil
}

func prefix(id string) string { return "conduit:runner:{" + id + "}:" }

// Separate queued and claimed states make cancellation safe even if the
// polling gateway dies between popping a list entry and claiming its task.
var enqueue = redis.NewScript(`
	if redis.call('EXISTS', KEYS[2]) == 1 then return 1 end
	if redis.call('LLEN', KEYS[1]) >= 64 then return 0 end
	redis.call('HSET', KEYS[2], 'state', 'queued', 'task', ARGV[2])
	redis.call('EXPIRE', KEYS[2], 60)
	redis.call('RPUSH', KEYS[1], ARGV[1])
	redis.call('EXPIRE', KEYS[1], 60)
	return 1`)

var claim = redis.NewScript(`
	if redis.call('HGET', KEYS[1], 'state') ~= 'queued' then return false end
	local task = redis.call('HGET', KEYS[1], 'task')
	redis.call('HSET', KEYS[1], 'state', 'claimed')
	redis.call('HDEL', KEYS[1], 'task')
	return task`)

var cancelTask = redis.NewScript(`
	local state = redis.call('HGET', KEYS[2], 'state')
	if state == 'queued' then
		redis.call('LREM', KEYS[1], 1, ARGV[1])
		redis.call('DEL', KEYS[2])
		return 1
	end
	return 0`)

var complete = redis.NewScript(`
	if redis.call('HGET',KEYS[1],'state') ~= 'claimed' then return 0 end
	redis.call('HSET', KEYS[1], 'state', 'done', 'result', ARGV[1])
	redis.call('EXPIRE', KEYS[1], 60)
	return 1`)

func (q Queue) Dispatch(ctx context.Context, runnerID string, task Task) (Result, error) {
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 45*time.Second {
		deadline = time.Now().Add(45 * time.Second)
	}
	if !deadline.After(time.Now()) {
		return Result{}, ErrOffline
	}
	ctx, stop := context.WithDeadline(ctx, deadline)
	defer stop()
	var id [16]byte
	_, _ = rand.Read(id[:])
	task.ID, task.Deadline = hex.EncodeToString(id[:]), deadline
	raw, err := json.Marshal(task)
	if err != nil {
		return Result{}, err
	}
	queue, key := prefix(runnerID)+"queue", prefix(runnerID)+task.ID
	queued, err := enqueue.Run(ctx, q.Redis, []string{queue, key}, task.ID, raw).Int()
	if err == nil && queued != 1 {
		return Result{}, ErrOffline
	}
	if err == nil {
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
	wait:
		for {
			select {
			case <-ctx.Done():
				break wait
			case <-t.C:
				value, err := q.Redis.HGet(ctx, key, "result").Bytes()
				switch {
				case err == nil:
					var result Result
					if json.Unmarshal(value, &result) != nil {
						return Result{}, ErrUnknown
					}
					return result, nil
				case !errors.Is(err, redis.Nil):
					break wait
				}
			}
		}
	}
	cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer done()
	n, err := cancelTask.Run(cleanup, q.Redis, []string{queue, key}, task.ID).Int()
	if err == nil && n == 1 {
		return Result{}, ErrOffline
	}
	return Result{}, ErrUnknown
}

func (q Queue) Poll(ctx context.Context, runnerID string) (*Task, error) {
	ctx, cancel := context.WithTimeout(ctx, PollFor)
	defer cancel()
	queue := prefix(runnerID) + "queue"
	t := time.NewTicker(150 * time.Millisecond)
	defer t.Stop()
	for {
		id, err := q.Redis.LPop(ctx, queue).Result()
		if err == nil {
			raw, err := claim.Run(ctx, q.Redis, []string{prefix(runnerID) + id}).Text()
			if err == nil {
				var task Task
				if err := json.Unmarshal([]byte(raw), &task); err != nil {
					return nil, err
				}
				if time.Now().Before(task.Deadline) {
					return &task, nil
				}
			} else if !errors.Is(err, redis.Nil) {
				return nil, err
			}
			continue
		}
		if !errors.Is(err, redis.Nil) && ctx.Err() == nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, nil
		case <-t.C:
		}
	}
}

func (q Queue) Complete(ctx context.Context, runnerID, id string, result Result) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	n, err := complete.Run(ctx, q.Redis, []string{prefix(runnerID) + id}, raw).Int()
	if err == nil && n != 1 {
		return ErrNoClaim
	}
	return err
}
