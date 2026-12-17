package restapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// Direct message channel of the recipient tests. It is not allowed for the restricted principal by the access
// rules, so the tests also show that the channel authorization is skipped for alerts routed to a recipient.
const recipientDMChannel = "D0123456789"

// resolverCalls records the principals that the recipient resolver of the recipient tests was called with.
type resolverCalls struct {
	mu         sync.Mutex
	principals []string
}

func (r *resolverCalls) record(principal *types.Principal) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if principal == nil {
		r.principals = append(r.principals, "")
		return
	}

	r.principals = append(r.principals, principal.ID)
}

func (r *resolverCalls) calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.principals
}

// resolveTestRecipient is the resolver logic of the recipient tests, by recipient key.
func resolveTestRecipient(ctx context.Context, alert *types.Alert) (*types.Recipient, error) {
	switch alert.RecipientKey {
	case "email":
		return &types.Recipient{Email: "someone@example.com"}, nil
	case "user":
		return &types.Recipient{UserID: "U1"}, nil
	case "forbidden":
		return nil, fmt.Errorf("team policy: %w", types.ErrForbidden)
	case "error":
		return nil, errors.New("directory unavailable")
	case "slow":
		<-ctx.Done()
		return nil, ctx.Err()
	case "invalid":
		return &types.Recipient{}, nil
	case "missing":
		return &types.Recipient{Email: "missing@example.com"}, nil
	case "lookupfail":
		return &types.Recipient{Email: "broken@example.com"}, nil
	case "disabled":
		return &types.Recipient{UserID: "UDISABLED"}, nil
	case "dmfail":
		return &types.Recipient{UserID: "UFAIL"}, nil
	default:
		return nil, nil
	}
}

// recipientTestServer is a channel authorization test server with a recipient resolver and a Slack client mock.
type recipientTestServer struct {
	*channelAuthTestServer

	resolver *resolverCalls
}

func newRecipientTestServer(t *testing.T, withResolver bool) *recipientTestServer {
	t.Helper()

	ts := &recipientTestServer{channelAuthTestServer: newChannelAuthTestServer(t, "allow"), resolver: &resolverCalls{}}

	if withResolver {
		ts.WithRecipientResolver(types.RecipientResolverFunc(func(ctx context.Context, alert *types.Alert, principal *types.Principal) (*types.Recipient, error) {
			ts.resolver.record(principal)
			return resolveTestRecipient(ctx, alert)
		}))
	}

	slackClient := &mockSlackClient{}
	slackClient.On("LookupUserIDByEmail", mock.Anything, "someone@example.com").Return("U1", nil)
	slackClient.On("LookupUserIDByEmail", mock.Anything, "missing@example.com").Return("", internal.ErrUserNotFound)
	slackClient.On("LookupUserIDByEmail", mock.Anything, "broken@example.com").Return("", errors.New("slack unavailable"))
	slackClient.On("OpenDirectMessage", mock.Anything, "U1").Return(recipientDMChannel, nil)
	slackClient.On("OpenDirectMessage", mock.Anything, "UDISABLED").Return("", fmt.Errorf("user UDISABLED: %w", internal.ErrDirectMessageUnavailable))
	slackClient.On("OpenDirectMessage", mock.Anything, "UFAIL").Return("", errors.New("slack unavailable"))
	ts.slackClient = slackClient

	return ts
}

func TestServer_RecipientRouting(t *testing.T) {
	t.Parallel()

	moveEscalation := `,"escalation":[{"severity":"panic","delaySeconds":60,"moveToChannel":"` + allowedChannel + `"}]`

	tests := []struct {
		name          string
		noResolver    bool
		timeoutMs     int
		body          string
		wantStatus    int
		wantChannel   string
		wantReason    string
		wantResult    string
		wantNoResolve bool
	}{
		{name: "email recipient", body: `{"header":"h","recipientKey":"email"}`, wantStatus: http.StatusAccepted, wantChannel: recipientDMChannel, wantResult: recipientResultFound},
		{name: "user ID recipient", body: `{"header":"h","recipientKey":" user "}`, wantStatus: http.StatusAccepted, wantChannel: recipientDMChannel, wantResult: recipientResultFound},
		{name: "recipient wins over route key", body: `{"header":"h","recipientKey":"user","routeKey":"forbidden-key"}`, wantStatus: http.StatusAccepted, wantChannel: recipientDMChannel, wantResult: recipientResultFound},
		{name: "no recipient falls back to route key", body: `{"header":"h","recipientKey":"nobody","routeKey":"allowed-key"}`, wantStatus: http.StatusAccepted, wantChannel: allowedChannel, wantResult: recipientResultNotFound},
		{name: "no recipient and no route key", body: `{"header":"h","recipientKey":"nobody"}`, wantStatus: http.StatusBadRequest, wantReason: rejectReasonRecipientNotFound, wantResult: recipientResultNotFound},
		{name: "channel ID wins, resolver not called", body: `{"header":"h","recipientKey":"user","slackChannelId":"` + allowedChannel + `"}`, wantStatus: http.StatusAccepted, wantChannel: allowedChannel, wantNoResolve: true},
		{name: "fallback to route key is still channel authorized", body: `{"header":"h","recipientKey":"nobody","routeKey":"forbidden-key"}`, wantStatus: http.StatusForbidden, wantReason: rejectReasonForbiddenChannel, wantResult: recipientResultNotFound},
		{name: "forbidden", body: `{"header":"h","recipientKey":"forbidden"}`, wantStatus: http.StatusForbidden, wantReason: rejectReasonForbiddenRecipient, wantResult: recipientResultForbidden},
		{name: "resolver error", body: `{"header":"h","recipientKey":"error"}`, wantStatus: http.StatusInternalServerError, wantReason: rejectReasonRecipientResolverFailed, wantResult: recipientResultError},
		{name: "resolver timeout", timeoutMs: 100, body: `{"header":"h","recipientKey":"slow"}`, wantStatus: http.StatusInternalServerError, wantReason: rejectReasonRecipientResolverFailed, wantResult: recipientResultTimeout},
		{name: "invalid recipient", body: `{"header":"h","recipientKey":"invalid"}`, wantStatus: http.StatusInternalServerError, wantReason: rejectReasonRecipientResolverFailed, wantResult: recipientResultError},
		{name: "email without Slack user", body: `{"header":"h","recipientKey":"missing"}`, wantStatus: http.StatusBadRequest, wantReason: rejectReasonRecipientNotFound, wantResult: recipientResultFound},
		{name: "email lookup fails", body: `{"header":"h","recipientKey":"lookupfail"}`, wantStatus: http.StatusInternalServerError, wantReason: rejectReasonChannelLookupFailed, wantResult: recipientResultFound},
		{name: "direct message unavailable", body: `{"header":"h","recipientKey":"disabled"}`, wantStatus: http.StatusBadRequest, wantReason: rejectReasonRecipientUnavailable, wantResult: recipientResultFound},
		{name: "opening direct message fails", body: `{"header":"h","recipientKey":"dmfail"}`, wantStatus: http.StatusInternalServerError, wantReason: rejectReasonChannelLookupFailed, wantResult: recipientResultFound},
		{name: "escalation move in direct message", body: `{"header":"h","recipientKey":"user"` + moveEscalation + `}`, wantStatus: http.StatusBadRequest, wantReason: rejectReasonValidation, wantResult: recipientResultFound},
		{name: "escalation move with fallback to route key", body: `{"header":"h","recipientKey":"nobody","routeKey":"allowed-key"` + moveEscalation + `}`, wantStatus: http.StatusAccepted, wantChannel: allowedChannel, wantResult: recipientResultNotFound},
		{name: "recipient key too long", body: `{"header":"h","recipientKey":"` + strings.Repeat("x", types.MaxRecipientKeyLength+1) + `"}`, wantStatus: http.StatusBadRequest, wantReason: rejectReasonValidation, wantNoResolve: true},
		{name: "no resolver, route key used", noResolver: true, body: `{"header":"h","recipientKey":"user","routeKey":"allowed-key"}`, wantStatus: http.StatusAccepted, wantChannel: allowedChannel, wantNoResolve: true},
		{name: "no resolver, no route key", noResolver: true, body: `{"header":"h","recipientKey":"user"}`, wantStatus: http.StatusBadRequest, wantReason: rejectReasonRecipientNotFound, wantNoResolve: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ts := newRecipientTestServer(t, !tt.noResolver)
			ts.cfg.RecipientResolverTimeoutMs = tt.timeoutMs

			w := ts.post(t, "/alerts", tt.body, bearer(testKeyRestricted))
			require.Equal(t, tt.wantStatus, w.Code, w.Body.String())

			if tt.wantChannel != "" {
				queued := ts.queuedAlerts()
				require.Len(t, queued, 1)
				assert.Equal(t, tt.wantChannel, queued[0].SlackChannelID)
			} else {
				assert.Empty(t, ts.queuedAlerts())
			}

			if tt.wantReason != "" {
				assert.InDelta(t, 1.0, ts.metrics.counter(alertsRejectedTotalMetric, tt.wantReason), 0)
			}

			if tt.wantNoResolve {
				assert.Empty(t, ts.resolver.calls())
				return
			}

			assert.Equal(t, []string{"restricted"}, ts.resolver.calls(), "the resolver gets the principal")
			assert.InDelta(t, 1.0, ts.metrics.counter(recipientResolutionsTotalMetric, tt.wantResult), 0)
		})
	}
}

func TestServer_RecipientRouting_AlertsTest(t *testing.T) {
	t.Parallel()

	ts := newRecipientTestServer(t, true)

	w := ts.post(t, "/alerts-test", `{"header":"h","recipientKey":"email"}`, bearer(testKeyRestricted))
	assert.Equal(t, http.StatusNoContent, w.Code, w.Body.String())

	w = ts.post(t, "/alerts-test", `{"header":"h","recipientKey":"forbidden"}`, bearer(testKeyRestricted))
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	w = ts.post(t, "/alerts-test", `{"header":"h","recipientKey":"error"}`, bearer(testKeyRestricted))
	assert.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())

	assert.Empty(t, ts.queuedAlerts())
}

func TestServer_RecipientRouting_QueuedAlert(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		recipientKey  string
		wantErr       bool
		wantRetryable bool
		wantReason    string
	}{
		{name: "routed", recipientKey: "user"},
		{name: "no recipient", recipientKey: "nobody", wantErr: true, wantReason: rejectReasonRecipientNotFound},
		{name: "forbidden", recipientKey: "forbidden", wantErr: true, wantReason: rejectReasonForbiddenRecipient},
		{name: "resolver error is retried", recipientKey: "error", wantErr: true, wantRetryable: true},
		{name: "Slack lookup error is retried", recipientKey: "dmfail", wantErr: true, wantRetryable: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ts := newRecipientTestServer(t, true)

			err := ts.processQueuedAlert(t.Context(), &types.Alert{Header: "h", RecipientKey: tt.recipientKey})

			assert.Equal(t, []string{""}, ts.resolver.calls(), "queued alerts have no principal")

			if !tt.wantErr {
				require.NoError(t, err)
				require.Len(t, ts.queuedAlerts(), 1)
				assert.Equal(t, recipientDMChannel, ts.queuedAlerts()[0].SlackChannelID)

				return
			}

			var pErr *processingError
			require.ErrorAs(t, err, &pErr)
			assert.Equal(t, tt.wantRetryable, pErr.IsRetryable())

			if tt.wantReason != "" {
				assert.Equal(t, tt.wantReason, pErr.reason)
			}
		})
	}
}

func TestServer_RecipientRouting_PrometheusWebhook(t *testing.T) {
	t.Parallel()

	server, _, _ := newTestServer(t)

	webhook := &PrometheusWebhook{
		Alerts: []*PrometheusAlert{
			{Status: "firing", Labels: map[string]string{"recipient_key": "Payments-Team"}},
			{Status: "firing", Labels: map[string]string{"recipient_key": "label"}, Annotations: map[string]string{"recipientKey": "annotation"}},
		},
	}

	alerts := server.mapPrometheusAlert(webhook)
	require.Len(t, alerts, 2)
	assert.Equal(t, "Payments-Team", alerts[0].RecipientKey, "the value keeps its case")
	assert.Equal(t, "annotation", alerts[1].RecipientKey, "annotations take precedence over labels")
}

func TestRoutingErrorStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		err  error
		want int
	}{
		{err: errors.New("no mapping"), want: http.StatusBadRequest},
		{err: newAlertRejection(rejectReasonRecipientNotFound, "x"), want: http.StatusBadRequest},
		{err: newAlertRejection(rejectReasonRecipientUnavailable, "x"), want: http.StatusBadRequest},
		{err: newAlertRejection(rejectReasonValidation, "x"), want: http.StatusBadRequest},
		{err: newAlertRejection(rejectReasonForbiddenRecipient, "x"), want: http.StatusForbidden},
		{err: newAlertRejection(rejectReasonRecipientResolverFailed, "x"), want: http.StatusInternalServerError},
		{err: newAlertRejection(rejectReasonChannelLookupFailed, "x"), want: http.StatusInternalServerError},
	}

	for _, tt := range tests {
		assert.Equal(t, tt.want, routingErrorStatus(tt.err), tt.err.Error())
	}
}

func TestServer_RecipientRouting_HandoffChannel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		authorization string
		body          string
		wantChannel   string
		wantHandoff   string
		wantRoute     string
	}{
		{name: "route key maps to the handoff channel", authorization: bearer(testKeyRestricted), body: `{"header":"h","recipientKey":"user","routeKey":"allowed-key"}`, wantChannel: recipientDMChannel, wantHandoff: allowedChannel, wantRoute: allowedChannel},
		{name: "route key is case-insensitive", authorization: bearer(testKeyRestricted), body: `{"header":"h","recipientKey":"user","routeKey":" Allowed-Key "}`, wantChannel: recipientDMChannel, wantHandoff: allowedChannel, wantRoute: allowedChannel},
		{name: "forbidden handoff channel is dropped, alert accepted", authorization: bearer(testKeyRestricted), body: `{"header":"h","recipientKey":"user","routeKey":"forbidden-key"}`, wantChannel: recipientDMChannel, wantRoute: forbiddenChannel},
		{name: "unrestricted principal may hand off to any channel", authorization: bearer(testKeyUnrestricted), body: `{"header":"h","recipientKey":"user","routeKey":"forbidden-key"}`, wantChannel: recipientDMChannel, wantHandoff: forbiddenChannel, wantRoute: forbiddenChannel},
		{name: "handoff disabled", authorization: bearer(testKeyRestricted), body: `{"header":"h","recipientKey":"user","routeKey":"allowed-key","handoff":{"disabled":true}}`, wantChannel: recipientDMChannel, wantRoute: allowedChannel},
		{name: "handoff button text only", authorization: bearer(testKeyRestricted), body: `{"header":"h","recipientKey":"user","routeKey":"allowed-key","handoff":{"buttonText":"Escalate"}}`, wantChannel: recipientDMChannel, wantHandoff: allowedChannel, wantRoute: allowedChannel},
		{name: "no route key", authorization: bearer(testKeyRestricted), body: `{"header":"h","recipientKey":"user"}`, wantChannel: recipientDMChannel},
		{name: "unknown route key", authorization: bearer(testKeyRestricted), body: `{"header":"h","recipientKey":"user","routeKey":"unknown-key"}`, wantChannel: recipientDMChannel},
		{name: "fallback to route key has no handoff", authorization: bearer(testKeyRestricted), body: `{"header":"h","recipientKey":"nobody","routeKey":"allowed-key"}`, wantChannel: allowedChannel},
		{name: "channel alert has no handoff", authorization: bearer(testKeyRestricted), body: `{"header":"h","routeKey":"allowed-key"}`, wantChannel: allowedChannel},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ts := newRecipientTestServer(t, true)

			w := ts.post(t, "/alerts", tt.body, tt.authorization)
			require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())

			queued := ts.queuedAlerts()
			require.Len(t, queued, 1)
			assert.Equal(t, tt.wantChannel, queued[0].SlackChannelID)
			assert.Equal(t, []string{tt.wantHandoff}, ts.queuedHandoffChannels())
			assert.Equal(t, []string{tt.wantRoute}, ts.queuedRouteChannels())
		})
	}
}

func TestServer_RecipientRouting_HandoffChannel_QueuedAlert(t *testing.T) {
	t.Parallel()

	ts := newRecipientTestServer(t, true)

	// Queued alerts have no principal, so the handoff channel is not authorized.
	require.NoError(t, ts.processQueuedAlert(t.Context(), &types.Alert{Header: "h", RecipientKey: "user", RouteKey: "forbidden-key"}))
	require.Len(t, ts.queuedAlerts(), 1)
	assert.Equal(t, recipientDMChannel, ts.queuedAlerts()[0].SlackChannelID)
	assert.Equal(t, []string{forbiddenChannel}, ts.queuedHandoffChannels())
	assert.Equal(t, []string{forbiddenChannel}, ts.queuedRouteChannels())
}

func TestServer_HandoffChannel(t *testing.T) {
	t.Parallel()

	settings := &config.APISettings{
		RoutingRules: []*config.RoutingRule{
			{Name: "team-a", Equals: []string{"team-a"}, Channel: "C0000000001"},
			{Name: "team-a-db", Equals: []string{"team-a"}, AlertType: "db", Channel: "C0000000002"},
			{Name: "prefix", HasPrefix: []string{"team-b"}, Channel: "C0000000003"},
			{Name: "catch-all", MatchAll: true, Channel: "C0000000009"},
		},
	}
	require.NoError(t, settings.InitAndValidate(&mockLogger{}))

	server, _, _ := newTestServer(t)

	tests := []struct {
		name  string
		alert *types.Alert
		want  string
	}{
		{name: "equals match", alert: &types.Alert{RouteKey: "team-a"}, want: "C0000000001"},
		{name: "alert type wins", alert: &types.Alert{RouteKey: "team-a", Type: "db"}, want: "C0000000002"},
		{name: "unknown alert type uses rule without type", alert: &types.Alert{RouteKey: "team-a", Type: "web"}, want: "C0000000001"},
		{name: "prefix match", alert: &types.Alert{RouteKey: "team-b-api"}, want: "C0000000003"},
		{name: "match-all rule is skipped", alert: &types.Alert{RouteKey: "team-c"}, want: ""},
		{name: "no route key", alert: &types.Alert{}, want: ""},
		{name: "disabled", alert: &types.Alert{RouteKey: "team-a", Handoff: &types.Handoff{Disabled: true}}, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, server.handoffChannel(settings, tt.alert))
		})
	}

	t.Run("route channel ignores a disabled handoff", func(t *testing.T) {
		t.Parallel()

		alert := &types.Alert{RouteKey: "team-a", Handoff: &types.Handoff{Disabled: true}}
		assert.Equal(t, recipientRoute{routeChannelID: "C0000000001"}, server.newRecipientRoute(settings, alert))
	})

	t.Run("route channel skips match-all rules", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, server.routeChannel(settings, &types.Alert{RouteKey: "team-c"}))
	})
}

func TestServer_RecipientRouting_HandoffChannel_AuthorizerFails(t *testing.T) {
	t.Parallel()

	ts := newRecipientTestServer(t, true)
	ts.WithAuthorizer(&channelAuthorizerStub{err: errors.New("policy service unavailable")})

	w := ts.post(t, "/alerts", `{"header":"h","recipientKey":"user","routeKey":"forbidden-key"}`, bearer(testKeyUnrestricted))
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())

	require.Len(t, ts.queuedAlerts(), 1)
	assert.Equal(t, recipientDMChannel, ts.queuedAlerts()[0].SlackChannelID)
	assert.Equal(t, []string{""}, ts.queuedHandoffChannels(), "the handoff channel is dropped, the alert is accepted")
}

func TestServer_DropHandoffChannel_LogLevel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		cancelled bool
		err       error
		wantLevel string
		wantMsg   string
	}{
		{name: "forbidden", err: fmt.Errorf("denied: %w", types.ErrForbidden), wantLevel: "debug", wantMsg: "Handoff channel dropped: the principal may not send alerts to it"},
		{name: "client closed request", cancelled: true, err: context.Canceled, wantLevel: "debug", wantMsg: "Handoff channel dropped: the client closed the request"},
		{name: "authorizer failure", err: errors.New("policy service unavailable"), wantLevel: "info", wantMsg: "Handoff channel dropped: channel authorization failed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			server, _, _ := newTestServer(t)
			logger := newCapturingLogger()
			server.logger = logger

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			if tt.cancelled {
				cancel()
			}

			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/alerts", nil)

			server.dropHandoffChannel(c, &types.Principal{ID: "p"}, allowedChannel, tt.err)

			require.Len(t, *logger.entries, 1)
			assert.Equal(t, tt.wantLevel, (*logger.entries)[0].level)
			assert.Equal(t, tt.wantMsg, (*logger.entries)[0].msg)
		})
	}
}
