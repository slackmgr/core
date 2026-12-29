package storage_test

import (
	"strings"
	"testing"
	"time"

	"github.com/slackmgr/core/storage"
	"github.com/stretchr/testify/assert"
)

func TestInsightsEvent_Normalize(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	t.Run("sets zero time to now", func(t *testing.T) {
		t.Parallel()

		e := storage.InsightsEvent{Type: storage.InsightsEventAlertGrouped}
		e.Normalize(now)
		assert.Equal(t, now, e.Time)
	})

	t.Run("converts time to UTC and keeps the instant", func(t *testing.T) {
		t.Parallel()

		local := time.Date(2026, 1, 2, 5, 4, 5, 0, time.FixedZone("CEST", 2*3600))
		e := storage.InsightsEvent{Time: local}
		e.Normalize(now)
		assert.Equal(t, time.UTC, e.Time.Location())
		assert.True(t, local.Equal(e.Time))
	})

	t.Run("truncates long detail", func(t *testing.T) {
		t.Parallel()

		e := storage.InsightsEvent{Detail: strings.Repeat("x", storage.InsightsMaxDetailLen+50)}
		e.Normalize(now)
		assert.Len(t, e.Detail, storage.InsightsMaxDetailLen)
	})

	t.Run("does not split multi-byte characters", func(t *testing.T) {
		t.Parallel()

		// "æ" is two bytes, so an odd byte limit would split it.
		e := storage.InsightsEvent{Detail: "a" + strings.Repeat("æ", storage.InsightsMaxDetailLen)}
		e.Normalize(now)
		assert.LessOrEqual(t, len(e.Detail), storage.InsightsMaxDetailLen)
		assert.True(t, strings.HasPrefix(e.Detail, "aæ"))
		assert.False(t, strings.ContainsRune(e.Detail, '�'))
		assert.Len(t, e.Detail, storage.InsightsMaxDetailLen-1)
	})

	t.Run("truncates long client by characters", func(t *testing.T) {
		t.Parallel()

		e := storage.InsightsEvent{Client: strings.Repeat("æ", storage.InsightsMaxClientLen+10)}
		e.Normalize(now)
		assert.Equal(t, strings.Repeat("æ", storage.InsightsMaxClientLen), e.Client)
	})

	t.Run("keeps client within the limit", func(t *testing.T) {
		t.Parallel()

		client := strings.Repeat("æ", storage.InsightsMaxClientLen)
		e := storage.InsightsEvent{Client: client}
		e.Normalize(now)
		assert.Equal(t, client, e.Client)
	})

	t.Run("keeps short detail", func(t *testing.T) {
		t.Parallel()

		e := storage.InsightsEvent{Detail: "short"}
		e.Normalize(now)
		assert.Equal(t, "short", e.Detail)
	})
}

// TestInsightsEvent_RateLimitWireValues guards the stored names of the rate limit event and values, which dashboards query.
func TestInsightsEvent_RateLimitWireValues(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "channel.rate_limit", string(storage.InsightsEventChannelRateLimit))
	assert.Equal(t, "rate_limit_tokens_min", storage.InsightsValueRateLimitTokensMin)
	assert.Equal(t, "rate_limit_burst", storage.InsightsValueRateLimitBurst)
	assert.Equal(t, "rate_limit_denied", storage.InsightsValueRateLimitDenied)
}
