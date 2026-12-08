package restapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// emailLookupFake is a Slack client whose email lookups are answered by email address:
//   - jane@example.com → U1, john@example.com → U2, nN@example.com → UN
//   - missing@example.com → not found
//   - broken@example.com → error
//   - slow@example.com → blocks until the context is done
type emailLookupFake struct {
	mockSlackClient

	groups     map[string]string
	groupsErr  error
	groupsSlow bool

	mu         sync.Mutex
	calls      []string
	groupCalls int
}

func (f *emailLookupFake) LookupUserIDByEmailNoWait(ctx context.Context, email string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, email)
	f.mu.Unlock()

	switch email {
	case "jane@example.com":
		return "U1", nil
	case "john@example.com":
		return "U2", nil
	case "missing@example.com":
		return "", internal.ErrUserNotFound
	case "broken@example.com":
		return "", errors.New("slack unavailable")
	case "slow@example.com":
		<-ctx.Done()
		return "", ctx.Err()
	}

	if n, ok := strings.CutSuffix(email, "@example.com"); ok && strings.HasPrefix(n, "n") {
		return "U" + strings.ToUpper(n), nil
	}

	return "", internal.ErrUserNotFound
}

func (f *emailLookupFake) ListUserGroupHandlesNoWait(ctx context.Context) (map[string]string, error) {
	f.mu.Lock()
	f.groupCalls++
	f.mu.Unlock()

	if f.groupsSlow {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	return f.groups, f.groupsErr
}

func (f *emailLookupFake) lookups() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.calls...)
}

func newEmailMentionTestServer(t *testing.T) (*channelAuthTestServer, *emailLookupFake) {
	t.Helper()

	ts := newChannelAuthTestServer(t, "allow")
	fake := &emailLookupFake{}
	ts.slackClient = fake
	ts.registerEmailMentionMetrics()
	ts.registerGroupMentionMetrics()

	return ts, fake
}

func TestResolveEmailMentions_Text(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		text       string
		want       string
		wantResult map[string]float64
	}{
		{
			name:       "resolved",
			text:       "Disk full, <@jane@example.com> please look",
			want:       "Disk full, <@U1> please look",
			wantResult: map[string]float64{emailMentionResultResolved: 1},
		},
		{
			name:       "case-insensitive and deduplicated",
			text:       "<@Jane@Example.com> and <@jane@example.com>",
			want:       "<@U1> and <@U1>",
			wantResult: map[string]float64{emailMentionResultResolved: 1},
		},
		{
			name:       "label is dropped when resolved",
			text:       "<@jane@example.com|Jane Doe>",
			want:       "<@U1>",
			wantResult: map[string]float64{emailMentionResultResolved: 1},
		},
		{
			name:       "not found becomes the email address",
			text:       "hi <@missing@example.com>",
			want:       "hi missing@example.com",
			wantResult: map[string]float64{emailMentionResultNotFound: 1},
		},
		{
			name:       "not found with label becomes the label",
			text:       "hi <@missing@example.com|Missing Person>",
			want:       "hi Missing Person",
			wantResult: map[string]float64{emailMentionResultNotFound: 1},
		},
		{
			name:       "error becomes the email address",
			text:       "hi <@broken@example.com>",
			want:       "hi broken@example.com",
			wantResult: map[string]float64{emailMentionResultError: 1},
		},
		{
			name:       "mixed",
			text:       "<@jane@example.com> <@missing@example.com> <@john@example.com> <@U9> <!here>",
			want:       "<@U1> missing@example.com <@U2> <@U9> <!here>",
			wantResult: map[string]float64{emailMentionResultResolved: 2, emailMentionResultNotFound: 1},
		},
		{
			name: "plain email addresses are not mentions",
			text: "mail jane@example.com or <mailto:jane@example.com|jane>",
			want: "mail jane@example.com or <mailto:jane@example.com|jane>",
		},
		{
			name: "too long address becomes plain text without a lookup",
			text: "<@" + strings.Repeat("a", types.MaxMentionEmailLength) + "@example.com>",
			want: strings.Repeat("a", types.MaxMentionEmailLength) + "@example.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ts, fake := newEmailMentionTestServer(t)
			alert := &types.Alert{Text: tt.text}

			ts.resolveMentions(t.Context(), alert)

			assert.Equal(t, tt.want, alert.Text)

			total := 0.0

			for result, want := range tt.wantResult {
				assert.InDelta(t, want, ts.metrics.counter(emailMentionLookupsTotalMetric, result), 0, result)
				total += want
			}

			assert.Len(t, fake.lookups(), int(total))
		})
	}
}

func TestResolveEmailMentions_LimitPerAlert(t *testing.T) {
	t.Parallel()

	ts, fake := newEmailMentionTestServer(t)

	text := make([]string, 0, maxEmailMentionsPerAlert+3)
	want := make([]string, 0, maxEmailMentionsPerAlert+3)

	for i := range maxEmailMentionsPerAlert + 2 {
		n := "n" + string(rune('a'+i))
		text = append(text, "<@"+n+"@example.com>")

		if i < maxEmailMentionsPerAlert {
			want = append(want, "<@U"+strings.ToUpper(n)+">")
		} else {
			want = append(want, n+"@example.com")
		}
	}

	// A repeated address does not count against the limit.
	text = append(text, "<@na@example.com>")
	want = append(want, "<@UNA>")

	alert := &types.Alert{Text: strings.Join(text, " ")}
	ts.resolveMentions(t.Context(), alert)

	assert.Equal(t, strings.Join(want, " "), alert.Text)
	assert.Len(t, fake.lookups(), maxEmailMentionsPerAlert)
	assert.InDelta(t, 2.0, ts.metrics.counter(emailMentionLookupsTotalMetric, emailMentionResultOverLimit), 0)
}

func TestResolveEmailMentions_Escalation(t *testing.T) {
	t.Parallel()

	ts, fake := newEmailMentionTestServer(t)

	alert := &types.Alert{
		Text: "<@jane@example.com>",
		Escalation: []*types.Escalation{
			nil,
			{SlackMentions: []string{"<!here>", "<@JANE@example.com>", "<@missing@example.com>", "<@U9>"}},
			{SlackMentions: []string{"<@broken@example.com>"}},
		},
	}

	ts.resolveMentions(t.Context(), alert)

	assert.Equal(t, "<@U1>", alert.Text)
	assert.Equal(t, []string{"<!here>", "<@U1>", "<@U9>"}, alert.Escalation[1].SlackMentions, "unresolved email mentions are dropped")
	assert.Empty(t, alert.Escalation[2].SlackMentions)
	assert.ElementsMatch(t, []string{"jane@example.com", "missing@example.com", "broken@example.com"}, fake.lookups(), "each address is looked up once")
}

func TestResolveEmailMentions_AcrossAlerts(t *testing.T) {
	t.Parallel()

	ts, fake := newEmailMentionTestServer(t)

	a1 := &types.Alert{Text: "<@jane@example.com>"}
	a2 := &types.Alert{Text: "<@jane@example.com> <@john@example.com>"}

	ts.resolveMentions(t.Context(), a1, a2)

	assert.Equal(t, "<@U1>", a1.Text)
	assert.Equal(t, "<@U1> <@U2>", a2.Text)
	assert.ElementsMatch(t, []string{"jane@example.com", "john@example.com"}, fake.lookups())
}

func TestResolveEmailMentions_Timeout(t *testing.T) {
	t.Parallel()

	ts, _ := newEmailMentionTestServer(t)
	ts.cfg.MentionLookupTimeoutMs = 100

	alert := &types.Alert{Text: "<@slow@example.com> <@jane@example.com>"}

	started := time.Now()
	ts.resolveMentions(t.Context(), alert)

	assert.Less(t, time.Since(started), time.Second, "the lookups are bounded by the time limit")
	assert.Equal(t, "slow@example.com <@U1>", alert.Text)
	assert.InDelta(t, 1.0, ts.metrics.counter(emailMentionLookupsTotalMetric, emailMentionResultTimeout), 0)
	assert.InDelta(t, 1.0, ts.metrics.counter(emailMentionLookupsTotalMetric, emailMentionResultResolved), 0)
}

func TestResolveEmailMentions_NoMentions(t *testing.T) {
	t.Parallel()

	ts, fake := newEmailMentionTestServer(t)

	alert := &types.Alert{Text: "no mentions <@U1>", Escalation: []*types.Escalation{{SlackMentions: []string{"<!here>"}}}}
	ts.resolveMentions(t.Context(), alert)

	assert.Equal(t, "no mentions <@U1>", alert.Text)
	assert.Equal(t, []string{"<!here>"}, alert.Escalation[0].SlackMentions)
	assert.Empty(t, fake.lookups())
}

func TestResolveEmailMentions_NoSlackClient(t *testing.T) {
	t.Parallel()

	ts, _ := newEmailMentionTestServer(t)
	ts.slackClient = nil

	alert := &types.Alert{Text: "<@jane@example.com>"}
	ts.resolveMentions(t.Context(), alert)

	assert.Equal(t, "jane@example.com", alert.Text)
}

func TestServer_EmailMentions(t *testing.T) {
	t.Parallel()

	ts, _ := newEmailMentionTestServer(t)

	body := `{"header":"h","slackChannelId":"` + allowedChannel + `","text":"<@jane@example.com> <@missing@example.com>",` +
		`"escalation":[{"severity":"panic","delaySeconds":60,"slackMentions":["<@john@example.com>","<@missing@example.com>"]}]}`

	w := ts.post(t, "/alerts", body, bearer(testKeyUnrestricted))
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())

	queued := ts.queuedAlerts()
	require.Len(t, queued, 1)
	assert.Equal(t, "<@U1> missing@example.com", queued[0].Text)
	require.Len(t, queued[0].Escalation, 1)
	assert.Equal(t, []string{"<@U2>"}, queued[0].Escalation[0].SlackMentions)
}

func TestServer_EmailMentions_QueuedAlert(t *testing.T) {
	t.Parallel()

	ts, _ := newEmailMentionTestServer(t)

	err := ts.processQueuedAlert(t.Context(), &types.Alert{Header: "h", SlackChannelID: allowedChannel, Text: "<@jane@example.com>"})
	require.NoError(t, err)

	queued := ts.queuedAlerts()
	require.Len(t, queued, 1)
	assert.Equal(t, "<@U1>", queued[0].Text)
}
