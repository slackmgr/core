//go:build integration

package restapi

import (
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/segmentio/ksuid"
	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRateLimitLevels_RedisLimiterAcrossInstances checks the recorded levels of two API instances sharing a Redis
// bucket: each instance records the lowest level it observed, so the minimum over the events of both instances is the
// lowest level of the bucket, and each rate limited request is counted once, by the instance that handled it.
func TestRateLimitLevels_RedisLimiterAcrossInstances(t *testing.T) {
	t.Parallel()

	client := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
	t.Cleanup(func() { _ = client.Close() })

	prefix := "__integration_test:" + ksuid.New().String() + ":"
	limit := config.RateLimitConfig{AlertsPerSecond: 0.001, AllowedBurst: 10}
	minute := time.Now().UTC().Truncate(time.Minute)
	clock := func() time.Time { return minute }

	type instance struct {
		limiter *RedisAlertRateLimiter
		levels  *rateLimitLevels
	}

	instances := make([]instance, 2)

	for i := range instances {
		instances[i] = instance{limiter: NewRedisAlertRateLimiter(client, prefix), levels: newRateLimitLevels()}
		instances[i].levels.now = clock
	}

	take := func(i, count int) {
		results, err := instances[i].limiter.TakeAll(t.Context(), map[string]int{"C1": count}, limit)
		require.NoError(t, err)

		limited, _ := mostLimitedChannel(results)
		instances[i].levels.observe(results, limit.AllowedBurst, limited)
	}

	take(0, 3) // 7 left
	take(1, 5) // 2 left (taken by instance 1)
	take(0, 4) // rate limited at 2: instance 0 sees the level left by instance 1
	take(1, 2) // 0 left: the lowest level, seen only by instance 1

	events := append(instances[0].levels.flush(true), instances[1].levels.flush(true)...)
	require.Len(t, events, 2)

	lowest, burst, denied, checks := events[0].Values[storage.InsightsValueRateLimitTokensMin], 0.0, 0.0, 0

	for _, e := range events {
		assert.Equal(t, minute, e.Time)
		assert.Equal(t, storage.InsightsEventChannelRateLimit, e.Type)
		assert.Equal(t, "C1", e.ChannelID)

		lowest = min(lowest, e.Values[storage.InsightsValueRateLimitTokensMin])
		burst = max(burst, e.Values[storage.InsightsValueRateLimitBurst])
		denied += e.Values[storage.InsightsValueRateLimitDenied]
		checks += e.Count
	}

	assert.InDelta(t, 0, lowest, 0)
	assert.InDelta(t, 10, burst, 0)
	assert.InDelta(t, 1, denied, 0)
	assert.Equal(t, 4, checks)

	// Each instance recorded the lowest level it observed.
	assert.Equal(t, rateLimitEvent("C1", minute, 2, 2, 10, 1), events[0])
	assert.Equal(t, rateLimitEvent("C1", minute, 2, 0, 10, 0), events[1])
}
