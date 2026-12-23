package config

import (
	"sync"

	"github.com/slackmgr/types"
)

// routeMatchCacheKey is the key of a cached route match. A struct key (rather than a concatenated string) means
// that no combination of route key and alert type can collide with another.
type routeMatchCacheKey struct {
	routeKey  string
	alertType string
}

// routeMatchResult is a cached route match. rule is nil if no rule matches. pattern is the value of the rule that
// matched (empty for match-all rules). route is only set when the settings have routes, and rule is then the
// translated routing rule.
type routeMatchResult struct {
	rule      *RoutingRule
	matchType types.RouteMatchType
	pattern   string
	route     *RouteResult
}

// routeMatchCache is a thread-safe cache of route match results, with a maximum size. When the cache is full,
// adding an entry evicts the oldest one (FIFO). A nil cache caches nothing.
type routeMatchCache struct {
	lock    sync.RWMutex
	entries map[routeMatchCacheKey]routeMatchResult
	order   []routeMatchCacheKey // ring buffer of the keys, in insertion order
	next    int                  // index in order of the oldest key, once order is full
	maxSize int
}

// newRouteMatchCache creates a cache that holds at most maxSize entries (at least 1).
func newRouteMatchCache(maxSize int) *routeMatchCache {
	maxSize = max(maxSize, 1)

	return &routeMatchCache{
		entries: make(map[routeMatchCacheKey]routeMatchResult),
		maxSize: maxSize,
	}
}

// get returns the cached result for key, and whether it was found.
func (c *routeMatchCache) get(key routeMatchCacheKey) (routeMatchResult, bool) {
	if c == nil {
		return routeMatchResult{}, false
	}

	c.lock.RLock()
	defer c.lock.RUnlock()

	result, ok := c.entries[key]

	return result, ok
}

// add caches result for key, evicting the oldest entry if the cache is full. A key that is already cached is
// left unchanged.
func (c *routeMatchCache) add(key routeMatchCacheKey, result routeMatchResult) {
	if c == nil {
		return
	}

	c.lock.Lock()
	defer c.lock.Unlock()

	if _, ok := c.entries[key]; ok {
		return
	}

	if len(c.order) < c.maxSize {
		c.order = append(c.order, key)
	} else {
		delete(c.entries, c.order[c.next])
		c.order[c.next] = key
		c.next = (c.next + 1) % c.maxSize
	}

	c.entries[key] = result
}

// len returns the number of cached entries.
func (c *routeMatchCache) len() int {
	if c == nil {
		return 0
	}

	c.lock.RLock()
	defer c.lock.RUnlock()

	return len(c.entries)
}
