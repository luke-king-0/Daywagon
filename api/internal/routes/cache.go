package routes

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

type cacheKey struct{ fromLat, fromLng, toLat, toLng int64 }

type cacheEntry struct {
	route   Route
	expires time.Time
}

// Cached is a Provider that remembers successful routes, so re-quoting unchanged addresses costs nothing.
// Errors are never cached.
type Cached struct {
	p   Provider
	ttl time.Duration
	max int
	now func() time.Time

	mu sync.Mutex
	m  map[cacheKey]cacheEntry
}

// NewCached wraps p, keeping at most size routes for ttl each.
func NewCached(p Provider, ttl time.Duration, size int) *Cached {
	return &Cached{p: p, ttl: ttl, max: size, now: time.Now, m: make(map[cacheKey]cacheEntry)}
}

// key rounds to 5 decimals, about 1 m.
func key(from, to pricing.Point) cacheKey {
	r := func(v float64) int64 { return int64(math.Round(v * 1e5)) }
	return cacheKey{r(from.Lat), r(from.Lng), r(to.Lat), r(to.Lng)}
}

// Route returns the cached route or asks the wrapped provider.
func (c *Cached) Route(ctx context.Context, from, to pricing.Point) (Route, error) {
	k := key(from, to)
	c.mu.Lock()
	e, ok := c.m[k]
	c.mu.Unlock()
	if ok && c.now().Before(e.expires) {
		return e.route, nil
	}
	r, err := c.p.Route(ctx, from, to)
	if err != nil {
		return Route{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.m[k]; !exists && len(c.m) >= c.max {
		c.evict()
	}
	c.m[k] = cacheEntry{route: r, expires: c.now().Add(c.ttl)}
	return r, nil
}

// evict drops expired entries, then the one closest to expiry if the cache is still full. Callers hold mu.
func (c *Cached) evict() {
	now := c.now()
	var oldest cacheKey
	var oldestAt time.Time
	first := true
	for k, e := range c.m {
		if !now.Before(e.expires) {
			delete(c.m, k)
			continue
		}
		if first || e.expires.Before(oldestAt) {
			oldest, oldestAt, first = k, e.expires, false
		}
	}
	if len(c.m) >= c.max && !first {
		delete(c.m, oldest)
	}
}
