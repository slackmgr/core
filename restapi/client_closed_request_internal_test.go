package restapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/slackmgr/core/config"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestClientClosedRequest(t *testing.T) {
	t.Parallel()

	cancelled := func(t *testing.T) context.Context {
		t.Helper()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		return ctx
	}

	timedOut := func(t *testing.T) context.Context {
		t.Helper()

		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		t.Cleanup(cancel)

		return ctx
	}

	live := func(t *testing.T) context.Context {
		t.Helper()
		return t.Context()
	}

	tests := []struct {
		name string
		ctx  func(t *testing.T) context.Context
		err  error
		want bool
	}{
		{name: "cancelled request, canceled error", ctx: cancelled, err: context.Canceled, want: true},
		{name: "cancelled request, wrapped canceled error", ctx: cancelled, err: fmt.Errorf("failed to send: %w", context.Canceled), want: true},
		{name: "cancelled request, other error", ctx: cancelled, err: errors.New("queue down")},
		{name: "live request, canceled error", ctx: live, err: context.Canceled},
		{name: "timed out request, deadline exceeded error", ctx: timedOut, err: context.DeadlineExceeded},
		{name: "timed out request, canceled error", ctx: timedOut, err: context.Canceled},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequestWithContext(tt.ctx(t), http.MethodPost, "/alerts", nil)

			assert.Equal(t, tt.want, clientClosedRequest(c, tt.err))
		})
	}
}

// newClientClosedTestServer returns a test server with a capturing logger, recording metrics, an error report
// channel, and an engine with the JSON request log and all routes.
func newClientClosedTestServer(t *testing.T) (*Server, *mockFifoQueueProducer, *mockChannelInfoProvider, *capturingLogger, *recordingMetrics, *gin.Engine) {
	t.Helper()

	server, queue, channelInfo := newTestServer(t)
	server.cfg.ErrorReportChannelID = "C-errors"

	logger := newCapturingLogger()
	server.logger = logger

	metrics := newRecordingMetrics()
	server.metrics = metrics

	engine := gin.New()
	engine.Use(server.requestLogMiddleware(true))
	server.registerRoutes(engine)

	return server, queue, channelInfo, logger, metrics, engine
}

// postAlertsWithContext posts one alert to channel C123 with the given request context.
func postAlertsWithContext(t *testing.T, ctx context.Context, engine *gin.Engine) *httptest.ResponseRecorder {
	t.Helper()

	body, err := json.Marshal(map[string]any{"alerts": []types.Alert{{SlackChannelID: "C123", Header: "a"}}})
	require.NoError(t, err)

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/alerts", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	return w
}

// errorEntries returns the messages logged at error level.
func (l *capturingLogger) errorEntries() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	var msgs []string

	for _, e := range *l.entries {
		if e.level == "error" {
			msgs = append(msgs, e.msg)
		}
	}

	return msgs
}

func TestServer_HandleAlerts_ClientClosedRequest(t *testing.T) {
	t.Parallel()

	t.Run("client closes the connection while the alert is queued", func(t *testing.T) {
		t.Parallel()

		_, queue, channelInfo, logger, metrics, engine := newClientClosedTestServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{ChannelExists: true, ManagerIsInChannel: true}, nil)
		queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).
			Run(func(mock.Arguments) { cancel() }).
			Return(fmt.Errorf("failed to send SQS message: %w", context.Canceled))

		w := postAlertsWithContext(t, ctx, engine)

		assert.Equal(t, statusClientClosedRequest, w.Code)
		assert.Empty(t, logger.errorEntries())

		request := logger.find("Client closed request")
		require.NotNil(t, request)
		assert.Equal(t, "debug", request.level)
		assert.Equal(t, statusClientClosedRequest, request.fields["status"])
		assert.Equal(t, rejectReasonClientClosedRequest, request.fields["reason"])
		assert.Contains(t, request.fields["error"], "context canceled")

		assert.InDelta(t, 1.0, metrics.counter(alertsRejectedTotalMetric, rejectReasonClientClosedRequest), 0)
		assert.InDelta(t, 0.0, metrics.counter(alertsRejectedTotalMetric, rejectReasonQueueError), 0)

		// No client error report is queued.
		queue.AssertNumberOfCalls(t, "Send", 1)
	})

	t.Run("client closes the connection during the channel lookup", func(t *testing.T) {
		t.Parallel()

		_, queue, channelInfo, logger, metrics, engine := newClientClosedTestServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").
			Run(func(mock.Arguments) { cancel() }).
			Return(nil, &url.Error{Op: "Post", URL: "https://slack.com/api/conversations.info", Err: context.Canceled})

		w := postAlertsWithContext(t, ctx, engine)

		assert.Equal(t, statusClientClosedRequest, w.Code)
		assert.Empty(t, logger.errorEntries())
		assert.InDelta(t, 1.0, metrics.counter(alertsRejectedTotalMetric, rejectReasonClientClosedRequest), 0)
		assert.InDelta(t, 0.0, metrics.counter(alertsRejectedTotalMetric, rejectReasonChannelLookupFailed), 0)
		queue.AssertNotCalled(t, "Send", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	})

	t.Run("canceled error while the request is live is a server error", func(t *testing.T) {
		t.Parallel()

		_, queue, channelInfo, logger, metrics, engine := newClientClosedTestServer(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{ChannelExists: true, ManagerIsInChannel: true}, nil)
		queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(context.Canceled).Once()
		queue.On("Send", mock.Anything, "C-errors", mock.Anything, mock.Anything).Return(nil).Once()

		w := postAlertsWithContext(t, t.Context(), engine)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Equal(t, []string{"Failed to queue alert"}, logger.errorEntries())
		assert.InDelta(t, 1.0, metrics.counter(alertsRejectedTotalMetric, rejectReasonQueueError), 0)
		assert.InDelta(t, 0.0, metrics.counter(alertsRejectedTotalMetric, rejectReasonClientClosedRequest), 0)

		// The client error report is queued.
		queue.AssertExpectations(t)
	})
}

// cancellingAlertRateLimiter is an AlertRateLimiter that fails with the error of the request context, after calling
// cancel.
type cancellingAlertRateLimiter struct {
	cancel context.CancelFunc
}

func (l cancellingAlertRateLimiter) TakeAll(ctx context.Context, _ map[string]int, _ config.RateLimitConfig) (map[string]RateLimitResult, error) {
	l.cancel()
	return nil, ctx.Err()
}

func TestServer_CheckRateLimit_ClientClosedRequest(t *testing.T) {
	t.Parallel()

	t.Run("client closed the connection", func(t *testing.T) {
		t.Parallel()

		server, _, _, logger, metrics, _ := newClientClosedTestServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		server.WithAlertRateLimiter(cancellingAlertRateLimiter{cancel: cancel})

		results, ok := server.checkRateLimit(ctx, map[string]int{"C123": 1})

		assert.Nil(t, results)
		assert.False(t, ok)
		assert.Empty(t, logger.errorEntries())
		assert.InDelta(t, 0.0, metrics.counter(alertRateLimiterErrorsMetric), 0)

		entry := logger.find("Alert rate limit check cancelled, the client closed the connection")
		require.NotNil(t, entry)
		assert.Equal(t, "debug", entry.level)
	})

	t.Run("limiter failure", func(t *testing.T) {
		t.Parallel()

		server, _, _, logger, metrics, _ := newClientClosedTestServer(t)
		server.WithAlertRateLimiter(failingAlertRateLimiter{})

		_, ok := server.checkRateLimit(t.Context(), map[string]int{"C123": 1})

		assert.False(t, ok)
		assert.Len(t, logger.errorEntries(), 1)
		assert.InDelta(t, 1.0, metrics.counter(alertRateLimiterErrorsMetric), 0)
	})
}

func TestServer_Auth_ClientClosedRequest(t *testing.T) {
	t.Parallel()

	server, metrics := newAuthTestServer(t)
	logger := newCapturingLogger()
	server.logger = logger
	server.apiKeyAuth = false

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	server.WithAuthenticator(types.AuthenticatorFunc(func(r *http.Request) (*types.Principal, error) {
		cancel()
		return nil, fmt.Errorf("token introspection: %w", r.Context().Err())
	}))

	engine := gin.New()
	engine.Use(server.requestLogMiddleware(true))
	server.registerRoutes(engine)

	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/mappings", nil)
	req.Header.Set("Authorization", bearer("x"))

	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	assert.Equal(t, statusClientClosedRequest, w.Code)
	assert.Empty(t, logger.errorEntries())
	assert.InDelta(t, 1.0, metrics.counter(httpAuthRequestsMetric, authResultClientClosed), 0)
	assert.InDelta(t, 0.0, metrics.counter(httpAuthRequestsMetric, authResultError), 0)

	entry := logger.find("Client closed request")
	require.NotNil(t, entry)
	assert.Equal(t, "debug", entry.level)
	assert.Equal(t, authResultClientClosed, entry.fields["auth_result"])
}
