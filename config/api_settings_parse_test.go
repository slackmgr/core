package config_test

import (
	"strings"
	"testing"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const parseSettings = `
keySeparators: ["-", "/"]
strictAlertTypes: [compliance]
fallback:
  channels: {default: C0000000001, compliance: C0000000002}
routes:
  - name: A
    owner: A
    domain: X
    keys: [a, "*-a"]
    channels: {default: C1000000001, compliance: C1000000002}
  - name: B
    owner: B
    keys: [b]
    channels: {default: C2000000001}
`

func TestParseAPISettings(t *testing.T) {
	t.Parallel()

	settings, err := config.ParseAPISettings([]byte(parseSettings), &types.NoopLogger{})
	require.NoError(t, err)

	channel, ok := settings.Match("a-foo", "compliance", &types.NoopLogger{})
	assert.True(t, ok, "the settings are initialized")
	assert.Equal(t, "C1000000002", channel)
	assert.Empty(t, settings.Warnings())
}

func TestParseAPISettingsAccepts(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, data string }{
		{name: "empty file"},
		{name: "only comments", data: "# nothing\n"},
		{name: "only document start", data: "---\n"},
		{name: "document start", data: "---\n" + parseSettings},
		{name: "words that are booleans in old YAML versions", data: strings.Replace(parseSettings, "[b]", "[no, on, y]", 1)},
		{name: "match all", data: "routingRules: [{name: A, matchAll: true, channel: C1000000001}]"},
		{name: "anchors and merge keys", data: `
fallback: {channels: &c {default: C0000000001}}
routes: [{name: A, keys: [a], channels: {<<: *c, other: C1000000001}}]`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := config.ParseAPISettings([]byte(tt.data), &types.NoopLogger{})
			assert.NoError(t, err)
		})
	}
}

func TestParseAPISettingsRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		old, new string // Replacement in parseSettings. Appended if old is empty.
		want     string
	}{
		{name: "invalid YAML", new: "\n\t- a", want: "failed to parse settings"},
		{name: "unknown top level field", old: "keySeparators", new: "keySeperators", want: "line 2: field keySeperators not found"},
		{name: "unknown route field", old: "owner: B", new: "onwer: B", want: "field onwer not found"},
		{name: "unknown fallback field", old: "  channels: {default: C0000000001", new: "  channel: {default: C0000000001", want: "field channel not found"},
		{name: "wrong case", old: "owner: B", new: "Owner: B", want: "field Owner not found"},
		{name: "duplicate field", old: "owner: B", new: "name: C", want: `mapping key "name" already defined`},
		{name: "duplicate alert type", old: "{default: C2000000001}", new: "{default: C2000000001, default: C3000000001}", want: `mapping key "default" already defined`},
		{name: "text instead of list", old: "[b]", new: "b", want: "cannot unmarshal"},
		{name: "number", old: "[b]", new: "[0123]", want: "0123 is not text in YAML (!!int): put it in quotes"},
		{name: "boolean", old: "[b]", new: "[true]", want: "true is not text in YAML (!!bool)"},
		{name: "date", old: "[b]", new: "[2026-01-02]", want: "2026-01-02 is not text"},
		{name: "number as alert type", old: "{default: C2000000001}", new: "{1: C2000000001}", want: "1 is not text"},
		{name: "null in list", old: "[b]", new: "[b, ]\n    description:", want: "missing value"},
		{name: "strict alert types without value", old: "strictAlertTypes: [compliance]", new: "strictAlertTypes:", want: "line 3: missing value"},
		{name: "second document", new: "---\nroutes: []\n", want: "more than one YAML document"},
		{name: "duplicate key", old: "[b]", new: "[A]", want: `"a" is already used by route "A"`},
		{name: "duplicate name", old: "name: B", new: "name: A", want: "is not unique"},
		{name: "missing name", old: "name: B", new: "description: B", want: "routes[1].name cannot be empty"},
		{name: "missing keys", old: "    keys: [b]\n", want: "routes[1].keys cannot be empty"},
		{name: "missing channels", old: "    channels: {default: C2000000001}\n", want: "routes[1].channels cannot be empty"},
		{name: "channel name", old: "C2000000001", new: "bcompliance", want: "channels.default is not a valid Slack channel ID"},
		{name: "user ID", old: "C2000000001", new: "U2000000001", want: "not a valid Slack channel ID"},
		{name: "channel name in access rule", new: "accessRules: [{name: A, principals: [a], channels: [compliance]}]", want: `channels[0] "compliance" is not a valid Slack channel ID`},
		{name: "lowercase channel ID in access rule", new: "accessRules: [{name: A, principals: [a], channels: [c1000000001]}]", want: `channels[0] "c1000000001" is not a valid Slack channel ID`},
		{name: "no default fallback", old: "default: C0000000001, ", want: "fallback.channels.default is required"},
		{name: "strict type without fallback", old: ", compliance: C0000000002", want: "(compliance) has no channel in fallback.channels"},
		{name: "invalid separator", old: `["-", "/"]`, new: `["--"]`, want: "must be a single character"},
		{name: "duplicate separator", old: `["-", "/"]`, new: `["-", "-"]`, want: "is not unique"},
		{name: "both formats", new: "routingRules: [{name: A, matchAll: true, channel: C1000000001}]", want: "cannot be combined"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			data := parseSettings + tt.new
			if tt.old != "" {
				require.Contains(t, parseSettings, tt.old)
				data = strings.Replace(parseSettings, tt.old, tt.new, 1)
			}

			settings, err := config.ParseAPISettings([]byte(data), &types.NoopLogger{})
			require.ErrorContains(t, err, tt.want)
			assert.Nil(t, settings)
		})
	}
}

func TestParseAPISettingsReturnsAllParseErrors(t *testing.T) {
	t.Parallel()

	_, err := config.ParseAPISettings([]byte("routes:\n  - foo: a\n  - bar: b\n"), &types.NoopLogger{})
	require.ErrorContains(t, err, "line 2: field foo")
	require.ErrorContains(t, err, "line 3: field bar")
}

func TestInitAndValidateNullRoutingRule(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{RoutingRules: []*config.RoutingRule{nil}}
	assert.ErrorContains(t, settings.InitAndValidate(&types.NoopLogger{}), "rule[0] cannot be null")
}

func TestWarnings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		old, new string // Replacement in parseSettings.
		want     string
	}{
		{name: "no separators", old: `keySeparators: ["-", "/"]`, want: "there are no keySeparators"},
		{name: "no owner", old: "    owner: B\n", want: `route "B" has no owner`},
		{name: "no default channel", old: "{default: C2000000001}", new: "{compliance: C2000000001}", want: `route "B" has no default channel`},
		{name: "space in key", old: "[b]", new: `["b c"]`, want: `has the key "b c"`},
		{name: "invisible character in key", old: "[b]", new: `["b\u200bc"]`, want: `has the key "b\u200bc"`},
		{name: "regular expression in key", old: "[b]", new: `["^b"]`, want: `has the key "^b"`},
		{name: "misspelled strict type", old: "{default: C2000000001}", new: "{default: C2000000001, compliances: C2000000002}", want: `"compliances": is it a misspelling of "compliance"?`},
		{name: "misspelled default", old: "{default: C2000000001}", new: "{defaults: C2000000001, default: C2000000002}", want: `misspelling of "default"`},
		{name: "strict type in default channel", old: "C1000000002", new: "C1000000001", want: `route "A" uses its default channel for the strict alert type "compliance"`},
		{name: "strict type in default fallback", old: "C0000000002", new: "C0000000001", want: "fallback uses its default channel"},
		{name: "unused strict type", old: ", compliance: C1000000002", want: "no route has a channel for the strict alert type"},
		{name: "shared channel", old: "C2000000001", new: "C1000000001", want: `"A" and "B" have different owners, but both use the channel C1000000001`},
		{name: "names different in case", old: "name: B", new: "name: a", want: `route names "A" and "a"`},
		{name: "owners different in case", old: "owner: B", new: "owner: a", want: `owners "A" and "a"`},
		{name: "domains different in case", old: "owner: B", new: "owner: B\n    domain: x", want: `domains "X" and "x"`},
		{name: "unreachable wildcard", old: "[b]", new: `[b, "*-b-a"]`, want: `the key "*-b-a" of route "B" never matches: "*-a" of route "A"`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.Contains(t, parseSettings, tt.old)

			settings, err := config.ParseAPISettings([]byte(strings.Replace(parseSettings, tt.old, tt.new, 1)), &types.NoopLogger{})
			require.NoError(t, err)

			warnings := settings.Warnings()
			require.Len(t, warnings, 1)
			assert.Contains(t, warnings[0], tt.want)
		})
	}
}

func TestWarningsNotGiven(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, old, new string }{
		{name: "similar alert types that are not strict", old: "{default: C2000000001}", new: "{default: C2000000001, test-1: C2000000002, test-2: C2000000003}"},
		{name: "shared channel with the same owner", old: "    owner: B\n    keys: [b]\n    channels: {default: C2000000001}", new: "    owner: A\n    keys: [b]\n    channels: {default: C1000000001}"},
		{name: "same domain with different owners", old: "owner: B", new: "owner: B\n    domain: X"},
		{name: "route with the fallback channel", old: "C2000000001", new: "C0000000001"},
		{name: "wildcard that matches more than an earlier one", old: "[b]", new: `[b, "*-b-a*"]`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.Contains(t, parseSettings, tt.old)

			settings, err := config.ParseAPISettings([]byte(strings.Replace(parseSettings, tt.old, tt.new, 1)), &types.NoopLogger{})
			require.NoError(t, err)
			assert.Empty(t, settings.Warnings())
		})
	}
}

func TestWarningsRoutingRules(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, data, want string }{
		{name: "empty", want: "there are no routes or routing rules"},
		{name: "no match-all rule", data: "routingRules: [{name: A, equals: [a], channel: C1000000001}]", want: "there is no match-all rule"},
		{name: "only fallback", data: "fallback: {channels: {default: C1000000001}}", want: "there are no routes: all alerts"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			settings, err := config.ParseAPISettings([]byte(tt.data), &types.NoopLogger{})
			require.NoError(t, err)

			warnings := settings.Warnings()
			require.Len(t, warnings, 1)
			assert.Contains(t, warnings[0], tt.want)
		})
	}
}
