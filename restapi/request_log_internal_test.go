package restapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestRequestLogMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		status    int
		rl        requestLog
		timedOut  bool
		wantMsg   string
		wantLevel logLevel
	}{
		{name: "completed", status: http.StatusAccepted, wantMsg: requestLogCompleted, wantLevel: logLevelInfo},
		{name: "rejected", status: http.StatusBadRequest, rl: requestLog{reason: rejectReasonValidation}, wantMsg: requestLogRejected, wantLevel: logLevelInfo},
		{name: "rejected ignores the message override", status: http.StatusUnauthorized, rl: requestLog{message: requestLogAuthnFailed}, wantMsg: requestLogRejected, wantLevel: logLevelInfo},
		{name: "server error by reason", status: http.StatusInternalServerError, rl: requestLog{reason: rejectReasonQueueError}, wantMsg: requestLogQueueFailed, wantLevel: logLevelError},
		{name: "server error by channel lookup reason", status: http.StatusInternalServerError, rl: requestLog{reason: rejectReasonChannelLookupFailed}, wantMsg: "Slack channel lookup failed", wantLevel: logLevelError},
		{name: "server error with message override", status: http.StatusInternalServerError, rl: requestLog{message: requestLogPanic, reason: rejectReasonQueueError}, wantMsg: requestLogPanic, wantLevel: logLevelError},
		{name: "server error with unmapped reason", status: http.StatusInternalServerError, rl: requestLog{reason: rejectReasonValidation}, wantMsg: requestLogFailed, wantLevel: logLevelError},
		{name: "server error without reason", status: http.StatusInternalServerError, wantMsg: requestLogFailed, wantLevel: logLevelError},
		{name: "client closed request", status: statusClientClosedRequest, rl: requestLog{reason: rejectReasonClientClosedRequest}, wantMsg: requestLogClientClosed, wantLevel: logLevelDebug},
		{name: "broken pipe", status: http.StatusOK, rl: requestLog{clientClosed: true}, wantMsg: requestLogClientClosed, wantLevel: logLevelDebug},
		{name: "timed out", status: http.StatusServiceUnavailable, timedOut: true, wantMsg: requestLogTimedOut, wantLevel: logLevelError},
		{name: "unavailable without timeout", status: http.StatusServiceUnavailable, wantMsg: requestLogFailed, wantLevel: logLevelError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()

			if tt.timedOut {
				var cancel context.CancelFunc

				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
			}

			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/alerts", nil)

			msg, level := requestLogMessage(c, tt.status, &tt.rl)

			assert.Equal(t, tt.wantMsg, msg)
			assert.Equal(t, tt.wantLevel, level)
		})
	}
}

// newRequestLogTestEngine returns a test server with a capturing logger, and an engine with the request log and
// recovery middleware, and the given extra routes.
func newRequestLogTestEngine(t *testing.T, logSuccess bool, routes func(*gin.Engine)) (*capturingLogger, *gin.Engine) {
	t.Helper()

	server, _, _ := newTestServer(t)
	logger := newCapturingLogger()
	server.logger = logger

	engine := gin.New()
	engine.Use(server.requestLogMiddleware(logSuccess), server.recoveryMiddleware())
	routes(engine)

	return logger, engine
}

func serveGet(t *testing.T, engine *gin.Engine, path string) *httptest.ResponseRecorder {
	t.Helper()

	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))

	return w
}

func TestServer_RequestLogMiddleware(t *testing.T) {
	t.Parallel()

	t.Run("logs completed requests with their fields", func(t *testing.T) {
		t.Parallel()

		logger, engine := newRequestLogTestEngine(t, true, func(e *gin.Engine) {
			e.GET("/ok", func(c *gin.Context) { c.Status(http.StatusOK) })
		})

		serveGet(t, engine, "/ok?x=1")

		entries := logger.all()
		require.Len(t, entries, 1)
		assert.Equal(t, requestLogCompleted, entries[0].msg)
		assert.Equal(t, "info", entries[0].level)
		assert.Equal(t, "/ok?x=1", entries[0].fields["path"])
		assert.Equal(t, http.MethodGet, entries[0].fields["method"])
		assert.Equal(t, http.StatusOK, entries[0].fields["status"])
		assert.Contains(t, entries[0].fields, "client_ip")
		assert.Contains(t, entries[0].fields, "duration")
		assert.NotContains(t, entries[0].fields, "error")
		assert.NotContains(t, entries[0].fields, "reason")
	})

	t.Run("without logSuccess, logs only requests that did not complete", func(t *testing.T) {
		t.Parallel()

		logger, engine := newRequestLogTestEngine(t, false, func(e *gin.Engine) {
			e.GET("/ok", func(c *gin.Context) { c.Status(http.StatusOK) })
			e.GET("/fail", func(c *gin.Context) { c.Status(http.StatusInternalServerError) })
		})

		serveGet(t, engine, "/ok")
		assert.Empty(t, logger.all())

		serveGet(t, engine, "/fail")
		assert.Equal(t, []string{requestLogFailed}, logger.errorEntries())
	})

	t.Run("logs a panic once, with the error and stack", func(t *testing.T) {
		t.Parallel()

		logger, engine := newRequestLogTestEngine(t, true, func(e *gin.Engine) {
			e.GET("/panic", func(*gin.Context) { panic("boom") })
		})

		w := serveGet(t, engine, "/panic")
		require.Equal(t, http.StatusInternalServerError, w.Code)

		entries := logger.all()
		require.Len(t, entries, 1)
		assert.Equal(t, requestLogPanic, entries[0].msg)
		assert.Equal(t, "error", entries[0].level)
		assert.Equal(t, "boom", entries[0].fields["error"])
		assert.NotEmpty(t, entries[0].fields["stack"])
	})

	t.Run("logs a broken pipe at debug level", func(t *testing.T) {
		t.Parallel()

		logger, engine := newRequestLogTestEngine(t, true, func(e *gin.Engine) {
			e.GET("/pipe", func(*gin.Context) {
				panic(&net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", syscall.EPIPE)})
			})
		})

		serveGet(t, engine, "/pipe")

		assert.Empty(t, logger.all())

		entry := logger.find(requestLogClientClosed)
		require.NotNil(t, entry)
		assert.Equal(t, "debug", entry.level)
		assert.Contains(t, entry.fields["error"], "broken pipe")
		assert.NotContains(t, entry.fields, "stack")
	})

	t.Run("logs a timed out request", func(t *testing.T) {
		t.Parallel()

		logger, engine := newRequestLogTestEngine(t, true, func(e *gin.Engine) {
			e.GET("/slow", func(c *gin.Context) {
				ctx, cancel := context.WithDeadline(c.Request.Context(), time.Now().Add(-time.Second))
				defer cancel()

				c.Request = c.Request.WithContext(ctx)
				c.JSON(http.StatusServiceUnavailable, errorResponse{Error: "Request timeout"})
			})
		})

		serveGet(t, engine, "/slow")

		assert.Equal(t, []string{requestLogTimedOut}, logger.errorEntries())
	})
}

func TestServer_HandleAlerts_RequestLog(t *testing.T) {
	t.Parallel()

	t.Run("queue outage logs one error, with the failed error report", func(t *testing.T) {
		t.Parallel()

		_, queue, channelInfo, logger, _, engine := newClientClosedTestServer(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{ChannelExists: true, ManagerIsInChannel: true}, nil)
		queue.On("Send", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(errors.New("queue down"))

		w := postAlertsWithContext(t, t.Context(), engine)
		require.Equal(t, http.StatusInternalServerError, w.Code)

		entries := logger.all()
		require.Len(t, entries, 1)
		assert.Equal(t, requestLogQueueFailed, entries[0].msg)
		assert.Equal(t, "error", entries[0].level)
		assert.Equal(t, "failed to send message to queue: queue down", entries[0].fields["error"])
		assert.Equal(t, rejectReasonQueueError, entries[0].fields["reason"])
		assert.Equal(t, "failed to send message to queue: queue down", entries[0].fields["error_report_error"])
		assert.Equal(t, "/alerts", entries[0].fields["path"])
	})

	t.Run("rejected request logs one info line with the reason", func(t *testing.T) {
		t.Parallel()

		_, queue, channelInfo, logger, _, engine := newClientClosedTestServer(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{ChannelExists: false}, nil)
		queue.On("Send", mock.Anything, "C-errors", mock.Anything, mock.Anything).Return(nil)

		w := postAlertsWithContext(t, t.Context(), engine)
		require.Equal(t, http.StatusBadRequest, w.Code)

		entries := logger.all()
		require.Len(t, entries, 1)
		assert.Equal(t, requestLogRejected, entries[0].msg)
		assert.Equal(t, "info", entries[0].level)
		assert.Equal(t, rejectReasonChannelNotFound, entries[0].fields["reason"])
		assert.Contains(t, entries[0].fields["error"], "unable to find channel C123")
	})
}

func TestServer_NewEngine_TextLogs(t *testing.T) {
	t.Parallel()

	server, _, _ := newTestServer(t)
	server.cfg.LogJSON = false

	logger := newCapturingLogger()
	server.logger = logger

	engine := newTestEngine(server)

	serveGet(t, engine, "/ping")
	assert.Empty(t, logger.all(), "gin's logger logs completed requests")

	serveGet(t, engine, "/ping?status=500")
	assert.Equal(t, []string{requestLogFailed}, logger.errorEntries())
}
