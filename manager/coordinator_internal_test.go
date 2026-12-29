package manager

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gaugeRecordingMetrics is a thread-safe types.Metrics implementation that records gauge values.
type gaugeRecordingMetrics struct {
	types.NoopMetrics

	mu     sync.Mutex
	gauges map[string]float64
}

func newGaugeRecordingMetrics() *gaugeRecordingMetrics {
	return &gaugeRecordingMetrics{gauges: make(map[string]float64)}
}

func (g *gaugeRecordingMetrics) GaugeSet(name string, value float64, _ ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.gauges[name] = value
}

func (g *gaugeRecordingMetrics) GaugeAdd(name string, value float64, _ ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.gauges[name] += value
}

func (g *gaugeRecordingMetrics) gauge(name string) float64 {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.gauges[name]
}

// activeChannelsDB is a stubDB returning a fixed list of active channels, or an error.
type activeChannelsDB struct {
	stubDB

	channels []string
	err      error
}

func (d *activeChannelsDB) FindActiveChannels(_ context.Context) ([]string, error) {
	return d.channels, d.err
}

func newTestCoordinator(t *testing.T, db DB, slackClient SlackClient, metrics types.Metrics) *coordinator {
	t.Helper()

	cfg := &config.ManagerConfig{
		SlackClient:                  config.NewDefaultSlackClientConfig(),
		ChannelManagerDrainTimeoutMs: 100,
	}

	settings := models.NewManagerSettingsWrapper(&config.ManagerSettings{
		DefaultAlertSeverity:              types.AlertError,
		DefaultPostUsername:               "testbot",
		DefaultPostIconEmoji:              ":robot:",
		DefaultIssueArchivingDelaySeconds: 600,
	})

	return newCoordinator(db, &stubFifoQueue{name: "alerts"}, slackClient, nil, &NoopChannelLocker{}, &mockLogger{},
		metrics, nil, &NoopRateLimitGate{}, cfg, settings)
}

// stopChannelManagers cancels the context and waits for all channel manager goroutines to exit.
func stopChannelManagers(t *testing.T, cancel context.CancelFunc, c *coordinator) {
	t.Helper()

	cancel()

	done := make(chan struct{})

	go func() {
		c.channelManagersWaitGroup.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("channel managers did not exit after context cancellation")
	}
}

func TestCoordinator_CreateChannelManager(t *testing.T) {
	t.Parallel()

	slackClient := newNamingSlackClient("alerts")
	metrics := newGaugeRecordingMetrics()
	c := newTestCoordinator(t, &stubDB{}, slackClient, metrics)

	recorder, _ := newTestRecorder(t)
	commandQueue := &stubFifoQueue{name: "commands"}
	c.insights = recorder
	c.commandQueue = commandQueue
	c.channelStatsInterval = 42 * time.Second

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cm, err := c.createChannelManager(ctx, "C1")
	require.NoError(t, err)
	require.NotNil(t, cm)

	assert.Equal(t, "C1", cm.channelID)
	assert.Same(t, recorder, cm.insights)
	assert.Same(t, commandQueue, cm.commandQueue)
	assert.Equal(t, 42*time.Second, cm.channelStatsInterval)

	assert.Same(t, cm, c.channelManagers["C1"])
	assert.InDelta(t, 1, metrics.gauge(activeChannelManagersMetric), 0)

	// The channel manager goroutine is running, and exits when the context is cancelled.
	stopChannelManagers(t, cancel, c)

	// The channel manager goroutine looked up the name when it started.
	assert.Equal(t, "alerts", cm.slackChannelName)
	assert.Equal(t, "alerts", cm.channelName)
	assert.Equal(t, int32(1), slackClient.lookups.Load())
	assert.True(t, slackClient.lookupHasDeadline.Load(), "the name lookup is bounded")
}

func TestCoordinator_CreateChannelManager_UnknownName(t *testing.T) {
	t.Parallel()

	slackClient := newNamingSlackClient("")
	c := newTestCoordinator(t, &stubDB{}, slackClient, &types.NoopMetrics{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cm, err := c.createChannelManager(ctx, "C1")
	require.NoError(t, err)

	stopChannelManagers(t, cancel, c)

	assert.Empty(t, cm.slackChannelName)
	assert.Equal(t, channelLabelPending, cm.labelState, "metrics are held while the name is unknown")
}

// TestCoordinator_CreateChannelManager_DoesNotWaitForLookup verifies that a slow channel name lookup (e.g. during a
// conversations.info backoff) does not block the coordinator, which routes alerts to all channels.
func TestCoordinator_CreateChannelManager_DoesNotWaitForLookup(t *testing.T) {
	t.Parallel()

	slackClient := newNamingSlackClient("alerts")
	slackClient.block = make(chan struct{})
	c := newTestCoordinator(t, &stubDB{}, slackClient, &types.NoopMetrics{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	start := time.Now()

	for _, channelID := range []string{"C1", "C2", "C3"} {
		_, err := c.createChannelManager(ctx, channelID)
		require.NoError(t, err)
	}

	assert.Less(t, time.Since(start), time.Second, "channel managers are created without waiting for the name lookups")

	close(slackClient.block)
	require.Eventually(t, func() bool { return slackClient.returned.Load() == 3 }, 2*time.Second, time.Millisecond)
	stopChannelManagers(t, cancel, c)

	for _, channelID := range []string{"C1", "C2", "C3"} {
		assert.Equal(t, "alerts", c.channelManagers[channelID].channelName)
	}
}

func TestCoordinator_FindOrCreateChannelManager(t *testing.T) {
	t.Parallel()

	slackClient := newNamingSlackClient("alerts")
	metrics := newGaugeRecordingMetrics()
	c := newTestCoordinator(t, &stubDB{}, slackClient, metrics)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	first, err := c.findOrCreateChannelManager(ctx, "C1")
	require.NoError(t, err)

	second, err := c.findOrCreateChannelManager(ctx, "C1")
	require.NoError(t, err)

	other, err := c.findOrCreateChannelManager(ctx, "C2")
	require.NoError(t, err)

	assert.Same(t, first, second, "an existing channel manager is reused")
	assert.NotSame(t, first, other)
	assert.Len(t, c.channelManagers, 2)
	assert.InDelta(t, 2, metrics.gauge(activeChannelManagersMetric), 0)

	stopChannelManagers(t, cancel, c)

	assert.Equal(t, int32(2), slackClient.lookups.Load(), "the name is looked up once per new channel manager")
}

func TestCoordinator_RefreshChannelManagers(t *testing.T) {
	t.Parallel()

	t.Run("creates missing and keeps existing", func(t *testing.T) {
		t.Parallel()

		db := &activeChannelsDB{channels: []string{"C1", "C2"}}
		metrics := newGaugeRecordingMetrics()
		c := newTestCoordinator(t, db, newNamingSlackClient("alerts"), metrics)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		existing, err := c.createChannelManager(ctx, "C1")
		require.NoError(t, err)

		require.NoError(t, c.refreshChannelManagers(ctx))

		assert.Len(t, c.channelManagers, 2)
		assert.Same(t, existing, c.channelManagers["C1"], "an existing channel manager is not replaced")
		assert.NotNil(t, c.channelManagers["C2"])
		assert.InDelta(t, 2, metrics.gauge(activeChannelManagersMetric), 0)

		stopChannelManagers(t, cancel, c)
	})

	t.Run("db error", func(t *testing.T) {
		t.Parallel()

		db := &activeChannelsDB{err: errors.New("boom")}
		c := newTestCoordinator(t, db, newNamingSlackClient("alerts"), &types.NoopMetrics{})

		err := c.refreshChannelManagers(context.Background())
		require.ErrorContains(t, err, "boom")
		assert.Empty(t, c.channelManagers)
	})
}

// capturingFifoQueue records the bodies of sent messages.
type capturingFifoQueue struct {
	stubFifoQueue

	bodies []string
}

func (q *capturingFifoQueue) Send(_ context.Context, _, _, body string) error {
	q.bodies = append(q.bodies, body)
	return nil
}

func TestCoordinator_HandleCreateIssueCommand_SetsSlackClient(t *testing.T) {
	t.Parallel()

	c := newTestCoordinator(t, &stubDB{}, newNamingSlackClient("alerts"), &types.NoopMetrics{})
	queue := &capturingFifoQueue{stubFifoQueue: stubFifoQueue{name: "alerts"}}
	c.alertQueue = queue

	cmd := &models.Command{
		SlackChannelID: "C12345678",
		UserID:         "U1",
		UserRealName:   "Jane Doe",
		Action:         models.CommandActionCreateIssue,
		Parameters:     map[string]any{"header": "Manual issue", "severity": "error"},
	}

	require.NoError(t, c.handleCreateIssueCommand(context.Background(), cmd))
	require.Len(t, queue.bodies, 1)

	var alert types.Alert
	require.NoError(t, json.Unmarshal([]byte(queue.bodies[0]), &alert))
	assert.Equal(t, SlackCommandClient, alert.Client)
	assert.Equal(t, "slack", alert.EffectiveClient(), "the Slack user's name must not become the client")
	assert.Equal(t, "Jane Doe", alert.Username)
}

// moveMappingDB is a stubDB that, like the real DB implementations, rejects an empty correlation ID,
// and returns the given move mapping for a matching channel and correlation ID.
type moveMappingDB struct {
	stubDB

	mapping *models.MoveMapping
	raw     json.RawMessage // returned for every lookup when set
}

func (d *moveMappingDB) FindMoveMapping(_ context.Context, channelID, correlationID string) (json.RawMessage, error) {
	if channelID == "" {
		return nil, errors.New("channel ID cannot be empty")
	}

	if correlationID == "" {
		return nil, errors.New("correlation ID cannot be empty")
	}

	// Like PostgreSQL, which cannot store NUL characters in text.
	if strings.ContainsRune(channelID+correlationID, 0) {
		return nil, errors.New("invalid byte sequence for encoding \"UTF8\": 0x00")
	}

	if d.raw != nil {
		return d.raw, nil
	}

	if d.mapping == nil || channelID != d.mapping.OriginalChannelID || correlationID != d.mapping.CorrelationID {
		return nil, nil
	}

	return json.Marshal(d.mapping)
}

func TestCoordinator_AddAlert_WithoutCorrelationID(t *testing.T) {
	t.Parallel()

	newAlert := func() *models.Alert {
		return &models.Alert{
			Alert: types.Alert{
				SlackChannelID: "C1",
				Header:         "Test Header",
				Author:         "test-author",
				Host:           "test-host",
				Text:           "Test text",
			},
		}
	}

	expected := newAlert()
	expected.SetDefaultCorrelationID()

	tests := []struct {
		name            string
		mapping         *models.MoveMapping
		expectedChannel string
	}{
		{
			name:            "no move mapping",
			expectedChannel: "C1",
		},
		{
			name:            "move mapping for the default correlation ID",
			mapping:         models.NewMoveMapping(expected.CorrelationID, "C1", "C2", models.MoveIssueReasonUserCommand),
			expectedChannel: "C2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := newTestCoordinator(t, &moveMappingDB{mapping: tt.mapping}, newNamingSlackClient("alerts"), &types.NoopMetrics{})

			// Channel managers that are not running, so the queued alert can be inspected without a race.
			queues := map[string]chan *models.Alert{}
			for _, id := range []string{"C1", "C2"} {
				queues[id] = make(chan *models.Alert, 1)
				c.channelManagers[id] = &channelManager{channelID: id, alertCh: queues[id]}
			}

			alert := newAlert()

			require.NoError(t, c.addAlert(context.Background(), alert))

			assert.Equal(t, expected.CorrelationID, alert.CorrelationID, "the default correlation ID is set before routing")
			assert.Equal(t, "C1", alert.OriginalSlackChannelID)
			assert.Equal(t, tt.expectedChannel, alert.SlackChannelID)
			assert.Len(t, queues[tt.expectedChannel], 1, "the alert is queued on the routed channel manager")
		})
	}
}

func TestCoordinator_AddAlert_RemovesNULCharacters(t *testing.T) {
	t.Parallel()

	c := newTestCoordinator(t, &moveMappingDB{}, newNamingSlackClient("alerts"), &types.NoopMetrics{})
	queue := make(chan *models.Alert, 1)
	c.channelManagers["C1"] = &channelManager{channelID: "C1", alertCh: queue}

	alert, acked, nacked := newTestAlertFromData(t, types.Alert{SlackChannelID: "C1\x00", CorrelationID: "corr\x00id", Text: "te\x00xt"})

	require.NoError(t, c.addAlert(context.Background(), alert))

	assert.Equal(t, "C1", alert.SlackChannelID)
	assert.Equal(t, "corrid", alert.CorrelationID)
	assert.Equal(t, "text", alert.Text)
	assert.Equal(t, "text", alert.OriginalText)
	assert.Len(t, queue, 1)
	assert.False(t, *acked, "acked by the channel manager, not the coordinator")
	assert.False(t, *nacked)
}

func TestCoordinator_AddAlert_DiscardsAlertsThatCanNeverSucceed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		db         DB
		alert      types.Alert
		wantReason string
	}{
		{
			name:       "empty channel ID",
			db:         &moveMappingDB{},
			alert:      types.Alert{CorrelationID: "corr", Header: "h"},
			wantReason: storage.InsightsReasonInvalid,
		},
		{
			name:       "channel ID with only NUL characters",
			db:         &moveMappingDB{},
			alert:      types.Alert{SlackChannelID: "\x00", CorrelationID: "corr", Header: "h"},
			wantReason: storage.InsightsReasonInvalid,
		},
		{
			name:       "corrupt move mapping",
			db:         &moveMappingDB{raw: json.RawMessage(`not json`)},
			alert:      types.Alert{SlackChannelID: "C1", CorrelationID: "corr", Header: "h"},
			wantReason: storage.InsightsReasonCorruptMoveMapping,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := newTestCoordinator(t, tt.db, newNamingSlackClient("alerts"), &types.NoopMetrics{})
			recorder, sink := newTestRecorder(t)
			c.insights = recorder

			alert, acked, nacked := newTestAlertFromData(t, tt.alert)

			require.Error(t, c.addAlert(context.Background(), alert))

			// The coordinator nacks after any error; that must have no effect on a discarded alert.
			alert.Nack()

			assert.True(t, *acked, "the alert is acked, so it is not redelivered")
			assert.False(t, *nacked)
			assert.Empty(t, c.channelManagers, "the alert is not routed")

			flush(recorder)

			dropped := sink.ofType(storage.InsightsEventAlertDropped)
			require.Len(t, dropped, 1)
			assert.Equal(t, tt.wantReason, dropped[0].Reason)
		})
	}
}

func TestCoordinator_AddAlert_DBErrorIsLeftForRetry(t *testing.T) {
	t.Parallel()

	c := newTestCoordinator(t, &failingMoveMappingDB{}, newNamingSlackClient("alerts"), &types.NoopMetrics{})

	alert, acked, nacked := newTestAlertFromData(t, types.Alert{SlackChannelID: "C1", CorrelationID: "corr", Header: "h"})

	require.Error(t, c.addAlert(context.Background(), alert))

	assert.False(t, *acked, "a DB error may be transient, so the alert is left to the caller to nack")
	assert.False(t, *nacked)
}

// failingMoveMappingDB is a stubDB whose move mapping lookup always fails.
type failingMoveMappingDB struct {
	stubDB
}

func (d *failingMoveMappingDB) FindMoveMapping(_ context.Context, _, _ string) (json.RawMessage, error) {
	return nil, errors.New("connection refused")
}

func TestCoordinator_HasOpenIssue(t *testing.T) {
	t.Parallel()

	db := storage.NewInMemoryDB()
	c := &coordinator{db: db, logger: &mockLogger{}}

	alert := &models.Alert{Alert: types.Alert{SlackChannelID: "C1", CorrelationID: "corr", Header: "h", Severity: types.AlertError, Timestamp: time.Now(), IssueFollowUpEnabled: true, AutoResolveSeconds: 3600}}
	require.NoError(t, db.SaveIssue(context.Background(), models.NewIssue(alert, &mockLogger{})))

	has, err := c.HasOpenIssue(context.Background(), "C1", "corr")
	require.NoError(t, err)
	assert.True(t, has)

	has, err = c.HasOpenIssue(context.Background(), "C2", "corr")
	require.NoError(t, err)
	assert.False(t, has)

	_, err = c.HasOpenIssue(context.Background(), "", "corr")
	require.Error(t, err)
}
