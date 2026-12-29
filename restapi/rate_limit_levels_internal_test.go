package restapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/insights"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// rateLimitLevelsStart is a minute start used by the rate limit level tests.
var rateLimitLevelsStart = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func newTestRateLimitLevels() (*rateLimitLevels, *fakeClock) {
	clock := &fakeClock{now: rateLimitLevelsStart.Add(10 * time.Second)}
	l := newRateLimitLevels()
	l.now = clock.Now

	return l, clock
}

// rateLimitEvent returns the expected channel rate limit event.
func rateLimitEvent(channel string, start time.Time, checks, minTokens, burst, denied int) storage.InsightsEvent {
	return storage.InsightsEvent{
		Time:      start,
		Type:      storage.InsightsEventChannelRateLimit,
		ChannelID: channel,
		Count:     checks,
		Values: map[string]float64{
			storage.InsightsValueRateLimitTokensMin: float64(minTokens),
			storage.InsightsValueRateLimitBurst:     float64(burst),
			storage.InsightsValueRateLimitDenied:    float64(denied),
		},
	}
}

// byChannel returns the events keyed by channel, failing on duplicates.
func byChannel(t *testing.T, events []storage.InsightsEvent) map[string]storage.InsightsEvent {
	t.Helper()

	result := make(map[string]storage.InsightsEvent, len(events))

	for _, e := range events {
		_, dup := result[e.ChannelID]
		require.False(t, dup, "duplicate event for channel %s", e.ChannelID)
		result[e.ChannelID] = e
	}

	return result
}

func TestRateLimitLevels_Observe(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		results []map[string]RateLimitResult
		limited []string
		burst   []int
		want    map[string]storage.InsightsEvent
	}{
		{
			name: "keeps the lowest level of the minute",
			results: []map[string]RateLimitResult{
				{"C1": {Allowed: true, Remaining: 30}},
				{"C1": {Allowed: true, Remaining: 4}},
				{"C1": {Allowed: true, Remaining: 12}},
			},
			want: map[string]storage.InsightsEvent{"C1": rateLimitEvent("C1", rateLimitLevelsStart, 3, 4, 40, 0)},
		},
		{
			name: "records the level of a rate limited check and counts it as denied",
			results: []map[string]RateLimitResult{
				{"C1": {Allowed: true, Remaining: 5}},
				{"C1": {Allowed: false, Remaining: 2, RetryAfter: 3 * time.Second}},
			},
			limited: []string{"", "C1"},
			want:    map[string]storage.InsightsEvent{"C1": rateLimitEvent("C1", rateLimitLevelsStart, 2, 2, 40, 1)},
		},
		{
			name: "only the channels with too few tokens are denied in a rejected request",
			results: []map[string]RateLimitResult{
				{
					"C1": {Allowed: false, Remaining: 1, RetryAfter: time.Second},
					"C2": {Allowed: false, Remaining: 2, RetryAfter: 2 * time.Second},
					"C3": {Allowed: false, Remaining: 25},
				},
			},
			limited: []string{"C2"},
			want: map[string]storage.InsightsEvent{
				"C1": rateLimitEvent("C1", rateLimitLevelsStart, 1, 1, 40, 1),
				"C2": rateLimitEvent("C2", rateLimitLevelsStart, 1, 2, 40, 1),
				"C3": rateLimitEvent("C3", rateLimitLevelsStart, 1, 25, 40, 0),
			},
		},
		{
			name: "the limited channel is denied without a retry after",
			results: []map[string]RateLimitResult{
				{"C1": {Allowed: false, Remaining: 0}},
			},
			limited: []string{"C1"},
			want:    map[string]storage.InsightsEvent{"C1": rateLimitEvent("C1", rateLimitLevelsStart, 1, 0, 40, 1)},
		},
		{
			name: "keeps the largest burst",
			results: []map[string]RateLimitResult{
				{"C1": {Allowed: true, Remaining: 20}},
				{"C1": {Allowed: true, Remaining: 19}},
			},
			burst: []int{30, 50},
			want:  map[string]storage.InsightsEvent{"C1": rateLimitEvent("C1", rateLimitLevelsStart, 2, 19, 50, 0)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			l, _ := newTestRateLimitLevels()

			for i, results := range tt.results {
				limited, burst := "", 40

				if i < len(tt.limited) {
					limited = tt.limited[i]
				}

				if i < len(tt.burst) {
					burst = tt.burst[i]
				}

				assert.Empty(t, l.observe(results, burst, limited), "no window ended")
			}

			assert.Equal(t, tt.want, byChannel(t, l.flush(true)))
		})
	}
}

func TestRateLimitLevels_WindowRollover(t *testing.T) {
	t.Parallel()

	l, clock := newTestRateLimitLevels()

	assert.Empty(t, l.observe(map[string]RateLimitResult{"C1": {Allowed: true, Remaining: 3}, "C2": {Allowed: true, Remaining: 8}}, 40, ""))

	// The next minute: the previous window of C1 ends at its next check. C2 is not checked, so its window stays.
	clock.Advance(time.Minute)

	ended := l.observe(map[string]RateLimitResult{"C1": {Allowed: true, Remaining: 20}}, 40, "")
	assert.Equal(t, []storage.InsightsEvent{rateLimitEvent("C1", rateLimitLevelsStart, 1, 3, 40, 0)}, ended)

	// A flush records the ended window of C2, and keeps the current window of C1.
	assert.Equal(t, []storage.InsightsEvent{rateLimitEvent("C2", rateLimitLevelsStart, 1, 8, 40, 0)}, l.flush(false))
	assert.Empty(t, l.flush(false))

	// The new window of C1 starts with the level of its first check.
	assert.Equal(t, []storage.InsightsEvent{rateLimitEvent("C1", rateLimitLevelsStart.Add(time.Minute), 1, 20, 40, 0)}, l.flush(true))
	assert.Empty(t, l.flush(true))
}

func TestRateLimitLevels_WindowsAlignedToMinutes(t *testing.T) {
	t.Parallel()

	l, clock := newTestRateLimitLevels()
	clock.now = time.Date(2026, 1, 1, 13, 59, 59, 999_000_000, time.FixedZone("CET", 3600))

	l.observe(map[string]RateLimitResult{"C1": {Allowed: true, Remaining: 1}}, 40, "")

	events := l.flush(true)
	require.Len(t, events, 1)
	assert.Equal(t, time.Date(2026, 1, 1, 12, 59, 0, 0, time.UTC), events[0].Time)
	assert.Equal(t, time.UTC, events[0].Time.Location())
}

func TestRateLimitLevels_Run(t *testing.T) {
	t.Parallel()

	l, clock := newTestRateLimitLevels()
	l.flushInterval = time.Millisecond

	l.observe(map[string]RateLimitResult{"C1": {Allowed: true, Remaining: 7}}, 40, "")
	clock.Advance(time.Minute)

	var (
		mu       sync.Mutex
		recorded []storage.InsightsEvent
	)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		l.run(ctx, func(events ...storage.InsightsEvent) {
			mu.Lock()
			defer mu.Unlock()

			recorded = append(recorded, events...)
		})
	}()

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()

		return len(recorded) == 1
	}, time.Second, time.Millisecond)

	cancel()
	<-done

	assert.Equal(t, rateLimitEvent("C1", rateLimitLevelsStart, 1, 7, 40, 0), recorded[0])
}

// TestRateLimitLevels_LocalLimiter checks the recorded levels of a real local limiter: the lowest level of the minute
// is the level after the last take that emptied the bucket, and a rate limited request records the level it found.
func TestRateLimitLevels_LocalLimiter(t *testing.T) {
	t.Parallel()

	limiter, clock := newTestLocalLimiter()
	levels := newRateLimitLevels()
	levels.now = clock.Now
	limit := config.RateLimitConfig{AlertsPerSecond: 1, AllowedBurst: 10}

	take := func(count int) {
		results, err := limiter.TakeAll(t.Context(), map[string]int{"C1": count}, limit)
		require.NoError(t, err)

		limited, _ := mostLimitedChannel(results)
		levels.observe(results, limit.AllowedBurst, limited)
	}

	take(4)                         // 6 left
	take(5)                         // 1 left
	clock.Advance(3 * time.Second)  // 4 left
	take(6)                         // rate limited, 4 left
	clock.Advance(30 * time.Second) // full again
	take(1)                         // 9 left

	assert.Equal(t, []storage.InsightsEvent{rateLimitEvent("C1", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 4, 1, 10, 1)}, levels.flush(true))
}

// newRateLimitLevelsTestServer returns a test server with a bucket of 3 alerts per channel that barely refills, a
// fixed clock, and accepted channels C123 and C456.
func newRateLimitLevelsTestServer(t *testing.T, withInsights bool) (*Server, *memorySink) {
	t.Helper()

	server, queue, channelInfo := newTestServer(t)
	server.cfg.RateLimitPerAlertChannel = &config.RateLimitConfig{AlertsPerSecond: 0.001, AllowedBurst: 3}

	clock := &fakeClock{now: rateLimitLevelsStart.Add(10 * time.Second)}
	limiter := NewLocalAlertRateLimiter()
	limiter.now = clock.Now
	server.WithAlertRateLimiter(limiter)
	server.rateLimitLevels.now = clock.Now

	for _, channel := range []string{"C123", "C456"} {
		channelInfo.On("MapChannelNameToIDIfNeeded", channel).Return(channel)
		channelInfo.On("GetChannelInfo", mock.Anything, channel).Return(&ChannelInfo{ChannelExists: true, ManagerIsInChannel: true}, nil)
		queue.On("Send", mock.Anything, channel, mock.Anything, mock.Anything).Return(nil)
	}

	sink := &memorySink{}

	if withInsights {
		server.insights = insights.NewRecorder(sink, nil, nil)
		server.insights.Start()
	}

	return server, sink
}

// alertsBody returns a request body with one alert per given channel.
func alertsBody(t *testing.T, channels ...string) []byte {
	t.Helper()

	alerts := make([]types.Alert, 0, len(channels))

	for i, channel := range channels {
		alerts = append(alerts, types.Alert{SlackChannelID: channel, Header: "alert", CorrelationID: fmt.Sprintf("corr-%d", i)})
	}

	body, err := json.Marshal(map[string]any{"alerts": alerts})
	require.NoError(t, err)

	return body
}

func TestServer_HandleAlerts_RateLimitLevels(t *testing.T) {
	t.Parallel()

	server, sink := newRateLimitLevelsTestServer(t, true)

	assert.Equal(t, http.StatusAccepted, postAlerts(t, server, alertsBody(t, "C123", "C123")))                // C123: 1 left
	assert.Equal(t, http.StatusTooManyRequests, postAlerts(t, server, alertsBody(t, "C123", "C123", "C456"))) // C123 has too few, C456 untouched
	assert.Equal(t, http.StatusAccepted, postAlerts(t, server, alertsBody(t, "C123", "C456")))                // C123: 0 left, C456: 2 left

	// Nothing is recorded until the minute ends (or the server shuts down).
	assert.Empty(t, sink.byType()[storage.InsightsEventChannelRateLimit])

	server.recordInsights(server.rateLimitLevels.flush(true)...)
	server.insights.Shutdown(time.Second)

	assert.Equal(t, map[string]storage.InsightsEvent{
		"C123": rateLimitEvent("C123", rateLimitLevelsStart, 3, 0, 3, 1),
		"C456": rateLimitEvent("C456", rateLimitLevelsStart, 2, 2, 3, 0),
	}, byChannel(t, sink.byType()[storage.InsightsEventChannelRateLimit]))
}

func TestServer_HandleAlerts_RateLimitLevels_NotRecorded(t *testing.T) {
	t.Parallel()

	t.Run("when the rate limit check fails open", func(t *testing.T) {
		t.Parallel()

		server, sink := newRateLimitLevelsTestServer(t, true)
		server.WithAlertRateLimiter(failingAlertRateLimiter{})

		assert.Equal(t, http.StatusAccepted, postAlerts(t, server, alertsBody(t, "C123")))

		server.recordInsights(server.rateLimitLevels.flush(true)...)
		server.insights.Shutdown(time.Second)

		events := sink.byType()
		assert.Len(t, events[storage.InsightsEventAlertQueued], 1)
		assert.Empty(t, events[storage.InsightsEventChannelRateLimit])
	})

	t.Run("when insights are disabled", func(t *testing.T) {
		t.Parallel()

		server, _ := newRateLimitLevelsTestServer(t, false)

		assert.Equal(t, http.StatusAccepted, postAlerts(t, server, alertsBody(t, "C123")))
		assert.Empty(t, server.rateLimitLevels.flush(true))
	})
}

// TestServer_HandleAlerts_RateLimitLevels_RecordsEndedMinute checks that the request in a new minute records the
// summary of the previous minute of its channel.
func TestServer_HandleAlerts_RateLimitLevels_RecordsEndedMinute(t *testing.T) {
	t.Parallel()

	server, sink := newRateLimitLevelsTestServer(t, true)
	clock := &fakeClock{now: rateLimitLevelsStart}
	server.rateLimitLevels.now = clock.Now

	assert.Equal(t, http.StatusAccepted, postAlerts(t, server, alertsBody(t, "C123")))

	clock.Advance(time.Minute)

	assert.Equal(t, http.StatusAccepted, postAlerts(t, server, alertsBody(t, "C123")))

	server.insights.Shutdown(time.Second)

	assert.Equal(t, []storage.InsightsEvent{rateLimitEvent("C123", rateLimitLevelsStart, 1, 2, 3, 0)}, sink.byType()[storage.InsightsEventChannelRateLimit])
}

// freePort returns a TCP port that is free right now.
func freePort(t *testing.T) string {
	t.Helper()

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	_, port, err := net.SplitHostPort(ln.Addr().String())
	require.NoError(t, err)
	require.NoError(t, ln.Close())

	return port
}

// TestServer_Run_RecordsRateLimitLevels checks that Run records the ended minutes periodically, and the current
// minute at shutdown.
func TestServer_Run_RecordsRateLimitLevels(t *testing.T) {
	t.Parallel()

	server, _, _ := newTestServer(t)
	server.cfg = config.NewDefaultAPIConfig()
	server.cfg.RestPort = freePort(t)
	server.cfg.SlackClient.AppToken = "xapp-test"
	server.cfg.SlackClient.BotToken = "xoxb-test"
	server.cfg.Insights = config.NewDefaultInsightsConfig()
	server.cfg.Insights.FlushIntervalMs = config.MinInsightsFlushIntervalMs
	server.slackClient = &mockSlackClient{}

	sink := &memorySink{}
	server.WithInsightsSink(sink)

	clock := &fakeClock{now: rateLimitLevelsStart}
	server.rateLimitLevels.now = clock.Now
	server.rateLimitLevels.flushInterval = time.Millisecond

	// C1 was checked in the previous minute, and C2 in the current one.
	server.rateLimitLevels.observe(map[string]RateLimitResult{"C1": {Allowed: true, Remaining: 5}}, 40, "")
	clock.Advance(time.Minute)
	server.rateLimitLevels.observe(map[string]RateLimitResult{"C2": {Allowed: true, Remaining: 9}}, 40, "")

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- server.Run(ctx) }()

	select {
	case err := <-done:
		require.FailNow(t, "server stopped", "%v", err)
	case <-time.After(10 * time.Millisecond):
	}

	// The ended minute of C1 is recorded while the server runs.
	require.Eventually(t, func() bool {
		server.rateLimitLevels.mu.Lock()
		defer server.rateLimitLevels.mu.Unlock()

		_, pending := server.rateLimitLevels.windows["C1"]

		return !pending
	}, 2*time.Second, time.Millisecond)

	cancel()
	require.ErrorIs(t, <-done, context.Canceled)

	assert.Equal(t, map[string]storage.InsightsEvent{
		"C1": rateLimitEvent("C1", rateLimitLevelsStart, 1, 5, 40, 0),
		"C2": rateLimitEvent("C2", rateLimitLevelsStart.Add(time.Minute), 1, 9, 40, 0),
	}, byChannel(t, sink.byType()[storage.InsightsEventChannelRateLimit]))
}
