package restapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/slackmgr/types"
)

// Messages of the request log. Each request is logged once, by [Server.requestLogMiddleware], with a constant
// message that says what happened. The details (error, reason, status, path, client IP etc.) are fields.
const (
	requestLogCompleted     = "Request completed"
	requestLogRejected      = "Request rejected"
	requestLogFailed        = "Request failed"
	requestLogClientClosed  = "Client closed request"
	requestLogTimedOut      = "Request timed out"
	requestLogPanic         = "Panic recovered"
	requestLogAuthnFailed   = "Authentication failed"
	requestLogAuthzFailed   = "Authorization failed"
	requestLogQueueFailed   = "Failed to queue alert"
	requestLogBodyReadError = "Failed to read request body"
)

// requestLogFailureMessages maps the rejection reasons of server errors (5xx) to the message of the request log.
// Server errors without a reason, or with a reason not listed here, get requestLogFailed.
var requestLogFailureMessages = map[string]string{ //nolint:gochecknoglobals // Read-only map
	rejectReasonQueueError:              requestLogQueueFailed,
	rejectReasonChannelLookupFailed:     "Slack channel lookup failed",
	rejectReasonRecipientResolverFailed: "Recipient resolver failed",
	rejectReasonAuthorizationFailed:     "Channel authorization failed",
	rejectReasonEncryptionFailed:        "Alert encryption failed",
	rejectReasonInvalidBody:             requestLogBodyReadError,
}

// requestLogKey is the gin context key of the *requestLog of a request.
const requestLogKey = "slackmgr.request_log"

// requestLog holds what handlers and middleware know about a request, for the request log. The error itself is
// attached to the gin context with [gin.Context.Error], so that gin's own request logger shows it too.
type requestLog struct {
	// message overrides the message derived from the status and reason.
	message string
	// reason is the rejection reason of a failed request, if any.
	reason string
	// authResult is the result of a failed authentication or authorization.
	authResult string
	// principal is the ID of the principal of a request that failed authorization, which is not stored in the
	// gin context.
	principal string
	// stack is the stack trace of a recovered panic.
	stack string
	// clientClosed is set when writing the response failed because the client closed the connection.
	clientClosed bool
	// errorReportError is the error of a client error report that could not be queued.
	errorReportError string
}

// requestLogOf returns the *requestLog of the request, and adds an empty one if it has none.
func requestLogOf(c *gin.Context) *requestLog {
	if v, ok := c.Get(requestLogKey); ok {
		if rl, ok := v.(*requestLog); ok {
			return rl
		}
	}

	rl := &requestLog{}
	c.Set(requestLogKey, rl)

	return rl
}

// logLevel is the level of a request log line.
type logLevel int

const (
	logLevelDebug logLevel = iota
	logLevelInfo
	logLevelError
)

// requestLogMessage returns the message and level of the request log line of a request with the given status.
//
// Server errors are logged at error level, and all other requests at info level, except requests whose client
// closed the connection, which are logged at debug level.
func requestLogMessage(c *gin.Context, status int, rl *requestLog) (string, logLevel) {
	switch {
	case rl.clientClosed || status == statusClientClosedRequest:
		return requestLogClientClosed, logLevelDebug
	case errors.Is(c.Request.Context().Err(), context.DeadlineExceeded):
		return requestLogTimedOut, logLevelError
	case status >= http.StatusInternalServerError:
		if rl.message != "" {
			return rl.message, logLevelError
		}

		if msg, ok := requestLogFailureMessages[rl.reason]; ok {
			return msg, logLevelError
		}

		return requestLogFailed, logLevelError
	case status >= http.StatusBadRequest:
		return requestLogRejected, logLevelInfo
	default:
		return requestLogCompleted, logLevelInfo
	}
}

// requestLogMiddleware is a Gin middleware that logs each request once, when it is done, with a constant message
// (see [requestLogMessage]) and the details as fields: client IP, duration, method, path, status, and if known, the
// principal, error, rejection reason, auth result and panic stack.
//
// With logSuccess false, requests that completed (status below 400) are not logged. This is used with gin's own
// request logger, which logs every request to stdout, but not to the injected logger.
func (s *Server) requestLogMiddleware(logSuccess bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()

		c.Next()

		status := c.Writer.Status()
		rl := requestLogOf(c)
		msg, level := requestLogMessage(c, status, rl)

		if !logSuccess && msg == requestLogCompleted {
			return
		}

		path := c.Request.URL.Path
		if raw := c.Request.URL.RawQuery; raw != "" {
			path = path + "?" + raw
		}

		logger := s.logger.
			WithField("client_ip", c.ClientIP()).
			WithField("duration", time.Since(start)).
			WithField("method", c.Request.Method).
			WithField("path", path).
			WithField("status", status)

		logger = withRequestLogFields(logger, c, rl)

		switch level {
		case logLevelDebug:
			logger.Debug(msg)
		case logLevelInfo:
			logger.Info(msg)
		case logLevelError:
			logger.Error(msg)
		}
	}
}

// withRequestLogFields adds the optional fields of the request log to logger.
func withRequestLogFields(logger types.Logger, c *gin.Context, rl *requestLog) types.Logger {
	if len(c.Errors) > 0 {
		logger = logger.WithField("error", strings.Join(c.Errors.Errors(), "; "))
	}

	if rl.reason != "" {
		logger = logger.WithField("reason", rl.reason)
	}

	if rl.authResult != "" {
		logger = logger.WithField("auth_result", rl.authResult)
	}

	if principal := principalFromContext(c); principal != nil {
		logger = logger.WithField("principal", principal.ID)
	} else if rl.principal != "" {
		logger = logger.WithField("principal", rl.principal)
	}

	if rl.stack != "" {
		logger = logger.WithField("stack", rl.stack)
	}

	if rl.errorReportError != "" {
		logger = logger.WithField("error_report_error", rl.errorReportError)
	}

	return logger
}
