package web

import (
	"context"
	"sync"
	"time"

	"baton/internal/rpc"
)

type overviewCall struct {
	done chan struct{}
	res  rpc.OverviewGetResponse
	err  error
}

type overviewCache struct {
	mu        sync.Mutex
	ttl       time.Duration
	now       func() time.Time
	gen       uint64
	has       bool
	cached    rpc.OverviewGetResponse
	fetchedAt time.Time
	inflight  *overviewCall
}

func newOverviewCache(ttl time.Duration) *overviewCache {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	return &overviewCache{
		ttl: ttl,
		now: time.Now,
	}
}

func (c *overviewCache) get(
	ctx context.Context,
	force bool,
	fetch func(context.Context) (rpc.OverviewGetResponse, error),
) (rpc.OverviewGetResponse, error) {
	c.mu.Lock()
	if !force && c.has && c.now().Sub(c.fetchedAt) < c.ttl {
		out := c.cached
		c.mu.Unlock()
		return out, nil
	}
	var call *overviewCall
	if !force && c.inflight != nil {
		call = c.inflight
		c.mu.Unlock()
	} else {
		call = &overviewCall{done: make(chan struct{})}
		c.inflight = call
		startGen := c.gen
		c.mu.Unlock()

		go func() {
			fetchCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()

			res, err := fetch(fetchCtx)
			call.res = res
			call.err = err

			c.mu.Lock()
			if c.inflight == call {
				c.inflight = nil
			}
			if err == nil && c.gen == startGen {
				c.cached = res
				c.fetchedAt = c.now()
				c.has = true
			}
			c.mu.Unlock()
			close(call.done)
		}()
	}

	select {
	case <-call.done:
		return call.res, call.err
	case <-ctx.Done():
		return rpc.OverviewGetResponse{}, ctx.Err()
	}
}

func (c *overviewCache) invalidate() {
	c.mu.Lock()
	c.gen++
	c.has = false
	c.inflight = nil
	c.mu.Unlock()
}
