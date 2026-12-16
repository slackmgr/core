package restapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	cachestore "github.com/eko/gocache/lib/v4/store"
	gocache_store "github.com/eko/gocache/store/go_cache/v4"
	"github.com/gin-contrib/timeout"
	"github.com/gin-gonic/gin"
	gocache "github.com/patrickmn/go-cache"
	"github.com/slack-go/slack"
	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/insights"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
	"golang.org/x/sync/errgroup"
)

const (
	httpRequestMetric            = "http_server_request_duration_seconds"
	httpInFlightMetric           = "http_server_requests_in_flight"
	httpAlertsRateLimitedMetric  = "http_alerts_rate_limited_total"
	alertRateLimiterErrorsMetric = "http_alert_rate_limiter_errors_total"
)

const (
	handlerTimeout     = 30 * time.Second
	readHeaderTimeout  = 5 * time.Second
	timeoutBuffer      = time.Second // wiggle room added to HTTP server timeouts
	idleTimeout        = 60 * time.Second
	maxRetryAfterDelay = 24 * time.Hour // Retry-After when the requested tokens can never be available
)

// FifoQueueConsumer is the read side of a FIFO queue. It is used by the [Server] to
// consume raw alert items delivered outside of the HTTP API (e.g. via a secondary
// SQS or Redis Streams queue registered with [Server.WithRawAlertConsumer]).
type FifoQueueConsumer interface {
	Receive(ctx context.Context, sinkCh chan<- *types.FifoQueueItem) error
}

// FifoQueueProducer is the write side of a FIFO queue. The [Server] uses it to
// dispatch processed alerts to the Manager for issue lifecycle handling.
type FifoQueueProducer interface {
	Send(ctx context.Context, slackChannelID, dedupID, body string) error
}

// SlackClient is the Slack API subset required by the [Server] for channel
// validation (membership checks, user counts), for listing managed channels, and for
// routing alerts to single users (see [Server.WithRecipientResolver]), and for translating email mentions to user
// mentions and user group handles to user group mentions.
type SlackClient interface {
	GetChannelInfo(ctx context.Context, channelID string) (*slack.Channel, error)
	GetUserIDsInChannel(ctx context.Context, channelID string) (map[string]struct{}, error)
	BotIsInChannel(ctx context.Context, channelID string) (bool, error)
	ListBotChannels(ctx context.Context) ([]*internal.ChannelSummary, error)
	LookupUserIDByEmail(ctx context.Context, email string) (string, error)
	LookupUserIDByEmailNoWait(ctx context.Context, email string) (string, error)
	ListUserGroupHandlesNoWait(ctx context.Context) (map[string]string, error)
	OpenDirectMessage(ctx context.Context, userID string) (string, error)
}

// Server is the Slack Manager REST API server. It accepts alerts from external
// monitoring systems, applies per-channel token-bucket rate limiting, and enqueues
// them for the Manager to process into Slack issues.
//
// Create a Server with [New] and start it with [Server.Run]. API settings can be
// updated at runtime via [Server.UpdateSettings] without restarting the service.
type Server struct {
	rawAlertConsumers   []FifoQueueConsumer
	alertQueue          FifoQueueProducer
	alertRateLimiter    AlertRateLimiter
	rateLimitLevels     *rateLimitLevels
	cacheStore          cachestore.StoreInterface
	slackClient         SlackClient
	channelInfoProvider ChannelInfoProvider
	logger              types.Logger
	metrics             types.Metrics
	apiSettings         atomic.Pointer[config.APISettings] // swapped atomically by UpdateSettings while handlers read it
	cfg                 *config.APIConfig
	defaultPretty       bool
	hooks               Hooks
	insightsSink        types.InsightsSink
	insights            *insights.Recorder
	apiKeyAuth          bool
	authenticator       types.Authenticator
	authorizer          types.Authorizer
	recipientResolver   types.RecipientResolver
}

// New creates a [Server] with the three required dependencies.
//
// Optional dependencies can be configured via method chaining before calling [Server.Run]:
//   - [Server.WithCacheStore] — sets the cache store (defaults to in-process go-cache, unsuitable for multi-instance)
//   - [Server.WithMetrics] — sets the metrics implementation (defaults to no-op)
//   - [Server.WithAlertRateLimiter] — sets the per-channel alert rate limiter (defaults to in-process, per instance)
//   - [Server.WithSettings] — sets the initial API settings (defaults to zero-value)
//   - [Server.WithAPIKeyAuth], [Server.WithAuthenticator], [Server.WithAuthorizer] — enable authentication and
//     authorization (defaults to none: all endpoints are open)
//   - [Server.WithRecipientResolver] — enables routing of alerts to single Slack users (defaults to none)
func New(alertQueue FifoQueueProducer, logger types.Logger, cfg *config.APIConfig) *Server {
	logger = internal.NewUniqueFieldsLogger(logger)

	s := &Server{
		alertQueue:       alertQueue,
		alertRateLimiter: NewLocalAlertRateLimiter(),
		rateLimitLevels:  newRateLimitLevels(),
		logger:           logger,
		metrics:          &types.NoopMetrics{},
		cfg:              cfg,
	}

	s.apiSettings.Store(&config.APISettings{})

	return s
}

// WithRawAlertConsumer registers a [FifoQueueConsumer] that reads alerts outside of
// the HTTP API (e.g. from SQS or Redis Streams). The consumer is started by [Server.Run]
// in a dedicated goroutine.
//
// Multiple raw alert consumers can be added.
//
// The server can receive alerts from both the main rest API and the raw alert consumers simultaneously.
//
// The queue item body must be a single JSON-serialized types.Alert. Prometheus webhooks are not supported here.
func (s *Server) WithRawAlertConsumer(consumer FifoQueueConsumer) *Server {
	s.rawAlertConsumers = append(s.rawAlertConsumers, consumer)
	return s
}

// WithCacheStore sets the cache store. If not called, [Server.Run] defaults to an
// in-process go-cache instance (unsuitable for multi-instance deployments that
// require shared channel-info caching). Passing nil is a no-op.
func (s *Server) WithCacheStore(cacheStore cachestore.StoreInterface) *Server {
	if cacheStore == nil {
		return s
	}
	s.cacheStore = cacheStore
	return s
}

// WithAlertRateLimiter sets the per-channel alert rate limiter. If not called, a
// [LocalAlertRateLimiter] is used, which limits each API instance separately. Use a
// [RedisAlertRateLimiter] to make APIConfig.RateLimitPerAlertChannel the total cap per
// channel across all API instances. Passing nil is a no-op.
//
// If the rate limiter returns an error, the alerts are allowed (fail open), the error is
// logged, and the http_alert_rate_limiter_errors_total metric is incremented.
func (s *Server) WithAlertRateLimiter(limiter AlertRateLimiter) *Server {
	if limiter == nil {
		return s
	}
	s.alertRateLimiter = limiter
	return s
}

// WithMetrics sets the metrics implementation. If not called, a no-op
// implementation is used. Passing nil is a no-op.
func (s *Server) WithMetrics(metrics types.Metrics) *Server {
	if metrics == nil {
		return s
	}
	s.metrics = metrics
	return s
}

// WithSettings sets the initial API settings. If not called, zero-value settings
// are used. The settings are copied and validated by [Server.Run]. For runtime updates after [Server.Run] is
// started, use [Server.UpdateSettings] instead. Passing nil is a no-op.
func (s *Server) WithSettings(settings *config.APISettings) *Server {
	if settings == nil {
		return s
	}
	s.apiSettings.Store(settings)
	return s
}

// WithInsightsSink sets a sink for alert intake insights events (queued, filtered and rejected alerts).
// If not called, the server records no insights events. Recording can be disabled with APIConfig.Insights.Disabled.
// Passing nil is a no-op.
//
// Insights recording never blocks or slows down request handling; see the insights package for details.
func (s *Server) WithInsightsSink(sink types.InsightsSink) *Server {
	if sink == nil {
		return s
	}
	s.insightsSink = sink
	return s
}

// WithHooks registers optional lifecycle callbacks for startup, readiness, and
// shutdown probe support. See [Hooks] for the available hooks and when
// they fire.
func (s *Server) WithHooks(hooks Hooks) *Server {
	s.hooks = hooks
	return s
}

// Run starts the HTTP server and handles incoming requests. It also initializes the Slack API client and the channel info syncer.
// If raw alert consumers are set, it will start dedicated consumers for those queues.
//
// This method blocks until the context is cancelled, or a server error occurs.
func (s *Server) Run(ctx context.Context) error {
	s.logger.Info("API server started")
	defer s.logger.Infof("API server exited")

	if s.alertQueue == nil {
		return errors.New("alert queue cannot be nil")
	}

	if s.cfg == nil {
		return errors.New("manager configuration cannot be nil")
	}

	if err := s.cfg.Validate(); err != nil {
		return fmt.Errorf("failed to validate manager configuration: %w", err)
	}

	if s.cfg.EncryptionKey == "" {
		s.logger.Error("No encryption key configured. The server will start, but alerts with webhook payloads will be rejected with HTTP 400.")
	}

	settings, err := s.initSettings(s.apiSettings.Load())
	if err != nil {
		return fmt.Errorf("failed to initialize API settings: %w", err)
	}

	s.apiSettings.Store(settings)

	if s.cacheStore == nil {
		gocacheClient := gocache.New(5*time.Minute, time.Minute)
		s.cacheStore = gocache_store.NewGoCache(gocacheClient)
	}

	// Wrap the metrics implementation with the configured prefix so all internal metric
	// names are automatically namespaced (e.g. "slackmgr_http_server_request_duration_seconds").
	s.metrics = internal.NewPrefixedMetrics(s.metrics, s.cfg.MetricsPrefix)

	// The insights recorder has its own lifecycle, so it can never fail or block the server.
	insightsCfg := s.cfg.Insights
	if insightsCfg == nil {
		insightsCfg = config.NewDefaultInsightsConfig()
	}

	if !insightsCfg.Disabled {
		s.insights = insights.NewRecorder(s.insightsSink, s.logger, s.metrics,
			insights.WithBufferSize(insightsCfg.BufferSize),
			insights.WithBatchSize(insightsCfg.BatchSize),
			insights.WithFlushInterval(time.Duration(insightsCfg.FlushIntervalMs)*time.Millisecond),
			insights.WithWriteTimeout(time.Duration(insightsCfg.WriteTimeoutMs)*time.Millisecond),
		)
	}

	s.insights.Start() //nolint:contextcheck // The recorder has its own lifecycle, independent of the Run context.

	defer s.insights.Shutdown(time.Duration(insightsCfg.ShutdownFlushTimeoutMs) * time.Millisecond) //nolint:contextcheck // Flushes with its own hard deadline.

	// Initialize Slack API client if not already set
	if s.slackClient == nil {
		slackAPI := internal.NewSlackAPIClient(s.cacheStore, s.cfg.CacheKeyPrefix, s.logger, s.metrics, s.cfg.SlackClient)

		if _, err := slackAPI.Connect(ctx); err != nil {
			return fmt.Errorf("failed to connect to Slack API: %w", err)
		}

		s.slackClient = slackAPI
	}

	// Initialize channel info provider if not already set
	if s.channelInfoProvider == nil {
		channelInfoSyncer := newChannelInfoSyncer(s.slackClient, s.cfg.ChannelInfoRefreshInterval(), s.logger)

		if err := channelInfoSyncer.Init(ctx); err != nil {
			return fmt.Errorf("failed to initialize channel info manager: %w", err)
		}

		s.channelInfoProvider = channelInfoSyncer
	}

	if s.hooks.OnStartup != nil {
		s.hooks.OnStartup()
	}

	if s.hooks.OnShutdown != nil {
		defer s.hooks.OnShutdown()
	}

	// Register HTTP server metrics.
	metricsLabels := []string{"path", "method", "status"}
	s.metrics.RegisterHistogram(httpRequestMetric, "Duration of incoming HTTP server requests in seconds",
		[]float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}, metricsLabels...)
	s.metrics.RegisterGauge(httpInFlightMetric, "Number of HTTP requests currently being processed")
	s.metrics.GaugeSet(httpInFlightMetric, 0)
	s.metrics.RegisterCounter(httpAlertsRateLimitedMetric, "Total alert requests rejected by the per-channel rate limiter", "channel")
	s.metrics.RegisterCounter(alertRateLimiterErrorsMetric, "Total alert rate limit checks that failed (e.g. Redis unavailable). The alerts are allowed (fail open)")
	s.metrics.CounterAdd(alertRateLimiterErrorsMetric, 0)
	s.registerAlertIntakeMetrics()
	s.registerAuthMetrics()
	s.registerRecipientMetrics()
	s.registerEmailMentionMetrics()
	s.registerGroupMentionMetrics()
	s.logAuthState()

	engine := s.newEngine() //nolint:contextcheck // Request handlers (including the auth middleware) use the request context.

	// Calculate timeouts for the HTTP server and handler middleware.
	readTimeout := readHeaderTimeout + handlerTimeout + timeoutBuffer
	writeTimeout := handlerTimeout + timeoutBuffer

	srv := &http.Server{
		Addr:              ":" + s.cfg.RestPort,
		Handler:           engine,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
	}

	s.logger.
		WithField("read_header_timeout", fmt.Sprintf("%v", readHeaderTimeout)).
		WithField("read_timeout", fmt.Sprintf("%v", readTimeout)).
		WithField("handler_timeout", fmt.Sprintf("%v", handlerTimeout)).
		WithField("write_timeout", fmt.Sprintf("%v", writeTimeout)).
		WithField("idle_timeout", fmt.Sprintf("%v", idleTimeout)).
		WithField("port", s.cfg.RestPort).
		Info("Starting API listener")

	errg, ctx := errgroup.WithContext(ctx)

	// Start each alert consumer, if any.
	for _, consumer := range s.rawAlertConsumers {
		errg.Go(func() error {
			return s.runRawAlertConsumer(ctx, consumer)
		})
	}

	// Record the per-minute rate limit levels of the channels, if insights are enabled.
	if s.insights.Enabled() {
		errg.Go(func() error {
			s.rateLimitLevels.run(ctx, s.recordInsights)
			return nil
		})
	}

	// Start the channel info syncer, if applicable.
	if syncer, ok := s.channelInfoProvider.(*channelInfoSyncer); ok {
		errg.Go(func() error {
			return syncer.Run(ctx)
		})
	}

	readyCh := make(chan struct{})

	errg.Go(func() error {
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", srv.Addr)
		if err != nil {
			return err
		}

		close(readyCh)

		// ErrServerClosed is the expected return value when the shutdown goroutine
		// calls srv.Shutdown() after ctx is cancelled. Treat it as a clean exit.
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			return err
		}

		return nil
	})

	errg.Go(func() error {
		select {
		case <-readyCh:
			if s.hooks.OnReady != nil {
				s.hooks.OnReady()
			}
		case <-ctx.Done():
			// Shutdown before port was bound; skip OnReady.
		}

		<-ctx.Done()

		if s.hooks.OnNotReady != nil {
			s.hooks.OnNotReady()
		}

		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Duration(s.cfg.ShutdownTimeoutMs)*time.Millisecond)
		defer cancel()

		if err := srv.Shutdown(shutdownCtx); err != nil { //nolint:contextcheck // ctx is already cancelled here; a fresh context is required for the shutdown deadline.
			s.logger.Errorf("Failed to shut down http server: %s", err)
		}

		return ctx.Err()
	})

	err = errg.Wait()

	// The HTTP server has shut down: record the rate limit levels of the current minute, before the deferred
	// shutdown of the insights recorder flushes its buffer.
	s.recordInsights(s.rateLimitLevels.flush(true)...)

	return err
}

// UpdateSettings hot-reloads API settings without restarting. It is safe to call
// concurrently with request handling. The new settings are validated before being applied; if validation fails the existing settings remain
// active and an error is returned. Passing nil replaces the current settings with
// zero-value defaults.
//
// The server uses a copy of the settings, so later changes to the passed struct have no effect until it is
// passed to UpdateSettings again. Passing the same struct again after changing it (e.g. to rotate an API key)
// applies the changes.
func (s *Server) UpdateSettings(settings *config.APISettings) error {
	settings, err := s.initSettings(settings)
	if err != nil {
		return fmt.Errorf("failed to initialize updated API settings (the existing settings will continue to be used): %w", err)
	}

	s.apiSettings.Store(settings)

	s.logger.Infof("API settings updated")
	s.logAPIKeyState()

	return nil
}

// newEngine returns the Gin engine with the global middleware (metrics, logging, recovery and the handler
// timeout) and all routes, as served by [Server.Run].
func (s *Server) newEngine() *gin.Engine {
	// Set release mode to mute a few annoying startup logs.
	// The actual runtime mode is set below, depending on config.
	gin.SetMode(gin.ReleaseMode)

	// Create a blank Gin engine, without any middleware.
	engine := gin.New()

	// Add global metrics middleware.
	engine.Use(s.metricsMiddleware())

	// Add logging middleware. Custom JSON if configured, otherwise the default stdout logger.
	if s.cfg.LogJSON {
		engine.Use(s.jsonLogMiddleware()) // Custom JSON logger

		gin.DebugPrintFunc = func(format string, args ...any) {
			s.logger.Debugf("gin: "+format, args...)
		}

		gin.DebugPrintRouteFunc = func(httpMethod, absolutePath, handlerName string, nuHandlers int) {
			s.logger.Debugf("gin: %s %s --> %s (%d handlers)", httpMethod, absolutePath, handlerName, nuHandlers)
		}
	} else {
		engine.Use(gin.Logger()) // Default logger
	}

	// Add recovery middleware to recover from any panics and write a 500 if there was one.
	// We add this *after* the metrics and logging middleware, so that calls that trigger a panic are still logged and measured.
	// We just need to make sure that the metrics and logging middleware don't themselves panic...
	engine.Use(s.recoveryMiddleware())

	// Set runtime mode and default pretty printing based on verbose config.
	if s.cfg.Verbose {
		gin.SetMode(gin.DebugMode)
		s.defaultPretty = true
	} else {
		gin.SetMode(gin.ReleaseMode)
		s.defaultPretty = false
	}

	// Apply timeout middleware globally.
	// This MUST be added before routes are registered, otherwise it won't apply to them.
	engine.Use(timeoutMiddleware())

	s.registerRoutes(engine)

	return engine
}

// initSettings returns an initialized and validated copy of the settings (zero-value settings if nil). The copy
// isolates the running server from later changes to the passed struct, and makes sure that every update is
// initialized from scratch, even if the passed struct was initialized before.
func (s *Server) initSettings(settings *config.APISettings) (*config.APISettings, error) {
	if settings == nil {
		settings = &config.APISettings{}
	}

	clone, err := settings.Clone()
	if err != nil {
		return nil, err
	}

	if err := clone.InitAndValidate(s.logger); err != nil {
		return nil, err
	}

	return clone, nil
}

// registerRoutes registers all HTTP routes on the engine. All routes except GET /ping, GET /openapi.yaml and
// GET / require a scope, which is checked when authentication is enabled (see [Server.WithAPIKeyAuth]). GET / is
// only registered when [config.APIConfig.RootRedirectURL] is set.
func (s *Server) registerRoutes(engine *gin.Engine) {
	authenticator := s.effectiveAuthenticator()
	authorizer := s.effectiveAuthorizer()

	alertsWrite := engine.Group("", s.authMiddleware(types.ScopeAlertsWrite, authenticator, authorizer))
	alertsTest := engine.Group("", s.authMiddleware(types.ScopeAlertsTest, authenticator, authorizer))
	configRead := engine.Group("", s.authMiddleware(types.ScopeConfigRead, authenticator, authorizer))

	// We support both /alert and /alerts endpoints for backwards compatibility.
	// Input is either a single alert (types.Alert), or an array of alerts.
	alertsWrite.POST("/alert", s.handleAlerts)
	alertsWrite.POST("/alert/:slackChannelId", s.handleAlerts)
	alertsWrite.POST("/alerts", s.handleAlerts)
	alertsWrite.POST("/alerts/:slackChannelId", s.handleAlerts)

	// Deprecated aliases, kept for compatibility with legacy clients.
	alertsWrite.POST("/slackalert", s.handleAlerts)
	alertsWrite.POST("/slackalert/:slackChannelId", s.handleAlerts)
	alertsWrite.POST("/slackalerts", s.handleAlerts)
	alertsWrite.POST("/slackalerts/:slackChannelId", s.handleAlerts)

	// Webhooks from Prometheus alert manager.
	// The alert format is defined in PrometheusWebhook.
	alertsWrite.POST("/prometheus-alert", s.handlePrometheusWebhook)
	alertsWrite.POST("/prometheus-alert/:slackChannelId", s.handlePrometheusWebhook)

	// Test endpoint for alerts, which writes the input body as an info log message.
	alertsTest.POST("/alerts-test", s.handleAlertsTest)
	alertsTest.POST("/alerts-test/:slackChannelId", s.handleAlertsTest)

	// Routing rules, and the rule that matches a route key
	configRead.GET("/mappings", s.handleMappings)
	configRead.GET("/mappings/match", s.handleMappingsMatch)

	// List channels managed by Slack Manager
	configRead.GET("/channels", s.handleChannels)

	// Ping (public)
	engine.GET("/ping", s.ping)

	// OpenAPI specification of this API (see openapi.yaml) (public)
	engine.GET("/openapi.yaml", s.handleOpenAPISpec)

	// Redirect to the configured URL, e.g. a web UI on the same host (public, opt-in)
	if s.cfg.RootRedirectURL != "" {
		engine.GET("/", s.handleRootRedirect)
	}

	// Unknown paths and methods get an explicit JSON error. Without these handlers, the global timeout
	// middleware turned Gin's default 404 into an empty HTTP 200, so a client sending to a wrong URL saw
	// success.
	engine.HandleMethodNotAllowed = true
	engine.NoRoute(handleNoRoute)
	engine.NoMethod(handleNoMethod)
}

// handleNoRoute answers requests for unknown paths with HTTP 404.
func handleNoRoute(c *gin.Context) {
	c.JSON(http.StatusNotFound, errorResponse{Error: "Not found"})
}

// handleNoMethod answers requests with a method that the path does not support with HTTP 405. Gin sets the
// Allow header.
func handleNoMethod(c *gin.Context) {
	c.JSON(http.StatusMethodNotAllowed, errorResponse{Error: "Method not allowed"})
}

// handleRootRedirect redirects to [config.APIConfig.RootRedirectURL], with HTTP 302 so that browsers do not
// cache the target.
func (s *Server) handleRootRedirect(c *gin.Context) {
	c.Redirect(http.StatusFound, s.cfg.RootRedirectURL)
}

// setChannelInfoProvider allows tests to inject a mock ChannelInfoProvider.
// This setter is intended for testing only and should not be used in production code.
func (s *Server) setChannelInfoProvider(provider ChannelInfoProvider) {
	s.channelInfoProvider = provider
}

// runRawAlertConsumer starts consuming alerts from the given FIFO queue consumer.
// Each alert is expected to be a JSON-serialized types.Alert.
//
// Retryable processing errors result in the message being nacked, thus allowing re-processing later.
// Non-retryable processing errors result in the message being acked, thus avoiding re-processing.
//
// This method blocks until the context is cancelled, i.e. the consumer.Receive() method exits.
func (s *Server) runRawAlertConsumer(ctx context.Context, consumer FifoQueueConsumer) error {
	s.logger.Info("Starting raw alert consumer")
	defer s.logger.Info("Raw alert consumer exited")

	queueCh := make(chan *types.FifoQueueItem, 100)

	errg, ctx := errgroup.WithContext(ctx)

	errg.Go(func() error {
		return consumer.Receive(ctx, queueCh)
	})

	errg.Go(func() error {
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case item, ok := <-queueCh:
				if !ok {
					return nil
				}

				logger := s.logger.WithField("message_id", item.MessageID).WithField("channel_id", item.SlackChannelID)
				logger.Debug("Alert received")

				var alert *types.Alert

				// Unmarshal the alert from the queue item body.
				// If the alert is invalid, we *ack* the message to avoid re-processing it.
				if err := json.Unmarshal([]byte(item.Body), &alert); err != nil {
					logger.Errorf("Failed to json unmarshal queued alert: %s", err)
					s.rejectAlerts(rejectReasonInvalidBody)

					if item.Ack != nil {
						item.Ack()
						logger.Debug("Alert acked")
					}

					continue
				}

				// Process the alert.
				// If processing fails with a retryable error, we *nack* the message, thus allowing it to be re-processed later.
				if err := s.processQueuedAlert(ctx, alert); err != nil {
					logger.Errorf("Failed to process queued alert: %s", err)

					var pErr *processingError

					if errors.As(err, &pErr) && pErr.IsRetryable() {
						if item.Nack != nil {
							item.Nack()
							logger.Debug("Alert nacked")
						}

						continue
					}

					s.rejectAlerts(rejectReasonOf(err, rejectReasonValidation), alert)
				}

				// At this point, the alert has been processed successfully OR it failed with a non-retryable error.
				// In both cases, we ack the message to avoid re-processing it.
				if item.Ack != nil {
					item.Ack()
					logger.Debug("Alert acked")
				}
			}
		}
	})

	return errg.Wait()
}

// writeErrorResponse logs a failed request and writes the error response. Server errors (5xx) are logged at error
// level, and all errors except rate limiting (429) are reported to the error report channel, if one is configured.
//
// A request that failed because the client closed the connection (see [clientClosedRequest]) is not a server error:
// it gets the status 499, is logged at debug level, and is not reported, whatever statusCode is.
func (s *Server) writeErrorResponse(c *gin.Context, err error, statusCode int, alert *types.Alert) {
	if clientClosedRequest(c, err) {
		s.logger.WithField("error", err.Error()).Debug("Request failed, the client closed the connection")
		c.JSON(statusClientClosedRequest, errorResponse{Error: "Client closed request"})

		return
	}

	errorMsg := err.Error()

	if statusCode < 500 {
		s.logger.WithField("error", err.Error()).Info("Request failed")
	} else {
		s.logger.WithField("error", err.Error()).Error("Request failed")
		errorMsg = "Internal server error"
	}

	if len(errorMsg) > 1 {
		errorMsg = strings.ToUpper(string(errorMsg[0])) + errorMsg[1:]
	}

	c.JSON(statusCode, errorResponse{Error: errorMsg})

	// Rate limit rejections (429) are expected under load and too noisy for the error report channel.
	if s.cfg.ErrorReportChannelID != "" && statusCode != http.StatusTooManyRequests {
		targetChannel := debugGetAlertChannelOrRouteKey(c, alert)
		debugFields := debugGetAlertFields(alert)

		alert := s.createClientErrorAlert(err, statusCode, debugFields, targetChannel)

		if err := s.queueAlert(c.Request.Context(), alert); err != nil {
			s.logger.Errorf("Failed to queue client error alert: %s", err)
		}
	}
}

// ClientErrorReportClient is the client ([types.Alert.Client]) of alerts that report client errors to the error
// report channel ([config.APIConfig.ErrorReportChannelID]). Without it, such alerts would be recorded in insights with
// the client [types.UnknownClient], since they have no username.
const ClientErrorReportClient = "slackmgr-api"

// createClientErrorAlert creates an alert for reporting client errors to the configured Slack error report channel.
// This is an optional debug feature, used by Slack Manager admins to track client errors that may indicate misconfiguration or integration issues.
func (s *Server) createClientErrorAlert(err error, statusCode int, debugFields map[string]string, targetChannel string) *types.Alert {
	severity := types.AlertWarning

	if statusCode >= 500 {
		severity = types.AlertError
	}

	targetChannel = sanitizeErrorReportCode(targetChannel, maxErrorReportTargetLength)

	if targetChannel == "" {
		targetChannel = NA
	}

	alert := types.NewAlert(severity)

	alert.CorrelationID = fmt.Sprintf("__client_error_%s_%s", targetChannel, internal.Hash(err.Error()))
	alert.Header = fmt.Sprintf(":status: Client error %d", statusCode)
	alert.FallbackText = fmt.Sprintf("Client error %d", statusCode)
	alert.SlackChannelID = s.cfg.ErrorReportChannelID
	alert.Client = ClientErrorReportClient
	alert.IssueFollowUpEnabled = true
	alert.AutoResolveSeconds = 3600
	alert.ArchivingDelaySeconds = 24 * 3600

	alert.Text = fmt.Sprintf("*Target*: `%s`\n*Error*: `%s`", targetChannel, escapeErrorReportCode(err.Error(), maxErrorReportErrorLength))

	for k, v := range debugFields {
		v = strings.ReplaceAll(v, "`", "")
		v = strings.ReplaceAll(v, "*", "")
		v = strings.ReplaceAll(v, "~", "")
		v = strings.ReplaceAll(v, "_", "")
		v = strings.ReplaceAll(v, ":status:", "")
		v = strings.ReplaceAll(v, "<", "")
		v = strings.ReplaceAll(v, ">", "")
		v = strings.ReplaceAll(v, "\n", " ")
		v = strings.TrimSpace(v)

		if len(v) > 100 {
			v = v[:97] + "..."
		}

		alert.Text += fmt.Sprintf("\n*%s*: `%s`", k, v)
	}

	return alert
}

// Maximum lengths of the target and the error in client error alerts (see createClientErrorAlert).
const (
	maxErrorReportTargetLength = 200
	maxErrorReportErrorLength  = 1000
)

// sanitizeErrorReportCode prepares a value that may hold client input (a target channel or route key) for an
// inline code span in a client error alert: it removes backticks (which would end the code span), angle brackets
// (Slack mentions and links), the :status: placeholder and newlines, and truncates the value to maxLen bytes.
func sanitizeErrorReportCode(v string, maxLen int) string {
	return truncateErrorReportCode(errorReportCodeCleaner.Replace(strings.NewReplacer("<", "", ">", "").Replace(v)), maxLen)
}

// escapeErrorReportCode prepares an error message, which may hold client input, for an inline code span in a client
// error alert. Unlike [sanitizeErrorReportCode], it keeps angle brackets (as in "expected value >=30"), escaping
// them as Slack mrkdwn entities, so that they show as typed but cannot form Slack mentions or links. The value is
// truncated to maxLen bytes before escaping, so that no entity is cut.
func escapeErrorReportCode(v string, maxLen int) string {
	return mrkdwnEntityEscaper.Replace(truncateErrorReportCode(errorReportCodeCleaner.Replace(v), maxLen))
}

// errorReportCodeCleaner removes backticks (which would end the code span), the :status: placeholder and newlines.
var errorReportCodeCleaner = strings.NewReplacer("`", "", ":status:", "", "\r", " ", "\n", " ") //nolint:gochecknoglobals // Read-only replacer

// mrkdwnEntityEscaper escapes the control characters of Slack mrkdwn as HTML entities.
var mrkdwnEntityEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;") //nolint:gochecknoglobals // Read-only replacer

// truncateErrorReportCode trims v and truncates it to maxLen bytes, keeping it valid UTF-8.
func truncateErrorReportCode(v string, maxLen int) string {
	v = strings.TrimSpace(v)

	if len(v) > maxLen {
		v = strings.ToValidUTF8(v[:maxLen-3], "") + "..."
	}

	return v
}

// queueAlert serializes the alert and sends it to the alert queue.
// Any returned errors are considered retryable, as they typically indicate transient queuing issues.
func (s *Server) queueAlert(ctx context.Context, alert *types.Alert) error {
	// Serialize the alert to JSON
	// This really can't fail, but if it does, we log the error and return nil.
	// Errors from this method are supposed to indicate retryable queuing errors, not fatal serialization errors.
	body, err := json.Marshal(alert)
	if err != nil {
		s.logger.Errorf("Failed to marshal alert: %s", err)
		return nil
	}

	// Send the alert to the queue. Any errors here are retryable and thus returned.
	if err := s.alertQueue.Send(ctx, alert.SlackChannelID, alert.UniqueID(), string(body)); err != nil {
		return fmt.Errorf("failed to send message to queue: %w", err)
	}

	return nil
}

// checkRateLimit takes the tokens of all channels in counts (channel -> number of alerts) at once. If the rate
// limiter fails, the alerts are allowed (fail open), and the returned bool is false, since the results hold no
// limiter state.
func (s *Server) checkRateLimit(ctx context.Context, counts map[string]int) (map[string]RateLimitResult, bool) {
	results, err := s.alertRateLimiter.TakeAll(ctx, counts, *s.cfg.RateLimitPerAlertChannel)
	if err != nil {
		// The client closed the connection: not a rate limiter failure. Queuing the alerts fails next.
		if errors.Is(err, context.Canceled) && requestCancelled(ctx) {
			s.logger.WithField("error", err.Error()).Debug("Alert rate limit check cancelled, the client closed the connection")
			return nil, false
		}

		s.metrics.CounterInc(alertRateLimiterErrorsMetric)
		s.logger.WithField("channel_ids", strings.Join(slices.Sorted(maps.Keys(counts)), ",")).WithField("error", err.Error()).Errorf("Alert rate limit check failed, allowing the alerts of %d channel(s)", len(counts))

		return nil, false
	}

	return results, true
}

// rateLimitInfo holds a snapshot of the rate limiter state for RateLimit-* headers.
type rateLimitInfo struct {
	limit     int
	remaining int
	resetSecs int
}

func (s *Server) setRateLimitHeaders(c *gin.Context, info rateLimitInfo) {
	c.Header("Ratelimit-Policy", rateLimitPolicy(s.cfg.RateLimitPerAlertChannel))
	c.Header("Ratelimit-Limit", strconv.Itoa(info.limit))
	c.Header("Ratelimit-Remaining", strconv.Itoa(info.remaining))
	c.Header("Ratelimit-Reset", strconv.Itoa(info.resetSecs))
}

// rateLimitPolicyName is the name of the per-channel quota policy in the RateLimit-Policy header.
const rateLimitPolicyName = "channel"

// rateLimitPolicy returns the RateLimit-Policy header value (IETF draft-ietf-httpapi-ratelimit-headers-11) for
// the per-channel token bucket, e.g. `"channel";q=30;w=30` for 1 alert per second with a burst of 30.
//
// The window is the time to refill an empty bucket, in whole seconds (at least 1), and the quota is the number of
// alerts refilled in that window. So q/w is the refill rate, as exact as whole numbers allow, and q equals the
// burst whenever the refill time is a whole number of seconds. The burst itself is in the RateLimit-Limit header.
func rateLimitPolicy(cfg *config.RateLimitConfig) string {
	window := max(1, math.Round(float64(cfg.AllowedBurst)/cfg.AlertsPerSecond))
	quota := math.Round(cfg.AlertsPerSecond * window)

	return fmt.Sprintf("%q;q=%d;w=%d", rateLimitPolicyName, int64(quota), int64(window))
}

// ceilSeconds rounds d up to whole seconds.
func ceilSeconds(d time.Duration) int {
	return int((d + time.Second - 1) / time.Second)
}

func (s *Server) debugLogRequest(c *gin.Context, body []byte) {
	s.logger.WithField("body", string(body)).Debugf("%s %s", c.Request.Method, c.Request.URL.Path)
}

// jsonLogMiddleware is a Gin middleware that logs HTTP requests in JSON format.
// It captures details such as client IP, request duration, method, path, and status code.
// Responses with status codes 500 and above are logged as errors, all others as info.
func (s *Server) jsonLogMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()

		// Process the request
		c.Next()

		duration := time.Since(start)

		path := c.Request.URL.Path
		raw := c.Request.URL.RawQuery

		if raw != "" {
			path = path + "?" + raw
		}

		errors := c.Errors.String()

		status := c.Writer.Status()

		logger := s.logger.
			WithField("client_ip", c.ClientIP()).
			WithField("duration", duration).
			WithField("method", c.Request.Method).
			WithField("path", path).
			WithField("status", status)

		if errors != "" {
			logger = logger.WithField("errors", errors)
		}

		if principal := principalFromContext(c); principal != nil {
			logger = logger.WithField("principal", principal.ID)
		}

		if status >= 500 {
			logger.Error("Request")
		} else {
			logger.Info("Request")
		}
	}
}

// metricsMiddleware is a Gin middleware that records HTTP request durations, status
// codes, and the number of in-flight requests.
func (s *Server) metricsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		s.metrics.GaugeAdd(httpInFlightMetric, 1)
		defer s.metrics.GaugeAdd(httpInFlightMetric, -1)

		start := time.Now()

		c.Next() // process request

		method := c.Request.Method
		path := c.FullPath() // uses route patterns like "/users/:id"

		// Ensure that the path is never empty (happens with 404s)
		if path == "" {
			path = "unmatched"
		}

		s.metrics.Observe(httpRequestMetric, time.Since(start).Seconds(), path, method, strconv.Itoa(c.Writer.Status()))
	}
}

// recoveryMiddleware is a Gin middleware that recovers from any panics and writes a 500 if there was one.
// Partially adapted from the Gin framework recovery middleware.
func (s *Server) recoveryMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				// Check for a broken connection, as it is not really a
				// condition that warrants a panic stack trace.
				var brokenPipe bool

				if ne, ok := rec.(*net.OpError); ok {
					if se, ok := errors.AsType[*os.SyscallError](ne); ok {
						seStr := strings.ToLower(se.Error())
						if strings.Contains(seStr, "broken pipe") || strings.Contains(seStr, "connection reset by peer") {
							brokenPipe = true
						}
					}
				}

				const stackSkip = 3

				if brokenPipe {
					s.logger.WithField("error", rec).Error("Connection error")
				} else {
					if s.cfg.LogJSON {
						s.logger.WithField("error", rec).WithField("stack", stack(stackSkip)).Error("Panic recovered")
					} else {
						s.logger.Errorf("Panic recovered:\n%s\n%s", rec, stack(stackSkip))
					}
				}

				if brokenPipe {
					// If the connection is dead, we can't write a status to it.
					c.Abort()
				} else {
					// If panic occurred but connection is still alive, return HTTP 500
					c.AbortWithStatusJSON(http.StatusInternalServerError, errorResponse{Error: "Internal server error"})
				}
			}
		}()

		c.Next()
	}
}

// timeoutMiddleware returns the timeout middleware, built once per process. timeout.New replaces a package
// variable (the buffer pool) on every call, which races with engines already serving requests, so it must not
// be called once per engine. The options are constants, so all engines can share it.
var timeoutMiddleware = sync.OnceValue(func() gin.HandlerFunc { //nolint:gochecknoglobals // Must be one per process, see above
	return timeout.New(
		timeout.WithTimeout(handlerTimeout),
		timeout.WithResponse(timeoutResponse),
	)
})

// timeoutResponse is called when a request times out. It sends a 503 Service Unavailable response with a "timeout" message.
func timeoutResponse(c *gin.Context) {
	c.JSON(http.StatusServiceUnavailable, errorResponse{Error: "Request timeout"})
}

func debugGetAlertChannelOrRouteKey(c *gin.Context, alert *types.Alert) string {
	if alert != nil && alert.SlackChannelID != "" {
		return fmt.Sprintf("%s (channel ID from alert body)", alert.SlackChannelID)
	}

	channelIDFromParam := c.Param("slackChannelId")

	if channelIDFromParam != "" {
		return fmt.Sprintf("%s (channel ID from URL param)", channelIDFromParam)
	}

	if alert != nil && alert.RouteKey != "" {
		return fmt.Sprintf("%s (route key)", alert.RouteKey)
	}

	return "[no channel ID or route key found]"
}

func debugGetAlertFields(alert *types.Alert) map[string]string {
	if alert == nil {
		return nil
	}

	header := alert.Header

	if len(header) > 200 {
		header = header[:200] + "..."
	}

	body := alert.Text

	if len(body) > 1000 {
		body = body[:1000] + "..."
	}

	return map[string]string{
		"CorrelationId": alert.CorrelationID,
		"Header":        header,
		"Body":          body,
	}
}

// stack returns a nicely formatted stack frame, skipping skip frames.
// Borrowed from the gin framework recovery.go file.
func stack(skip int) string {
	buf := new(bytes.Buffer) // the returned data
	// As we loop, we open files and read them. These variables record the currently
	// loaded file.
	var lines [][]byte
	var lastFile string
	for i := skip; ; i++ { // Skip the expected number of frames
		pc, file, line, ok := runtime.Caller(i)
		if !ok {
			break
		}
		// Print this much at least.  If we can't find the source, it won't show.
		fmt.Fprintf(buf, "%s:%d (0x%x)\n", file, line, pc)
		if file != lastFile {
			data, err := os.ReadFile(file) // #nosec G304 -- file path comes from runtime.Caller(), not user input
			if err != nil {
				continue
			}
			lines = bytes.Split(data, []byte{'\n'})
			lastFile = file
		}
		fmt.Fprintf(buf, "\t%s: %s\n", function(pc), source(lines, line))
	}
	return buf.String()
}

// source returns a space-trimmed slice of the n'th line.
// Borrowed from the gin framework recovery.go file.
func source(lines [][]byte, n int) []byte {
	n-- // in stack trace, lines are 1-indexed but our array is 0-indexed
	if n < 0 || n >= len(lines) {
		return []byte("n/a")
	}
	return bytes.TrimSpace(lines[n])
}

// function returns, if possible, the name of the function containing the PC.
// Borrowed from the gin framework recovery.go file.
func function(pc uintptr) string {
	fn := runtime.FuncForPC(pc)
	if fn == nil {
		return "n/a"
	}
	name := fn.Name()
	// The name includes the path name to the package, which is unnecessary
	// since the file name is already included.  Plus, it has center dots.
	// That is, we see
	//	runtime/debug.*T·ptrmethod
	// and want
	//	*T.ptrmethod
	// Also the package path might contain dot (e.g. code.google.com/...),
	// so first eliminate the path prefix
	if lastSlash := strings.LastIndexByte(name, '/'); lastSlash >= 0 {
		name = name[lastSlash+1:]
	}
	if period := strings.IndexByte(name, '.'); period >= 0 {
		name = name[period+1:]
	}
	name = strings.ReplaceAll(name, "·", ".")
	return name
}
