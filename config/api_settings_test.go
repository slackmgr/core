package config_test

import (
	"testing"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockLogger implements types.Logger for testing.
type mockLogger struct{}

func (m *mockLogger) Debug(_ string)                           {}
func (m *mockLogger) Debugf(_ string, _ ...any)                {}
func (m *mockLogger) Info(_ string)                            {}
func (m *mockLogger) Infof(_ string, _ ...any)                 {}
func (m *mockLogger) Error(_ string)                           {}
func (m *mockLogger) Errorf(_ string, _ ...any)                {}
func (m *mockLogger) WithField(_ string, _ any) types.Logger   { return m }
func (m *mockLogger) WithFields(_ map[string]any) types.Logger { return m }

func TestAPISettings_InitAndValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		settings    *config.APISettings
		expectError string
	}{
		{
			name:        "empty settings is valid",
			settings:    &config.APISettings{},
			expectError: "",
		},
		{
			name: "valid rule with equals",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:    "test-rule",
						Equals:  []string{"key1", "key2"},
						Channel: "C1234567890",
					},
				},
			},
			expectError: "",
		},
		{
			name: "valid rule with prefix",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:      "test-rule",
						HasPrefix: []string{"prefix-"},
						Channel:   "C1234567890",
					},
				},
			},
			expectError: "",
		},
		{
			name: "valid rule with match all",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:     "catch-all",
						MatchAll: true,
						Channel:  "C1234567890",
					},
				},
			},
			expectError: "",
		},
		{
			name: "empty rule name",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:    "",
						Equals:  []string{"key1"},
						Channel: "C1234567890",
					},
				},
			},
			expectError: "rule[0].name cannot be empty",
		},
		{
			name: "whitespace only rule name",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:    "   ",
						Equals:  []string{"key1"},
						Channel: "C1234567890",
					},
				},
			},
			expectError: "rule[0].name cannot be empty",
		},
		{
			name: "duplicate rule names",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:    "rule-1",
						Equals:  []string{"key1"},
						Channel: "C1234567890",
					},
					{
						Name:    "rule-1",
						Equals:  []string{"key2"},
						Channel: "C1234567891",
					},
				},
			},
			expectError: "rule[1].name is not unique",
		},
		{
			name: "empty equals value",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:    "test-rule",
						Equals:  []string{"key1", ""},
						Channel: "C1234567890",
					},
				},
			},
			expectError: "rule[0].equals[1] cannot be empty",
		},
		{
			name: "empty prefix value",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:      "test-rule",
						HasPrefix: []string{""},
						Channel:   "C1234567890",
					},
				},
			},
			expectError: "rule[0].hasPrefix[0] cannot be empty",
		},
		{
			name: "empty regex value",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:         "test-rule",
						MatchesRegex: []string{""},
						Channel:      "C1234567890",
					},
				},
			},
			expectError: "rule[0].matchesRegex[0] cannot be empty",
		},
		{
			name: "invalid regex",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:         "test-rule",
						MatchesRegex: []string{"[invalid"},
						Channel:      "C1234567890",
					},
				},
			},
			expectError: "failed to compile regex for rule[0]: error parsing regexp: missing closing ]: `[invalid`",
		},
		{
			name: "valid regex rule",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:         "test-rule",
						MatchesRegex: []string{"^prod-.*"},
						Channel:      "C1234567890",
					},
				},
			},
			expectError: "",
		},
		{
			name: "rule matches nothing",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:    "test-rule",
						Channel: "C1234567890",
					},
				},
			},
			expectError: "rule[0] does not match anything",
		},
		{
			name: "empty channel",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:    "test-rule",
						Equals:  []string{"key1"},
						Channel: "",
					},
				},
			},
			expectError: "rule[0].channel cannot be empty",
		},
		{
			name: "invalid channel ID format",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:    "test-rule",
						Equals:  []string{"key1"},
						Channel: "invalid",
					},
				},
			},
			expectError: "rule[0].channel is not a valid Slack channel ID",
		},
		{
			name: "channel ID too short",
			settings: &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:    "test-rule",
						Equals:  []string{"key1"},
						Channel: "C12345",
					},
				},
			},
			expectError: "rule[0].channel is not a valid Slack channel ID",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.settings.InitAndValidate(&mockLogger{})

			if tt.expectError == "" {
				assert.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Equal(t, tt.expectError, err.Error())
			}
		})
	}
}

func TestAPISettings_InitAndValidate_Idempotent(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{
		RoutingRules: []*config.RoutingRule{
			{
				Name:    "test-rule",
				Equals:  []string{"key1"},
				Channel: "C1234567890",
			},
		},
	}

	logger := &mockLogger{}

	err := settings.InitAndValidate(logger)
	require.NoError(t, err)

	// Calling again should not error (idempotent)
	err = settings.InitAndValidate(logger)
	assert.NoError(t, err)
}

func TestAPISettings_InitAndValidate_NormalizesValues(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{
		RoutingRules: []*config.RoutingRule{
			{
				Name:      "  test-rule  ",
				Owner:     "  Team Payments  ",
				AlertType: "  SECURITY  ",
				Equals:    []string{"  KEY1  ", "KEY2"},
				HasPrefix: []string{"  PREFIX-  "},
				Channel:   "  C1234567890  ",
			},
		},
	}

	err := settings.InitAndValidate(&mockLogger{})
	require.NoError(t, err)

	rule := settings.RoutingRules[0]
	assert.Equal(t, "test-rule", rule.Name)
	assert.Equal(t, "Team Payments", rule.Owner, "owner is trimmed, but keeps its case")
	assert.Equal(t, "security", rule.AlertType)
	assert.Equal(t, []string{"key1", "key2"}, rule.Equals)
	assert.Equal(t, []string{"prefix-"}, rule.HasPrefix)
	assert.Equal(t, "C1234567890", rule.Channel)
}

func TestAPISettings_Match(t *testing.T) {
	t.Parallel()
	settings := &config.APISettings{
		RoutingRules: []*config.RoutingRule{
			{
				Name:      "exact-with-type",
				AlertType: "security",
				Equals:    []string{"exact-key"},
				Channel:   "C1111111111",
			},
			{
				Name:    "exact-no-type",
				Equals:  []string{"exact-key"},
				Channel: "C2222222222",
			},
			{
				Name:      "prefix-rule",
				HasPrefix: []string{"prod-"},
				Channel:   "C3333333333",
			},
			{
				Name:         "regex-rule",
				MatchesRegex: []string{"^test-.*-end$"},
				Channel:      "C4444444444",
			},
			{
				Name:     "catch-all",
				MatchAll: true,
				Channel:  "C5555555555",
			},
		},
	}

	logger := &mockLogger{}
	err := settings.InitAndValidate(logger)
	require.NoError(t, err)

	tests := []struct {
		name            string
		routeKey        string
		alertType       string
		expectedChannel string
		expectedMatch   bool
	}{
		{
			name:            "exact match with matching alert type",
			routeKey:        "exact-key",
			alertType:       "security",
			expectedChannel: "C1111111111",
			expectedMatch:   true,
		},
		{
			name:            "exact match with non-matching alert type falls back",
			routeKey:        "exact-key",
			alertType:       "other",
			expectedChannel: "C2222222222",
			expectedMatch:   true,
		},
		{
			name:            "exact match case insensitive",
			routeKey:        "EXACT-KEY",
			alertType:       "",
			expectedChannel: "C2222222222",
			expectedMatch:   true,
		},
		{
			name:            "prefix match",
			routeKey:        "prod-service-1",
			alertType:       "",
			expectedChannel: "C3333333333",
			expectedMatch:   true,
		},
		{
			name:            "regex match",
			routeKey:        "test-something-end",
			alertType:       "",
			expectedChannel: "C4444444444",
			expectedMatch:   true,
		},
		{
			name:            "regex match case insensitive",
			routeKey:        "TEST-SOMETHING-END",
			alertType:       "",
			expectedChannel: "C4444444444",
			expectedMatch:   true,
		},
		{
			name:            "catch-all match",
			routeKey:        "unknown-key",
			alertType:       "",
			expectedChannel: "C5555555555",
			expectedMatch:   true,
		},
		{
			name:            "empty route key with catch-all",
			routeKey:        "",
			alertType:       "",
			expectedChannel: "C5555555555",
			expectedMatch:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			channel, matched := settings.Match(tt.routeKey, tt.alertType, logger)

			assert.Equal(t, tt.expectedMatch, matched)
			assert.Equal(t, tt.expectedChannel, channel)
		})
	}
}

func TestAPISettings_Match_TrimsInput(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{
		RoutingRules: []*config.RoutingRule{
			{Name: "typed", AlertType: "security", Equals: []string{"my-key"}, Channel: "C1111111111"},
			{Name: "untyped", Equals: []string{"my-key"}, Channel: "C2222222222"},
		},
	}
	require.NoError(t, settings.InitAndValidate(&mockLogger{}))

	channel, ok := settings.Match("  My-Key\t", "", &mockLogger{})
	assert.True(t, ok)
	assert.Equal(t, "C2222222222", channel)

	channel, ok = settings.Match(" my-key ", " Security ", &mockLogger{})
	assert.True(t, ok)
	assert.Equal(t, "C1111111111", channel)
}

func TestAPISettings_Match_NoRules(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{}
	logger := &mockLogger{}

	err := settings.InitAndValidate(logger)
	require.NoError(t, err)

	channel, matched := settings.Match("any-key", "", logger)

	assert.False(t, matched)
	assert.Empty(t, channel)
}

func TestAPISettings_Match_Caching(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{
		RoutingRules: []*config.RoutingRule{
			{
				Name:    "test-rule",
				Equals:  []string{"key1"},
				Channel: "C1234567890",
			},
		},
	}

	logger := &mockLogger{}
	err := settings.InitAndValidate(logger)
	require.NoError(t, err)

	// First call
	channel1, matched1 := settings.Match("key1", "", logger)
	require.True(t, matched1)
	require.Equal(t, "C1234567890", channel1)

	// Second call should use cache
	channel2, matched2 := settings.Match("key1", "", logger)
	assert.True(t, matched2)
	assert.Equal(t, "C1234567890", channel2)

	// Non-match should also be cached
	channel3, matched3 := settings.Match("unknown", "", logger)
	assert.False(t, matched3)
	assert.Empty(t, channel3)

	// Second call for non-match
	channel4, matched4 := settings.Match("unknown", "", logger)
	assert.False(t, matched4)
	assert.Empty(t, channel4)
}

func TestAPISettings_Match_Precedence(t *testing.T) {
	t.Parallel()

	// Test that exact match takes precedence over prefix, regex, and match-all
	settings := &config.APISettings{
		RoutingRules: []*config.RoutingRule{
			{
				Name:     "catch-all",
				MatchAll: true,
				Channel:  "C1111111111",
			},
			{
				Name:         "regex-rule",
				MatchesRegex: []string{"^dev-.*-test$"},
				Channel:      "C2222222222",
			},
			{
				Name:      "prefix-rule",
				HasPrefix: []string{"prod-"},
				Channel:   "C3333333333",
			},
			{
				Name:    "exact-rule",
				Equals:  []string{"prod-service"},
				Channel: "C4444444444",
			},
		},
	}

	logger := &mockLogger{}
	err := settings.InitAndValidate(logger)
	require.NoError(t, err)

	// Exact match should win over prefix, regex, and catch-all
	channel, matched := settings.Match("prod-service", "", logger)
	assert.True(t, matched)
	assert.Equal(t, "C4444444444", channel)

	// Prefix should win over regex and catch-all
	channel, matched = settings.Match("prod-other", "", logger)
	assert.True(t, matched)
	assert.Equal(t, "C3333333333", channel)

	// Regex should win over catch-all
	channel, matched = settings.Match("dev-foo-test", "", logger)
	assert.True(t, matched)
	assert.Equal(t, "C2222222222", channel)

	// Catch-all for non-matching keys
	channel, matched = settings.Match("unknown", "", logger)
	assert.True(t, matched)
	assert.Equal(t, "C1111111111", channel)
}

func TestAPISettings_Match_AlertTypePrecedence(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{
		RoutingRules: []*config.RoutingRule{
			{
				Name:      "exact-with-type",
				AlertType: "security",
				Equals:    []string{"key1"},
				Channel:   "C1111111111",
			},
			{
				Name:    "exact-no-type",
				Equals:  []string{"key1"},
				Channel: "C2222222222",
			},
		},
	}

	logger := &mockLogger{}
	err := settings.InitAndValidate(logger)
	require.NoError(t, err)

	// Matching alert type should take precedence
	channel, matched := settings.Match("key1", "security", logger)
	assert.True(t, matched)
	assert.Equal(t, "C1111111111", channel)

	// Non-matching alert type falls back to rule without alert type
	channel, matched = settings.Match("key1", "other", logger)
	assert.True(t, matched)
	assert.Equal(t, "C2222222222", channel)
}

func TestAPISettings_Match_NoCacheKeyCollisions(t *testing.T) {
	t.Parallel()

	// With a concatenated "routeKey:alertType" cache key, both lookups below would share the key "a:b:c".
	settings := &config.APISettings{
		RoutingRules: []*config.RoutingRule{
			{Name: "rule-1", AlertType: "c", Equals: []string{"a:b"}, Channel: "C1111111111"},
			{Name: "rule-2", AlertType: "b:c", Equals: []string{"a"}, Channel: "C2222222222"},
		},
	}

	logger := &mockLogger{}
	require.NoError(t, settings.InitAndValidate(logger))

	channel, matched := settings.Match("a:b", "c", logger)
	assert.True(t, matched)
	assert.Equal(t, "C1111111111", channel)

	channel, matched = settings.Match("a", "b:c", logger)
	assert.True(t, matched)
	assert.Equal(t, "C2222222222", channel)
}

func TestAPISettings_Match_Uninitialized(t *testing.T) {
	t.Parallel()

	// Settings that were never initialized have no cache, but can still be matched.
	settings := &config.APISettings{
		RoutingRules: []*config.RoutingRule{
			{Name: "rule", Equals: []string{"key"}, Channel: "C1111111111"},
		},
	}

	channel, matched := settings.Match("key", "", &mockLogger{})
	assert.True(t, matched)
	assert.Equal(t, "C1111111111", channel)
}

func TestAPISettings_MatchRule(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{
		RoutingRules: []*config.RoutingRule{
			{Name: "exact", Owner: "team-exact", Description: "Exact", Equals: []string{"other-key", "Exact-Key"}, Channel: "C1111111111"},
			{Name: "exact-typed", Owner: "team-security", AlertType: "security", Equals: []string{"exact-key"}, Channel: "C2222222222"},
			{Name: "prefix", Owner: "team-prefix", HasPrefix: []string{"stage-", "PROD-", "prod-a"}, Channel: "C3333333333"},
			{Name: "regex", MatchesRegex: []string{"^x$", "^dev-.*-test$", "^dev-"}, Channel: "C4444444444"},
			{Name: "regex-with-flag", MatchesRegex: []string{"(?i)^qa-"}, Channel: "C4444444444"},
			{Name: "catch-all", MatchAll: true, Channel: "C5555555555"},
		},
	}

	logger := &mockLogger{}
	require.NoError(t, settings.InitAndValidate(logger))

	tests := []struct {
		name          string
		routeKey      string
		alertType     string
		wantRule      string
		wantOwner     string
		wantMatchType types.RouteMatchType
		wantPattern   string
	}{
		{name: "exact match", routeKey: "exact-key", wantRule: "exact", wantOwner: "team-exact", wantMatchType: types.RouteMatchEquals, wantPattern: "exact-key"},
		{name: "exact match with alert type", routeKey: " EXACT-KEY ", alertType: "Security", wantRule: "exact-typed", wantOwner: "team-security", wantMatchType: types.RouteMatchEquals, wantPattern: "exact-key"},
		{name: "prefix match returns the first matching prefix", routeKey: "Prod-API", wantRule: "prefix", wantOwner: "team-prefix", wantMatchType: types.RouteMatchPrefix, wantPattern: "prod-"},
		{name: "regex match returns the first matching regex", routeKey: "dev-foo-test", wantRule: "regex", wantMatchType: types.RouteMatchRegex, wantPattern: "(?i)^dev-.*-test$"},
		{name: "regex match with the case flag configured", routeKey: "QA-1", wantRule: "regex-with-flag", wantMatchType: types.RouteMatchRegex, wantPattern: "(?i)^qa-"},
		{name: "catch-all match has no pattern", routeKey: "unknown", wantRule: "catch-all", wantMatchType: types.RouteMatchAll},
		{name: "empty route key matches the catch-all rule", routeKey: "  ", wantRule: "catch-all", wantMatchType: types.RouteMatchAll},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			match, matched := settings.MatchRule(tt.routeKey, tt.alertType, logger)
			require.True(t, matched)
			require.NotNil(t, match)
			require.NotNil(t, match.Rule)
			assert.Equal(t, tt.wantRule, match.Rule.Name)
			assert.Equal(t, tt.wantOwner, match.Rule.Owner)
			assert.Equal(t, tt.wantMatchType, match.Type)
			assert.Equal(t, tt.wantPattern, match.Pattern)

			// The same lookup (now cached) gives the same result.
			again, matched := settings.MatchRule(tt.routeKey, tt.alertType, logger)
			assert.True(t, matched)
			assert.Equal(t, match, again)
		})
	}

	t.Run("returns a copy of the rule", func(t *testing.T) {
		t.Parallel()

		match, matched := settings.MatchRule("exact-key", "", logger)
		require.True(t, matched)

		match.Rule.Owner = "changed"
		match.Rule.Equals[0] = "changed"

		again, _ := settings.MatchRule("exact-key", "", logger)
		assert.Equal(t, "team-exact", again.Rule.Owner)
		assert.Equal(t, []string{"other-key", "exact-key"}, again.Rule.Equals)
	})

	t.Run("no match", func(t *testing.T) {
		t.Parallel()

		noCatchAll := &config.APISettings{
			RoutingRules: []*config.RoutingRule{{Name: "exact", Equals: []string{"key"}, Channel: "C1111111111"}},
		}
		require.NoError(t, noCatchAll.InitAndValidate(logger))

		match, matched := noCatchAll.MatchRule("other", "", logger)
		assert.False(t, matched)
		assert.Nil(t, match)

		match, matched = noCatchAll.MatchRule("", "", logger)
		assert.False(t, matched)
		assert.Nil(t, match)
	})

	t.Run("no rules", func(t *testing.T) {
		t.Parallel()

		empty := &config.APISettings{}
		require.NoError(t, empty.InitAndValidate(logger))

		match, matched := empty.MatchRule("key", "", logger)
		assert.False(t, matched)
		assert.Nil(t, match)
	})
}

func TestRoutingRule_ValidChannelIDFormats(t *testing.T) {
	t.Parallel()

	validChannelIDs := []string{
		"C1234567890",     // 11 chars
		"C12345678901234", // 15 chars (max)
		"C123456789",      // 10 chars
		"CABC123DEF",      // mixed alphanumeric
	}

	for _, channelID := range validChannelIDs {
		t.Run(channelID, func(t *testing.T) {
			t.Parallel()

			settings := &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{
						Name:    "test-rule",
						Equals:  []string{"key1"},
						Channel: channelID,
					},
				},
			}

			err := settings.InitAndValidate(&mockLogger{})
			assert.NoError(t, err)
		})
	}
}

func TestAPISettings_Clone(t *testing.T) {
	t.Parallel()

	t.Run("creates independent copy of settings", func(t *testing.T) {
		t.Parallel()

		original := &config.APISettings{
			RoutingRules: []*config.RoutingRule{
				{
					Name:         "rule-1",
					Description:  "First rule",
					AlertType:    "security",
					Equals:       []string{"exact-match"},
					HasPrefix:    []string{"prefix-"},
					MatchesRegex: []string{"regex.*"},
					Channel:      "C1234567890",
				},
				{
					Name:     "rule-2",
					MatchAll: true,
					Channel:  "C0987654321",
				},
			},
		}

		clone, err := original.Clone()

		require.NoError(t, err)
		require.NotNil(t, clone)

		// Verify the clone has the same values
		require.Len(t, clone.RoutingRules, 2)
		assert.Equal(t, original.RoutingRules[0].Name, clone.RoutingRules[0].Name)
		assert.Equal(t, original.RoutingRules[0].Description, clone.RoutingRules[0].Description)
		assert.Equal(t, original.RoutingRules[0].AlertType, clone.RoutingRules[0].AlertType)
		assert.Equal(t, original.RoutingRules[0].Equals, clone.RoutingRules[0].Equals)
		assert.Equal(t, original.RoutingRules[0].HasPrefix, clone.RoutingRules[0].HasPrefix)
		assert.Equal(t, original.RoutingRules[0].MatchesRegex, clone.RoutingRules[0].MatchesRegex)
		assert.Equal(t, original.RoutingRules[0].Channel, clone.RoutingRules[0].Channel)

		assert.Equal(t, original.RoutingRules[1].Name, clone.RoutingRules[1].Name)
		assert.Equal(t, original.RoutingRules[1].MatchAll, clone.RoutingRules[1].MatchAll)
		assert.Equal(t, original.RoutingRules[1].Channel, clone.RoutingRules[1].Channel)
	})

	t.Run("modifications to original do not affect clone", func(t *testing.T) {
		t.Parallel()

		original := &config.APISettings{
			RoutingRules: []*config.RoutingRule{
				{
					Name:    "rule-1",
					Equals:  []string{"key1", "key2"},
					Channel: "C1234567890",
				},
			},
		}

		clone, err := original.Clone()
		require.NoError(t, err)

		// Modify the original
		original.RoutingRules[0].Name = "modified-name"
		original.RoutingRules[0].Equals[0] = "modified-key"
		original.RoutingRules[0].Equals = append(original.RoutingRules[0].Equals, "key3")
		original.RoutingRules = append(original.RoutingRules, &config.RoutingRule{
			Name:    "rule-2",
			Channel: "C0000000000",
		})

		// Clone should be unaffected
		assert.Equal(t, "rule-1", clone.RoutingRules[0].Name)
		assert.Equal(t, []string{"key1", "key2"}, clone.RoutingRules[0].Equals)
		assert.Len(t, clone.RoutingRules, 1)
	})

	t.Run("modifications to clone do not affect original", func(t *testing.T) {
		t.Parallel()

		original := &config.APISettings{
			RoutingRules: []*config.RoutingRule{
				{
					Name:    "rule-1",
					Equals:  []string{"key1"},
					Channel: "C1234567890",
				},
			},
		}

		clone, err := original.Clone()
		require.NoError(t, err)

		// Modify the clone
		clone.RoutingRules[0].Name = "clone-name"
		clone.RoutingRules[0].Equals[0] = "clone-key"

		// Original should be unaffected
		assert.Equal(t, "rule-1", original.RoutingRules[0].Name)
		assert.Equal(t, []string{"key1"}, original.RoutingRules[0].Equals)
	})

	t.Run("clone is not initialized", func(t *testing.T) {
		t.Parallel()

		original := &config.APISettings{
			RoutingRules: []*config.RoutingRule{
				{
					Name:    "rule-1",
					Equals:  []string{"key1"},
					Channel: "C1234567890",
				},
			},
		}

		// Initialize the original
		logger := &mockLogger{}
		err := original.InitAndValidate(logger)
		require.NoError(t, err)

		// Clone should not be initialized
		clone, err := original.Clone()
		require.NoError(t, err)

		// The clone should work after InitAndValidate is called
		err = clone.InitAndValidate(logger)
		assert.NoError(t, err)
	})

	t.Run("clone can be validated and used independently", func(t *testing.T) {
		t.Parallel()

		original := &config.APISettings{
			RoutingRules: []*config.RoutingRule{
				{
					Name:    "rule-1",
					Equals:  []string{"key1"},
					Channel: "C1234567890",
				},
			},
		}

		clone, err := original.Clone()
		require.NoError(t, err)

		// Clone should validate successfully
		logger := &mockLogger{}
		err = clone.InitAndValidate(logger)
		require.NoError(t, err)

		// Clone should be usable for matching
		channel, matched := clone.Match("key1", "", logger)
		assert.True(t, matched)
		assert.Equal(t, "C1234567890", channel)
	})

	t.Run("empty settings clone successfully", func(t *testing.T) {
		t.Parallel()

		original := &config.APISettings{}

		clone, err := original.Clone()

		require.NoError(t, err)
		require.NotNil(t, clone)
		assert.Nil(t, clone.RoutingRules)
	})

	t.Run("settings with empty routing rules clone successfully", func(t *testing.T) {
		t.Parallel()

		original := &config.APISettings{
			RoutingRules: []*config.RoutingRule{},
		}

		clone, err := original.Clone()

		require.NoError(t, err)
		require.NotNil(t, clone)
		assert.Empty(t, clone.RoutingRules)
	})
}

func TestAPISettings_InitAndValidate_StrictAlertTypes(t *testing.T) {
	t.Parallel()

	typedCatchAll := &config.RoutingRule{Name: "catch-all-dg", AlertType: "data-governance", MatchAll: true, Channel: "C1111111111"}
	catchAll := &config.RoutingRule{Name: "catch-all", MatchAll: true, Channel: "C2222222222"}
	typedExact := &config.RoutingRule{Name: "exact-dg", AlertType: "data-governance", Equals: []string{"key"}, Channel: "C3333333333"}

	tests := []struct {
		name        string
		rules       []*config.RoutingRule
		strict      []string
		expectError string
	}{
		{name: "strict type with typed match-all rule", rules: []*config.RoutingRule{typedCatchAll, catchAll}, strict: []string{"data-governance"}},
		{name: "strict type is case-insensitive and trimmed", rules: []*config.RoutingRule{typedCatchAll}, strict: []string{" Data-Governance "}},
		{name: "empty strict type", rules: []*config.RoutingRule{typedCatchAll}, strict: []string{" "}, expectError: "strictAlertTypes[0] cannot be empty"},
		{name: "duplicate strict type", rules: []*config.RoutingRule{typedCatchAll}, strict: []string{"data-governance", "DATA-GOVERNANCE"}, expectError: "strictAlertTypes[1] is not unique"},
		{name: "strict type without match-all rule", rules: []*config.RoutingRule{typedExact, catchAll}, strict: []string{"data-governance"}, expectError: "strictAlertTypes[0] (data-governance) has no match-all rule with that alert type"},
		{name: "strict type without any rule", rules: []*config.RoutingRule{catchAll}, strict: []string{"security"}, expectError: "strictAlertTypes[0] (security) has no match-all rule with that alert type"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			settings := &config.APISettings{StrictAlertTypes: tt.strict}
			for _, r := range tt.rules {
				c := *r
				settings.RoutingRules = append(settings.RoutingRules, &c)
			}

			err := settings.InitAndValidate(&mockLogger{})
			if tt.expectError != "" {
				require.EqualError(t, err, tt.expectError)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, []string{"data-governance"}, settings.StrictAlertTypes)
		})
	}
}

func TestAPISettings_Match_StrictAlertTypes(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{
		StrictAlertTypes: []string{"data-governance"},
		RoutingRules: []*config.RoutingRule{
			{Name: "ap", Equals: []string{"ap"}, HasPrefix: []string{"ap-"}, MatchesRegex: []string{"^analyse"}, Channel: "C1000000001"},
			{Name: "ap-dg", AlertType: "data-governance", HasPrefix: []string{"ap-"}, Channel: "C1000000002"},
			{Name: "di-dg", AlertType: "data-governance", MatchesRegex: []string{"^di"}, Channel: "C1000000003"},
			{Name: "di", Equals: []string{"di"}, Channel: "C1000000004"},
			{Name: "fallback-dg", AlertType: "data-governance", MatchAll: true, Channel: "C1000000005"},
			{Name: "fallback", MatchAll: true, Channel: "C1000000006"},
		},
	}

	logger := &mockLogger{}
	require.NoError(t, settings.InitAndValidate(logger))

	tests := []struct {
		name          string
		routeKey      string
		alertType     string
		wantRule      string
		wantMatchType types.RouteMatchType
	}{
		{name: "strict: typed prefix rule", routeKey: "ap-foo", alertType: "data-governance", wantRule: "ap-dg", wantMatchType: types.RouteMatchPrefix},
		{name: "strict: alert type is normalized", routeKey: "ap-foo", alertType: " Data-Governance ", wantRule: "ap-dg", wantMatchType: types.RouteMatchPrefix},
		{name: "strict: untyped equals rule skipped for later typed rule", routeKey: "di", alertType: "data-governance", wantRule: "di-dg", wantMatchType: types.RouteMatchRegex},
		{name: "strict: untyped rules at all levels skipped, typed fallback", routeKey: "ap", alertType: "data-governance", wantRule: "fallback-dg", wantMatchType: types.RouteMatchAll},
		{name: "strict: untyped regex skipped, typed fallback", routeKey: "analyse", alertType: "data-governance", wantRule: "fallback-dg", wantMatchType: types.RouteMatchAll},
		{name: "strict: unknown key goes to typed fallback", routeKey: "unknown", alertType: "data-governance", wantRule: "fallback-dg", wantMatchType: types.RouteMatchAll},
		{name: "strict: empty key goes to typed fallback", routeKey: "", alertType: "data-governance", wantRule: "fallback-dg", wantMatchType: types.RouteMatchAll},
		{name: "untyped alert unchanged", routeKey: "ap", wantRule: "ap", wantMatchType: types.RouteMatchEquals},
		{name: "untyped alert skips typed rules", routeKey: "ap-foo", wantRule: "ap", wantMatchType: types.RouteMatchPrefix},
		{name: "untyped alert uses untyped fallback", routeKey: "unknown", wantRule: "fallback", wantMatchType: types.RouteMatchAll},
		{name: "non-strict type falls back to untyped rule", routeKey: "ap-foo", alertType: "kafka-compliance", wantRule: "ap", wantMatchType: types.RouteMatchPrefix},
		{name: "non-strict type uses untyped fallback", routeKey: "unknown", alertType: "kafka-compliance", wantRule: "fallback", wantMatchType: types.RouteMatchAll},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			match, matched := settings.MatchRule(tt.routeKey, tt.alertType, logger)
			require.True(t, matched)
			assert.Equal(t, tt.wantRule, match.Rule.Name)
			assert.Equal(t, tt.wantMatchType, match.Type)

			channel, matched := settings.Match(tt.routeKey, tt.alertType, logger)
			assert.True(t, matched)
			assert.Equal(t, match.Rule.Channel, channel)
		})
	}
}

func TestAPISettings_Clone_StrictAlertTypes(t *testing.T) {
	t.Parallel()

	original := &config.APISettings{StrictAlertTypes: []string{"data-governance"}}

	clone, err := original.Clone()
	require.NoError(t, err)
	assert.Equal(t, original.StrictAlertTypes, clone.StrictAlertTypes)

	original.StrictAlertTypes[0] = "changed"
	assert.Equal(t, []string{"data-governance"}, clone.StrictAlertTypes)
}
