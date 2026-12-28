package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	slackapi "github.com/slack-go/slack"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newArchivedButtonsTestIssue returns an archived, resolved issue with an existing Slack post, and a webhook button
// that is always shown.
func newArchivedButtonsTestIssue() *models.Issue {
	issue := newUpdateTestIssue("a", "ts-a")
	issue.LastAlert.Severity = types.AlertResolved
	issue.LastAlert.Webhooks = []*types.Webhook{{ID: "refresh", URL: "https://example.com", ButtonText: "Refresh", DisplayMode: types.WebhookDisplayModeAlways}}
	issue.SlackPostNeedsUpdate = false
	issue.SlackPostLastAction = models.ActionResolve
	issue.SlackAlertSentAtLeastOnce = true
	issue.Archived = true

	return issue
}

func TestGetWebhookButtons_ArchivedIssue(t *testing.T) {
	t.Parallel()

	issue := newArchivedButtonsTestIssue()
	issue.Archived = false
	assert.Len(t, getWebhookButtons(issue), 1, "always shown while the issue is active")

	issue.Archived = true
	assert.Empty(t, getWebhookButtons(issue), "never shown once the issue is archived")

	// The rest of the post is unchanged: only the webhook actions block is removed.
	c := newUpdateTestClient(t, &fakeSlackAPI{})

	issue.Archived = false
	active, err := json.Marshal(c.getMessageBlocks(issue, models.ActionResolve, postUpdateMethodUpdate))
	require.NoError(t, err)

	issue.Archived = true
	archived, err := json.Marshal(c.getMessageBlocks(issue, models.ActionResolve, postUpdateMethodUpdate))
	require.NoError(t, err)

	assert.Contains(t, string(active), `"action_id":"webhook_action`)
	assert.NotContains(t, string(archived), `"action_id":"webhook_action`)
	assert.Contains(t, string(archived), "Header a")
}

func TestClient_RemoveArchivedButtons(t *testing.T) {
	t.Parallel()

	t.Run("updates the post without webhook buttons, using the no-wait update", func(t *testing.T) {
		t.Parallel()

		api := &fakeSlackAPI{}
		c := newUpdateTestClient(t, api)
		issue := newArchivedButtonsTestIssue()

		before, err := json.Marshal(issue)
		require.NoError(t, err)

		require.NoError(t, c.RemoveArchivedButtons(context.Background(), issue))

		assert.Equal(t, []string{"ts-a"}, api.noWaitUpdates)
		assert.Empty(t, api.posts)
		assert.Empty(t, api.deletes)

		after, err := json.Marshal(issue)
		require.NoError(t, err)
		assert.JSONEq(t, string(before), string(after), "the issue is not changed")
	})

	skipped := []struct {
		name   string
		mutate func(issue *models.Issue)
	}{
		{name: "not archived", mutate: func(issue *models.Issue) { issue.Archived = false }},
		{name: "no Slack post", mutate: func(issue *models.Issue) { issue.SlackPostID = "" }},
		{name: "pending Slack post", mutate: func(issue *models.Issue) { issue.SlackPostPendingSince = time.Now() }},
		{name: "invalid channel", mutate: func(issue *models.Issue) { issue.SlackPostID = models.PostIDInvalidChannel }},
		{name: "terminated by emoji", mutate: func(issue *models.Issue) { issue.IsEmojiTerminated = true }},
	}

	for _, tt := range skipped {
		t.Run("skipped: "+tt.name, func(t *testing.T) {
			t.Parallel()

			api := &fakeSlackAPI{}
			c := newUpdateTestClient(t, api)
			issue := newArchivedButtonsTestIssue()
			tt.mutate(issue)

			require.NoError(t, c.RemoveArchivedButtons(context.Background(), issue))
			assert.Empty(t, api.updates)
			assert.Empty(t, api.posts)
			assert.Empty(t, api.deletes)
		})
	}

	t.Run("post without last action is rendered as an alert", func(t *testing.T) {
		t.Parallel()

		api := &fakeSlackAPI{}
		c := newUpdateTestClient(t, api)
		issue := newArchivedButtonsTestIssue()
		issue.SlackPostLastAction = models.ActionNone

		require.NoError(t, c.RemoveArchivedButtons(context.Background(), issue))
		assert.Equal(t, []string{"ts-a"}, api.noWaitUpdates)
	})

	errorTests := []struct {
		name    string
		err     error
		wantErr bool
	}{
		{name: "message unavailable is ignored", err: slackapi.SlackErrorResponse{Err: "message_not_found"}},
		{name: "channel unavailable is ignored", err: slackapi.SlackErrorResponse{Err: "channel_not_found"}},
		{name: "rate limit is returned", err: fmt.Errorf("failed to call Slack API chat.update: rate limit error: %w", &slackapi.RateLimitedError{}), wantErr: true},
		{name: "other error is returned", err: errors.New("some_unknown_error"), wantErr: true},
	}

	for _, tt := range errorTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			api := &fakeSlackAPI{updateErr: func(string) error { return tt.err }}
			c := newUpdateTestClient(t, api)
			issue := newArchivedButtonsTestIssue()

			err := c.RemoveArchivedButtons(context.Background(), issue)

			if tt.wantErr {
				require.ErrorIs(t, err, tt.err)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, "ts-a", issue.SlackPostID, "the post is never unregistered")
			assert.True(t, issue.Archived)
		})
	}
}
