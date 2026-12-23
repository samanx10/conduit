package embed

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync"

	"golang.org/x/sync/singleflight"
)

// Cache is a bounded LRU of query vectors with singleflight in front: agents
// repeat the same searches, and twenty concurrent identical queries should be
// one call to the embedder, not twenty. Keys carry the space (and, for BYOK
// spaces, the tenant and model), so a vector never leaks across spaces or
// workspaces. Only successes are cached; a failure is retried next time.
type Cache struct {
	mu    sync.Mutex
	max   int
	ll    *list.List
	items map[string]*list.Element
	group singleflight.Group

	hits, misses uint64
}

type cacheEntry struct {
	key string
	vec []float32
}

// NewCache returns a cache of up to size vectors; size <= 0 disables caching
// (singleflight still collapses concurrent calls).
func NewCache(size int) *Cache {
	return &Cache{max: size, ll: list.New(), items: map[string]*list.Element{}}
}

func (c *Cache) get(key string) ([]float32, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		c.hits++
		return el.Value.(*cacheEntry).vec, true
	}
	c.misses++
	return nil, false
}

func (c *Cache) put(key string, vec []float32) {
	if c.max <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		el.Value.(*cacheEntry).vec = vec
		return
	}
	c.items[key] = c.ll.PushFront(&cacheEntry{key: key, vec: vec})
	for c.ll.Len() > c.max {
		last := c.ll.Back()
		c.ll.Remove(last)
		delete(c.items, last.Value.(*cacheEntry).key)
	}
}

// Len is the number of cached vectors.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

// Stats returns hit and miss counts since start.
func (c *Cache) Stats() (hits, misses uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits, c.misses
}

// Wrap caches q's vectors under scope (which must name the space and, for a
// per-tenant provider, the tenant and model).
func (c *Cache) Wrap(scope string, q QueryEmbedder) QueryEmbedder {
	if c == nil {
		return q
	}
	return cached{c: c, scope: scope, q: q}
}

type cached struct {
	c     *Cache
	scope string
	q     QueryEmbedder
}

func (w cached) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	sum := sha256.Sum256([]byte(text))
	key := w.scope + "|" + hex.EncodeToString(sum[:])
	if v, ok := w.c.get(key); ok {
		return v, nil
	}
	// The shared call must not die with the first caller's request context:
	// it runs on a detached context, bounded by the embedder's own timeout.
	ch := w.c.group.DoChan(key, func() (any, error) {
		v, err := w.q.EmbedQuery(context.WithoutCancel(ctx), text)
		if err == nil {
			w.c.put(key, v)
		}
		return v, err
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.([]float32), nil
	case <-ctx.Done():
		return nil, unavailable("query cancelled", ctx.Err())
	}
}
