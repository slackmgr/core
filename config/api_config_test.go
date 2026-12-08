package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/slackmgr/core/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewDefaultAPIConfig(t *testing.T) {
	t.Parallel()

	cfg := config.NewDefaultAPIConfig()

	assert.True(t, cfg.LogJSON)
	assert.False(t, cfg.Verbose)
	assert.Equal(t, "8080", cfg.RestPort)
	assert.Empty(t, cfg.EncryptionKey)
	assert.Equal(t, "slack-manager:", cfg.CacheKeyPrefix)
	assert.Equal(t, config.DefaultMetricsPrefix, cfg.MetricsPrefix)
	assert.Empty(t, cfg.ErrorReportChannelID)
	assert.Equal(t, 100, cfg.MaxUsersInAlertChannel)

	require.NotNil(t, cfg.RateLimitPerAlertChannel)
	assert.InDelta(t, 1.0, cfg.RateLimitPerAlertChannel.AlertsPerSecond, 0.001)
	assert.Equal(t, 30, cfg.RateLimitPerAlertChannel.AllowedBurst)

	require.NotNil(t, cfg.SlackClient)
}

func TestAPIConfig_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		modify      func(*config.APIConfig)
		expectError string
	}{
		{
			name:        "valid config",
			modify:      func(c *config.APIConfig) {},
			expectError: "",
		},
		// RestPort validation
		{
			name: "empty rest port",
			modify: func(c *config.APIConfig) {
				c.RestPort = ""
			},
			expectError: "rest port is required",
		},
		{
			name: "rest port is not a number",
			modify: func(c *config.APIConfig) {
				c.RestPort = "abc"
			},
			expectError: "rest port must be a valid number",
		},
		{
			name: "rest port is zero",
			modify: func(c *config.APIConfig) {
				c.RestPort = "0"
			},
			expectError: "rest port must be between 1 and 65535",
		},
		{
			name: "rest port exceeds maximum",
			modify: func(c *config.APIConfig) {
				c.RestPort = "65536"
			},
			expectError: "rest port must be between 1 and 65535",
		},
		// EncryptionKey validation
		{
			name: "empty encryption key",
			modify: func(c *config.APIConfig) {
				c.EncryptionKey = ""
			},
			expectError: "",
		},
		{
			name: "encryption key too short",
			modify: func(c *config.APIConfig) {
				c.EncryptionKey = "abc123"
			},
			expectError: "encryption key must be a 32 character alphanumeric string",
		},
		{
			name: "encryption key too long",
			modify: func(c *config.APIConfig) {
				c.EncryptionKey = "abcdefghijklmnopqrstuvwxyz1234567890"
			},
			expectError: "encryption key must be a 32 character alphanumeric string",
		},
		{
			name: "encryption key with special characters",
			modify: func(c *config.APIConfig) {
				c.EncryptionKey = "abcdefghijklmnopqrstuvwxyz12345!"
			},
			expectError: "encryption key must be a 32 character alphanumeric string",
		},
		// CacheKeyPrefix validation
		{
			name: "empty cache key prefix",
			modify: func(c *config.APIConfig) {
				c.CacheKeyPrefix = ""
			},
			expectError: "cache key prefix is required",
		},
		{
			name: "cache key prefix too long",
			modify: func(c *config.APIConfig) {
				c.CacheKeyPrefix = strings.Repeat("a", config.MaxCacheKeyPrefixLen+1)
			},
			expectError: "cache key prefix must not exceed 100 characters",
		},
		{
			name: "cache key prefix with space",
			modify: func(c *config.APIConfig) {
				c.CacheKeyPrefix = "my prefix:"
			},
			expectError: "cache key prefix may only contain letters, digits, '.', '_', ':', or '-'",
		},
		{
			name: "cache key prefix with at sign",
			modify: func(c *config.APIConfig) {
				c.CacheKeyPrefix = "my@prefix:"
			},
			expectError: "cache key prefix may only contain letters, digits, '.', '_', ':', or '-'",
		},
		// MetricsPrefix validation
		{
			name: "empty metrics prefix is valid",
			modify: func(c *config.APIConfig) {
				c.MetricsPrefix = ""
			},
			expectError: "",
		},
		{
			name: "metrics prefix too long",
			modify: func(c *config.APIConfig) {
				c.MetricsPrefix = strings.Repeat("a", config.MaxMetricsPrefixLen+1)
			},
			expectError: "metrics prefix must not exceed 64 characters",
		},
		{
			name: "metrics prefix starts with digit",
			modify: func(c *config.APIConfig) {
				c.MetricsPrefix = "1invalid_"
			},
			expectError: "metrics prefix must start with a letter or underscore and contain only letters, digits, or underscores",
		},
		{
			name: "metrics prefix contains hyphen",
			modify: func(c *config.APIConfig) {
				c.MetricsPrefix = "slackmgr-"
			},
			expectError: "metrics prefix must start with a letter or underscore and contain only letters, digits, or underscores",
		},
		{
			name: "metrics prefix contains colon",
			modify: func(c *config.APIConfig) {
				c.MetricsPrefix = "slackmgr:"
			},
			expectError: "metrics prefix must start with a letter or underscore and contain only letters, digits, or underscores",
		},
		// MaxUsersInAlertChannel validation
		{
			name: "max users in alert channel is zero",
			modify: func(c *config.APIConfig) {
				c.MaxUsersInAlertChannel = 0
			},
			expectError: "max users in alert channel must be between 1 and 10000",
		},
		{
			name: "max users in alert channel is negative",
			modify: func(c *config.APIConfig) {
				c.MaxUsersInAlertChannel = -1
			},
			expectError: "max users in alert channel must be between 1 and 10000",
		},
		{
			name: "max users in alert channel exceeds limit",
			modify: func(c *config.APIConfig) {
				c.MaxUsersInAlertChannel = 10001
			},
			expectError: "max users in alert channel must be between 1 and 10000",
		},
		// RateLimitPerAlertChannel validation
		{
			name: "nil rate limit config",
			modify: func(c *config.APIConfig) {
				c.RateLimitPerAlertChannel = nil
			},
			expectError: "rate limit config is required",
		},
		{
			name: "alerts per second is zero",
			modify: func(c *config.APIConfig) {
				c.RateLimitPerAlertChannel.AlertsPerSecond = 0
			},
			expectError: "rate limit config is invalid: alerts per second must be between 0.001 and 1000",
		},
		{
			name: "alerts per second is negative",
			modify: func(c *config.APIConfig) {
				c.RateLimitPerAlertChannel.AlertsPerSecond = -1
			},
			expectError: "rate limit config is invalid: alerts per second must be between 0.001 and 1000",
		},
		{
			name: "alerts per second exceeds maximum",
			modify: func(c *config.APIConfig) {
				c.RateLimitPerAlertChannel.AlertsPerSecond = 1001
			},
			expectError: "rate limit config is invalid: alerts per second must be between 0.001 and 1000",
		},
		{
			name: "allowed burst is zero",
			modify: func(c *config.APIConfig) {
				c.RateLimitPerAlertChannel.AllowedBurst = 0
			},
			expectError: "rate limit config is invalid: allowed burst must be between 1 and 10000",
		},
		{
			name: "allowed burst is negative",
			modify: func(c *config.APIConfig) {
				c.RateLimitPerAlertChannel.AllowedBurst = -1
			},
			expectError: "rate limit config is invalid: allowed burst must be between 1 and 10000",
		},
		{
			name: "allowed burst exceeds maximum",
			modify: func(c *config.APIConfig) {
				c.RateLimitPerAlertChannel.AllowedBurst = 10001
			},
			expectError: "rate limit config is invalid: allowed burst must be between 1 and 10000",
		},
		// SlackClient validation
		{
			name: "nil slack client config",
			modify: func(c *config.APIConfig) {
				c.SlackClient = nil
			},
			expectError: "slack client config is required",
		},
		{
			name: "invalid slack client config - missing app token",
			modify: func(c *config.APIConfig) {
				c.SlackClient.AppToken = ""
			},
			expectError: "slack client config is invalid: app token is empty",
		},
		{
			name: "invalid slack client config - missing bot token",
			modify: func(c *config.APIConfig) {
				c.SlackClient.BotToken = ""
				c.SlackClient.AppToken = "xapp-test-token"
			},
			expectError: "slack client config is invalid: bot token is empty",
		},
		// RootRedirectURL validation
		{
			name:   "root redirect to a path",
			modify: func(c *config.APIConfig) { c.RootRedirectURL = "/dashboard" },
		},
		{
			name:   "root redirect to a path with a query",
			modify: func(c *config.APIConfig) { c.RootRedirectURL = "/dashboard/?tab=overview" },
		},
		{
			name:   "root redirect to an https URL",
			modify: func(c *config.APIConfig) { c.RootRedirectURL = "https://example.com/dashboard" },
		},
		{
			name:   "root redirect to an http URL",
			modify: func(c *config.APIConfig) { c.RootRedirectURL = "http://localhost:8060/" },
		},
		{
			name: "root redirect of maximum length",
			modify: func(c *config.APIConfig) {
				c.RootRedirectURL = "/" + strings.Repeat("a", config.MaxRootRedirectURLLength-1)
			},
		},
		{
			name: "root redirect too long",
			modify: func(c *config.APIConfig) {
				c.RootRedirectURL = "/" + strings.Repeat("a", config.MaxRootRedirectURLLength)
			},
			expectError: "root redirect URL is invalid: must be at most 2048 characters",
		},
		{
			name:        "root redirect to itself",
			modify:      func(c *config.APIConfig) { c.RootRedirectURL = "/" },
			expectError: "root redirect URL is invalid: must not be / itself",
		},
		{
			name:        "root redirect to itself with a query",
			modify:      func(c *config.APIConfig) { c.RootRedirectURL = "/?x=1" },
			expectError: "root redirect URL is invalid: must not be / itself",
		},
		{
			name:        "root redirect to a protocol-relative URL",
			modify:      func(c *config.APIConfig) { c.RootRedirectURL = "//evil.example.com" },
			expectError: "root redirect URL is invalid: a path must start with a single '/'",
		},
		{
			name:        "root redirect with a backslash after the slash",
			modify:      func(c *config.APIConfig) { c.RootRedirectURL = `/\evil.example.com` },
			expectError: "root redirect URL is invalid: a path must start with a single '/'",
		},
		{
			name:        "root redirect with whitespace",
			modify:      func(c *config.APIConfig) { c.RootRedirectURL = "/dash board" },
			expectError: "root redirect URL is invalid: must not contain whitespace or control characters",
		},
		{
			name:        "root redirect with a control character",
			modify:      func(c *config.APIConfig) { c.RootRedirectURL = "/dashboard\x7f" },
			expectError: "root redirect URL is invalid: must not contain whitespace or control characters",
		},
		{
			name:        "root redirect that does not parse",
			modify:      func(c *config.APIConfig) { c.RootRedirectURL = "https://example.com/%zz" },
			expectError: "root redirect URL is invalid: must be a valid URL",
		},
		{
			name:        "root redirect to a relative path",
			modify:      func(c *config.APIConfig) { c.RootRedirectURL = "dashboard" },
			expectError: "root redirect URL is invalid: must be a path starting with '/' or an absolute http or https URL",
		},
		{
			name:        "root redirect to another scheme",
			modify:      func(c *config.APIConfig) { c.RootRedirectURL = "javascript:alert(1)" },
			expectError: "root redirect URL is invalid: must be a path starting with '/' or an absolute http or https URL",
		},
		{
			name:        "root redirect to a URL without a host",
			modify:      func(c *config.APIConfig) { c.RootRedirectURL = "https:///dashboard" },
			expectError: "root redirect URL is invalid: must be a path starting with '/' or an absolute http or https URL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := validAPIConfig()
			tt.modify(cfg)

			err := cfg.Validate()

			if tt.expectError == "" {
				assert.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Equal(t, tt.expectError, err.Error())
			}
		})
	}
}

func TestAPIConfig_Validate_PrefixVariations(t *testing.T) {
	t.Parallel()

	// CacheKeyPrefix valid variants
	t.Run("cache key prefix with colon separator", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.CacheKeyPrefix = "slack-manager:"
		assert.NoError(t, cfg.Validate())
	})

	t.Run("cache key prefix with underscore and dot", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.CacheKeyPrefix = "my_app.v2:"
		assert.NoError(t, cfg.Validate())
	})

	t.Run("cache key prefix at max length", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.CacheKeyPrefix = strings.Repeat("a", config.MaxCacheKeyPrefixLen)
		assert.NoError(t, cfg.Validate())
	})

	// MetricsPrefix valid variants
	t.Run("metrics prefix with trailing underscore", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.MetricsPrefix = "slackmgr_"
		assert.NoError(t, cfg.Validate())
	})

	t.Run("metrics prefix starting with underscore", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.MetricsPrefix = "_internal_"
		assert.NoError(t, cfg.Validate())
	})

	t.Run("metrics prefix at max length", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.MetricsPrefix = strings.Repeat("a", config.MaxMetricsPrefixLen)
		assert.NoError(t, cfg.Validate())
	})
}

func TestAPIConfig_Validate_BoundaryValues(t *testing.T) {
	t.Parallel()

	// RestPort boundaries
	t.Run("rest port at lower bound", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.RestPort = "1"
		assert.NoError(t, cfg.Validate())
	})

	t.Run("rest port at upper bound", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.RestPort = "65535"
		assert.NoError(t, cfg.Validate())
	})

	// MaxUsersInAlertChannel boundaries
	t.Run("max users at lower bound", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.MaxUsersInAlertChannel = config.MinMaxUsersInAlertChannel
		assert.NoError(t, cfg.Validate())
	})

	t.Run("max users at upper bound", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.MaxUsersInAlertChannel = config.MaxMaxUsersInAlertChannel
		assert.NoError(t, cfg.Validate())
	})

	// EncryptionKey boundaries
	t.Run("encryption key exactly 32 alphanumeric chars", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.EncryptionKey = "abcdefghijklmnopqrstuvwxyz123456"
		assert.NoError(t, cfg.Validate())
	})

	t.Run("encryption key with uppercase", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.EncryptionKey = "ABCDEFGHIJKLMNOPQRSTUVWXYZ123456"
		assert.NoError(t, cfg.Validate())
	})

	t.Run("encryption key mixed case", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.EncryptionKey = "AbCdEfGhIjKlMnOpQrStUvWxYz123456"
		assert.NoError(t, cfg.Validate())
	})

	// AlertsPerSecond boundaries
	t.Run("alerts per second at lower bound", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.RateLimitPerAlertChannel.AlertsPerSecond = config.MinAlertsPerSecond
		assert.NoError(t, cfg.Validate())
	})

	t.Run("alerts per second at upper bound", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.RateLimitPerAlertChannel.AlertsPerSecond = config.MaxAlertsPerSecond
		assert.NoError(t, cfg.Validate())
	})

	// AllowedBurst boundaries
	t.Run("allowed burst at lower bound", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.RateLimitPerAlertChannel.AllowedBurst = config.MinAllowedBurst
		assert.NoError(t, cfg.Validate())
	})

	t.Run("allowed burst at upper bound", func(t *testing.T) {
		t.Parallel()
		cfg := validAPIConfig()
		cfg.RateLimitPerAlertChannel.AllowedBurst = config.MaxAllowedBurst
		assert.NoError(t, cfg.Validate())
	})
}

// validAPIConfig returns an APIConfig with all required fields populated for testing.
func validAPIConfig() *config.APIConfig {
	cfg := config.NewDefaultAPIConfig()
	cfg.EncryptionKey = "abcdefghijklmnopqrstuvwxyz123456"
	cfg.SlackClient.AppToken = "xapp-test-token"
	cfg.SlackClient.BotToken = "xoxb-test-token"
	return cfg
}

func TestAPIConfig_ChannelInfoRefreshInterval(t *testing.T) {
	t.Parallel()

	t.Run("default", func(t *testing.T) {
		t.Parallel()

		cfg := config.NewDefaultAPIConfig()
		assert.Equal(t, config.DefaultChannelInfoRefreshIntervalSeconds, cfg.ChannelInfoRefreshIntervalSeconds)
		assert.Equal(t, 5*time.Minute, cfg.ChannelInfoRefreshInterval())
		assert.Equal(t, 5*time.Minute, (&config.APIConfig{}).ChannelInfoRefreshInterval(), "unset means default")
	})

	t.Run("custom", func(t *testing.T) {
		t.Parallel()

		cfg := &config.APIConfig{ChannelInfoRefreshIntervalSeconds: 60}
		assert.Equal(t, time.Minute, cfg.ChannelInfoRefreshInterval())
	})

	tests := []struct {
		name          string
		interval      int
		cacheTTL      int
		wantErrSubstr string
	}{
		{name: "zero means default", interval: 0},
		{name: "at lower bound", interval: config.MinChannelInfoRefreshIntervalSeconds},
		{name: "equal to cache TTL", interval: 300, cacheTTL: 300},
		{name: "shorter than cache TTL", interval: 60, cacheTTL: 300},
		{name: "longer than cache TTL", interval: 600, cacheTTL: 300, wantErrSubstr: "must be at least the channel info refresh interval"},
		{name: "longer than default cache TTL", interval: 600, wantErrSubstr: "must be at least the channel info refresh interval"},
		{name: "at upper bound with long cache TTL", interval: config.MaxChannelInfoRefreshIntervalSeconds, cacheTTL: config.MaxChannelInfoRefreshIntervalSeconds},
		{name: "below minimum", interval: config.MinChannelInfoRefreshIntervalSeconds - 1, wantErrSubstr: "channel info refresh interval must be between"},
		{name: "above maximum", interval: config.MaxChannelInfoRefreshIntervalSeconds + 1, cacheTTL: 86400, wantErrSubstr: "channel info refresh interval must be between"},
		{name: "negative", interval: -1, wantErrSubstr: "channel info refresh interval must be between"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := validAPIConfig()
			cfg.ChannelInfoRefreshIntervalSeconds = tc.interval
			cfg.SlackClient.ChannelInfoCacheTTLSeconds = tc.cacheTTL

			err := cfg.Validate()

			if tc.wantErrSubstr == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErrSubstr)
			}
		})
	}
}

func TestAPIConfig_RecipientResolverTimeout(t *testing.T) {
	t.Parallel()

	t.Run("default", func(t *testing.T) {
		t.Parallel()

		cfg := config.NewDefaultAPIConfig()
		assert.Equal(t, config.DefaultRecipientResolverTimeoutMs, cfg.RecipientResolverTimeoutMs)
		assert.Equal(t, 5*time.Second, cfg.RecipientResolverTimeout())
		assert.Equal(t, 5*time.Second, (&config.APIConfig{}).RecipientResolverTimeout(), "unset means default")
	})

	t.Run("custom", func(t *testing.T) {
		t.Parallel()

		cfg := &config.APIConfig{RecipientResolverTimeoutMs: 250}
		assert.Equal(t, 250*time.Millisecond, cfg.RecipientResolverTimeout())
	})

	tests := []struct {
		name          string
		timeoutMs     int
		wantErrSubstr string
	}{
		{name: "zero means default", timeoutMs: 0},
		{name: "at lower bound", timeoutMs: config.MinRecipientResolverTimeoutMs},
		{name: "at upper bound", timeoutMs: config.MaxRecipientResolverTimeoutMs},
		{name: "below minimum", timeoutMs: config.MinRecipientResolverTimeoutMs - 1, wantErrSubstr: "recipient resolver timeout must be between"},
		{name: "above maximum", timeoutMs: config.MaxRecipientResolverTimeoutMs + 1, wantErrSubstr: "recipient resolver timeout must be between"},
		{name: "negative", timeoutMs: -1, wantErrSubstr: "recipient resolver timeout must be between"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := validAPIConfig()
			cfg.RecipientResolverTimeoutMs = tc.timeoutMs

			err := cfg.Validate()

			if tc.wantErrSubstr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErrSubstr)
			}
		})
	}
}

func TestAPIConfig_EmailMentionLookupTimeout(t *testing.T) {
	t.Parallel()

	t.Run("default", func(t *testing.T) {
		t.Parallel()

		cfg := config.NewDefaultAPIConfig()
		assert.Equal(t, config.DefaultEmailMentionLookupTimeoutMs, cfg.EmailMentionLookupTimeoutMs)
		assert.Equal(t, 5*time.Second, cfg.EmailMentionLookupTimeout())
		assert.Equal(t, 5*time.Second, (&config.APIConfig{}).EmailMentionLookupTimeout(), "unset means default")
	})

	t.Run("custom", func(t *testing.T) {
		t.Parallel()

		cfg := &config.APIConfig{EmailMentionLookupTimeoutMs: 250}
		assert.Equal(t, 250*time.Millisecond, cfg.EmailMentionLookupTimeout())
	})

	tests := []struct {
		name          string
		timeoutMs     int
		wantErrSubstr string
	}{
		{name: "zero means default", timeoutMs: 0},
		{name: "at lower bound", timeoutMs: config.MinEmailMentionLookupTimeoutMs},
		{name: "at upper bound", timeoutMs: config.MaxEmailMentionLookupTimeoutMs},
		{name: "below minimum", timeoutMs: config.MinEmailMentionLookupTimeoutMs - 1, wantErrSubstr: "email mention lookup timeout must be between"},
		{name: "above maximum", timeoutMs: config.MaxEmailMentionLookupTimeoutMs + 1, wantErrSubstr: "email mention lookup timeout must be between"},
		{name: "negative", timeoutMs: -1, wantErrSubstr: "email mention lookup timeout must be between"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := validAPIConfig()
			cfg.EmailMentionLookupTimeoutMs = tc.timeoutMs

			err := cfg.Validate()

			if tc.wantErrSubstr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErrSubstr)
			}
		})
	}
}
