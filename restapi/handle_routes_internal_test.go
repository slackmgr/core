package restapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testRouteSettings returns initialized settings with routes.
func testRouteSettings(t *testing.T) *config.APISettings {
	t.Helper()

	settings := &config.APISettings{
		KeySeparators:    []string{"-"},
		StrictAlertTypes: []string{"compliance"},
		Fallback:         &config.RouteFallback{Channels: map[string]string{"default": "C000000001", "compliance": "C000000002"}},
		Routes: []*config.Route{
			{Name: "PAY", Description: "Payments", Owner: "team-pay", Domain: "Commerce", Keys: []string{"pay"}, Channels: map[string]string{"default": "C100000001", "security": "C100000002"}},
			{Name: "WEB", Keys: []string{"web*"}, Channels: map[string]string{"compliance": "C200000002"}},
		},
	}
	require.NoError(t, settings.InitAndValidate(&types.NoopLogger{}))

	return settings
}

func newRouteTestServer(t *testing.T) *Server {
	t.Helper()

	server, _, channelInfo := newTestServer(t)
	channelInfo.On("ManagedChannels").Return([]*internal.ChannelSummary{{ID: "C100000002", Name: "pay-security"}})
	server.apiSettings.Store(testRouteSettings(t))

	return server
}

func TestServer_HandleRoutes(t *testing.T) {
	t.Parallel()

	w := serve(t, newRouteTestServer(t), http.MethodGet, "/routes", "")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{
		"keySeparators": ["-"],
		"strictAlertTypes": ["compliance"],
		"fallback": {"channels": {"default": "C000000001", "compliance": "C000000002"}},
		"routes": [
			{"name": "PAY", "description": "Payments", "owner": "team-pay", "domain": "Commerce", "keys": ["pay"], "channels": {"default": "C100000001", "security": "C100000002"}},
			{"name": "WEB", "description": "", "owner": "", "domain": "", "keys": ["web*"], "channels": {"compliance": "C200000002"}}
		]
	}`, w.Body.String())
}

func TestServer_HandleRoutes_Empty(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{Fallback: &config.RouteFallback{Channels: map[string]string{"default": "C000000001"}}}
	require.NoError(t, settings.InitAndValidate(&types.NoopLogger{}))

	server, _, _ := newTestServer(t)
	server.apiSettings.Store(settings)

	w := serve(t, server, http.MethodGet, "/routes", "")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"keySeparators": [], "strictAlertTypes": [], "fallback": {"channels": {"default": "C000000001"}}, "routes": []}`, w.Body.String())
}

func TestServer_HandleRoutesMatch(t *testing.T) {
	t.Parallel()

	pay := &types.RouteResolutionRoute{Name: "PAY", Description: "Payments", Owner: "team-pay", Domain: "Commerce"}

	tests := []struct {
		name  string
		query string
		want  *types.RouteResolution
	}{
		{
			name: "route with channel name", query: "?routeKey=Pay-API&alertType=Security",
			want: &types.RouteResolution{RouteKey: "pay-api", AlertType: "security", Route: pay, MatchType: types.RouteKeyMatchPrefix, Key: "pay", ChannelType: "security", Channel: "C100000002", ChannelName: "pay-security"},
		},
		{
			name: "route with fallback channel", query: "?routeKey=pay&alertType=compliance",
			want: &types.RouteResolution{RouteKey: "pay", AlertType: "compliance", Route: pay, MatchType: types.RouteKeyMatchExact, Key: "pay", Fallback: true, ChannelType: "compliance", Channel: "C000000002"},
		},
		{
			name: "no route", query: "?routeKey=unknown",
			want: &types.RouteResolution{RouteKey: "unknown", Fallback: true, ChannelType: "default", Channel: "C000000001"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := serve(t, newRouteTestServer(t), http.MethodGet, "/routes/match"+tt.query, "")
			require.Equal(t, http.StatusOK, w.Code)

			got := &types.RouteResolution{}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), got))
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("invalid query", func(t *testing.T) {
		t.Parallel()

		tooLong := strings.Repeat("a", types.MaxRouteKeyLength+1)
		for _, query := range []string{"", "?routeKey=%20", "?routeKey=" + tooLong, "?routeKey=a&alertType=" + tooLong} {
			assert.Equal(t, http.StatusBadRequest, serve(t, newRouteTestServer(t), http.MethodGet, "/routes/match"+query, "").Code)
		}
	})
}

func TestServer_Routes_NotConfigured(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/routes", "/routes/match?routeKey=a"} {
		server, _, _ := newTestServer(t)

		w := serve(t, server, http.MethodGet, path, "")
		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.JSONEq(t, `{"error":"`+routesNotConfigured+`"}`, w.Body.String())
	}
}

func TestServer_HandleMappings_Routes(t *testing.T) {
	t.Parallel()

	server := newRouteTestServer(t)

	w := serve(t, server, http.MethodGet, "/mappings", "")
	require.Equal(t, http.StatusOK, w.Code)

	var mappings mappingsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &mappings))

	names := make([]string, 0, len(mappings.Rules))
	for _, rule := range mappings.Rules {
		names = append(names, rule.Name)
	}

	assert.Equal(t, []string{"PAY", "PAY:security", "WEB:compliance", "FALLBACK", "FALLBACK:compliance"}, names)
	assert.Equal(t, []string{"compliance"}, mappings.StrictAlertTypes)

	// The matching rule has the name of a rule in GET /mappings.
	w = serve(t, server, http.MethodGet, "/mappings/match?routeKey=pay-api&alertType=security", "")
	require.Equal(t, http.StatusOK, w.Code)

	got := &types.RouteMatch{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), got))
	assert.Equal(t, &types.RouteMatch{
		RouteKey: "pay-api", AlertType: "security", Matched: true, MatchType: types.RouteMatchPrefix, Pattern: "pay-",
		Rule: &types.RouteMatchRule{Name: "PAY:security", Description: "Payments", Owner: "team-pay", AlertType: "security", Channel: "C100000002", ChannelName: "pay-security"},
	}, got)
}

func TestServer_AlertChannels_Routes(t *testing.T) {
	t.Parallel()

	server := newRouteTestServer(t)
	settings := server.apiSettings.Load()

	for _, tt := range []struct{ routeKey, alertType, want, wantHandoff string }{
		{routeKey: "pay-api", want: "C100000001", wantHandoff: "C100000001"},
		{routeKey: "pay-api", alertType: "security", want: "C100000002", wantHandoff: "C100000002"},
		{routeKey: "pay-api", alertType: "compliance", want: "C000000002"},
		{routeKey: "unknown", want: "C000000001"},
		{want: "C000000001"},
	} {
		channel, ok := settings.Match(tt.routeKey, tt.alertType, server.logger)
		assert.True(t, ok)
		assert.Equal(t, tt.want, channel)

		// Fallback channels are not used for handoffs.
		assert.Equal(t, tt.wantHandoff, server.handoffChannel(settings, &types.Alert{RouteKey: tt.routeKey, Type: tt.alertType}))
	}
}
