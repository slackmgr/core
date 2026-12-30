package config_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	chFallback   = "C0000000001"
	chFallbackDG = "C0000000002"
	chDP         = "C1000000001"
	chDPDG       = "C1000000002"
	chDII        = "C2000000001"
	chNSA        = "C3000000001"
	chTV2NO      = "C4000000001"
	chOnlyDG     = "C5000000001"
	chWild       = "C6000000001"
)

// routeSettings returns new, uninitialized settings with routes.
func routeSettings() *config.APISettings {
	return &config.APISettings{
		KeySeparators:    []string{"-", "/"},
		StrictAlertTypes: []string{"data-governance"},
		Fallback:         &config.RouteFallback{Channels: map[string]string{"default": chFallback, "data-governance": chFallbackDG}},
		Routes: []*config.Route{
			{Name: "DP", Description: "Data platform", Owner: "team-dp", Keys: []string{"dp", "Dataplattform"}, Channels: map[string]string{"default": chDP, "Data-Governance": chDPDG}},
			{Name: "DII", Owner: "team-dii", Keys: []string{"d2", "plan"}, Channels: map[string]string{"default": chDII}},
			{Name: "NSA", Owner: "team-nsa", Keys: []string{"d2-resultatservice", "planning"}, Channels: map[string]string{"default": chNSA}},
			{Name: "TV2NO", Keys: []string{"tv2no*", "core", "*-tips-*"}, Channels: map[string]string{"default": chTV2NO}},
			{Name: "ONLY-DG", Keys: []string{"onlydg"}, Channels: map[string]string{"data-governance": chOnlyDG}},
			{Name: "WILD", Keys: []string{"*-tips", "tv2no", "*a.b"}, Channels: map[string]string{"default": chWild}},
		},
	}
}

func TestAPISettings_MatchRoute(t *testing.T) {
	t.Parallel()

	settings := routeSettings()
	require.NoError(t, settings.InitAndValidate(&mockLogger{}))

	const dg = "data-governance"

	tests := []struct {
		name      string
		routeKey  string
		alertType string

		wantRoute    string
		wantMatch    types.RouteKeyMatchType
		wantKey      string
		wantType     string
		wantFallback bool
		wantChannel  string

		// The same match, translated to a routing rule.
		wantRule      string
		wantRuleMatch types.RouteMatchType
		wantPattern   string
	}{
		{
			name: "exact", routeKey: " DP ", wantRoute: "DP", wantMatch: types.RouteKeyMatchExact, wantKey: "dp", wantType: "default", wantChannel: chDP,
			wantRule: "DP", wantRuleMatch: types.RouteMatchEquals, wantPattern: "dp",
		},
		{
			name: "prefix", routeKey: "dataplattform/foo", wantRoute: "DP", wantMatch: types.RouteKeyMatchPrefix, wantKey: "dataplattform", wantType: "default", wantChannel: chDP,
			wantRule: "DP", wantRuleMatch: types.RouteMatchPrefix, wantPattern: "dataplattform/",
		},
		{
			name: "alert type with own channel", routeKey: "dp-foo", alertType: " Data-Governance ", wantRoute: "DP", wantMatch: types.RouteKeyMatchPrefix, wantKey: "dp", wantType: dg, wantChannel: chDPDG,
			wantRule: "DP:data-governance", wantRuleMatch: types.RouteMatchPrefix, wantPattern: "dp-",
		},
		{
			name: "alert type without own channel", routeKey: "dp", alertType: "security", wantRoute: "DP", wantMatch: types.RouteKeyMatchExact, wantKey: "dp", wantType: "default", wantChannel: chDP,
			wantRule: "DP", wantRuleMatch: types.RouteMatchEquals, wantPattern: "dp",
		},
		{
			name: "strict alert type without own channel", routeKey: "d2-foo", alertType: dg, wantRoute: "DII", wantMatch: types.RouteKeyMatchPrefix, wantKey: "d2", wantType: dg, wantFallback: true, wantChannel: chFallbackDG,
			wantRule: "FALLBACK:data-governance", wantRuleMatch: types.RouteMatchAll,
		},
		{
			name: "route without default channel", routeKey: "onlydg", wantRoute: "ONLY-DG", wantMatch: types.RouteKeyMatchExact, wantKey: "onlydg", wantType: "default", wantFallback: true, wantChannel: chFallback,
			wantRule: "FALLBACK", wantRuleMatch: types.RouteMatchAll,
		},
		{
			name: "key without separator does not match", routeKey: "dpfoo", wantType: "default", wantFallback: true, wantChannel: chFallback,
			wantRule: "FALLBACK", wantRuleMatch: types.RouteMatchAll,
		},
		{
			name: "no key", wantType: "default", wantFallback: true, wantChannel: chFallback,
			wantRule: "FALLBACK", wantRuleMatch: types.RouteMatchAll,
		},
		{
			name: "no matching key, strict alert type", routeKey: "unknown", alertType: dg, wantType: dg, wantFallback: true, wantChannel: chFallbackDG,
			wantRule: "FALLBACK:data-governance", wantRuleMatch: types.RouteMatchAll,
		},
		{
			name: "longest key wins, regardless of order", routeKey: "d2-resultatservice-api", wantRoute: "NSA", wantMatch: types.RouteKeyMatchPrefix, wantKey: "d2-resultatservice", wantType: "default", wantChannel: chNSA,
			wantRule: "NSA", wantRuleMatch: types.RouteMatchPrefix, wantPattern: "d2-resultatservice-",
		},
		{
			name: "shorter key when the longer one does not match", routeKey: "d2-resultat", wantRoute: "DII", wantMatch: types.RouteKeyMatchPrefix, wantKey: "d2", wantType: "default", wantChannel: chDII,
			wantRule: "DII", wantRuleMatch: types.RouteMatchPrefix, wantPattern: "d2-",
		},
		{
			name: "planning is not plan", routeKey: "planning-x", wantRoute: "NSA", wantMatch: types.RouteKeyMatchPrefix, wantKey: "planning", wantType: "default", wantChannel: chNSA,
			wantRule: "NSA", wantRuleMatch: types.RouteMatchPrefix, wantPattern: "planning-",
		},
		{
			name: "trailing wildcard", routeKey: "tv2noplay", wantRoute: "TV2NO", wantMatch: types.RouteKeyMatchWildcard, wantKey: "tv2no*", wantType: "default", wantChannel: chTV2NO,
			wantRule: "TV2NO", wantRuleMatch: types.RouteMatchPrefix, wantPattern: "tv2no",
		},
		{
			name: "key without wildcard wins over the same text with wildcard", routeKey: "tv2no-play", wantRoute: "WILD", wantMatch: types.RouteKeyMatchPrefix, wantKey: "tv2no", wantType: "default", wantChannel: chWild,
			wantRule: "WILD", wantRuleMatch: types.RouteMatchPrefix, wantPattern: "tv2no-",
		},
		{
			name: "leading and trailing wildcard", routeKey: "x-tips-y", wantRoute: "TV2NO", wantMatch: types.RouteKeyMatchWildcard, wantKey: "*-tips-*", wantType: "default", wantChannel: chTV2NO,
			wantRule: "TV2NO", wantRuleMatch: types.RouteMatchRegex, wantPattern: "(?i)-tips-",
		},
		{
			name: "first leading wildcard wins", routeKey: "x-tips-y-tips", wantRoute: "TV2NO", wantMatch: types.RouteKeyMatchWildcard, wantKey: "*-tips-*", wantType: "default", wantChannel: chTV2NO,
			wantRule: "TV2NO", wantRuleMatch: types.RouteMatchRegex, wantPattern: "(?i)-tips-",
		},
		{
			name: "leading wildcard matches the end only", routeKey: "x-a.b", wantRoute: "WILD", wantMatch: types.RouteKeyMatchWildcard, wantKey: "*a.b", wantType: "default", wantChannel: chWild,
			wantRule: "WILD", wantRuleMatch: types.RouteMatchRegex, wantPattern: `(?i)a\.b$`,
		},
		{
			name: "leading wildcard does not match in the middle", routeKey: "x-a.b-c", wantType: "default", wantFallback: true, wantChannel: chFallback,
			wantRule: "FALLBACK", wantRuleMatch: types.RouteMatchAll,
		},
		{
			name: "leading wildcard is tried last", routeKey: "core-tips-x", wantRoute: "TV2NO", wantMatch: types.RouteKeyMatchPrefix, wantKey: "core", wantType: "default", wantChannel: chTV2NO,
			wantRule: "TV2NO", wantRuleMatch: types.RouteMatchPrefix, wantPattern: "core-",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// The second round is served from the cache.
			for range 2 {
				got, ok := settings.MatchRoute(tt.routeKey, tt.alertType, &mockLogger{})
				require.True(t, ok)

				if tt.wantRoute == "" {
					assert.Nil(t, got.Route)
				} else {
					require.NotNil(t, got.Route)
					assert.Equal(t, tt.wantRoute, got.Route.Name)
				}

				assert.Equal(t, tt.wantMatch, got.MatchType)
				assert.Equal(t, tt.wantKey, got.Key)
				assert.Equal(t, tt.wantFallback, got.Fallback)
				assert.Equal(t, tt.wantType, got.ChannelType)
				assert.Equal(t, tt.wantChannel, got.Channel)

				rule, ok := settings.MatchRule(tt.routeKey, tt.alertType, &mockLogger{})
				require.True(t, ok)
				assert.Equal(t, tt.wantRule, rule.Rule.Name)
				assert.Equal(t, tt.wantChannel, rule.Rule.Channel)
				assert.Equal(t, tt.wantRuleMatch, rule.Type)
				assert.Equal(t, tt.wantPattern, rule.Pattern)

				channel, ok := settings.Match(tt.routeKey, tt.alertType, &mockLogger{})
				assert.True(t, ok)
				assert.Equal(t, tt.wantChannel, channel)
			}
		})
	}
}

func TestAPISettings_MatchRoute_OrderIndependent(t *testing.T) {
	t.Parallel()

	settings, reversed := routeSettings(), routeSettings()
	slices.Reverse(reversed.Routes)
	require.NoError(t, settings.InitAndValidate(&mockLogger{}))
	require.NoError(t, reversed.InitAndValidate(&mockLogger{}))

	for _, key := range []string{"dp", "dp-foo", "d2-foo", "d2-resultatservice", "d2-resultatservice-x", "plan/x", "planning/x", "tv2no", "tv2nox", "core-tips-x", "unknown"} {
		want, _ := settings.MatchRoute(key, "", &mockLogger{})
		got, _ := reversed.MatchRoute(key, "", &mockLogger{})
		assert.Equal(t, want, got, key)
	}
}

func TestAPISettings_MatchRoute_WithoutSeparators(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{
		Fallback: &config.RouteFallback{Channels: map[string]string{"default": chFallback}},
		Routes:   []*config.Route{{Name: "DP", Keys: []string{"dp", "foo/"}, Channels: map[string]string{"default": chDP}}},
	}
	require.NoError(t, settings.InitAndValidate(&mockLogger{}))

	for key, want := range map[string]string{"dp": chDP, "foo/": chDP, "dp-foo": chFallback, "foo/bar": chFallback} {
		channel, ok := settings.Match(key, "", &mockLogger{})
		assert.True(t, ok)
		assert.Equal(t, want, channel, key)
	}
}

func TestAPISettings_MatchRoute_WithoutRoutes(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{RoutingRules: []*config.RoutingRule{{Name: "a", Equals: []string{"a"}, Channel: chDP}}}
	require.NoError(t, settings.InitAndValidate(&mockLogger{}))

	assert.False(t, settings.UsesRoutes())

	result, ok := settings.MatchRoute("a", "", &mockLogger{})
	assert.False(t, ok)
	assert.Nil(t, result)

	rules := settings.EffectiveRoutingRules()
	assert.Equal(t, settings.RoutingRules, rules)
	assert.NotSame(t, settings.RoutingRules[0], rules[0])
}

func TestAPISettings_MatchRoute_ReturnsCopy(t *testing.T) {
	t.Parallel()

	settings := routeSettings()
	require.NoError(t, settings.InitAndValidate(&mockLogger{}))

	result, _ := settings.MatchRoute("dp", "", &mockLogger{})
	result.Channel = "changed"
	result.Route.Keys[0] = "changed"
	result.Route.Channels["default"] = "changed"

	again, _ := settings.MatchRoute("dp", "", &mockLogger{})
	assert.Equal(t, chDP, again.Channel)
	assert.Equal(t, []string{"dp", "dataplattform"}, again.Route.Keys)
	assert.Equal(t, chDP, again.Route.Channels["default"])
}

func TestAPISettings_EffectiveRoutingRules(t *testing.T) {
	t.Parallel()

	settings := routeSettings()
	settings.Routes = []*config.Route{settings.Routes[3], settings.Routes[0], settings.Routes[4]}
	require.NoError(t, settings.InitAndValidate(&mockLogger{}))
	assert.True(t, settings.UsesRoutes())

	dp := config.RoutingRule{
		Name: "DP", Description: "Data platform", Owner: "team-dp", Equals: []string{"dp", "dataplattform"},
		HasPrefix: []string{"dp-", "dp/", "dataplattform-", "dataplattform/"}, Channel: chDP,
	}
	dpDG := dp
	dpDG.Name, dpDG.AlertType, dpDG.Channel = "DP:data-governance", "data-governance", chDPDG

	want := []*config.RoutingRule{
		{Name: "TV2NO", Equals: []string{"core"}, HasPrefix: []string{"tv2no", "core-", "core/"}, MatchesRegex: []string{"(?i)-tips-"}, Channel: chTV2NO},
		&dp,
		&dpDG,
		{Name: "ONLY-DG:data-governance", AlertType: "data-governance", Equals: []string{"onlydg"}, HasPrefix: []string{"onlydg-", "onlydg/"}, Channel: chOnlyDG},
		{Name: "FALLBACK", MatchAll: true, Channel: chFallback},
		{Name: "FALLBACK:data-governance", AlertType: "data-governance", MatchAll: true, Channel: chFallbackDG},
	}

	rules := settings.EffectiveRoutingRules()
	assert.Equal(t, want, rules)
	assert.Empty(t, settings.RoutingRules)

	// Clients validate GET /mappings as routing rules.
	translated := &config.APISettings{RoutingRules: rules, StrictAlertTypes: settings.StrictAlertTypes}
	require.NoError(t, translated.InitAndValidate(&mockLogger{}))
}

func TestAPISettings_Clone_Routes(t *testing.T) {
	t.Parallel()

	original := routeSettings()
	require.NoError(t, original.InitAndValidate(&mockLogger{}))

	// The API server clones and initializes settings that may be initialized already.
	clone, err := original.Clone()
	require.NoError(t, err)
	assert.False(t, clone.UsesRoutes(), "not initialized")
	require.NoError(t, clone.InitAndValidate(&mockLogger{}))

	assert.Equal(t, original.Routes, clone.Routes)
	assert.Equal(t, original.EffectiveRoutingRules(), clone.EffectiveRoutingRules())

	original.Routes[0].Channels["default"] = "changed"
	original.Fallback.Channels["default"] = "changed"
	assert.Equal(t, chDP, clone.Routes[0].Channels["default"])
	assert.Equal(t, chFallback, clone.Fallback.Channels["default"])
}

func TestAPISettings_Routes_JSON(t *testing.T) {
	t.Parallel()

	var settings config.APISettings

	require.NoError(t, json.Unmarshal([]byte(`{
		"keySeparators": ["-"],
		"strictAlertTypes": ["compliance"],
		"fallback": {"channels": {"default": "C0000000001", "compliance": "C0000000002"}},
		"routes": [{"name": "DP", "description": "Data platform", "owner": "team-dp", "domain": "  Data and AI ", "keys": ["dp"], "channels": {"default": "C1000000001"}}]
	}`), &settings))
	require.NoError(t, settings.InitAndValidate(&mockLogger{}))

	result, ok := settings.MatchRoute("dp-x", "", &mockLogger{})
	require.True(t, ok)
	assert.Equal(t, &config.RouteResult{
		Route:     &config.Route{Name: "DP", Description: "Data platform", Owner: "team-dp", Domain: "Data and AI", Keys: []string{"dp"}, Channels: map[string]string{"default": chDP}},
		MatchType: types.RouteKeyMatchPrefix, Key: "dp", ChannelType: "default", Channel: chDP,
	}, result)
}

func TestAPISettings_InitAndValidate_Routes(t *testing.T) {
	t.Parallel()

	setKey := func(key string) func(*config.APISettings) {
		return func(s *config.APISettings) { s.Routes[0].Keys = []string{"ok", key} }
	}
	setSeparator := func(sep string) func(*config.APISettings) {
		return func(s *config.APISettings) { s.KeySeparators = []string{"-", sep} }
	}

	const badSeparator = "must be a single character, and not a letter, digit, whitespace or '*'"

	tests := []struct {
		name   string
		mutate func(s *config.APISettings)
		want   string
	}{
		{name: "valid", mutate: func(*config.APISettings) {}},
		{name: "fallback only", mutate: func(s *config.APISettings) { s.Routes = nil }},
		{name: "multi-byte separator", mutate: setSeparator("→")},
		{name: "wildcard key may end with separator", mutate: setKey("mta/*")},
		{name: "combined with routing rules", mutate: func(s *config.APISettings) {
			s.RoutingRules = []*config.RoutingRule{{Name: "a", MatchAll: true, Channel: chDP}}
		}, want: "routingRules cannot be combined with routes, keySeparators or fallback"},
		{name: "no fallback", mutate: func(s *config.APISettings) { s.Fallback, s.StrictAlertTypes = nil, nil }, want: "fallback.channels.default is required"},
		{name: "no fallback with strict type", mutate: func(s *config.APISettings) { s.Fallback = nil }, want: "strictAlertTypes[0] (data-governance) has no channel in fallback.channels"},
		{name: "empty fallback", mutate: func(s *config.APISettings) { s.Fallback, s.StrictAlertTypes = &config.RouteFallback{}, nil }, want: "fallback.channels cannot be empty"},
		{name: "no default fallback", mutate: func(s *config.APISettings) { delete(s.Fallback.Channels, "default") }, want: "fallback.channels.default is required"},
		{name: "invalid fallback channel", mutate: func(s *config.APISettings) { s.Fallback.Channels["default"] = "#foo" }, want: "fallback.channels.default is not a valid Slack channel ID"},
		{name: "strict type without fallback", mutate: func(s *config.APISettings) { s.StrictAlertTypes = []string{"security"} }, want: "strictAlertTypes[0] (security) has no channel in fallback.channels"},
		{name: "strict default", mutate: func(s *config.APISettings) { s.StrictAlertTypes = []string{"Default"} }, want: `strictAlertTypes[0] cannot be "default"`},
		{name: "empty separator", mutate: setSeparator(""), want: `keySeparators[1] "" ` + badSeparator},
		{name: "long separator", mutate: setSeparator("--"), want: `keySeparators[1] "--" ` + badSeparator},
		{name: "wildcard separator", mutate: setSeparator("*"), want: `keySeparators[1] "*" ` + badSeparator},
		{name: "letter separator", mutate: setSeparator("ø"), want: `keySeparators[1] "ø" ` + badSeparator},
		{name: "digit separator", mutate: setSeparator("1"), want: `keySeparators[1] "1" ` + badSeparator},
		{name: "whitespace separator", mutate: setSeparator(" "), want: `keySeparators[1] " " ` + badSeparator},
		{name: "duplicate separator", mutate: setSeparator("-"), want: `keySeparators[1] "-" is not unique`},
		{name: "null route", mutate: func(s *config.APISettings) { s.Routes[1] = nil }, want: "routes[1] cannot be null"},
		{name: "empty name", mutate: func(s *config.APISettings) { s.Routes[1].Name = " " }, want: "routes[1].name cannot be empty"},
		{name: "duplicate name", mutate: func(s *config.APISettings) { s.Routes[1].Name = "DP " }, want: `routes[1].name "DP" is not unique`},
		{name: "no keys", mutate: func(s *config.APISettings) { s.Routes[1].Keys = nil }, want: "routes[1].keys cannot be empty"},
		{name: "empty key", mutate: setKey(" "), want: `routes[0].keys[1] "" cannot be empty`},
		{name: "lone wildcard", mutate: setKey("*"), want: `routes[0].keys[1] "*" matches everything: use the fallback instead`},
		{name: "double wildcard", mutate: setKey("**"), want: `routes[0].keys[1] "**" matches everything: use the fallback instead`},
		{name: "wildcard in the middle", mutate: setKey("a*b"), want: `routes[0].keys[1] "a*b" can only have '*' at the start and end`},
		{name: "key ends with separator", mutate: setKey("mta/"), want: `routes[0].keys[1] "mta/" cannot end with the key separator "/": remove it, or add '*' to match the prefix`},
		{name: "duplicate key in route", mutate: setKey("OK"), want: `routes[0].keys[1] "ok" is already used by route "DP"`},
		{name: "duplicate key in other route", mutate: func(s *config.APISettings) { s.Routes[1].Keys = []string{"DP"} }, want: `routes[1].keys[0] "dp" is already used by route "DP"`},
		{name: "no channels", mutate: func(s *config.APISettings) { s.Routes[1].Channels = nil }, want: "routes[1].channels cannot be empty"},
		{name: "empty alert type", mutate: func(s *config.APISettings) { s.Routes[1].Channels[" "] = chDP }, want: "routes[1].channels cannot have an empty alert type"},
		{name: "duplicate alert type", mutate: func(s *config.APISettings) { s.Routes[1].Channels["DEFAULT"] = chDP }, want: `routes[1].channels has more than one entry for "default"`},
		{name: "invalid channel", mutate: func(s *config.APISettings) { s.Routes[1].Channels["security"] = "" }, want: "routes[1].channels.security is not a valid Slack channel ID"},
		{name: "name clashes with translated name", mutate: func(s *config.APISettings) { s.Routes[1].Name = "DP:data-governance" }, want: `routes[1].name "DP:data-governance" clashes with another name: the routing rule name "DP:data-governance" in GET /mappings must be unique`},
		{name: "name clashes with fallback", mutate: func(s *config.APISettings) { s.Routes[1].Name = "FALLBACK" }, want: `fallback clashes with another name: the routing rule name "FALLBACK" in GET /mappings must be unique`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			settings := routeSettings()
			tt.mutate(settings)

			err := settings.InitAndValidate(&mockLogger{})
			if tt.want == "" {
				require.NoError(t, err)
				return
			}

			require.EqualError(t, err, tt.want)
		})
	}
}
