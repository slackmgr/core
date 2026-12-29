package restapi

import (
	"context"
	"sync"
	"time"

	"github.com/slackmgr/core/storage"
)

const (
	// rateLimitLevelWindow is the period summarized by one channel rate limit insights event. It matches the smallest
	// insights time bucket, and windows are aligned to the Unix epoch like the buckets.
	rateLimitLevelWindow = time.Minute

	// rateLimitLevelFlushInterval is how often ended windows are recorded.
	rateLimitLevelFlushInterval = 10 * time.Second
)

// rateLimitLevels collects the alert rate limit level of each channel per minute, and records it as one
// [storage.InsightsEventChannelRateLimit] event per channel and minute.
//
// Recording the level on every [storage.InsightsEventAlertQueued] would add values to the most frequent event. Instead,
// each request updates an in-memory summary of its channels (a map update under a mutex, without allocations), and
// the summaries of ended minutes are recorded every [rateLimitLevelFlushInterval]. The minimum of each minute stays
// exact: a token bucket only drops when tokens are taken, and every take is observed. With several API instances
// sharing a bucket (Redis), each instance records the minimum it observed, and the minimum over all instances is the
// minimum of the bucket.
type rateLimitLevels struct {
	mu            sync.Mutex
	windows       map[string]rateLimitLevelWindowState
	now           func() time.Time
	flushInterval time.Duration
}

// rateLimitLevelWindowState is the summary of the rate limit checks of one channel in one window.
type rateLimitLevelWindowState struct {
	start     time.Time
	minTokens int
	burst     int
	checks    int
	denied    int
}

func newRateLimitLevels() *rateLimitLevels {
	return &rateLimitLevels{
		windows:       make(map[string]rateLimitLevelWindowState),
		now:           time.Now,
		flushInterval: rateLimitLevelFlushInterval,
	}
}

// observe adds the results of a successful rate limit check (one request) with the given burst. A channel counts as
// denied if it had too few tokens: RetryAfter is set, or it is the limited channel of the request. It returns the
// events of windows that ended since the previous check of the channel, to be recorded by the caller.
func (l *rateLimitLevels) observe(results map[string]RateLimitResult, burst int, limited string) []storage.InsightsEvent {
	start := l.now().UTC().Truncate(rateLimitLevelWindow)

	var ended []storage.InsightsEvent

	l.mu.Lock()
	defer l.mu.Unlock()

	for channel, res := range results {
		w, ok := l.windows[channel]

		if ok && !w.start.Equal(start) {
			ended = append(ended, w.event(channel))
			ok = false
		}

		if !ok {
			w = rateLimitLevelWindowState{start: start, minTokens: res.Remaining, burst: burst}
		}

		w.minTokens = min(w.minTokens, res.Remaining)
		w.burst = max(w.burst, burst)
		w.checks++

		if !res.Allowed && (res.RetryAfter > 0 || channel == limited) {
			w.denied++
		}

		l.windows[channel] = w
	}

	return ended
}

// flush removes and returns the events of all windows that ended before now, or of all windows if all is true (at
// shutdown).
func (l *rateLimitLevels) flush(all bool) []storage.InsightsEvent {
	start := l.now().UTC().Truncate(rateLimitLevelWindow)

	l.mu.Lock()
	defer l.mu.Unlock()

	var ended []storage.InsightsEvent

	for channel, w := range l.windows {
		if all || w.start.Before(start) {
			ended = append(ended, w.event(channel))
			delete(l.windows, channel)
		}
	}

	return ended
}

// run records the ended windows every flush interval ([rateLimitLevelFlushInterval]), until ctx is done.
func (l *rateLimitLevels) run(ctx context.Context, record func(...storage.InsightsEvent)) {
	ticker := time.NewTicker(l.flushInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			record(l.flush(false)...)
		}
	}
}

func (w *rateLimitLevelWindowState) event(channel string) storage.InsightsEvent {
	return storage.InsightsEvent{
		Time:      w.start,
		Type:      storage.InsightsEventChannelRateLimit,
		ChannelID: channel,
		Count:     w.checks,
		Values: map[string]float64{
			storage.InsightsValueRateLimitTokensMin: float64(w.minTokens),
			storage.InsightsValueRateLimitBurst:     float64(w.burst),
			storage.InsightsValueRateLimitDenied:    float64(w.denied),
		},
	}
}
