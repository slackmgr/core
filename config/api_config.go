package config

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Validation constants for APIConfig fields.
const (
	// EncryptionKeyLength is the required length for the encryption key.
	// The key must be exactly 32 alphanumeric characters to work with AES-256 encryption.
	EncryptionKeyLength = 32

	// MinRestPort is the minimum valid TCP port number. Port 0 is reserved and cannot be used.
	MinRestPort = 1

	// MaxRestPort is the maximum valid TCP port number. Ports above 65535 do not exist
	// in the TCP/IP protocol.
	MaxRestPort = 65535

	// MinMaxUsersInAlertChannel is the minimum allowed value for MaxUsersInAlertChannel.
	// At least one user must be allowed in a channel for alerts to be useful.
	MinMaxUsersInAlertChannel = 1

	// MaxMaxUsersInAlertChannel is the maximum allowed value for MaxUsersInAlertChannel.
	// This limit prevents accidental alerts to large public channels which could cause
	// spam and excessive Slack API usage. The value of 10,000 accommodates most
	// legitimate use cases while still providing protection.
	MaxMaxUsersInAlertChannel = 10000
)

// Validation constants for shutdown timeout.
const (
	// MinShutdownTimeoutMs is the minimum allowed HTTP server shutdown timeout, in milliseconds.
	// 500 ms gives in-flight requests a brief window to complete before connections are closed.
	MinShutdownTimeoutMs = 500

	// MaxShutdownTimeoutMs is the maximum allowed HTTP server shutdown timeout, in milliseconds.
	// 30 seconds matches the per-handler timeout; waiting longer than that is not useful
	// because no handler can still be running.
	MaxShutdownTimeoutMs = 30_000

	// DefaultShutdownTimeoutMs is the default HTTP server shutdown timeout, in milliseconds.
	// 3 seconds is long enough to drain typical short-lived alert handlers while keeping
	// Kubernetes rolling restarts fast (well within a standard terminationGracePeriodSeconds).
	DefaultShutdownTimeoutMs = 3_000
)

// MaxRootRedirectURLLength is the maximum length of [APIConfig.RootRedirectURL].
const MaxRootRedirectURLLength = 2048

// Validation constants for the channel info refresh interval.
const (
	// MinChannelInfoRefreshIntervalSeconds is the minimum channel info refresh interval.
	MinChannelInfoRefreshIntervalSeconds = 10

	// MaxChannelInfoRefreshIntervalSeconds is the maximum channel info refresh interval (1 hour).
	MaxChannelInfoRefreshIntervalSeconds = 3600

	// DefaultChannelInfoRefreshIntervalSeconds is the default interval (in seconds) between background
	// refreshes of the channel info used to validate alerts. It equals the default channel info cache TTL
	// ([DefaultChannelInfoCacheTTLSeconds]), so that most refreshes are served from the shared cache and
	// each channel causes about one conversations.info call per TTL across all API and Manager instances.
	DefaultChannelInfoRefreshIntervalSeconds = 300
)

// Validation constants for the recipient resolver timeout.
const (
	// MinRecipientResolverTimeoutMs is the minimum recipient resolver timeout, in milliseconds.
	MinRecipientResolverTimeoutMs = 100

	// MaxRecipientResolverTimeoutMs is the maximum recipient resolver timeout, in milliseconds. It is well below
	// the 30 second request handler timeout, which also covers the Slack lookups after the resolver call.
	MaxRecipientResolverTimeoutMs = 10_000

	// DefaultRecipientResolverTimeoutMs is the default recipient resolver timeout, in milliseconds.
	DefaultRecipientResolverTimeoutMs = 5_000
)

// Validation constants for the email mention lookup timeout.
const (
	// MinEmailMentionLookupTimeoutMs is the minimum email mention lookup timeout, in milliseconds.
	MinEmailMentionLookupTimeoutMs = 100

	// MaxEmailMentionLookupTimeoutMs is the maximum email mention lookup timeout, in milliseconds. It is well below
	// the 30 second request handler timeout.
	MaxEmailMentionLookupTimeoutMs = 10_000

	// DefaultEmailMentionLookupTimeoutMs is the default email mention lookup timeout, in milliseconds.
	DefaultEmailMentionLookupTimeoutMs = 5_000
)

// Validation constants for RateLimitConfig fields.
// These limits ensure the rate limiter operates within reasonable bounds.
const (
	// MinAlertsPerSecond is the minimum token refill rate.
	// A value of 0.001 means 1 token per 1000 seconds (~16.7 minutes), which is
	// useful for very strict rate limiting during incidents or testing.
	MinAlertsPerSecond = 0.001

	// MaxAlertsPerSecond is the maximum token refill rate.
	// A value of 1000 allows up to 1000 alerts per second per channel, which is
	// more than sufficient for any realistic alerting workload.
	MaxAlertsPerSecond = 1000

	// MinAllowedBurst is the minimum bucket capacity.
	// At least 1 token must be allowed, otherwise no alerts could ever be sent.
	MinAllowedBurst = 1

	// MaxAllowedBurst is the maximum bucket capacity.
	// A burst of 10,000 alerts allows handling large batch imports or incident
	// recovery scenarios while still providing meaningful rate protection.
	MaxAllowedBurst = 10000
)

// APIConfig holds configuration for the Slack Manager REST API server.
//
// These settings are read at startup and cannot be changed without restarting the server.
// For runtime-configurable settings, see APISettings which can be reloaded dynamically.
type APIConfig struct {
	// LogJSON controls the log output format. When true, logs are written as structured
	// JSON objects suitable for log aggregation systems like Elasticsearch or Splunk.
	// When false, logs are written in a human-readable text format for local development.
	LogJSON bool `json:"logJson" mapstructure:"logJson" yaml:"logJson"`

	// Verbose enables debug-level logging when true. This includes detailed information
	// about request processing, rate limiting decisions, and internal state changes.
	// Should be disabled in production to reduce log volume and avoid exposing
	// sensitive information.
	Verbose bool `json:"verbose" mapstructure:"verbose" yaml:"verbose"`

	// RestPort specifies the TCP port the HTTP server listens on. The value is stored
	// as a string to allow easy configuration from environment variables. Common values
	// are "8080" for development and "80" or "443" for production (though TLS termination
	// is typically handled by a reverse proxy).
	RestPort string `json:"restPort" mapstructure:"restPort" yaml:"restPort"`

	// EncryptionKey is a 32-character alphanumeric key used for AES-256 encryption of
	// sensitive data such as webhook payloads. This key must be identical in both the
	// API and Manager configurations to ensure encrypted data can be decrypted correctly.
	// Generate a secure random key for production use; never use predictable values.
	EncryptionKey string `json:"encryptionKey" mapstructure:"encryptionKey" yaml:"encryptionKey"`

	// CacheKeyPrefix is prepended to all Redis cache keys to namespace them. Using the
	// same prefix in both the API and Manager allows them to share cached data (such as
	// channel information), reducing Slack API calls. Use different prefixes if running
	// multiple independent Slack Manager instances against the same Redis cluster.
	CacheKeyPrefix string `json:"cacheKeyPrefix" mapstructure:"cacheKeyPrefix" yaml:"cacheKeyPrefix"`

	// MetricsPrefix is prepended to all metric names registered by the API server,
	// including the HTTP request duration histogram and Slack API metrics. This
	// namespaces slackmgr metrics so they are easy to identify and filter in dashboards.
	//
	// Defaults to "slackmgr_" (e.g. "slackmgr_http_server_request_duration_seconds").
	// Set to an empty string to disable prefixing and keep bare metric names.
	MetricsPrefix string `json:"metricsPrefix" mapstructure:"metricsPrefix" yaml:"metricsPrefix"`

	// ErrorReportChannelID is the Slack channel where the API posts error reports for
	// failed requests (4xx and 5xx responses, except 429 rate limit rejections). This is useful for monitoring API health
	// and debugging integration issues. Leave empty to disable error reporting.
	// The channel must exist and the bot must be a member.
	ErrorReportChannelID string `json:"errorReportChannelId" mapstructure:"errorReportChannelId" yaml:"errorReportChannelId"`

	// MaxUsersInAlertChannel sets the maximum number of members allowed in a channel
	// that receives alerts. The API returns HTTP 400 if an alert targets a channel
	// exceeding this limit. This prevents accidental alerts to large public channels
	// (like #general) which could spam many users and trigger Slack API rate limits.
	MaxUsersInAlertChannel int `json:"maxUsersInAlertChannel" mapstructure:"maxUsersInAlertChannel" yaml:"maxUsersInAlertChannel"`

	// RateLimitPerAlertChannel configures the token bucket rate limiter that controls
	// how many alerts can be sent to each Slack channel. Each channel has its own
	// independent rate limiter. See RateLimitConfig for detailed documentation.
	RateLimitPerAlertChannel *RateLimitConfig `json:"rateLimitPerAlertChannel" mapstructure:"rateLimitPerAlertChannel" yaml:"rateLimitPerAlertChannel"`

	// ShutdownTimeoutMs is the maximum time in milliseconds the HTTP server waits for
	// in-flight requests to complete during graceful shutdown. Once this deadline passes,
	// remaining connections are closed forcefully. Set this to a value shorter than your
	// Kubernetes terminationGracePeriodSeconds to ensure the process exits cleanly.
	//
	// Defaults to 3000 ms (3 seconds). Valid range: 500–30,000 ms.
	ShutdownTimeoutMs int `json:"shutdownTimeoutMs" mapstructure:"shutdownTimeoutMs" yaml:"shutdownTimeoutMs"`

	// SlackClient contains configuration for connecting to the Slack API, including
	// authentication tokens and API behavior settings.
	SlackClient *SlackClientConfig `json:"slackClient" mapstructure:"slackClient" yaml:"slackClient"`

	// ChannelInfoRefreshIntervalSeconds is the interval between background refreshes of the channel info
	// (name, archived, member count, bot membership) for channels that received alerts in the last 12 hours.
	// It must not be longer than SlackClient.ChannelInfoCacheTTLSeconds: with a TTL at least as long as the
	// interval, only the first refresh after the TTL has expired calls Slack, and the shared cache serves the
	// other API and Manager instances. With a shorter TTL, nearly every refresh in every instance calls Slack.
	//
	// Default: 300 (5 minutes). Valid range: 10–3600 seconds. Zero means the default.
	ChannelInfoRefreshIntervalSeconds int `json:"channelInfoRefreshIntervalSeconds" mapstructure:"channelInfoRefreshIntervalSeconds" yaml:"channelInfoRefreshIntervalSeconds"`

	// RecipientResolverTimeoutMs is the timeout of each call to the recipient resolver (see
	// Server.WithRecipientResolver), in milliseconds. A call that times out rejects the alert with HTTP 500, so
	// that the client retries.
	//
	// Default: 5000 (5 seconds). Valid range: 100–10,000 ms. Zero means the default.
	RecipientResolverTimeoutMs int `json:"recipientResolverTimeoutMs" mapstructure:"recipientResolverTimeoutMs" yaml:"recipientResolverTimeoutMs"`

	// EmailMentionLookupTimeoutMs is the total time allowed for looking up the Slack users of the email mentions
	// (<@jane@example.com>) in a request (or in an alert from a raw alert queue), in milliseconds. The lookups run
	// in parallel, and are mostly served from the cache. Email mentions that are not resolved in time are posted
	// as plain text, and the alert is accepted.
	//
	// Default: 5000 (5 seconds). Valid range: 100–10,000 ms. Zero means the default.
	EmailMentionLookupTimeoutMs int `json:"emailMentionLookupTimeoutMs" mapstructure:"emailMentionLookupTimeoutMs" yaml:"emailMentionLookupTimeoutMs"`

	// Insights controls recording of alert intake insights events (queued, filtered and rejected alerts).
	// They are only recorded when the host sets an insights sink with Server.WithInsightsSink.
	// ChannelStatsIntervalSeconds is not used by the API. See InsightsConfig for details.
	//
	// Default: nil, which means default values. Zero or negative fields are set to their defaults by Validate.
	Insights *InsightsConfig `json:"insights" mapstructure:"insights" yaml:"insights"`

	// Auth configures how authentication is enforced, when it is enabled with Server.WithAPIKeyAuth or
	// Server.WithAuthenticator. See AuthConfig for details.
	//
	// Default: nil, which means default values (strict mode).
	Auth *AuthConfig `json:"auth" mapstructure:"auth" yaml:"auth"`

	// RootRedirectURL makes GET / answer with a redirect (HTTP 302) to this URL, for example to a web UI
	// served next to the API on the same host. It is either a path on the same host, starting with a single
	// '/' (e.g. "/dashboard"), or an absolute http or https URL. GET / is public: it needs no credentials, even
	// when authentication is enabled. HTTP 302 rather than 301, so that browsers do not cache the target.
	//
	// Default: empty, which means no route for / (HTTP 404).
	RootRedirectURL string `json:"rootRedirectUrl" mapstructure:"rootRedirectUrl" yaml:"rootRedirectUrl"`
}

// RateLimitConfig configures the token bucket rate limiter for alert processing.
//
// # Token Bucket Algorithm
//
// The rate limiter uses a token bucket algorithm, which can be visualized as a bucket
// that holds tokens. Each alert consumes one token from the bucket. The bucket has
// two key properties:
//
//   - Capacity (AllowedBurst): The maximum number of tokens the bucket can hold.
//   - Refill Rate (AlertsPerSecond): How fast tokens are added back to the bucket.
//
// # How It Works
//
// 1. The bucket starts full with AllowedBurst tokens.
// 2. Each alert request removes one token from the bucket.
// 3. Tokens are continuously added at the AlertsPerSecond rate, up to the maximum capacity.
// 4. If the bucket does not have enough tokens, the request is rejected immediately with HTTP 429.
//
// # Example Configuration
//
// With AlertsPerSecond=1 and AllowedBurst=30:
//   - A burst of up to 30 alerts can be sent immediately (draining the bucket).
//   - After the burst, alerts are limited to 1 per second (the refill rate).
//   - If no alerts are sent for 30 seconds, the bucket refills completely.
//
// # Choosing Values
//
//   - AllowedBurst: Set this to handle expected traffic spikes. For example, if your
//     monitoring system sends 20 alerts during an incident, set AllowedBurst >= 20.
//   - AlertsPerSecond: Set this to the sustained rate you want to allow. A value of 1
//     means one alert per second during continuous traffic.
//
// The combination allows short bursts while preventing sustained flooding.
type RateLimitConfig struct {
	// AlertsPerSecond controls the token refill rate - how many tokens are added to
	// the bucket per second. This determines the sustained alert rate after a burst
	// has depleted the bucket. For example:
	//   - 1.0 = one alert per second (one token added every second)
	//   - 0.5 = one alert every 2 seconds (one token added every 2 seconds)
	//   - 10.0 = ten alerts per second (ten tokens added every second)
	//
	// This value can be fractional to allow rates slower than 1 per second.
	AlertsPerSecond float64 `json:"alertsPerSecond" mapstructure:"alertsPerSecond" yaml:"alertsPerSecond"`

	// AllowedBurst sets the token bucket capacity - the maximum number of tokens that
	// can accumulate. This determines how many alerts can be sent in a rapid burst
	// before rate limiting kicks in. The bucket starts full and refills over time
	// when not in use.
	//
	// This value also serves as the maximum number of alerts allowed in a single API
	// request. Requests exceeding this limit are rejected with HTTP 400 immediately.
	AllowedBurst int `json:"allowedBurst" mapstructure:"allowedBurst" yaml:"allowedBurst"`
}

// NewDefaultAPIConfig returns an APIConfig populated with sensible default values.
//
// The defaults are configured for a typical production deployment:
//   - JSON logging enabled for log aggregation compatibility
//   - Verbose logging disabled to reduce noise
//   - Port 8080 (standard non-privileged HTTP port)
//   - Rate limiting: 1 alert/second sustained, 30 alert burst capacity
//   - Max 100 users per alert channel (prevents accidental spam to large channels)
//
// The EncryptionKey is intentionally left empty and must be set before use.
// The ErrorReportChannelID is also empty; set it to enable error reporting.
func NewDefaultAPIConfig() *APIConfig {
	return &APIConfig{
		LogJSON:                true,
		Verbose:                false,
		RestPort:               "8080",
		EncryptionKey:          "",
		CacheKeyPrefix:         DefaultKeyPrefix,
		MetricsPrefix:          DefaultMetricsPrefix,
		ErrorReportChannelID:   "",
		MaxUsersInAlertChannel: 100,
		RateLimitPerAlertChannel: &RateLimitConfig{
			AlertsPerSecond: 1,
			AllowedBurst:    30,
		},
		ShutdownTimeoutMs:                 DefaultShutdownTimeoutMs,
		SlackClient:                       NewDefaultSlackClientConfig(),
		ChannelInfoRefreshIntervalSeconds: DefaultChannelInfoRefreshIntervalSeconds,
		RecipientResolverTimeoutMs:        DefaultRecipientResolverTimeoutMs,
		EmailMentionLookupTimeoutMs:       DefaultEmailMentionLookupTimeoutMs,
	}
}

// EmailMentionLookupTimeout returns the effective email mention lookup timeout, i.e.
// [APIConfig.EmailMentionLookupTimeoutMs], or [DefaultEmailMentionLookupTimeoutMs] if it is not set.
func (c *APIConfig) EmailMentionLookupTimeout() time.Duration {
	if c.EmailMentionLookupTimeoutMs <= 0 {
		return DefaultEmailMentionLookupTimeoutMs * time.Millisecond
	}

	return time.Duration(c.EmailMentionLookupTimeoutMs) * time.Millisecond
}

// RecipientResolverTimeout returns the effective recipient resolver timeout, i.e.
// [APIConfig.RecipientResolverTimeoutMs], or [DefaultRecipientResolverTimeoutMs] if it is not set.
func (c *APIConfig) RecipientResolverTimeout() time.Duration {
	if c.RecipientResolverTimeoutMs <= 0 {
		return DefaultRecipientResolverTimeoutMs * time.Millisecond
	}

	return time.Duration(c.RecipientResolverTimeoutMs) * time.Millisecond
}

// ChannelInfoRefreshInterval returns the effective channel info refresh interval, i.e.
// [APIConfig.ChannelInfoRefreshIntervalSeconds], or [DefaultChannelInfoRefreshIntervalSeconds] if it is not set.
func (c *APIConfig) ChannelInfoRefreshInterval() time.Duration {
	if c.ChannelInfoRefreshIntervalSeconds <= 0 {
		return DefaultChannelInfoRefreshIntervalSeconds * time.Second
	}

	return time.Duration(c.ChannelInfoRefreshIntervalSeconds) * time.Second
}

// Validate checks that all required fields are present and all values are within
// acceptable ranges. It returns a descriptive error for the first validation failure
// encountered, or nil if the configuration is valid.
//
// Validation includes:
//   - RestPort: must be a valid port number (1-65535)
//   - EncryptionKey: if non-empty, must be exactly 32 alphanumeric characters
//   - CacheKeyPrefix: required; max 100 chars; only letters, digits, '.', '_', ':', '-'
//   - MetricsPrefix: if non-empty, must be a valid Prometheus name prefix (letters, digits, '_'; max 64 chars)
//   - MaxUsersInAlertChannel: must be between 1 and 10,000
//   - RateLimitPerAlertChannel: must not be nil, and all fields must be valid
//   - SlackClient: must not be nil, and must pass its own validation
//   - ChannelInfoRefreshIntervalSeconds: zero (default) or between 10 and 3600 seconds, and not longer than the
//     effective SlackClient channel info cache TTL
//   - RecipientResolverTimeoutMs: zero (default) or between 100 and 10,000 ms
//   - EmailMentionLookupTimeoutMs: zero (default) or between 100 and 10,000 ms
//   - Insights: if non-nil, defaults are applied to unset fields and it must pass its own validation
//   - Auth: if non-nil, it must pass its own validation
//   - RootRedirectURL: if non-empty, a path starting with a single '/' (other than "/" itself), or an
//     absolute http or https URL with a host; max 2048 characters, no whitespace
func (c *APIConfig) Validate() error {
	if err := c.validateRestPort(); err != nil {
		return err
	}

	if c.EncryptionKey != "" && !encryptionKeyRegex.MatchString(c.EncryptionKey) {
		return fmt.Errorf("encryption key must be a %d character alphanumeric string", EncryptionKeyLength)
	}

	if err := validateCacheKeyPrefix(c.CacheKeyPrefix); err != nil {
		return err
	}

	if err := validateMetricsPrefix(c.MetricsPrefix); err != nil {
		return err
	}

	if c.MaxUsersInAlertChannel < MinMaxUsersInAlertChannel || c.MaxUsersInAlertChannel > MaxMaxUsersInAlertChannel {
		return fmt.Errorf("max users in alert channel must be between %d and %d", MinMaxUsersInAlertChannel, MaxMaxUsersInAlertChannel)
	}

	if c.RateLimitPerAlertChannel == nil {
		return errors.New("rate limit config is required")
	}

	if err := c.RateLimitPerAlertChannel.validate(); err != nil {
		return fmt.Errorf("rate limit config is invalid: %w", err)
	}

	if c.ShutdownTimeoutMs < MinShutdownTimeoutMs || c.ShutdownTimeoutMs > MaxShutdownTimeoutMs {
		return fmt.Errorf("shutdown timeout must be between %d ms and %d ms", MinShutdownTimeoutMs, MaxShutdownTimeoutMs)
	}

	if c.SlackClient == nil {
		return errors.New("slack client config is required")
	}

	if err := c.SlackClient.Validate(); err != nil {
		return fmt.Errorf("slack client config is invalid: %w", err)
	}

	if err := c.validateChannelInfoRefreshInterval(); err != nil {
		return err
	}

	if c.RecipientResolverTimeoutMs != 0 && (c.RecipientResolverTimeoutMs < MinRecipientResolverTimeoutMs || c.RecipientResolverTimeoutMs > MaxRecipientResolverTimeoutMs) {
		return fmt.Errorf("recipient resolver timeout must be between %d ms and %d ms", MinRecipientResolverTimeoutMs, MaxRecipientResolverTimeoutMs)
	}

	if c.EmailMentionLookupTimeoutMs != 0 && (c.EmailMentionLookupTimeoutMs < MinEmailMentionLookupTimeoutMs || c.EmailMentionLookupTimeoutMs > MaxEmailMentionLookupTimeoutMs) {
		return fmt.Errorf("email mention lookup timeout must be between %d ms and %d ms", MinEmailMentionLookupTimeoutMs, MaxEmailMentionLookupTimeoutMs)
	}

	if c.Insights != nil {
		c.Insights.SetDefaults()

		if err := c.Insights.Validate(); err != nil {
			return fmt.Errorf("insights config is invalid: %w", err)
		}
	}

	if c.Auth != nil {
		if err := c.Auth.Validate(); err != nil {
			return fmt.Errorf("auth config is invalid: %w", err)
		}
	}

	if err := validateRootRedirectURL(c.RootRedirectURL); err != nil {
		return fmt.Errorf("root redirect URL is invalid: %w", err)
	}

	return nil
}

// validateRootRedirectURL checks [APIConfig.RootRedirectURL]. A path must start with a single '/': "//host"
// and "/\host" are treated by browsers as URLs on another host. "/" itself would redirect to itself.
func validateRootRedirectURL(target string) error {
	if target == "" {
		return nil
	}

	if len(target) > MaxRootRedirectURLLength {
		return fmt.Errorf("must be at most %d characters", MaxRootRedirectURLLength)
	}

	if strings.ContainsFunc(target, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return errors.New("must not contain whitespace or control characters")
	}

	u, err := url.Parse(target)
	if err != nil {
		return errors.New("must be a valid URL")
	}

	if strings.HasPrefix(target, "/") {
		switch {
		case strings.HasPrefix(target, "//"), strings.HasPrefix(target, "/\\"):
			return errors.New("a path must start with a single '/'")
		case u.Path == "/":
			return errors.New("must not be / itself")
		}

		return nil
	}

	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("must be a path starting with '/' or an absolute http or https URL")
	}

	return nil
}

// validateChannelInfoRefreshInterval checks the channel info refresh interval range, and that the channel
// info cache TTL is at least the refresh interval, so that the shared cache dedups refreshes across instances.
func (c *APIConfig) validateChannelInfoRefreshInterval() error {
	if c.ChannelInfoRefreshIntervalSeconds != 0 && (c.ChannelInfoRefreshIntervalSeconds < MinChannelInfoRefreshIntervalSeconds || c.ChannelInfoRefreshIntervalSeconds > MaxChannelInfoRefreshIntervalSeconds) {
		return fmt.Errorf("channel info refresh interval must be between %d and %d seconds", MinChannelInfoRefreshIntervalSeconds, MaxChannelInfoRefreshIntervalSeconds)
	}

	if interval, ttl := c.ChannelInfoRefreshInterval(), c.SlackClient.ChannelInfoCacheTTL(); ttl < interval {
		return fmt.Errorf("slack client channel info cache TTL (%s) must be at least the channel info refresh interval (%s)", ttl, interval)
	}

	return nil
}

// validateRestPort checks that RestPort is a non-empty string containing a valid
// TCP port number (1-65535). Port 0 is reserved and not allowed.
func (c *APIConfig) validateRestPort() error {
	if c.RestPort == "" {
		return errors.New("rest port is required")
	}

	port, err := strconv.Atoi(c.RestPort)
	if err != nil {
		return errors.New("rest port must be a valid number")
	}

	if port < MinRestPort || port > MaxRestPort {
		return fmt.Errorf("rest port must be between %d and %d", MinRestPort, MaxRestPort)
	}

	return nil
}

// validate checks that all rate limit configuration values are within acceptable ranges.
// Returns a descriptive error for the first validation failure, or nil if valid.
//
// Validation ensures:
//   - AlertsPerSecond is between 0.001 and 1000 (allowing very slow to very fast rates)
//   - AllowedBurst is between 1 and 10,000 (at least one alert must be allowed)
func (c *RateLimitConfig) validate() error {
	if c.AlertsPerSecond < MinAlertsPerSecond || c.AlertsPerSecond > MaxAlertsPerSecond {
		return fmt.Errorf("alerts per second must be between %v and %v", MinAlertsPerSecond, MaxAlertsPerSecond)
	}

	if c.AllowedBurst < MinAllowedBurst || c.AllowedBurst > MaxAllowedBurst {
		return fmt.Errorf("allowed burst must be between %d and %d", MinAllowedBurst, MaxAllowedBurst)
	}

	return nil
}
