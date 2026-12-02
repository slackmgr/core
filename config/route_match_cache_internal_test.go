package config

import (
	"fmt"
	"sync"
	"testing"

	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRouteMatchCache(t *testing.T) {
	t.Parallel()

	key := func(i int) routeMatchCacheKey {
		return routeMatchCacheKey{routeKey: fmt.Sprintf("key-%d", i)}
	}

	t.Run("returns cached results", func(t *testing.T) {
		t.Parallel()

		c := newRouteMatchCache(10)
		rule := &RoutingRule{Name: "rule"}

		_, ok := c.get(key(1))
		assert.False(t, ok)

		c.add(key(1), routeMatchResult{rule: rule, matchType: types.RouteMatchEquals, pattern: "key-1"})
		c.add(key(2), routeMatchResult{}) // a cached non-match

		result, ok := c.get(key(1))
		require.True(t, ok)
		assert.Same(t, rule, result.rule)
		assert.Equal(t, types.RouteMatchEquals, result.matchType)
		assert.Equal(t, "key-1", result.pattern)

		result, ok = c.get(key(2))
		require.True(t, ok)
		assert.Nil(t, result.rule)
		assert.Equal(t, 2, c.len())
	})

	t.Run("evicts the oldest entries when full", func(t *testing.T) {
		t.Parallel()

		c := newRouteMatchCache(3)

		for i := range 3 {
			c.add(key(i), routeMatchResult{})
		}

		c.add(key(3), routeMatchResult{}) // evicts key 0
		c.add(key(4), routeMatchResult{}) // evicts key 1

		assert.Equal(t, 3, c.len())

		for i, want := range []bool{false, false, true, true, true} {
			_, ok := c.get(key(i))
			assert.Equal(t, want, ok, "key %d", i)
		}

		// Wraps around the ring buffer.
		for i := 5; i < 9; i++ {
			c.add(key(i), routeMatchResult{})
		}

		assert.Equal(t, 3, c.len())

		for i := range 9 {
			_, ok := c.get(key(i))
			assert.Equal(t, i >= 6, ok, "key %d", i)
		}
	})

	t.Run("does not re-add cached keys", func(t *testing.T) {
		t.Parallel()

		c := newRouteMatchCache(2)
		first := &RoutingRule{Name: "first"}

		c.add(key(1), routeMatchResult{rule: first})
		c.add(key(1), routeMatchResult{rule: &RoutingRule{Name: "second"}})
		c.add(key(2), routeMatchResult{})

		result, ok := c.get(key(1))
		require.True(t, ok, "a re-added key must not take up a second slot")
		assert.Same(t, first, result.rule)
		assert.Equal(t, 2, c.len())
	})

	t.Run("keys with the same concatenation do not collide", func(t *testing.T) {
		t.Parallel()

		c := newRouteMatchCache(10)
		c.add(routeMatchCacheKey{routeKey: "a:b", alertType: "c"}, routeMatchResult{matchType: types.RouteMatchEquals})

		_, ok := c.get(routeMatchCacheKey{routeKey: "a", alertType: "b:c"})
		assert.False(t, ok)
	})

	t.Run("size is at least one", func(t *testing.T) {
		t.Parallel()

		c := newRouteMatchCache(0)
		c.add(key(1), routeMatchResult{})
		c.add(key(2), routeMatchResult{})

		assert.Equal(t, 1, c.len())

		_, ok := c.get(key(2))
		assert.True(t, ok)
	})

	t.Run("nil cache caches nothing", func(t *testing.T) {
		t.Parallel()

		var c *routeMatchCache
		c.add(key(1), routeMatchResult{})

		_, ok := c.get(key(1))
		assert.False(t, ok)
		assert.Zero(t, c.len())
	})

	t.Run("is safe for concurrent use", func(t *testing.T) {
		t.Parallel()

		c := newRouteMatchCache(50)
		wg := sync.WaitGroup{}

		for g := range 8 {
			wg.Go(func() {
				for i := range 200 {
					c.add(key(g*1000+i), routeMatchResult{})
					c.get(key(i))
				}
			})
		}

		wg.Wait()
		assert.Equal(t, 50, c.len())
	})
}

func TestAPISettings_Match_CacheIsBounded(t *testing.T) {
	t.Parallel()

	settings := &APISettings{
		RoutingRules: []*RoutingRule{{Name: "catch-all", MatchAll: true, Channel: "C1111111111"}},
	}
	require.NoError(t, settings.InitAndValidate(&types.NoopLogger{}))

	for i := range MaxRouteMatchCacheSize + 100 {
		_, matched := settings.Match(fmt.Sprintf("key-%d", i), "", &types.NoopLogger{})
		require.True(t, matched)
	}

	assert.Equal(t, MaxRouteMatchCacheSize, settings.ruleMatchCache.len())
}
