package restapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/slackmgr/core/insights"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// recordingMetrics is a thread-safe types.Metrics implementation that records counter values for assertions.
type recordingMetrics struct {
	mu       sync.Mutex
	counters map[string]float64
}

func newRecordingMetrics() *recordingMetrics {
	return &recordingMetrics{counters: make(map[string]float64)}
}

func (r *recordingMetrics) RegisterCounter(_, _ string, _ ...string)                {}
func (r *recordingMetrics) RegisterGauge(_, _ string, _ ...string)                  {}
func (r *recordingMetrics) RegisterHistogram(_, _ string, _ []float64, _ ...string) {}
func (r *recordingMetrics) GaugeSet(_ string, _ float64, _ ...string)               {}
func (r *recordingMetrics) GaugeAdd(_ string, _ float64, _ ...string)               {}
func (r *recordingMetrics) Observe(_ string, _ float64, _ ...string)                {}
func (r *recordingMetrics) CounterInc(name string, labelValues ...string) {
	r.CounterAdd(name, 1, labelValues...)
}

func (r *recordingMetrics) CounterAdd(name string, value float64, labelValues ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.counters[name+"{"+strings.Join(labelValues, ",")+"}"] += value
}

func (r *recordingMetrics) counter(name string, labelValues ...string) float64 {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.counters[name+"{"+strings.Join(labelValues, ",")+"}"]
}

func postAlerts(t *testing.T, server *Server, body []byte) int {
	t.Helper()

	router := gin.New()
	router.POST("/alert", server.handleAlerts)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	return w.Code
}

func TestServer_HandleAlerts_RejectionMetrics(t *testing.T) {
	t.Parallel()

	twoAlerts := func(t *testing.T) []byte {
		t.Helper()

		body, err := json.Marshal(map[string]any{"alerts": []types.Alert{
			{SlackChannelID: "C123", Header: "a"},
			{SlackChannelID: "C123", Header: "b"},
		}})
		require.NoError(t, err)

		return body
	}

	tests := []struct {
		name        string
		body        func(t *testing.T) []byte
		channelInfo *ChannelInfo
		wantStatus  int
		wantReason  string
		wantCount   float64
	}{
		{
			name:       "unparseable body counts as one",
			body:       func(_ *testing.T) []byte { return []byte("{not json") },
			wantStatus: http.StatusBadRequest,
			wantReason: rejectReasonInvalidBody,
			wantCount:  1,
		},
		{
			name: "validation failure rejects all alerts in the request",
			body: func(t *testing.T) []byte {
				t.Helper()

				body, err := json.Marshal(map[string]any{"alerts": []types.Alert{
					{SlackChannelID: "C123", Header: "a"},
					{SlackChannelID: "C123"},
				}})
				require.NoError(t, err)

				return body
			},
			wantStatus: http.StatusBadRequest,
			wantReason: rejectReasonValidation,
			wantCount:  2,
		},
		{
			name:        "channel not found",
			body:        twoAlerts,
			channelInfo: &ChannelInfo{ChannelExists: false},
			wantStatus:  http.StatusBadRequest,
			wantReason:  rejectReasonChannelNotFound,
			wantCount:   2,
		},
		{
			name:        "channel archived",
			body:        twoAlerts,
			channelInfo: &ChannelInfo{ChannelExists: true, ChannelIsArchived: true},
			wantStatus:  http.StatusBadRequest,
			wantReason:  rejectReasonChannelArchived,
			wantCount:   2,
		},
		{
			name:        "channel read-only",
			body:        twoAlerts,
			channelInfo: &ChannelInfo{ChannelExists: true, ChannelIsReadOnly: true, ManagerIsInChannel: true},
			wantStatus:  http.StatusBadRequest,
			wantReason:  rejectReasonChannelReadOnly,
			wantCount:   2,
		},
		{
			name:        "not in channel",
			body:        twoAlerts,
			channelInfo: &ChannelInfo{ChannelExists: true},
			wantStatus:  http.StatusBadRequest,
			wantReason:  rejectReasonNotInChannel,
			wantCount:   2,
		},
		{
			name:        "too many users",
			body:        twoAlerts,
			channelInfo: &ChannelInfo{ChannelExists: true, ManagerIsInChannel: true, UserCount: 5000},
			wantStatus:  http.StatusBadRequest,
			wantReason:  rejectReasonTooManyUsers,
			wantCount:   2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			server, _, channelInfo := newTestServer(t)
			metrics := newRecordingMetrics()
			server.metrics = metrics

			channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
			if tt.channelInfo != nil {
				channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(tt.channelInfo, nil)
			}

			assert.Equal(t, tt.wantStatus, postAlerts(t, server, tt.body(t)))
			assert.InDelta(t, tt.wantCount, metrics.counter(alertsRejectedTotalMetric, tt.wantReason), 0)
		})
	}
}

func TestServer_HandleAlerts_FilteredMetric(t *testing.T) {
	t.Parallel()

	server, queue, channelInfo := newTestServer(t)
	metrics := newRecordingMetrics()
	server.metrics = metrics

	channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
	channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{ChannelExists: true, ManagerIsInChannel: true}, nil)
	queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(nil)

	body, err := json.Marshal(map[string]any{"alerts": []types.Alert{
		{SlackChannelID: "C123", Header: "a", Text: "contains noise", IgnoreIfTextContains: []string{"noise"}},
		{SlackChannelID: "C123", Header: "b", Text: "real"},
	}})
	require.NoError(t, err)

	assert.Equal(t, http.StatusAccepted, postAlerts(t, server, body))
	assert.InDelta(t, 1.0, metrics.counter(alertsFilteredTotalMetric, filterReasonIgnoreTerm), 0)
	queue.AssertNumberOfCalls(t, "Send", 1)
}

func TestServer_HandleAlerts_QueueErrorCountsOnlyUnqueuedAlerts(t *testing.T) {
	t.Parallel()

	server, queue, channelInfo := newTestServer(t)
	metrics := newRecordingMetrics()
	server.metrics = metrics

	channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
	channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{ChannelExists: true, ManagerIsInChannel: true}, nil)
	queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(nil).Once()
	queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(errors.New("queue down"))

	body, err := json.Marshal(map[string]any{"alerts": []types.Alert{
		{SlackChannelID: "C123", Header: "a"},
		{SlackChannelID: "C123", Header: "b"},
		{SlackChannelID: "C123", Header: "c"},
	}})
	require.NoError(t, err)

	assert.Equal(t, http.StatusInternalServerError, postAlerts(t, server, body))
	assert.InDelta(t, 2.0, metrics.counter(alertsRejectedTotalMetric, rejectReasonQueueError), 0)
}

func TestRejectReasonOf(t *testing.T) {
	t.Parallel()

	assert.Equal(t, rejectReasonChannelArchived, rejectReasonOf(newAlertRejection(rejectReasonChannelArchived, "x"), "fallback"))
	assert.Equal(t, rejectReasonNoRoute, rejectReasonOf(newNonRetryableProcessingError("x").withReason(rejectReasonNoRoute), "fallback"))
	assert.Equal(t, rejectReasonNotInChannel, rejectReasonOf(
		newNonRetryableProcessingError("wrapped: %w", newAlertRejection(rejectReasonNotInChannel, "x")).withReason(rejectReasonNotInChannel), "fallback"))
	assert.Equal(t, "fallback", rejectReasonOf(errors.New("plain"), "fallback"))
	assert.Equal(t, "fallback", rejectReasonOf(newNonRetryableProcessingError("no reason"), "fallback"))

	r := newAlertRejection(rejectReasonQueueError, "boom: %w", errors.ErrUnsupported)
	require.ErrorIs(t, r, errors.ErrUnsupported)
	assert.Equal(t, "boom: unsupported operation", r.Error())
}

func TestServer_RunRawAlertConsumer_RejectionMetrics(t *testing.T) {
	t.Parallel()

	server, _, channelInfo := newTestServerWithInitializedSettings(t)
	metrics := newRecordingMetrics()
	server.metrics = metrics

	channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
	channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{ChannelExists: true, ChannelIsArchived: true}, nil)

	consumer := newMockFifoQueueConsumer()
	consumer.On("Receive", mock.Anything, mock.Anything).Return(nil)

	archivedAlert, err := json.Marshal(types.Alert{SlackChannelID: "C123", Header: "x"})
	require.NoError(t, err)

	var acks sync.WaitGroup
	acks.Add(2)

	consumer.SendItem(&types.FifoQueueItem{MessageID: "1", Body: "invalid json", Ack: acks.Done, Nack: func() {}})
	consumer.SendItem(&types.FifoQueueItem{MessageID: "2", Body: string(archivedAlert), Ack: acks.Done, Nack: func() {}})

	ctx, cancel := context.WithCancel(t.Context())

	go func() {
		acks.Wait()
		cancel()
	}()

	_ = server.runRawAlertConsumer(ctx, consumer)

	assert.InDelta(t, 1.0, metrics.counter(alertsRejectedTotalMetric, rejectReasonInvalidBody), 0)
	assert.InDelta(t, 1.0, metrics.counter(alertsRejectedTotalMetric, rejectReasonChannelArchived), 0)
}

// memorySink is a storage.InsightsSink that stores events in memory.
type memorySink struct {
	mu     sync.Mutex
	events []storage.InsightsEvent
}

func (s *memorySink) WriteInsightsEvents(_ context.Context, events []storage.InsightsEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.events = append(s.events, events...)

	return nil
}

func (s *memorySink) byType() map[storage.InsightsEventType][]storage.InsightsEvent {
	s.mu.Lock()
	defer s.mu.Unlock()

	result := map[storage.InsightsEventType][]storage.InsightsEvent{}
	for _, e := range s.events {
		result[e.Type] = append(result[e.Type], e)
	}

	return result
}

func TestServer_HandleAlerts_InsightsEvents(t *testing.T) {
	t.Parallel()

	server, queue, channelInfo := newTestServer(t)
	sink := &memorySink{}
	server.insights = insights.NewRecorder(sink, nil, nil)
	server.insights.Start()

	channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
	channelInfo.On("MapChannelNameToIDIfNeeded", "C456").Return("C456")
	channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{ChannelExists: true, ManagerIsInChannel: true}, nil)
	channelInfo.On("GetChannelInfo", mock.Anything, "C456").Return(&ChannelInfo{ChannelExists: false}, nil)
	queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(nil)

	// Accepted request: one queued, one filtered.
	body, err := json.Marshal(map[string]any{"alerts": []types.Alert{
		{SlackChannelID: "C123", Header: "a", Text: "noise", IgnoreIfTextContains: []string{"noise"}, RouteKey: "rk", Username: "Noisy Bot"},
		{SlackChannelID: "C123", Header: "b", CorrelationID: "corr-b", RouteKey: "rk", Client: " prometheus "},
	}})
	require.NoError(t, err)
	assert.Equal(t, http.StatusAccepted, postAlerts(t, server, body))

	// Rejected request (unknown channel): both alerts are rejected.
	body, err = json.Marshal(map[string]any{"alerts": []types.Alert{
		{SlackChannelID: "C456", Header: "c", Client: "grafana"},
		{SlackChannelID: "C456", Header: "d", Client: "grafana"},
	}})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, postAlerts(t, server, body))

	// Unparseable body: one rejection without alert details.
	assert.Equal(t, http.StatusBadRequest, postAlerts(t, server, []byte("{")))

	server.insights.Shutdown(time.Second)

	events := sink.byType()

	require.Len(t, events[storage.InsightsEventAlertQueued], 1)
	assert.Equal(t, "corr-b", events[storage.InsightsEventAlertQueued][0].CorrelationID)
	assert.Equal(t, "C123", events[storage.InsightsEventAlertQueued][0].ChannelID)
	assert.Equal(t, "rk", events[storage.InsightsEventAlertQueued][0].RouteKey)
	assert.Equal(t, "prometheus", events[storage.InsightsEventAlertQueued][0].Client)

	// The queued alert carries the cleaned client to the manager.
	queued := queue.Calls[0].Arguments.String(3)
	assert.Contains(t, queued, `"client":"prometheus"`)

	require.Len(t, events[storage.InsightsEventAlertFiltered], 1)
	assert.Equal(t, filterReasonIgnoreTerm, events[storage.InsightsEventAlertFiltered][0].Reason)
	assert.Equal(t, "Noisy Bot", events[storage.InsightsEventAlertFiltered][0].Client)

	rejected := events[storage.InsightsEventAlertRejected]
	require.Len(t, rejected, 3)

	reasons := map[string]int{}
	clients := map[string]int{}

	for _, e := range rejected {
		reasons[e.Reason]++
		clients[e.Client]++
	}

	assert.Equal(t, map[string]int{rejectReasonChannelNotFound: 2, rejectReasonInvalidBody: 1}, reasons)
	assert.Equal(t, map[string]int{"grafana": 2, "": 1}, clients, "a rejection without alert details has no client")
}

func TestAlertInsightsEvent_ChannelID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		eventType     storage.InsightsEventType
		reason        string
		channel       string
		wantChannelID string
		wantDetail    string
	}{
		{name: "rejected with channel ID", eventType: storage.InsightsEventAlertRejected, reason: rejectReasonRateLimited, channel: "C0123456789", wantChannelID: "C0123456789"},
		{name: "rejected with private channel ID", eventType: storage.InsightsEventAlertRejected, reason: rejectReasonNotInChannel, channel: "G0123456789", wantChannelID: "G0123456789"},
		{name: "rejected with unmapped channel name", eventType: storage.InsightsEventAlertRejected, reason: rejectReasonChannelNotFound, channel: "NEW-ALERTS", wantDetail: "NEW-ALERTS"},
		{name: "not found channel name in ID format", eventType: storage.InsightsEventAlertRejected, reason: rejectReasonChannelNotFound, channel: "DEPLOYMENTS", wantDetail: "DEPLOYMENTS"},
		{name: "not found channel ID", eventType: storage.InsightsEventAlertRejected, reason: rejectReasonChannelNotFound, channel: "C0123456789", wantDetail: "C0123456789"},
		{name: "rejected with invalid value", eventType: storage.InsightsEventAlertRejected, reason: rejectReasonValidation, channel: "NOT A CHANNEL!", wantDetail: "NOT A CHANNEL!"},
		{name: "rejected without channel", eventType: storage.InsightsEventAlertRejected, reason: rejectReasonNoRoute},
		{name: "filtered with unmapped channel name", eventType: storage.InsightsEventAlertFiltered, reason: filterReasonIgnoreTerm, channel: "NEW-ALERTS", wantDetail: "NEW-ALERTS"},
		{name: "filtered with channel ID", eventType: storage.InsightsEventAlertFiltered, reason: filterReasonIgnoreTerm, channel: "C0123456789", wantChannelID: "C0123456789"},
		{name: "queued channel is verified", eventType: storage.InsightsEventAlertQueued, channel: "C123", wantChannelID: "C123"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := alertInsightsEvent(tt.eventType, tt.reason, &types.Alert{SlackChannelID: tt.channel, CorrelationID: "corr"})

			assert.Equal(t, tt.wantChannelID, e.ChannelID)
			assert.Equal(t, tt.wantDetail, e.Detail)
			assert.Equal(t, "corr", e.CorrelationID)
			assert.Equal(t, types.UnknownClient, e.Client)
		})
	}
}

func TestAlertInsightsEvent_Client(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		alert types.Alert
		want  string
	}{
		{"client", types.Alert{Client: "prometheus", Username: "Prom Bot"}, "prometheus"},
		{"untrimmed client of an alert rejected before cleaning", types.Alert{Client: "  prometheus  "}, "prometheus"},
		{"username fallback", types.Alert{Username: "Prom Bot"}, "Prom Bot"},
		{"unknown", types.Alert{}, types.UnknownClient},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			for _, eventType := range []storage.InsightsEventType{storage.InsightsEventAlertQueued, storage.InsightsEventAlertFiltered, storage.InsightsEventAlertRejected} {
				assert.Equal(t, tt.want, alertInsightsEvent(eventType, "", &tt.alert).Client, eventType)
			}
		})
	}
}

// TestServer_HandleAlerts_InsightsEvents_UnmappedChannelName verifies that an alert for a channel name the API cannot
// map to an ID is rejected with the name in Detail, not in ChannelID.
func TestServer_HandleAlerts_InsightsEvents_UnmappedChannelName(t *testing.T) {
	t.Parallel()

	server, _, channelInfo := newTestServer(t)
	sink := &memorySink{}
	server.insights = insights.NewRecorder(sink, nil, nil)
	server.insights.Start()

	// The unmapped name is kept, and upper-cased when the alert is cleaned (after mapping, before the channel lookup).
	channelInfo.On("MapChannelNameToIDIfNeeded", "new-alerts").Return("new-alerts")
	channelInfo.On("GetChannelInfo", mock.Anything, "NEW-ALERTS").Return(&ChannelInfo{ChannelExists: false}, nil)

	body, err := json.Marshal(map[string]any{"alerts": []types.Alert{{SlackChannelID: "new-alerts", Header: "a"}}})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, postAlerts(t, server, body))

	server.insights.Shutdown(time.Second)

	rejected := sink.byType()[storage.InsightsEventAlertRejected]
	require.Len(t, rejected, 1)
	assert.Equal(t, rejectReasonChannelNotFound, rejected[0].Reason)
	assert.Empty(t, rejected[0].ChannelID)
	assert.Equal(t, "NEW-ALERTS", rejected[0].Detail)
}
