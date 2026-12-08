package restapi

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveMentions_GroupHandles(t *testing.T) {
	t.Parallel()

	t.Run("handles of user groups are translated, other handles are kept", func(t *testing.T) {
		t.Parallel()

		ts, fake := newEmailMentionTestServer(t)
		fake.groups = map[string]string{"S1": "OnCall", "S2": "team-a", "S3": ""}

		a1 := &types.Alert{Escalation: []*types.Escalation{nil, {SlackMentions: []string{"@oncall", "@jane", "<!here>", "@Team-A"}}}}
		a2 := &types.Alert{Escalation: []*types.Escalation{{SlackMentions: []string{"@team-a"}}}}

		ts.resolveMentions(t.Context(), a1, a2)

		assert.Equal(t, []string{"<!subteam^S1>", "@jane", "<!here>", "<!subteam^S2>"}, a1.Escalation[1].SlackMentions)
		assert.Equal(t, []string{"<!subteam^S2>"}, a2.Escalation[0].SlackMentions)
		assert.Equal(t, 1, fake.groupCalls, "the user group handles are read once per request")
		assert.InDelta(t, 2.0, ts.metrics.counter(groupMentionLookupsTotalMetric, groupMentionResultResolved), 0)
		assert.InDelta(t, 1.0, ts.metrics.counter(groupMentionLookupsTotalMetric, groupMentionResultNotFound), 0)
	})

	t.Run("handles of user groups in the text are translated", func(t *testing.T) {
		t.Parallel()

		ts, fake := newEmailMentionTestServer(t)
		fake.groups = map[string]string{"S1": "oncall"}

		alert := &types.Alert{Text: "Ping @OnCall and @jane, not `@oncall`, mail oncall@example.com, @here"}
		ts.resolveMentions(t.Context(), alert)

		assert.Equal(t, "Ping <!subteam^S1> and @jane, not `@oncall`, mail oncall@example.com, @here", alert.Text)
		assert.InDelta(t, 1.0, ts.metrics.counter(groupMentionLookupsTotalMetric, groupMentionResultResolved), 0)
		assert.InDelta(t, 1.0, ts.metrics.counter(groupMentionLookupsTotalMetric, groupMentionResultNotFound), 0, "@here is never looked up")
	})

	t.Run("special handles alone cause no lookup", func(t *testing.T) {
		t.Parallel()

		ts, fake := newEmailMentionTestServer(t)

		alert := &types.Alert{Text: "@here @channel @everyone", Escalation: []*types.Escalation{{SlackMentions: []string{"@here"}}}}
		ts.resolveMentions(t.Context(), alert)

		assert.Equal(t, "@here @channel @everyone", alert.Text)
		assert.Zero(t, fake.groupCalls)
	})

	t.Run("lookup error keeps the handles", func(t *testing.T) {
		t.Parallel()

		ts, fake := newEmailMentionTestServer(t)
		fake.groupsErr = errors.New("ratelimited")

		alert := &types.Alert{Escalation: []*types.Escalation{{SlackMentions: []string{"@oncall", "@jane"}}}}
		ts.resolveMentions(t.Context(), alert)

		assert.Equal(t, []string{"@oncall", "@jane"}, alert.Escalation[0].SlackMentions)
		assert.InDelta(t, 2.0, ts.metrics.counter(groupMentionLookupsTotalMetric, groupMentionResultError), 0)
	})

	t.Run("timeout keeps the handles, and email lookups share the time limit", func(t *testing.T) {
		t.Parallel()

		ts, fake := newEmailMentionTestServer(t)
		ts.cfg.MentionLookupTimeoutMs = 100
		fake.groupsSlow = true

		alert := &types.Alert{
			Text:       "<@slow@example.com> <@jane@example.com>",
			Escalation: []*types.Escalation{{SlackMentions: []string{"@oncall"}}},
		}

		started := time.Now()
		ts.resolveMentions(t.Context(), alert)

		assert.Less(t, time.Since(started), time.Second)
		assert.Equal(t, "slow@example.com <@U1>", alert.Text)
		assert.Equal(t, []string{"@oncall"}, alert.Escalation[0].SlackMentions)
		assert.InDelta(t, 1.0, ts.metrics.counter(groupMentionLookupsTotalMetric, groupMentionResultTimeout), 0)
	})

	t.Run("no handles, no lookup", func(t *testing.T) {
		t.Parallel()

		ts, fake := newEmailMentionTestServer(t)

		alert := &types.Alert{Escalation: []*types.Escalation{{SlackMentions: []string{"<!here>", "<!subteam^S1>"}}}}
		ts.resolveMentions(t.Context(), alert)

		assert.Equal(t, []string{"<!here>", "<!subteam^S1>"}, alert.Escalation[0].SlackMentions)
		assert.Zero(t, fake.groupCalls)
	})
}

func TestServer_GroupMentions(t *testing.T) {
	t.Parallel()

	ts, fake := newEmailMentionTestServer(t)
	fake.groups = map[string]string{"S1": "oncall"}

	body := `{"header":"h","slackChannelId":"` + allowedChannel + `",` +
		`"escalation":[{"severity":"panic","delaySeconds":60,"slackMentions":["@oncall","<!subteam^S2>","@jane"]}]}`

	w := ts.post(t, "/alerts", body, bearer(testKeyUnrestricted))
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())

	queued := ts.queuedAlerts()
	require.Len(t, queued, 1)
	assert.Equal(t, []string{"<!subteam^S1>", "<!subteam^S2>", "@jane"}, queued[0].Escalation[0].SlackMentions)
}
