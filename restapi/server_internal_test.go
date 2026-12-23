package restapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/slack-go/slack"
	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

// --- Mocks ---

type mockLogger struct {
	mock.Mock
}

func (m *mockLogger) Debug(msg string)                              {}
func (m *mockLogger) Debugf(format string, args ...any)             {}
func (m *mockLogger) Info(msg string)                               {}
func (m *mockLogger) Infof(format string, args ...any)              {}
func (m *mockLogger) Error(msg string)                              {}
func (m *mockLogger) Errorf(format string, args ...any)             {}
func (m *mockLogger) WithField(key string, value any) types.Logger  { return m }
func (m *mockLogger) WithFields(fields map[string]any) types.Logger { return m }

type mockFifoQueueProducer struct {
	mock.Mock
}

func (m *mockFifoQueueProducer) Send(ctx context.Context, slackChannelID, dedupID, body string) error {
	args := m.Called(ctx, slackChannelID, dedupID, body)
	return args.Error(0)
}

type mockChannelInfoProvider struct {
	mock.Mock
}

type mockSlackClient struct {
	mock.Mock
}

func (m *mockSlackClient) GetChannelInfo(ctx context.Context, channelID string) (*slack.Channel, error) {
	args := m.Called(ctx, channelID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	channel, ok := args.Get(0).(*slack.Channel)
	if !ok {
		return nil, args.Error(1)
	}

	return channel, args.Error(1)
}

func (m *mockSlackClient) GetUserIDsInChannel(ctx context.Context, channelID string) (map[string]struct{}, error) {
	args := m.Called(ctx, channelID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	userIDs, ok := args.Get(0).(map[string]struct{})
	if !ok {
		return nil, args.Error(1)
	}

	return userIDs, args.Error(1)
}

func (m *mockSlackClient) BotIsInChannel(ctx context.Context, channelID string) (bool, error) {
	args := m.Called(ctx, channelID)
	return args.Bool(0), args.Error(1)
}

func (m *mockSlackClient) ListBotChannels(ctx context.Context) ([]*internal.ChannelSummary, error) {
	args := m.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	channels, ok := args.Get(0).([]*internal.ChannelSummary)
	if !ok {
		return nil, args.Error(1)
	}

	return channels, args.Error(1)
}

func (m *mockSlackClient) LookupUserIDByEmail(ctx context.Context, email string) (string, error) {
	args := m.Called(ctx, email)
	return args.String(0), args.Error(1)
}

func (m *mockSlackClient) LookupUserIDByEmailNoWait(ctx context.Context, email string) (string, error) {
	args := m.Called(ctx, email)
	return args.String(0), args.Error(1)
}

func (m *mockSlackClient) ListUserGroupHandlesNoWait(ctx context.Context) (map[string]string, error) {
	args := m.Called(ctx)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	handles, _ := args.Get(0).(map[string]string)

	return handles, args.Error(1)
}

func (m *mockSlackClient) OpenDirectMessage(ctx context.Context, userID string) (string, error) {
	args := m.Called(ctx, userID)
	return args.String(0), args.Error(1)
}

func (m *mockChannelInfoProvider) GetChannelInfo(ctx context.Context, channel string) (*ChannelInfo, error) {
	args := m.Called(ctx, channel)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}

	info, ok := args.Get(0).(*ChannelInfo)
	if !ok {
		return nil, args.Error(1)
	}

	return info, args.Error(1)
}

func (m *mockChannelInfoProvider) MapChannelNameToIDIfNeeded(channelName string) string {
	args := m.Called(channelName)
	return args.String(0)
}

func (m *mockChannelInfoProvider) ManagedChannels() []*internal.ChannelSummary {
	args := m.Called()
	if args.Get(0) == nil {
		return nil
	}

	channels, ok := args.Get(0).([]*internal.ChannelSummary)
	if !ok {
		return nil
	}

	return channels
}

// --- Test Helpers ---

// assertJSONError verifies that the response is a JSON error with the expected content-type
// and that the error message contains the expected substring.
func assertJSONError(t *testing.T, w *httptest.ResponseRecorder, expectedContains string) {
	t.Helper()

	// Verify Content-Type header
	contentType := w.Header().Get("Content-Type")
	assert.Contains(t, contentType, "application/json", "expected JSON content-type")

	// Parse the JSON response
	var errResp errorResponse
	err := json.Unmarshal(w.Body.Bytes(), &errResp)
	require.NoError(t, err, "response should be valid JSON")

	// Verify the error field contains the expected substring
	assert.Contains(t, errResp.Error, expectedContains, "error message should contain expected text")
}

func newTestServer(t *testing.T) (*Server, *mockFifoQueueProducer, *mockChannelInfoProvider) {
	t.Helper()

	logger := &mockLogger{}
	queue := &mockFifoQueueProducer{}
	channelInfo := &mockChannelInfoProvider{}

	cfg := &config.APIConfig{
		RestPort:               "8080",
		MaxUsersInAlertChannel: 1000,
		ShutdownTimeoutMs:      config.DefaultShutdownTimeoutMs,
		RateLimitPerAlertChannel: &config.RateLimitConfig{
			AlertsPerSecond: 10,
			AllowedBurst:    100,
		},
	}

	server := New(queue, logger, cfg)
	server.setChannelInfoProvider(channelInfo)
	server.apiSettings.Store(&config.APISettings{})

	return server, queue, channelInfo
}

// failingAlertRateLimiter is an AlertRateLimiter that always fails.
type failingAlertRateLimiter struct{}

func (failingAlertRateLimiter) TakeAll(_ context.Context, _ map[string]int, _ config.RateLimitConfig) (map[string]RateLimitResult, error) {
	return nil, errors.New("redis unavailable")
}

// --- Tests ---

func TestServer_HandlePing(t *testing.T) {
	t.Parallel()

	t.Run("returns 200 OK", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		router := gin.New()
		router.GET("/ping", server.ping)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ping", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("returns custom status code", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		router := gin.New()
		router.GET("/ping", server.ping)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ping?status=503", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	})

	t.Run("ignores invalid status code", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		router := gin.New()
		router.GET("/ping", server.ping)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ping?status=9999", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
	})
}

func TestServer_HandleChannels(t *testing.T) {
	t.Parallel()

	t.Run("returns channel list", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)

		channels := []*internal.ChannelSummary{
			{ID: "C123", Name: "general"},
			{ID: "C456", Name: "random"},
		}
		channelInfo.On("ManagedChannels").Return(channels)

		router := gin.New()
		router.GET("/channels", server.handleChannels)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/channels", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

		var result []*internal.ChannelSummary
		err := json.Unmarshal(w.Body.Bytes(), &result)
		require.NoError(t, err)
		assert.Len(t, result, 2)
		assert.Equal(t, "C123", result[0].ID)
	})

	t.Run("returns empty array when no channels", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("ManagedChannels").Return([]*internal.ChannelSummary{})

		router := gin.New()
		router.GET("/channels", server.handleChannels)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/channels", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "[]", w.Body.String())
	})

	t.Run("returns empty array when channel list is not loaded", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("ManagedChannels").Return(nil)

		router := gin.New()
		router.GET("/channels", server.handleChannels)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/channels", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "[]", w.Body.String())
	})
}

func TestServer_HandleMappings(t *testing.T) {
	t.Parallel()

	getMappings := func(t *testing.T, server *Server) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()

		router := gin.New()
		router.GET("/mappings", server.handleMappings)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mappings", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))

		return w, body
	}

	t.Run("returns routing rules", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.apiSettings.Store(&config.APISettings{
			RoutingRules: []*config.RoutingRule{
				{
					Name:         "test-rule",
					Description:  "Test rule",
					Owner:        "Team Test",
					Equals:       []string{"test"},
					HasPrefix:    []string{"prefix-"},
					MatchesRegex: []string{"^re-.*$"},
					Channel:      "C123456789",
				},
				{Name: "catch-all", MatchAll: true, Channel: "C987654321"},
			},
		})

		w, body := getMappings(t, server)

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Header().Get("Content-Type"), "application/json")
		require.Len(t, body, 2)
		assert.Equal(t, []any{}, body["strictAlertTypes"], "always an array, never null")

		rules, ok := body["rules"].([]any)
		require.True(t, ok)
		require.Len(t, rules, 2)

		assert.Equal(t, map[string]any{
			"name":         "test-rule",
			"description":  "Test rule",
			"owner":        "Team Test",
			"alertType":    "",
			"equals":       []any{"test"},
			"hasPrefix":    []any{"prefix-"},
			"matchesRegex": []any{"^re-.*$"},
			"channel":      "C123456789",
			"matchAll":     false,
		}, rules[0])

		assert.Equal(t, map[string]any{
			"name":         "catch-all",
			"description":  "", // no fallback to the rule name
			"owner":        "", // no default owner
			"alertType":    "",
			"equals":       nil,
			"hasPrefix":    nil,
			"matchesRegex": nil,
			"channel":      "C987654321",
			"matchAll":     true,
		}, rules[1])
	})

	t.Run("returns strict alert types", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.apiSettings.Store(&config.APISettings{
			StrictAlertTypes: []string{"data-governance"},
			RoutingRules: []*config.RoutingRule{
				{Name: "fallback-dg", AlertType: "data-governance", MatchAll: true, Channel: "C123456789"},
			},
		})

		_, body := getMappings(t, server)

		assert.Equal(t, []any{"data-governance"}, body["strictAlertTypes"])
	})

	t.Run("includes rules restricted to an alert type", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.apiSettings.Store(&config.APISettings{
			RoutingRules: []*config.RoutingRule{
				{Name: "typed", AlertType: "security", Equals: []string{"test"}, Channel: "C123456789"},
				{Name: "untyped", Equals: []string{"test"}, Channel: "C987654321"},
			},
		})

		_, body := getMappings(t, server)

		rules, ok := body["rules"].([]any)
		require.True(t, ok)
		require.Len(t, rules, 2)

		typed, ok := rules[0].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "typed", typed["name"])
		assert.Equal(t, "security", typed["alertType"])

		untyped, ok := rules[1].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "untyped", untyped["name"])
		assert.Empty(t, untyped["alertType"])
	})

	t.Run("returns empty rules list when no rules exist", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)

		_, body := getMappings(t, server)

		assert.Equal(t, []any{}, body["rules"])
	})
}

func TestServer_HandleMappingsMatch(t *testing.T) {
	t.Parallel()

	newServer := func(t *testing.T) *Server {
		t.Helper()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("ManagedChannels").Return([]*internal.ChannelSummary{
			{ID: "C111111111", Name: "payments-alerts"},
			{ID: "C222222222", Name: "security-alerts"},
		})

		settings := &config.APISettings{
			RoutingRules: []*config.RoutingRule{
				{Name: "payments", Description: "Payments alerts", Owner: "Team Payments", HasPrefix: []string{"payments-"}, Channel: "C111111111"},
				{Name: "payments-security", Owner: "Team Security", AlertType: "security", HasPrefix: []string{"payments-"}, Channel: "C222222222"},
				{Name: "exact", Equals: []string{"exact-key"}, Channel: "C333333333"},
				{Name: "regex", MatchesRegex: []string{"^dev-.*$"}, Channel: "C111111111"},
				{Name: "catch-all", MatchAll: true, Channel: "C444444444"},
			},
		}
		require.NoError(t, settings.InitAndValidate(&types.NoopLogger{}))
		server.apiSettings.Store(settings)

		return server
	}

	get := func(t *testing.T, server *Server, query string) *httptest.ResponseRecorder {
		t.Helper()

		router := gin.New()
		router.GET("/mappings/match", server.handleMappingsMatch)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mappings/match"+query, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		return w
	}

	tests := []struct {
		name  string
		query string
		want  *types.RouteMatch
	}{
		{
			name:  "prefix match with owner and channel name",
			query: "?routeKey=Payments-API",
			want: &types.RouteMatch{
				RouteKey: "payments-api", Matched: true, MatchType: types.RouteMatchPrefix, Pattern: "payments-",
				Rule: &types.RouteMatchRule{
					Name: "payments", Description: "Payments alerts", Owner: "Team Payments",
					Channel: "C111111111", ChannelName: "payments-alerts",
				},
			},
		},
		{
			name:  "alert type selects typed rule",
			query: "?routeKey=payments-api&alertType=%20Security%20",
			want: &types.RouteMatch{
				RouteKey: "payments-api", AlertType: "security", Matched: true, MatchType: types.RouteMatchPrefix, Pattern: "payments-",
				Rule: &types.RouteMatchRule{
					Name: "payments-security", Owner: "Team Security", AlertType: "security",
					Channel: "C222222222", ChannelName: "security-alerts",
				},
			},
		},
		{
			name:  "exact match without owner, in an unmanaged channel",
			query: "?routeKey=exact-key",
			want: &types.RouteMatch{
				RouteKey: "exact-key", Matched: true, MatchType: types.RouteMatchEquals, Pattern: "exact-key",
				Rule: &types.RouteMatchRule{Name: "exact", Channel: "C333333333"},
			},
		},
		{
			name:  "regex match with escaped route key",
			query: "?routeKey=dev-a%2Fb%26c",
			want: &types.RouteMatch{
				RouteKey: "dev-a/b&c", Matched: true, MatchType: types.RouteMatchRegex, Pattern: "(?i)^dev-.*$",
				Rule: &types.RouteMatchRule{Name: "regex", Channel: "C111111111", ChannelName: "payments-alerts"},
			},
		},
		{
			name:  "catch-all match",
			query: "?routeKey=unknown",
			want: &types.RouteMatch{
				RouteKey: "unknown", Matched: true, MatchType: types.RouteMatchAll,
				Rule: &types.RouteMatchRule{Name: "catch-all", Channel: "C444444444"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := get(t, newServer(t), tt.query)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

			got := &types.RouteMatch{}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), got))
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("no match", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		settings := &config.APISettings{
			RoutingRules: []*config.RoutingRule{{Name: "exact", Equals: []string{"exact-key"}, Channel: "C333333333"}},
		}
		require.NoError(t, settings.InitAndValidate(&types.NoopLogger{}))
		server.apiSettings.Store(settings)

		w := get(t, server, "?routeKey=other")
		require.Equal(t, http.StatusOK, w.Code)
		assert.JSONEq(t, `{"routeKey":"other","alertType":"","matched":false}`, w.Body.String())
	})

	invalid := []struct {
		name      string
		query     string
		wantError string
	}{
		{name: "missing route key", query: "", wantError: "The routeKey query parameter is required"},
		{name: "blank route key", query: "?routeKey=%20%20", wantError: "The routeKey query parameter is required"},
		{name: "route key too long", query: "?routeKey=" + strings.Repeat("a", types.MaxRouteKeyLength+1), wantError: "The routeKey query parameter cannot be longer than 1000 characters"},
		{name: "alert type too long", query: "?routeKey=a&alertType=" + strings.Repeat("a", types.MaxRouteKeyLength+1), wantError: "The alertType query parameter cannot be longer than 1000 characters"},
	}

	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := get(t, newServer(t), tt.query)
			require.Equal(t, http.StatusBadRequest, w.Code)
			assert.JSONEq(t, `{"error":"`+tt.wantError+`"}`, w.Body.String())
		})
	}

	t.Run("accepts route key of maximum length", func(t *testing.T) {
		t.Parallel()

		w := get(t, newServer(t), "?routeKey="+strings.Repeat("a", types.MaxRouteKeyLength))
		assert.Equal(t, http.StatusOK, w.Code)
	})
}

func TestServer_RegisterRoutes(t *testing.T) {
	t.Parallel()

	server, _, _ := newTestServer(t)
	engine := gin.New()
	server.registerRoutes(engine)

	routes := make(map[string]struct{})
	for _, r := range engine.Routes() {
		routes[r.Method+" "+r.Path] = struct{}{}
	}

	expected := []string{
		"POST /alert",
		"POST /alert/:slackChannelId",
		"POST /alerts",
		"POST /alerts/:slackChannelId",
		"POST /slackalert",
		"POST /slackalert/:slackChannelId",
		"POST /slackalerts",
		"POST /slackalerts/:slackChannelId",
		"POST /prometheus-alert",
		"POST /prometheus-alert/:slackChannelId",
		"POST /alerts-test",
		"POST /alerts-test/:slackChannelId",
		"GET /mappings",
		"GET /mappings/match",
		"GET /routes",
		"GET /routes/match",
		"GET /channels",
		"GET /ping",
		"GET /openapi.yaml",
	}

	for _, route := range expected {
		assert.Contains(t, routes, route)
	}

	assert.Len(t, routes, len(expected))
	assert.NotContains(t, routes, "GET /", "GET / is only registered with a root redirect URL")
}

func TestServer_RootRedirect(t *testing.T) {
	t.Parallel()

	t.Run("redirects GET / to the configured URL", func(t *testing.T) {
		t.Parallel()

		for _, target := range []string{"/dashboard", "/dashboard/?tab=overview", "https://example.com/dashboard"} {
			server, _, _ := newTestServer(t)
			server.cfg.RootRedirectURL = target

			w := serve(t, server, http.MethodGet, "/", "")

			assert.Equal(t, http.StatusFound, w.Code, target)
			assert.Equal(t, target, w.Header().Get("Location"))
		}
	})

	t.Run("keeps other routes", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.cfg.RootRedirectURL = "/dashboard"

		w := serve(t, server, http.MethodGet, "/ping", "")

		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "pong", w.Body.String())
	})

	t.Run("has no route for / when not configured", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)

		w := serve(t, server, http.MethodGet, "/", "")

		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.Empty(t, w.Header().Get("Location"))
	})

	t.Run("needs no credentials when authentication is enabled", func(t *testing.T) {
		t.Parallel()

		server, metrics := newAuthTestServer(t)
		server.cfg.RootRedirectURL = "/dashboard"

		w := serve(t, server, http.MethodGet, "/", "")

		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/dashboard", w.Header().Get("Location"))
		// The redirect does not go through the auth middleware.
		for _, result := range allAuthResults {
			assert.InDelta(t, 0.0, metrics.counter(httpAuthRequestsMetric, result), 0, result)
		}
	})
}

func TestServer_LegacyAlertRoutes(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"/slackalert", "/slackalerts"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			server, queue, channelInfo := newTestServer(t)
			channelInfo.On("MapChannelNameToIDIfNeeded", "C123456789").Return("C123456789")
			channelInfo.On("GetChannelInfo", mock.Anything, "C123456789").Return(&ChannelInfo{
				ChannelExists:      true,
				ManagerIsInChannel: true,
			}, nil)
			queue.On("Send", mock.Anything, "C123456789", mock.Anything, mock.Anything).Return(nil)

			engine := gin.New()
			server.registerRoutes(engine)

			body := `{"alerts":[{"slackChannelId":"C123456789","header":"Test","severity":"error"}]}`
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)

			assert.Equal(t, http.StatusAccepted, w.Code)
			queue.AssertNumberOfCalls(t, "Send", 1)
		})
	}
}

func TestServer_HandleAlerts_Validation(t *testing.T) {
	t.Parallel()

	t.Run("returns 400 for empty body", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", nil)
		req.Header.Set("Content-Type", "application/json")
		req.ContentLength = 0
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "POST body")
	})

	t.Run("returns 400 for empty body when ErrorReportChannelID is set", func(t *testing.T) {
		t.Parallel()

		server, queue, _ := newTestServer(t)
		server.cfg.ErrorReportChannelID = "C-errors"
		queue.On("Send", mock.Anything, "C-errors", mock.Anything, mock.Anything).Return(nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", nil)
		req.Header.Set("Content-Type", "application/json")
		req.ContentLength = 0
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "POST body")
	})

	t.Run("returns 400 for invalid JSON", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader([]byte("invalid json")))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "parse")
	})

	t.Run("returns 400 for empty alerts array", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		body := `[]`
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "no alerts")
	})
}

func TestServer_HandleAlerts_Success(t *testing.T) {
	t.Parallel()

	t.Run("accepts valid alert and queues it", func(t *testing.T) {
		t.Parallel()

		server, queue, channelInfo := newTestServer(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)
		queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		alert := types.Alert{
			SlackChannelID: "C123",
			Header:         "Test Alert",
		}
		body, err := json.Marshal(alert)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusAccepted, w.Code)
		queue.AssertCalled(t, "Send", mock.Anything, "C123", mock.Anything, mock.Anything)
	})

	t.Run("uses channel ID from URL parameter", func(t *testing.T) {
		t.Parallel()

		server, queue, channelInfo := newTestServer(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C456").Return("C456")
		channelInfo.On("GetChannelInfo", mock.Anything, "C456").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)
		queue.On("Send", mock.Anything, "C456", mock.Anything, mock.Anything).Return(nil)

		router := gin.New()
		router.POST("/alert/:slackChannelId", server.handleAlerts)

		alert := types.Alert{Header: "Test Alert"}
		body, err := json.Marshal(alert)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert/C456", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusAccepted, w.Code)
		queue.AssertCalled(t, "Send", mock.Anything, "C456", mock.Anything, mock.Anything)
	})
}

func TestServer_HandleAlerts_ChannelValidation(t *testing.T) {
	t.Parallel()

	t.Run("returns 400 for non-existent channel", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists: false,
		}, nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		alert := types.Alert{SlackChannelID: "C123", Header: "Test"}
		body, err := json.Marshal(alert)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "Unable to find channel")
	})

	t.Run("returns 400 for archived channel", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:     true,
			ChannelIsArchived: true,
		}, nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		alert := types.Alert{SlackChannelID: "C123", Header: "Test"}
		body, err := json.Marshal(alert)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "archived")
	})

	t.Run("returns 400 when bot not in channel", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: false,
		}, nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		alert := types.Alert{SlackChannelID: "C123", Header: "Test"}
		body, err := json.Marshal(alert)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "not in channel")
	})

	t.Run("returns 400 when channel has too many users", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		server.cfg.MaxUsersInAlertChannel = 100

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          500,
		}, nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		alert := types.Alert{SlackChannelID: "C123", Header: "Test"}
		body, err := json.Marshal(alert)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "exceeds the limit")
	})
}

func TestServer_HandleAlerts_RateLimiting(t *testing.T) {
	t.Parallel()

	t.Run("returns 400 when too many alerts for channel", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		server.cfg.RateLimitPerAlertChannel.AllowedBurst = 3 // Only allow 3 alerts per channel

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		// Send 5 alerts which exceeds AllowedBurst of 3
		alerts := []types.Alert{
			{SlackChannelID: "C123", Header: "Alert 1"},
			{SlackChannelID: "C123", Header: "Alert 2"},
			{SlackChannelID: "C123", Header: "Alert 3"},
			{SlackChannelID: "C123", Header: "Alert 4"},
			{SlackChannelID: "C123", Header: "Alert 5"},
		}
		body, err := json.Marshal(alerts)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "Too many alerts")
	})

	t.Run("returns 429 when rate limit exceeded", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		server.cfg.RateLimitPerAlertChannel.AlertsPerSecond = 0.001 // Very slow
		server.cfg.RateLimitPerAlertChannel.AllowedBurst = 1

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)

		// Exhaust the rate limit
		res, err := takeOne(t.Context(), server.alertRateLimiter, "C123", 1, *server.cfg.RateLimitPerAlertChannel)
		require.NoError(t, err)
		require.True(t, res.Allowed)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		alert := types.Alert{
			SlackChannelID: "C123",
			Header:         "Test Alert",
		}
		body, err := json.Marshal(alert)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusTooManyRequests, w.Code)
		assertJSONError(t, w, "Rate limit exceeded")
		assert.NotEmpty(t, w.Header().Get("Retry-After"))
		assert.NotEmpty(t, w.Header().Get("Ratelimit-Policy"))
		assert.NotEmpty(t, w.Header().Get("Ratelimit-Limit"))
		assert.Equal(t, "0", w.Header().Get("Ratelimit-Remaining"))
		assert.NotEmpty(t, w.Header().Get("Ratelimit-Reset"))
	})

	t.Run("does not report 429 to ErrorReportChannelID", func(t *testing.T) {
		t.Parallel()

		server, queue, channelInfo := newTestServer(t)
		server.cfg.ErrorReportChannelID = "C-errors"
		server.cfg.RateLimitPerAlertChannel.AlertsPerSecond = 0.001
		server.cfg.RateLimitPerAlertChannel.AllowedBurst = 1

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)

		res, err := takeOne(t.Context(), server.alertRateLimiter, "C123", 1, *server.cfg.RateLimitPerAlertChannel)
		require.NoError(t, err)
		require.True(t, res.Allowed)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		body, err := json.Marshal(types.Alert{SlackChannelID: "C123", Header: "Test Alert"})
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusTooManyRequests, w.Code)
		queue.AssertNotCalled(t, "Send", mock.Anything, "C-errors", mock.Anything, mock.Anything)
	})

	t.Run("accepts alerts within burst limit", func(t *testing.T) {
		t.Parallel()

		server, queue, channelInfo := newTestServer(t)
		server.cfg.RateLimitPerAlertChannel.AlertsPerSecond = 100
		server.cfg.RateLimitPerAlertChannel.AllowedBurst = 10

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)

		queueCallCount := 0
		queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
			queueCallCount++
		}).Return(nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		// Send 5 alerts which is within AllowedBurst of 10
		alerts := []types.Alert{
			{SlackChannelID: "C123", Header: "Alert 1"},
			{SlackChannelID: "C123", Header: "Alert 2"},
			{SlackChannelID: "C123", Header: "Alert 3"},
			{SlackChannelID: "C123", Header: "Alert 4"},
			{SlackChannelID: "C123", Header: "Alert 5"},
		}
		body, err := json.Marshal(alerts)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusAccepted, w.Code)
		assert.Equal(t, 5, queueCallCount, "expected all 5 alerts to be queued")
	})

	t.Run("sets RateLimit headers on successful request", func(t *testing.T) {
		t.Parallel()

		server, queue, channelInfo := newTestServer(t)
		server.cfg.RateLimitPerAlertChannel.AlertsPerSecond = 100
		server.cfg.RateLimitPerAlertChannel.AllowedBurst = 10

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)
		queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		alert := types.Alert{SlackChannelID: "C123", Header: "Test Alert"}
		body, err := json.Marshal(alert)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusAccepted, w.Code)
		assert.Equal(t, `"channel";q=100;w=1`, w.Header().Get("Ratelimit-Policy"))
		assert.Equal(t, "10", w.Header().Get("Ratelimit-Limit"))
		assert.NotEmpty(t, w.Header().Get("Ratelimit-Remaining"))
		assert.NotEmpty(t, w.Header().Get("Ratelimit-Reset"))
	})

	t.Run("accepts alerts without RateLimit headers when the limiter fails", func(t *testing.T) {
		t.Parallel()

		server, queue, channelInfo := newTestServer(t)
		server.WithAlertRateLimiter(failingAlertRateLimiter{})

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)
		queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		alert := types.Alert{SlackChannelID: "C123", Header: "Test Alert"}
		body, err := json.Marshal(alert)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusAccepted, w.Code)
		assert.Empty(t, w.Header().Get("Ratelimit-Limit"))
		assert.Empty(t, w.Header().Get("Ratelimit-Policy"))
		queue.AssertNumberOfCalls(t, "Send", 1)
	})

	t.Run("handles multiple channels independently", func(t *testing.T) {
		t.Parallel()

		server, queue, channelInfo := newTestServer(t)
		server.cfg.RateLimitPerAlertChannel.AlertsPerSecond = 100
		server.cfg.RateLimitPerAlertChannel.AllowedBurst = 100

		channelInfo.On("MapChannelNameToIDIfNeeded", "C111").Return("C111")
		channelInfo.On("MapChannelNameToIDIfNeeded", "C222").Return("C222")
		channelInfo.On("GetChannelInfo", mock.Anything, "C111").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)
		channelInfo.On("GetChannelInfo", mock.Anything, "C222").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)

		channelCounts := make(map[string]int)
		queue.On("Send", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
			channelID := args.String(1)
			channelCounts[channelID]++
		}).Return(nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		// Send alerts to two different channels
		alerts := []types.Alert{
			{SlackChannelID: "C111", Header: "Alert 1"},
			{SlackChannelID: "C111", Header: "Alert 2"},
			{SlackChannelID: "C222", Header: "Alert 3"},
		}
		body, err := json.Marshal(alerts)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusAccepted, w.Code)
		assert.Equal(t, 2, channelCounts["C111"], "expected 2 alerts for C111")
		assert.Equal(t, 1, channelCounts["C222"], "expected 1 alert for C222")
	})
}

func TestServer_ValidateChannelInfo(t *testing.T) {
	t.Parallel()

	server, _, _ := newTestServer(t)
	server.cfg.MaxUsersInAlertChannel = 100

	tests := []struct {
		name        string
		channelInfo *ChannelInfo
		expectError bool
		errorMsg    string
	}{
		{
			name: "valid channel",
			channelInfo: &ChannelInfo{
				ChannelExists:      true,
				ManagerIsInChannel: true,
				UserCount:          50,
			},
			expectError: false,
		},
		{
			name: "channel does not exist",
			channelInfo: &ChannelInfo{
				ChannelExists: false,
			},
			expectError: true,
			errorMsg:    "unable to find channel",
		},
		{
			name: "channel is archived",
			channelInfo: &ChannelInfo{
				ChannelExists:     true,
				ChannelIsArchived: true,
			},
			expectError: true,
			errorMsg:    "archived",
		},
		{
			name: "bot not in channel",
			channelInfo: &ChannelInfo{
				ChannelExists:      true,
				ManagerIsInChannel: false,
			},
			expectError: true,
			errorMsg:    "not in channel",
		},
		{
			name: "too many users",
			channelInfo: &ChannelInfo{
				ChannelExists:      true,
				ManagerIsInChannel: true,
				UserCount:          500,
			},
			expectError: true,
			errorMsg:    "exceeds the limit",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := server.validateChannelInfo("C123", tt.channelInfo)

			if tt.expectError {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errorMsg)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestServer_SetSlackChannelID(t *testing.T) {
	t.Parallel()

	t.Run("returns nil for empty alerts slice", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		_, err := server.setSlackChannelID(t.Context(), nil)
		require.NoError(t, err)
	})

	t.Run("uses channel ID from alert body", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")

		alert := &types.Alert{SlackChannelID: "C123"}
		_, err := server.setSlackChannelID(t.Context(), nil, alert)

		require.NoError(t, err)
		assert.Equal(t, "C123", alert.SlackChannelID)
	})

	t.Run("maps channel name to ID", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("MapChannelNameToIDIfNeeded", "general").Return("C999888777")

		alert := &types.Alert{SlackChannelID: "general"}
		_, err := server.setSlackChannelID(t.Context(), nil, alert)

		require.NoError(t, err)
		assert.Equal(t, "C999888777", alert.SlackChannelID)
	})

	t.Run("trims channel ID from alert body before mapping", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("MapChannelNameToIDIfNeeded", "general").Return("C999888777")

		alert := &types.Alert{SlackChannelID: "  general  "}
		_, err := server.setSlackChannelID(t.Context(), nil, alert)

		require.NoError(t, err)
		assert.Equal(t, "C999888777", alert.SlackChannelID)
	})

	t.Run("trims route key before matching", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.apiSettings.Store(&config.APISettings{
			RoutingRules: []*config.RoutingRule{
				{Name: "prod-alerts", Equals: []string{"production"}, Channel: "C111222333"},
			},
		})
		require.NoError(t, server.apiSettings.Load().InitAndValidate(&mockLogger{}))

		alert := &types.Alert{RouteKey: "  Production \n"}
		_, err := server.setSlackChannelID(t.Context(), nil, alert)

		require.NoError(t, err)
		assert.Equal(t, "C111222333", alert.SlackChannelID)
		assert.Equal(t, "Production", alert.RouteKey)
	})

	t.Run("maps escalation moveToChannel names to IDs", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("MapChannelNameToIDIfNeeded", "escalations").Return("C555666777")
		channelInfo.On("MapChannelNameToIDIfNeeded", "unknown-channel").Return("unknown-channel")

		alert := &types.Alert{
			SlackChannelID: "C123",
			Escalation: []*types.Escalation{
				nil,
				{DelaySeconds: 60, MoveToChannel: ""},
				{DelaySeconds: 90, MoveToChannel: " escalations "},
				{DelaySeconds: 120, MoveToChannel: "unknown-channel"},
			},
		}
		_, err := server.setSlackChannelID(t.Context(), nil, alert)

		require.NoError(t, err)
		assert.Empty(t, alert.Escalation[1].MoveToChannel)
		assert.Equal(t, "C555666777", alert.Escalation[2].MoveToChannel)
		assert.Equal(t, "unknown-channel", alert.Escalation[3].MoveToChannel)
		channelInfo.AssertNumberOfCalls(t, "MapChannelNameToIDIfNeeded", 3)
	})

	t.Run("uses route key to find channel via routing rules", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("MapChannelNameToIDIfNeeded", mock.Anything).Return("")

		// Set up routing rules
		server.apiSettings.Store(&config.APISettings{
			RoutingRules: []*config.RoutingRule{
				{
					Name:    "prod-alerts",
					Equals:  []string{"production"},
					Channel: "C111222333",
				},
			},
		})
		require.NoError(t, server.apiSettings.Load().InitAndValidate(&mockLogger{}))

		alert := &types.Alert{RouteKey: "production"}
		_, err := server.setSlackChannelID(t.Context(), nil, alert)

		require.NoError(t, err)
		assert.Equal(t, "C111222333", alert.SlackChannelID)
	})

	t.Run("uses fallback match-all rule when route key has no specific match", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("MapChannelNameToIDIfNeeded", mock.Anything).Return("")

		// Set up routing rules with a fallback
		server.apiSettings.Store(&config.APISettings{
			RoutingRules: []*config.RoutingRule{
				{
					Name:     "fallback",
					MatchAll: true,
					Channel:  "C444555666",
				},
			},
		})
		require.NoError(t, server.apiSettings.Load().InitAndValidate(&mockLogger{}))

		alert := &types.Alert{RouteKey: "unknown-key"}
		_, err := server.setSlackChannelID(t.Context(), nil, alert)

		require.NoError(t, err)
		assert.Equal(t, "C444555666", alert.SlackChannelID)
	})

	t.Run("returns error when no mapping exists for route key", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("MapChannelNameToIDIfNeeded", mock.Anything).Return("")

		// No routing rules
		server.apiSettings.Store(&config.APISettings{})
		require.NoError(t, server.apiSettings.Load().InitAndValidate(&mockLogger{}))

		alert := &types.Alert{RouteKey: "unmapped-key", Type: "test"}
		_, err := server.setSlackChannelID(t.Context(), nil, alert)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "no mapping exists for route key")
	})

	t.Run("returns error when no route key and no fallback", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("MapChannelNameToIDIfNeeded", mock.Anything).Return("")

		// No routing rules
		server.apiSettings.Store(&config.APISettings{})
		require.NoError(t, server.apiSettings.Load().InitAndValidate(&mockLogger{}))

		alert := &types.Alert{} // No SlackChannelID, no RouteKey
		_, err := server.setSlackChannelID(t.Context(), nil, alert)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "no route key")
	})

	t.Run("handles multiple alerts with different channel sources", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("MapChannelNameToIDIfNeeded", "C456").Return("C456")

		alerts := []*types.Alert{
			{SlackChannelID: "C123"},
			{SlackChannelID: "C456"},
		}
		_, err := server.setSlackChannelID(t.Context(), nil, alerts...)

		require.NoError(t, err)
		assert.Equal(t, "C123", alerts[0].SlackChannelID)
		assert.Equal(t, "C456", alerts[1].SlackChannelID)
	})
}

func TestServer_CheckRateLimit(t *testing.T) {
	t.Parallel()

	t.Run("returns limiter results", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.cfg.RateLimitPerAlertChannel.AlertsPerSecond = 100
		server.cfg.RateLimitPerAlertChannel.AllowedBurst = 100

		results, ok := server.checkRateLimit(t.Context(), map[string]int{"C123": 5, "C456": 10})

		assert.True(t, ok)
		assert.True(t, results["C123"].Allowed)
		assert.Equal(t, 95, results["C123"].Remaining)
		assert.Equal(t, 90, results["C456"].Remaining)
	})

	t.Run("fails open and counts the error when the limiter fails", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		metrics := newRecordingMetrics()
		server.metrics = metrics
		server.WithAlertRateLimiter(failingAlertRateLimiter{})

		results, ok := server.checkRateLimit(t.Context(), map[string]int{"C123": 5})

		assert.False(t, ok)
		assert.Nil(t, results)
		assert.InDelta(t, 1.0, metrics.counter(alertRateLimiterErrorsMetric), 0)
	})
}

func TestMostLimitedChannel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		results     map[string]RateLimitResult
		wantChannel string
		wantLimited bool
	}{
		{name: "no results (fail open)", results: nil},
		{name: "allowed", results: map[string]RateLimitResult{"C1": {Allowed: true}, "C2": {Allowed: true}}},
		{
			name:        "longest retry after",
			results:     map[string]RateLimitResult{"C1": {RetryAfter: time.Second}, "C2": {RetryAfter: 3 * time.Second}, "C3": {}},
			wantChannel: "C2",
			wantLimited: true,
		},
		{
			name:        "ties broken by channel ID",
			results:     map[string]RateLimitResult{"C3": {RetryAfter: time.Second}, "C1": {RetryAfter: time.Second}, "C2": {}},
			wantChannel: "C1",
			wantLimited: true,
		},
		{
			name:        "denied without retry after",
			results:     map[string]RateLimitResult{"C2": {}, "C1": {}},
			wantChannel: "C1",
			wantLimited: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			channel, limited := mostLimitedChannel(tt.results)

			assert.Equal(t, tt.wantChannel, channel)
			assert.Equal(t, tt.wantLimited, limited)
		})
	}
}

func TestServer_WithAlertRateLimiter(t *testing.T) {
	t.Parallel()

	t.Run("defaults to local limiter", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		assert.IsType(t, &LocalAlertRateLimiter{}, server.alertRateLimiter)
	})

	t.Run("sets limiter", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		limiter := failingAlertRateLimiter{}
		assert.Same(t, server, server.WithAlertRateLimiter(limiter))
		assert.Equal(t, limiter, server.alertRateLimiter)
	})

	t.Run("nil is a no-op", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.WithAlertRateLimiter(nil)
		assert.IsType(t, &LocalAlertRateLimiter{}, server.alertRateLimiter)
	})
}

// --- Processing Error Tests ---

func TestProcessingError(t *testing.T) {
	t.Parallel()

	t.Run("retryable error", func(t *testing.T) {
		t.Parallel()

		err := newRetryableProcessingError("test error: %s", "details")
		assert.True(t, err.IsRetryable())
		assert.Equal(t, "test error: details", err.Error())
		assert.Error(t, err.Unwrap())
	})

	t.Run("non-retryable error", func(t *testing.T) {
		t.Parallel()

		err := newNonRetryableProcessingError("test error: %d", 42)
		assert.False(t, err.IsRetryable())
		assert.Equal(t, "test error: 42", err.Error())
		assert.Error(t, err.Unwrap())
	})
}

// --- Prometheus Webhook Tests ---

func TestServer_HandlePrometheusWebhook_Validation(t *testing.T) {
	t.Parallel()

	t.Run("returns 400 for empty body", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		router := gin.New()
		router.POST("/prometheus-alert", server.handlePrometheusWebhook)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/prometheus-alert", nil)
		req.Header.Set("Content-Type", "application/json")
		req.ContentLength = 0
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "POST body")
	})

	t.Run("returns 400 for invalid JSON", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		router := gin.New()
		router.POST("/prometheus-alert", server.handlePrometheusWebhook)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/prometheus-alert", bytes.NewReader([]byte("invalid json")))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "decode")
	})

	t.Run("returns 400 for empty alerts array", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		router := gin.New()
		router.POST("/prometheus-alert", server.handlePrometheusWebhook)

		body := `{"alerts": []}`
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/prometheus-alert", bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "empty")
	})
}

func TestServer_HandlePrometheusWebhook_Success(t *testing.T) {
	t.Parallel()

	t.Run("accepts valid prometheus webhook and queues alerts", func(t *testing.T) {
		t.Parallel()

		server, queue, channelInfo := newTestServer(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)
		queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(nil)

		router := gin.New()
		router.POST("/prometheus-alert", server.handlePrometheusWebhook)

		webhook := PrometheusWebhook{
			GroupKey: "test-group",
			Alerts: []*PrometheusAlert{
				{
					Status: "firing",
					Labels: map[string]string{
						"alertname": "TestAlert",
						"channel":   "C123",
					},
					Annotations: map[string]string{
						"summary": "Test alert summary",
					},
					StartsAt: time.Now(),
				},
			},
		}
		body, err := json.Marshal(webhook)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/prometheus-alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusAccepted, w.Code)
		queue.AssertCalled(t, "Send", mock.Anything, "C123", mock.Anything, mock.Anything)
	})

	t.Run("maps resolved status to resolved severity", func(t *testing.T) {
		t.Parallel()

		server, queue, channelInfo := newTestServer(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)
		queue.On("Send", mock.Anything, "C123", mock.Anything, mock.MatchedBy(func(body string) bool {
			return strings.Contains(body, `"severity":"resolved"`)
		})).Return(nil)

		router := gin.New()
		router.POST("/prometheus-alert", server.handlePrometheusWebhook)

		webhook := PrometheusWebhook{
			Alerts: []*PrometheusAlert{
				{
					Status: "resolved",
					Labels: map[string]string{"channel": "C123"},
				},
			},
		}
		body, err := json.Marshal(webhook)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/prometheus-alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusAccepted, w.Code)
	})
}

func TestMapPrometheusAlert(t *testing.T) {
	t.Parallel()

	server, _, _ := newTestServer(t)

	t.Run("maps basic alert fields", func(t *testing.T) {
		t.Parallel()

		webhook := &PrometheusWebhook{
			GroupKey: "test-group",
			Alerts: []*PrometheusAlert{
				{
					Status: "firing",
					Labels: map[string]string{
						"alertname": "TestAlert",
					},
					Annotations: map[string]string{
						"summary":     "Test summary",
						"description": "Test description",
					},
					StartsAt: time.Now(),
				},
			},
		}

		alerts := server.mapPrometheusAlert(webhook)

		require.Len(t, alerts, 1)
		assert.Equal(t, ":status: Test summary", alerts[0].Header)
		assert.Equal(t, "Test description", alerts[0].Text)
	})

	t.Run("uses channel from labels", func(t *testing.T) {
		t.Parallel()

		webhook := &PrometheusWebhook{
			Alerts: []*PrometheusAlert{
				{
					Labels: map[string]string{
						"slack_channel_id": "C999",
					},
				},
			},
		}

		alerts := server.mapPrometheusAlert(webhook)

		require.Len(t, alerts, 1)
		assert.Equal(t, "C999", alerts[0].SlackChannelID)
	})

	t.Run("maps severity correctly", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			severity string
			expected types.AlertSeverity
		}{
			{"critical", types.AlertError},
			{"error", types.AlertError},
			{"warning", types.AlertWarning},
			{"info", types.AlertInfo},
			{"", types.AlertError}, // default
		}

		for _, tt := range tests {
			webhook := &PrometheusWebhook{
				Alerts: []*PrometheusAlert{
					{
						Labels: map[string]string{"severity": tt.severity},
					},
				},
			}

			alerts := server.mapPrometheusAlert(webhook)
			assert.Equal(t, tt.expected, alerts[0].Severity, "severity: %s", tt.severity)
		}
	})

	t.Run("generates correlation ID from labels", func(t *testing.T) {
		t.Parallel()

		webhook := &PrometheusWebhook{
			Alerts: []*PrometheusAlert{
				{
					Labels: map[string]string{
						"namespace": "prod",
						"alertname": "HighCPU",
						"job":       "api-server",
					},
				},
			},
		}

		alerts := server.mapPrometheusAlert(webhook)

		require.Len(t, alerts, 1)
		assert.NotEmpty(t, alerts[0].CorrelationID)
	})

	t.Run("sets ignore if text contains", func(t *testing.T) {
		t.Parallel()

		webhook := &PrometheusWebhook{
			Alerts: []*PrometheusAlert{
				{
					Annotations: map[string]string{
						"ignoreIfTextContains": "test-ignore",
					},
				},
			},
		}

		alerts := server.mapPrometheusAlert(webhook)

		require.Len(t, alerts, 1)
		assert.Contains(t, alerts[0].IgnoreIfTextContains, "test-ignore")
	})

	t.Run("maps client", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name        string
			annotations map[string]string
			labels      map[string]string
			want        string
		}{
			{"none", nil, nil, ""},
			{"annotation", map[string]string{"slackmgr_client": " grafana "}, nil, "grafana"},
			{"camel case annotation", map[string]string{"slackmgrClient": "grafana"}, nil, "grafana"},
			{"label", nil, map[string]string{"slackmgr_client": "prometheus"}, "prometheus"},
			{"annotation takes precedence over label", map[string]string{"slackmgr_client": "grafana"}, map[string]string{"slackmgr_client": "prometheus"}, "grafana"},
			{"plain client key is ignored", map[string]string{"client": "acme"}, map[string]string{"client": "acme"}, ""},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				webhook := &PrometheusWebhook{Alerts: []*PrometheusAlert{{Annotations: tt.annotations, Labels: tt.labels}}}

				alerts := server.mapPrometheusAlert(webhook)

				require.Len(t, alerts, 1)
				assert.Equal(t, tt.want, alerts[0].Client)
			})
		}
	})
}

func TestCorrelationIDFromLabels(t *testing.T) {
	t.Parallel()

	t.Run("returns empty for nil labels", func(t *testing.T) {
		t.Parallel()
		result := correlationIDFromLabels(nil)
		assert.Empty(t, result)
	})

	t.Run("returns empty for empty labels", func(t *testing.T) {
		t.Parallel()
		result := correlationIDFromLabels(map[string]string{})
		assert.Empty(t, result)
	})

	t.Run("returns empty for labels without known keys", func(t *testing.T) {
		t.Parallel()
		result := correlationIDFromLabels(map[string]string{"unknown": "value"})
		assert.Empty(t, result)
	})

	t.Run("uses namespace and alertname", func(t *testing.T) {
		t.Parallel()
		labels := map[string]string{
			"namespace": "prod",
			"alertname": "HighCPU",
		}
		result := correlationIDFromLabels(labels)
		assert.NotEmpty(t, result)
	})

	t.Run("includes instance for monitoring namespace", func(t *testing.T) {
		t.Parallel()
		labels := map[string]string{
			"namespace": "monitoring",
			"alertname": "HighCPU",
			"instance":  "server-1",
		}
		result := correlationIDFromLabels(labels)
		assert.NotEmpty(t, result)
	})

	t.Run("same labels produce same correlation ID", func(t *testing.T) {
		t.Parallel()
		labels := map[string]string{
			"namespace": "prod",
			"alertname": "HighCPU",
			"job":       "api",
		}
		result1 := correlationIDFromLabels(labels)
		result2 := correlationIDFromLabels(labels)
		assert.Equal(t, result1, result2)
	})
}

func TestHelperFunctions(t *testing.T) {
	t.Parallel()

	t.Run("find returns first match from map1", func(t *testing.T) {
		t.Parallel()
		map1 := map[string]string{"key1": "value1"}
		map2 := map[string]string{"key2": "value2"}

		result := find(map1, map2, "key1", "key2")
		assert.Equal(t, "value1", result)
	})

	t.Run("find falls back to map2", func(t *testing.T) {
		t.Parallel()
		map1 := map[string]string{"other": "value1"}
		map2 := map[string]string{"key2": "value2"}

		result := find(map1, map2, "key2")
		assert.Equal(t, "value2", result)
	})

	t.Run("find returns empty for no match", func(t *testing.T) {
		t.Parallel()
		result := find(nil, nil, "missing")
		assert.Empty(t, result)
	})

	t.Run("find trims whitespace", func(t *testing.T) {
		t.Parallel()
		map1 := map[string]string{"key": "  value  "}

		result := find(map1, nil, "key")
		assert.Equal(t, "value", result)
	})

	t.Run("valueOrDefault returns value if not empty", func(t *testing.T) {
		t.Parallel()
		result := valueOrDefault("value", "default")
		assert.Equal(t, "value", result)
	})

	t.Run("valueOrDefault returns default if empty", func(t *testing.T) {
		t.Parallel()
		result := valueOrDefault("", "default")
		assert.Equal(t, "default", result)
	})

	t.Run("createLowerCaseKeys handles nil map", func(t *testing.T) {
		t.Parallel()
		// Should not panic
		createLowerCaseKeys(nil)
	})

	t.Run("createLowerCaseKeys adds lowercase keys", func(t *testing.T) {
		t.Parallel()
		m := map[string]string{"Key": "value", "UPPER": "data"}
		createLowerCaseKeys(m)

		assert.Equal(t, "value", m["key"])
		assert.Equal(t, "data", m["upper"])
		// Original keys should still exist
		assert.Equal(t, "value", m["Key"])
	})
}

func TestDebugGetAlertFields(t *testing.T) {
	t.Parallel()

	t.Run("returns nil for nil alert", func(t *testing.T) {
		t.Parallel()
		result := debugGetAlertFields(nil)
		assert.Nil(t, result)
	})

	t.Run("returns fields from alert", func(t *testing.T) {
		t.Parallel()
		alert := &types.Alert{
			CorrelationID: "corr-123",
			Header:        "Test Header",
			Text:          "Test Body",
		}

		result := debugGetAlertFields(alert)

		assert.Equal(t, "corr-123", result["CorrelationId"])
		assert.Equal(t, "Test Header", result["Header"])
		assert.Equal(t, "Test Body", result["Body"])
	})

	t.Run("truncates long header", func(t *testing.T) {
		t.Parallel()
		longHeader := make([]byte, 300)
		for i := range longHeader {
			longHeader[i] = 'a'
		}

		alert := &types.Alert{Header: string(longHeader)}
		result := debugGetAlertFields(alert)

		assert.Len(t, result["Header"], 203) // 200 + "..."
		assert.LessOrEqual(t, len(result["Header"]), 203)
	})

	t.Run("truncates long body", func(t *testing.T) {
		t.Parallel()
		longBody := make([]byte, 1500)
		for i := range longBody {
			longBody[i] = 'b'
		}

		alert := &types.Alert{Text: string(longBody)}
		result := debugGetAlertFields(alert)

		assert.Len(t, result["Body"], 1003) // 1000 + "..."
	})
}

// --- Channel Info Syncer Tests ---

func newTestChannelInfoSyncer(slackClient SlackClient) *channelInfoSyncer {
	return newChannelInfoSyncer(slackClient, config.DefaultChannelInfoRefreshIntervalSeconds*time.Second, &mockLogger{})
}

func TestChannelInfoSyncer_Init(t *testing.T) {
	t.Parallel()

	t.Run("initializes with channel list", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{
			{ID: "C123", Name: "general"},
			{ID: "C456", Name: "random"},
		}, nil)

		syncer := newTestChannelInfoSyncer(slackClient)
		err := syncer.Init(context.Background())

		require.NoError(t, err)
		channels := syncer.ManagedChannels()
		assert.Len(t, channels, 2)
	})

	t.Run("returns error on slack API failure", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return(nil, errors.New("slack API error"))

		syncer := newTestChannelInfoSyncer(slackClient)
		err := syncer.Init(context.Background())

		require.Error(t, err)
	})
}

func TestChannelInfoSyncer_MapChannelNameToIDIfNeeded(t *testing.T) {
	t.Parallel()

	t.Run("returns empty for empty input", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{}, nil)

		syncer := newTestChannelInfoSyncer(slackClient)
		_ = syncer.Init(context.Background())

		result := syncer.MapChannelNameToIDIfNeeded("")
		assert.Empty(t, result)
	})

	t.Run("maps channel name to ID", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{
			{ID: "C123", Name: "general"},
		}, nil)

		syncer := newTestChannelInfoSyncer(slackClient)
		_ = syncer.Init(context.Background())

		result := syncer.MapChannelNameToIDIfNeeded("general")
		assert.Equal(t, "C123", result)
	})

	t.Run("maps channel name case-insensitively", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{
			{ID: "C123", Name: "General"},
		}, nil)

		syncer := newTestChannelInfoSyncer(slackClient)
		_ = syncer.Init(context.Background())

		result := syncer.MapChannelNameToIDIfNeeded("GENERAL")
		assert.Equal(t, "C123", result)
	})

	t.Run("returns original value if not found", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{}, nil)

		syncer := newTestChannelInfoSyncer(slackClient)
		_ = syncer.Init(context.Background())

		result := syncer.MapChannelNameToIDIfNeeded("C999")
		assert.Equal(t, "C999", result)
	})
}

func TestChannelInfoSyncer_GetChannelInfo(t *testing.T) {
	t.Parallel()

	t.Run("fetches channel info from Slack", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{}, nil)
		slackClient.On("GetChannelInfo", mock.Anything, "C123").Return(&slack.Channel{
			GroupConversation: slack.GroupConversation{
				Conversation: slack.Conversation{
					ID: "C123",
				},
			},
		}, nil)
		slackClient.On("GetUserIDsInChannel", mock.Anything, "C123").Return(map[string]struct{}{
			"U001": {},
			"U002": {},
		}, nil)
		slackClient.On("BotIsInChannel", mock.Anything, "C123").Return(true, nil)

		syncer := newTestChannelInfoSyncer(slackClient)
		_ = syncer.Init(context.Background())

		info, err := syncer.GetChannelInfo(context.Background(), "C123")

		require.NoError(t, err)
		assert.True(t, info.ChannelExists)
		assert.True(t, info.ManagerIsInChannel)
		assert.Equal(t, 2, info.UserCount)
	})

	t.Run("returns not found for non-existent channel", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{}, nil)
		slackClient.On("GetChannelInfo", mock.Anything, "C999").Return(nil, errors.New(internal.SlackErrChannelNotFound))

		syncer := newTestChannelInfoSyncer(slackClient)
		_ = syncer.Init(context.Background())

		info, err := syncer.GetChannelInfo(context.Background(), "C999")

		require.NoError(t, err)
		assert.False(t, info.ChannelExists)
	})

	t.Run("returns error on Slack API failure", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{}, nil)
		slackClient.On("GetChannelInfo", mock.Anything, "C123").Return(nil, errors.New("network error"))

		syncer := newTestChannelInfoSyncer(slackClient)
		_ = syncer.Init(context.Background())

		_, err := syncer.GetChannelInfo(context.Background(), "C123")

		require.Error(t, err)
	})

	t.Run("caches channel info", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{}, nil)
		slackClient.On("GetChannelInfo", mock.Anything, "C123").Return(&slack.Channel{}, nil).Once()
		slackClient.On("GetUserIDsInChannel", mock.Anything, "C123").Return(map[string]struct{}{}, nil).Once()
		slackClient.On("BotIsInChannel", mock.Anything, "C123").Return(true, nil).Once()

		syncer := newTestChannelInfoSyncer(slackClient)
		_ = syncer.Init(context.Background())

		// First call - fetches from Slack
		info1, err := syncer.GetChannelInfo(context.Background(), "C123")
		require.NoError(t, err)

		// Second call - should use cache
		info2, err := syncer.GetChannelInfo(context.Background(), "C123")
		require.NoError(t, err)

		assert.Equal(t, info1, info2)
		// Verify Slack API was only called once
		slackClient.AssertNumberOfCalls(t, "GetChannelInfo", 1)
	})

	t.Run("detects archived channel", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{}, nil)
		slackClient.On("GetChannelInfo", mock.Anything, "C123").Return(&slack.Channel{
			GroupConversation: slack.GroupConversation{
				IsArchived: true,
			},
		}, nil)
		slackClient.On("GetUserIDsInChannel", mock.Anything, "C123").Return(map[string]struct{}{}, nil)
		slackClient.On("BotIsInChannel", mock.Anything, "C123").Return(true, nil)

		syncer := newTestChannelInfoSyncer(slackClient)
		_ = syncer.Init(context.Background())

		info, err := syncer.GetChannelInfo(context.Background(), "C123")

		require.NoError(t, err)
		assert.True(t, info.ChannelIsArchived)
	})

	t.Run("detects read-only channel", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{}, nil)
		slackClient.On("GetChannelInfo", mock.Anything, "C123").Return(&slack.Channel{
			GroupConversation: slack.GroupConversation{
				Conversation: slack.Conversation{IsReadOnly: true},
			},
		}, nil)
		slackClient.On("GetUserIDsInChannel", mock.Anything, "C123").Return(map[string]struct{}{}, nil)
		slackClient.On("BotIsInChannel", mock.Anything, "C123").Return(true, nil)

		syncer := newTestChannelInfoSyncer(slackClient)
		_ = syncer.Init(context.Background())

		info, err := syncer.GetChannelInfo(context.Background(), "C123")

		require.NoError(t, err)
		assert.True(t, info.ChannelIsReadOnly)
		assert.False(t, info.ChannelIsArchived)
	})

	t.Run("detects direct message", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name         string
			userDeleted  bool
			wantArchived bool
		}{
			{name: "active user"},
			{name: "deactivated user", userDeleted: true, wantArchived: true},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				slackClient := &mockSlackClient{}
				slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{}, nil)
				slackClient.On("GetChannelInfo", mock.Anything, "D123").Return(&slack.Channel{
					GroupConversation: slack.GroupConversation{
						Conversation: slack.Conversation{IsIM: true, IsUserDeleted: tt.userDeleted, User: "U1"},
					},
				}, nil)
				slackClient.On("GetUserIDsInChannel", mock.Anything, "D123").Return(map[string]struct{}{"U1": {}, "UBOT": {}}, nil)
				slackClient.On("BotIsInChannel", mock.Anything, "D123").Return(true, nil)

				syncer := newTestChannelInfoSyncer(slackClient)
				_ = syncer.Init(context.Background())

				info, err := syncer.GetChannelInfo(context.Background(), "D123")

				require.NoError(t, err)
				assert.True(t, info.IsDirectMessage)
				assert.Equal(t, tt.wantArchived, info.ChannelIsArchived)
				assert.Equal(t, 2, info.UserCount)
				assert.Equal(t, directMessageMetricsLabel, info.metricsLabel("D123"))
			})
		}
	})
}

func TestChannelInfo_MetricsLabel(t *testing.T) {
	t.Parallel()

	var nilInfo *ChannelInfo

	assert.Equal(t, "C123", nilInfo.metricsLabel("C123"))
	assert.Equal(t, "C123", (&ChannelInfo{}).metricsLabel("C123"))
	assert.Equal(t, "alerts", (&ChannelInfo{Name: "alerts"}).metricsLabel("C123"))
	assert.Equal(t, directMessageMetricsLabel, (&ChannelInfo{IsDirectMessage: true}).metricsLabel("D123"))
}

func TestChannelInfoSyncer_ManagedChannels(t *testing.T) {
	t.Parallel()

	t.Run("returns nil before init", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		syncer := newTestChannelInfoSyncer(slackClient)

		channels := syncer.ManagedChannels()
		assert.Nil(t, channels)
	})

	t.Run("returns channels after init", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("ListBotChannels", mock.Anything).Return([]*internal.ChannelSummary{
			{ID: "C123", Name: "general"},
			{ID: "C456", Name: "random"},
		}, nil)

		syncer := newTestChannelInfoSyncer(slackClient)
		_ = syncer.Init(context.Background())

		channels := syncer.ManagedChannels()
		assert.Len(t, channels, 2)
	})
}

// --- Additional Server Tests ---

func TestServer_CreateClientErrorAlert(t *testing.T) {
	t.Parallel()

	t.Run("creates warning alert for 4xx errors", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.cfg.ErrorReportChannelID = "C-errors"

		alert := server.createClientErrorAlert(
			errors.New("bad request"),
			400,
			nil,
			"C123",
		)

		assert.Equal(t, types.AlertWarning, alert.Severity)
		assert.Equal(t, "C-errors", alert.SlackChannelID)
		assert.Contains(t, alert.Header, "400")
		assert.Equal(t, ClientErrorReportClient, alert.Client)
		assert.Empty(t, alert.Username, "username is left to the manager default post username")
		assert.Equal(t, ClientErrorReportClient, alert.EffectiveClient())
	})

	t.Run("creates error alert for 5xx errors", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.cfg.ErrorReportChannelID = "C-errors"

		alert := server.createClientErrorAlert(
			errors.New("internal error"),
			500,
			nil,
			"",
		)

		assert.Equal(t, types.AlertError, alert.Severity)
		assert.Contains(t, alert.Text, "N/A") // empty target channel
	})

	t.Run("includes debug fields", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.cfg.ErrorReportChannelID = "C-errors"

		debugFields := map[string]string{
			"CorrelationId": "corr-123",
			"Header":        "Test Header",
		}

		alert := server.createClientErrorAlert(
			errors.New("error"),
			400,
			debugFields,
			"C123",
		)

		assert.Contains(t, alert.Text, "corr-123")
		assert.Contains(t, alert.Text, "Test Header")
	})

	t.Run("sanitizes debug field values", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.cfg.ErrorReportChannelID = "C-errors"

		debugFields := map[string]string{
			"Header": ":status: *bold* `code` <link>",
		}

		alert := server.createClientErrorAlert(
			errors.New("error"),
			400,
			debugFields,
			"C123",
		)

		// Markdown chars should be removed
		assert.NotContains(t, alert.Text, ":status:")
		assert.NotContains(t, alert.Text, "*bold*")
		assert.NotContains(t, alert.Text, "`code`")
	})

	t.Run("sanitizes the error and the target", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.cfg.ErrorReportChannelID = "C-errors"

		alert := server.createClientErrorAlert(
			errors.New("channel `<@U0ADMIN>` :status: <https://evil.example|click>\nnext"),
			400,
			nil,
			"<!channel> `x` (route key)",
		)

		assert.NotContains(t, alert.Text, "<")
		assert.NotContains(t, alert.Text, ">")
		assert.NotContains(t, alert.Text, ":status:")
		assert.Equal(t, 4, strings.Count(alert.Text, "`"), "only the backticks of the two code spans")
		assert.Contains(t, alert.Text, "channel &lt;@U0ADMIN&gt;  &lt;https://evil.example|click&gt; next")
		assert.Contains(t, alert.Text, "`!channel x (route key)`")
		assert.NotContains(t, alert.CorrelationID, "<")
	})

	t.Run("keeps comparison operators in the error", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.cfg.ErrorReportChannelID = "C-errors"

		alert := server.createClientErrorAlert(
			errors.New("autoResolveSeconds 0 is too low, expected value >=30, and <=10 & more"),
			400,
			nil,
			"C123",
		)

		assert.Contains(t, alert.Text, "*Error*: `autoResolveSeconds 0 is too low, expected value &gt;=30, and &lt;=10 &amp; more`")
	})

	t.Run("does not cut an entity when truncating", func(t *testing.T) {
		t.Parallel()

		got := escapeErrorReportCode(strings.Repeat(">", 20), 10)

		assert.Equal(t, strings.Repeat("&gt;", 7)+"...", got)
	})

	t.Run("truncates a long error", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.cfg.ErrorReportChannelID = "C-errors"

		alert := server.createClientErrorAlert(errors.New(strings.Repeat("é", 2000)), 400, nil, "C123")

		assert.Less(t, len(alert.Text), maxErrorReportErrorLength+100)
		assert.True(t, utf8.ValidString(alert.Text))
		assert.Contains(t, alert.Text, "...")
	})

	t.Run("truncates long debug field values", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		server.cfg.ErrorReportChannelID = "C-errors"

		longValue := make([]byte, 200)
		for i := range longValue {
			longValue[i] = 'x'
		}

		debugFields := map[string]string{
			"LongField": string(longValue),
		}

		alert := server.createClientErrorAlert(
			errors.New("error"),
			400,
			debugFields,
			"C123",
		)

		// Value should be truncated to 100 chars + "..."
		assert.Contains(t, alert.Text, "...")
	})
}

func TestServer_QueueAlert(t *testing.T) {
	t.Parallel()

	t.Run("queues alert successfully", func(t *testing.T) {
		t.Parallel()

		server, queue, _ := newTestServer(t)
		queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(nil)

		alert := &types.Alert{
			SlackChannelID: "C123",
			Header:         "Test",
		}

		err := server.queueAlert(context.Background(), alert, recipientRoute{})

		require.NoError(t, err)
		queue.AssertCalled(t, "Send", mock.Anything, "C123", mock.Anything, mock.Anything)
	})

	t.Run("returns error on queue failure", func(t *testing.T) {
		t.Parallel()

		server, queue, _ := newTestServer(t)
		queue.On("Send", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(errors.New("queue error"))

		alert := &types.Alert{
			SlackChannelID: "C123",
			Header:         "Test",
		}

		err := server.queueAlert(context.Background(), alert, recipientRoute{})

		require.Error(t, err)
		assert.Contains(t, err.Error(), "queue")
	})
}

func TestServer_UpdateSettings(t *testing.T) {
	t.Parallel()

	t.Run("updates settings successfully", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)

		newSettings := &config.APISettings{
			RoutingRules: []*config.RoutingRule{
				{Name: "new-rule", Equals: []string{"test-key"}, Channel: "C123ABC456"},
			},
		}

		err := server.UpdateSettings(newSettings)

		require.NoError(t, err)

		active := server.apiSettings.Load()
		assert.NotSame(t, newSettings, active, "the server uses a copy")
		channel, ok := active.Match("test-key", "", &mockLogger{})
		assert.True(t, ok)
		assert.Equal(t, "C123ABC456", channel)

		// Later changes to the passed struct have no effect.
		newSettings.RoutingRules[0].Channel = "C999999999"
		channel, _ = server.apiSettings.Load().Match("test-key", "", &mockLogger{})
		assert.Equal(t, "C123ABC456", channel)
	})

	t.Run("applies changes to a struct that was passed before", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)

		settings := &config.APISettings{
			APIKeys:     []*config.APIKey{{ID: "client", KeySHA256: config.HashAPIKey("old-key"), Scopes: []string{types.ScopeAlertsWrite}}},
			AccessRules: []*config.AccessRule{{Name: "client", Principals: []string{"client"}, Channels: []string{"C1111111111"}}},
		}
		require.NoError(t, server.UpdateSettings(settings))
		require.NotNil(t, server.apiSettings.Load().LookupAPIKey("old-key"))

		// Rotate the key and restrict the default access on the same struct, and update again.
		settings.APIKeys[0].KeySHA256 = config.HashAPIKey("new-key")
		settings.DefaultChannelAccess = " Deny "
		require.NoError(t, server.UpdateSettings(settings))

		active := server.apiSettings.Load()
		assert.Nil(t, active.LookupAPIKey("old-key"), "the rotated key must be revoked")
		assert.NotNil(t, active.LookupAPIKey("new-key"))
		assert.Equal(t, config.ChannelAccessDeny, active.DefaultChannelAccess)
		assert.False(t, active.ChannelAccessAllowed("other", "C1111111111"))
	})

	t.Run("keeps the existing settings if the update is invalid", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)
		before := server.apiSettings.Load()

		err := server.UpdateSettings(&config.APISettings{DefaultChannelAccess: "maybe"})

		require.Error(t, err)
		assert.Same(t, before, server.apiSettings.Load())
	})

	t.Run("handles nil settings", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServer(t)

		err := server.UpdateSettings(nil)

		require.NoError(t, err)
		assert.NotNil(t, server.apiSettings.Load())
	})

	// Run with -race: UpdateSettings must be safe to call while requests are routed.
	t.Run("is safe to call concurrently with routing", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServer(t)
		channelInfo.On("MapChannelNameToIDIfNeeded", mock.Anything).Return("")

		newSettings := func() *config.APISettings {
			return &config.APISettings{
				RoutingRules: []*config.RoutingRule{
					{Name: "fallback", MatchAll: true, Channel: "C123ABC456"},
				},
			}
		}

		require.NoError(t, server.UpdateSettings(newSettings()))

		var wg sync.WaitGroup

		for range 4 {
			wg.Go(func() {
				for range 50 {
					if err := server.UpdateSettings(newSettings()); err != nil {
						t.Error(err)
						return
					}
				}
			})

			wg.Go(func() {
				for range 50 {
					alert := &types.Alert{RouteKey: "anything"}
					if _, err := server.setSlackChannelID(t.Context(), nil, alert); err != nil {
						t.Error(err)
						return
					}
					assert.Equal(t, "C123ABC456", alert.SlackChannelID)
				}
			})
		}

		wg.Wait()
	})
}

func TestIgnoreAlert(t *testing.T) {
	t.Parallel()

	t.Run("returns false for nil alert", func(t *testing.T) {
		t.Parallel()

		ignore, _ := ignoreAlert(nil)
		assert.False(t, ignore)
	})

	t.Run("returns false when no ignore terms", func(t *testing.T) {
		t.Parallel()

		alert := &types.Alert{
			Text: "Some error message",
		}

		ignore, _ := ignoreAlert(alert)
		assert.False(t, ignore)
	})

	t.Run("returns false when text is empty", func(t *testing.T) {
		t.Parallel()

		alert := &types.Alert{
			IgnoreIfTextContains: []string{"error"},
			Text:                 "",
		}

		ignore, _ := ignoreAlert(alert)
		assert.False(t, ignore)
	})

	t.Run("returns true when ignore term found", func(t *testing.T) {
		t.Parallel()

		alert := &types.Alert{
			IgnoreIfTextContains: []string{"ignore-this"},
			Text:                 "This message contains ignore-this text",
		}

		ignore, reason := ignoreAlert(alert)
		assert.True(t, ignore)
		assert.NotEmpty(t, reason)
	})

	t.Run("case insensitive matching", func(t *testing.T) {
		t.Parallel()

		alert := &types.Alert{
			IgnoreIfTextContains: []string{"ERROR"},
			Text:                 "This has an error in it",
		}

		ignore, _ := ignoreAlert(alert)
		assert.True(t, ignore)
	})

	t.Run("skips empty ignore terms", func(t *testing.T) {
		t.Parallel()

		alert := &types.Alert{
			IgnoreIfTextContains: []string{"", "  ", "specific-term"},
			Text:                 "Text without that term",
		}

		ignore, _ := ignoreAlert(alert)
		assert.False(t, ignore)
	})
}

// --- Webhook Without Key Tests ---

func TestServer_HandleAlerts_WebhooksWithoutKey(t *testing.T) {
	t.Parallel()

	t.Run("returns 400 for alert with webhooks when no encryption key configured", func(t *testing.T) {
		t.Parallel()

		// newTestServer creates a server with cfg.EncryptionKey = "" by default
		server, _, channelInfo := newTestServer(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		alert := types.Alert{
			SlackChannelID: "C123",
			Header:         "Test Alert",
			Webhooks: []*types.Webhook{
				{
					ID:         "webhook-1",
					URL:        "https://example.com/webhook",
					ButtonText: "Click me",
				},
			},
		}
		body, err := json.Marshal(alert)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
		assertJSONError(t, w, "no encryption key")
	})

	t.Run("accepts alert with webhooks when encryption key is configured", func(t *testing.T) {
		t.Parallel()

		server, queue, channelInfo := newTestServer(t)
		server.cfg.EncryptionKey = "abcdefghijklmnopqrstuvwxyz123456"

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)
		queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(nil)

		router := gin.New()
		router.POST("/alert", server.handleAlerts)

		alert := types.Alert{
			SlackChannelID: "C123",
			Header:         "Test Alert",
			Webhooks: []*types.Webhook{
				{
					ID:         "webhook-1",
					URL:        "https://example.com/webhook",
					ButtonText: "Click me",
				},
			},
		}
		body, err := json.Marshal(alert)
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusAccepted, w.Code)
	})
}

// --- Raw Alert Consumer Tests ---

type mockFifoQueueConsumer struct {
	mock.Mock

	items chan *types.FifoQueueItem
}

func newMockFifoQueueConsumer() *mockFifoQueueConsumer {
	return &mockFifoQueueConsumer{
		items: make(chan *types.FifoQueueItem, 10),
	}
}

func (m *mockFifoQueueConsumer) Receive(ctx context.Context, sinkCh chan<- *types.FifoQueueItem) error {
	args := m.Called(ctx, sinkCh)

	// Forward items from internal channel to sink channel
	for {
		select {
		case <-ctx.Done():
			close(sinkCh)
			return ctx.Err()
		case item, ok := <-m.items:
			if !ok {
				close(sinkCh)
				return args.Error(0)
			}
			sinkCh <- item
		}
	}
}

func (m *mockFifoQueueConsumer) SendItem(item *types.FifoQueueItem) {
	m.items <- item
}

func (m *mockFifoQueueConsumer) Close() {
	close(m.items)
}

func newTestServerWithInitializedSettings(t *testing.T) (*Server, *mockFifoQueueProducer, *mockChannelInfoProvider) {
	t.Helper()

	server, queue, channelInfo := newTestServer(t)
	// Initialize settings to set up the internal matchCache
	_ = server.apiSettings.Load().InitAndValidate(&mockLogger{})
	return server, queue, channelInfo
}

func TestServer_RunRawAlertConsumer(t *testing.T) {
	t.Parallel()

	t.Run("acks message on successful processing", func(t *testing.T) {
		t.Parallel()

		server, queue, channelInfo := newTestServerWithInitializedSettings(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)
		queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(nil)

		consumer := newMockFifoQueueConsumer()
		consumer.On("Receive", mock.Anything, mock.Anything).Return(nil)

		ackCalled := false
		nackCalled := false

		alert := types.Alert{
			SlackChannelID: "C123",
			Header:         "Test Alert",
		}
		alertJSON, err := json.Marshal(alert)
		require.NoError(t, err)

		item := &types.FifoQueueItem{
			MessageID:      "msg-1",
			SlackChannelID: "C123",
			Body:           string(alertJSON),
			Ack:            func() { ackCalled = true },
			Nack:           func() { nackCalled = true },
		}

		ctx, cancel := context.WithCancel(context.Background())

		go func() {
			consumer.SendItem(item)
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()

		_ = server.runRawAlertConsumer(ctx, consumer)

		assert.True(t, ackCalled, "ack should be called on successful processing")
		assert.False(t, nackCalled, "nack should not be called on successful processing")
	})

	t.Run("acks message on invalid JSON", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServerWithInitializedSettings(t)

		consumer := newMockFifoQueueConsumer()
		consumer.On("Receive", mock.Anything, mock.Anything).Return(nil)

		ackCalled := false
		nackCalled := false

		item := &types.FifoQueueItem{
			MessageID:      "msg-1",
			SlackChannelID: "C123",
			Body:           "invalid json",
			Ack:            func() { ackCalled = true },
			Nack:           func() { nackCalled = true },
		}

		ctx, cancel := context.WithCancel(context.Background())

		go func() {
			consumer.SendItem(item)
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()

		_ = server.runRawAlertConsumer(ctx, consumer)

		assert.True(t, ackCalled, "ack should be called on invalid JSON to avoid reprocessing")
		assert.False(t, nackCalled, "nack should not be called on invalid JSON")
	})

	t.Run("nacks message on retryable processing error", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServerWithInitializedSettings(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", "C123").Return("C123")
		// Return an error from GetChannelInfo - this causes a retryable error
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(nil, errors.New("transient error"))

		consumer := newMockFifoQueueConsumer()
		consumer.On("Receive", mock.Anything, mock.Anything).Return(nil)

		ackCalled := false
		nackCalled := false

		alert := types.Alert{
			SlackChannelID: "C123",
			Header:         "Test Alert",
		}
		alertJSON, err := json.Marshal(alert)
		require.NoError(t, err)

		item := &types.FifoQueueItem{
			MessageID:      "msg-1",
			SlackChannelID: "C123",
			Body:           string(alertJSON),
			Ack:            func() { ackCalled = true },
			Nack:           func() { nackCalled = true },
		}

		ctx, cancel := context.WithCancel(context.Background())

		go func() {
			consumer.SendItem(item)
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()

		_ = server.runRawAlertConsumer(ctx, consumer)

		assert.False(t, ackCalled, "ack should not be called on retryable error")
		assert.True(t, nackCalled, "nack should be called on retryable error")
	})

	t.Run("acks message on non-retryable processing error", func(t *testing.T) {
		t.Parallel()

		server, _, channelInfo := newTestServerWithInitializedSettings(t)

		// No channel ID and no route key match - this causes a non-retryable error
		channelInfo.On("MapChannelNameToIDIfNeeded", "").Return("")

		consumer := newMockFifoQueueConsumer()
		consumer.On("Receive", mock.Anything, mock.Anything).Return(nil)

		ackCalled := false
		nackCalled := false

		// Alert without SlackChannelID - will fail validation (non-retryable)
		alert := types.Alert{
			Header: "Test Alert",
		}
		alertJSON, err := json.Marshal(alert)
		require.NoError(t, err)

		item := &types.FifoQueueItem{
			MessageID:      "msg-1",
			SlackChannelID: "",
			Body:           string(alertJSON),
			Ack:            func() { ackCalled = true },
			Nack:           func() { nackCalled = true },
		}

		ctx, cancel := context.WithCancel(context.Background())

		go func() {
			consumer.SendItem(item)
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()

		_ = server.runRawAlertConsumer(ctx, consumer)

		assert.True(t, ackCalled, "ack should be called on non-retryable error to avoid reprocessing")
		assert.False(t, nackCalled, "nack should not be called on non-retryable error")
	})

	t.Run("handles nil ack and nack functions", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServerWithInitializedSettings(t)

		consumer := newMockFifoQueueConsumer()
		consumer.On("Receive", mock.Anything, mock.Anything).Return(nil)

		item := &types.FifoQueueItem{
			MessageID:      "msg-1",
			SlackChannelID: "C123",
			Body:           "invalid json",
			Ack:            nil,
			Nack:           nil,
		}

		ctx, cancel := context.WithCancel(context.Background())

		go func() {
			consumer.SendItem(item)
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()

		// Should not panic when Ack/Nack are nil
		err := server.runRawAlertConsumer(ctx, consumer)
		assert.ErrorIs(t, err, context.Canceled)
	})

	t.Run("processes multiple messages in order", func(t *testing.T) {
		t.Parallel()

		server, queue, channelInfo := newTestServerWithInitializedSettings(t)

		channelInfo.On("MapChannelNameToIDIfNeeded", mock.Anything).Return("C123")
		channelInfo.On("GetChannelInfo", mock.Anything, "C123").Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
		}, nil)
		queue.On("Send", mock.Anything, "C123", mock.Anything, mock.Anything).Return(nil)

		consumer := newMockFifoQueueConsumer()
		consumer.On("Receive", mock.Anything, mock.Anything).Return(nil)

		ackCount := 0

		ctx, cancel := context.WithCancel(context.Background())

		go func() {
			for i := range 3 {
				alert := types.Alert{
					SlackChannelID: "C123",
					Header:         "Test Alert",
				}
				alertJSON, err := json.Marshal(alert)
				assert.NoError(t, err)

				item := &types.FifoQueueItem{
					MessageID:      "msg-" + string(rune('1'+i)),
					SlackChannelID: "C123",
					Body:           string(alertJSON),
					Ack:            func() { ackCount++ },
					Nack:           nil,
				}
				consumer.SendItem(item)
			}
			time.Sleep(100 * time.Millisecond)
			cancel()
		}()

		_ = server.runRawAlertConsumer(ctx, consumer)

		assert.Equal(t, 3, ackCount, "all messages should be acked")
	})

	t.Run("returns error from consumer", func(t *testing.T) {
		t.Parallel()

		server, _, _ := newTestServerWithInitializedSettings(t)

		consumer := newMockFifoQueueConsumer()
		expectedErr := errors.New("consumer error")
		consumer.On("Receive", mock.Anything, mock.Anything).Return(expectedErr)

		go func() {
			time.Sleep(10 * time.Millisecond)
			consumer.Close()
		}()

		err := server.runRawAlertConsumer(context.Background(), consumer)

		assert.ErrorIs(t, err, expectedErr)
	})
}

func TestChannelInfoSyncer_RefreshData(t *testing.T) {
	t.Parallel()

	t.Run("a failed channel does not stop the other refreshes", func(t *testing.T) {
		t.Parallel()

		slackClient := &mockSlackClient{}
		slackClient.On("GetChannelInfo", mock.Anything, "C-FAIL").Return(nil, errors.New("rate limited"))

		for _, id := range []string{"C1", "C2", "C3"} {
			slackClient.On("GetChannelInfo", mock.Anything, id).Return(&slack.Channel{
				GroupConversation: slack.GroupConversation{Name: "name-" + id},
			}, nil)
			slackClient.On("GetUserIDsInChannel", mock.Anything, id).Return(map[string]struct{}{"U1": {}}, nil)
			slackClient.On("BotIsInChannel", mock.Anything, id).Return(true, nil)
		}

		syncer := newTestChannelInfoSyncer(slackClient)
		for _, id := range []string{"C-FAIL", "C1", "C2", "C3"} {
			syncer.channelsLastSeen[id] = time.Now()
		}

		err := syncer.refreshData(context.Background())

		require.Error(t, err)
		assert.Contains(t, err.Error(), "C-FAIL")

		for _, id := range []string{"C1", "C2", "C3"} {
			info, found := syncer.getCachedInfo(id)
			require.True(t, found, id)
			assert.Equal(t, "name-"+id, info.Name)
		}

		_, found := syncer.getCachedInfo("C-FAIL")
		assert.False(t, found)
	})

	t.Run("no errors", func(t *testing.T) {
		t.Parallel()

		syncer := newTestChannelInfoSyncer(&mockSlackClient{})
		require.NoError(t, syncer.refreshData(context.Background()))
	})

	t.Run("cancelled context", func(t *testing.T) {
		t.Parallel()

		syncer := newTestChannelInfoSyncer(&mockSlackClient{})
		syncer.channelsLastSeen["C1"] = time.Now()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		require.ErrorIs(t, syncer.refreshData(ctx), context.Canceled)
	})
}

func TestChannelInfoSyncer_RunUsesRefreshInterval(t *testing.T) {
	t.Parallel()

	slackClient := &mockSlackClient{}
	slackClient.On("GetChannelInfo", mock.Anything, "C1").Return(&slack.Channel{
		GroupConversation: slack.GroupConversation{Name: "alerts"},
	}, nil)
	slackClient.On("GetUserIDsInChannel", mock.Anything, "C1").Return(map[string]struct{}{}, nil)
	slackClient.On("BotIsInChannel", mock.Anything, "C1").Return(true, nil)

	syncer := newChannelInfoSyncer(slackClient, 50*time.Millisecond, &mockLogger{})
	syncer.channelsLastSeen["C1"] = time.Now()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	require.ErrorIs(t, syncer.Run(ctx), context.DeadlineExceeded)

	info, found := syncer.getCachedInfo("C1")
	require.True(t, found, "refreshed by the background loop")
	assert.Equal(t, "alerts", info.Name)
}

func TestRateLimitPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		rate     float64
		burst    int
		expected string
	}{
		{"defaults", 1, 30, `"channel";q=30;w=30`},
		{"fractional rate", 0.5, 30, `"channel";q=30;w=60`},
		{"refill time not whole seconds", 0.7, 30, `"channel";q=30;w=43`},
		{"refill faster than a second", 100, 10, `"channel";q=100;w=1`},
		{"slow rate", 0.01, 1, `"channel";q=1;w=100`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := rateLimitPolicy(&config.RateLimitConfig{AlertsPerSecond: tt.rate, AllowedBurst: tt.burst})
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestServer_HandleAlerts_RateLimitsAllChannelsAtOnce(t *testing.T) {
	t.Parallel()

	server, queue, channelInfo := newTestServer(t)
	metrics := newRecordingMetrics()
	server.metrics = metrics
	server.cfg.RateLimitPerAlertChannel.AlertsPerSecond = 0.001
	server.cfg.RateLimitPerAlertChannel.AllowedBurst = 5

	for _, channel := range []string{"C1", "C2"} {
		channelInfo.On("MapChannelNameToIDIfNeeded", channel).Return(channel)
		channelInfo.On("GetChannelInfo", mock.Anything, channel).Return(&ChannelInfo{
			ChannelExists:      true,
			ManagerIsInChannel: true,
			UserCount:          10,
			Name:               "name-" + channel,
		}, nil)
	}

	queue.On("Send", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)

	// C2 has 1 token left, so a request with 2 alerts for it is rate limited.
	res, err := takeOne(t.Context(), server.alertRateLimiter, "C2", 4, *server.cfg.RateLimitPerAlertChannel)
	require.NoError(t, err)
	require.True(t, res.Allowed)

	router := gin.New()
	router.POST("/alert", server.handleAlerts)

	post := func(alerts []types.Alert) *httptest.ResponseRecorder {
		body, err := json.Marshal(alerts)
		require.NoError(t, err)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alert", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		return w
	}

	w := post([]types.Alert{
		{SlackChannelID: "C1", Header: "Alert 1"},
		{SlackChannelID: "C1", Header: "Alert 2"},
		{SlackChannelID: "C2", Header: "Alert 3"},
		{SlackChannelID: "C2", Header: "Alert 4"},
	})

	// The whole request is rejected: no alert is queued, not even those for C1.
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assertJSONError(t, w, "C2")
	assert.Equal(t, "1000", w.Header().Get("Retry-After"))
	assert.Equal(t, "0", w.Header().Get("Ratelimit-Remaining"))
	queue.AssertNotCalled(t, "Send", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
	assert.InDelta(t, 1.0, metrics.counter(httpAlertsRateLimitedMetric, "name-C2"), 0)
	assert.InDelta(t, 0.0, metrics.counter(httpAlertsRateLimitedMetric, "name-C1"), 0)

	// C1 kept all its tokens.
	w = post([]types.Alert{
		{SlackChannelID: "C1", Header: "Alert 1"},
		{SlackChannelID: "C1", Header: "Alert 2"},
		{SlackChannelID: "C1", Header: "Alert 3"},
		{SlackChannelID: "C1", Header: "Alert 4"},
		{SlackChannelID: "C1", Header: "Alert 5"},
	})

	assert.Equal(t, http.StatusAccepted, w.Code)
	assert.Equal(t, "0", w.Header().Get("Ratelimit-Remaining"))
	queue.AssertNumberOfCalls(t, "Send", 5)
}

// TestServer_NewEngine serves requests through the engine of Run, with the global middleware, which the other
// tests leave out: the timeout middleware buffers responses, and used to turn Gin's default 404 into an empty
// HTTP 200.
func TestServer_NewEngine(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		wantBody   string
		wantHeader map[string]string
	}{
		{name: "known route", method: http.MethodGet, path: "/ping", wantStatus: http.StatusOK, wantBody: "pong"},
		{
			name: "root redirect", method: http.MethodGet, path: "/", wantStatus: http.StatusFound,
			wantHeader: map[string]string{"Location": "/dashboard"},
		},
		{name: "unknown path", method: http.MethodGet, path: "/nope", wantStatus: http.StatusNotFound, wantBody: `{"error":"Not found"}`},
		{name: "unknown path with POST", method: http.MethodPost, path: "/alertz", wantStatus: http.StatusNotFound, wantBody: `{"error":"Not found"}`},
		{
			name: "GET on a POST route", method: http.MethodGet, path: "/alerts", wantStatus: http.StatusMethodNotAllowed,
			wantBody: `{"error":"Method not allowed"}`, wantHeader: map[string]string{"Allow": "POST"},
		},
		{
			name: "POST on a GET route", method: http.MethodPost, path: "/ping", wantStatus: http.StatusMethodNotAllowed,
			wantBody: `{"error":"Method not allowed"}`, wantHeader: map[string]string{"Allow": "GET"},
		},
		{name: "HEAD on a GET route", method: http.MethodHead, path: "/ping", wantStatus: http.StatusMethodNotAllowed},
	}

	server, _, _ := newTestServer(t)
	server.cfg.RootRedirectURL = "/dashboard"
	engine := newTestEngine(server)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := httptest.NewRecorder()
			engine.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, http.NoBody))

			assert.Equal(t, tt.wantStatus, w.Code)

			if tt.wantBody != "" {
				assert.Equal(t, tt.wantBody, w.Body.String())
			}

			for k, v := range tt.wantHeader {
				assert.Equal(t, v, w.Header().Get(k), k)
			}
		})
	}
}

// TestServer_NewEngine_AlertStatuses checks that the statuses of the alert handlers survive the global
// middleware, including responses without a body.
func TestServer_NewEngine_AlertStatuses(t *testing.T) {
	t.Parallel()

	server, queue, channelInfo := newTestServerWithInitializedSettings(t)
	channelInfo.On("MapChannelNameToIDIfNeeded", mock.Anything).Return("C123")
	channelInfo.On("GetChannelInfo", mock.Anything, mock.Anything).Return(&ChannelInfo{
		ChannelExists:      true,
		ManagerIsInChannel: true,
		UserCount:          10,
	}, nil)
	queue.On("Send", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)

	engine := newTestEngine(server)

	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{name: "accepted", body: `{"alerts":[{"header":"Header","slackChannelId":"C123"}]}`, wantStatus: http.StatusAccepted},
		{name: "all ignored", body: `{"alerts":[{"text":"some noise","slackChannelId":"C123","ignoreIfTextContains":["noise"]}]}`, wantStatus: http.StatusNoContent},
		{name: "invalid", body: `{"alerts":[{"slackChannelId":"C123"}]}`, wantStatus: http.StatusBadRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alerts", strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")

			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)

			assert.Equal(t, tt.wantStatus, w.Code, w.Body.String())
		})
	}
}

// newTestEngine returns the engine of Run for s. Build it once per test and share it between parallel subtests.
func newTestEngine(s *Server) *gin.Engine {
	return s.newEngine()
}

// TestServer_NewEngine_Concurrent builds engines and serves requests concurrently, as several servers in
// one process (or parallel tests) do. gin-contrib/timeout sets a package variable in timeout.New, which
// raced with other engines serving requests before the middleware was built once per process.
func TestServer_NewEngine_Concurrent(t *testing.T) {
	t.Parallel()

	servers := make([]*Server, 8)
	for i := range servers {
		servers[i], _, _ = newTestServer(t)
	}

	var wg sync.WaitGroup

	for _, server := range servers {
		wg.Go(func() {
			engine := server.newEngine()

			w := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ping", nil)
			engine.ServeHTTP(w, req)

			assert.Equal(t, http.StatusOK, w.Code)
		})
	}

	wg.Wait()
}
