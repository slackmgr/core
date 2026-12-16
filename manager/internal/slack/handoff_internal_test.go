package slack

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	slackapi "github.com/slack-go/slack"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/core/manager/internal/slack/controllers"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const handoffTestChannel = "C0HANDOFF01"

// newHandoffTestIssue returns an open issue with follow-up in a direct message that can be handed off to
// handoffTestChannel.
func newHandoffTestIssue() *models.Issue {
	issue := newUpdateTestIssue("a", "ts-a") // Has follow-up enabled
	issue.LastAlert.SlackChannelID = "D0123456789"
	issue.LastAlert.OriginalSlackChannelID = "D0123456789"
	issue.LastAlert.HandoffChannelID = handoffTestChannel

	return issue
}

func TestClient_GetHandoffButton(t *testing.T) {
	t.Parallel()

	c := newUpdateTestClient(t, &fakeSlackAPI{})

	t.Run("default button text, with confirmation", func(t *testing.T) {
		t.Parallel()

		button := c.getHandoffButton(newHandoffTestIssue())
		require.NotNil(t, button)
		assert.Equal(t, controllers.HandoffAction, button.ActionID)
		assert.Equal(t, "Move to team channel", button.Text.Text)
		require.NotNil(t, button.Confirm)
		assert.Contains(t, button.Confirm.Text.Text, "<#"+handoffTestChannel+">")
	})

	t.Run("alert button text wins", func(t *testing.T) {
		t.Parallel()

		issue := newHandoffTestIssue()
		issue.LastAlert.Handoff = &types.Handoff{ButtonText: "Escalate to platform"}

		button := c.getHandoffButton(issue)
		require.NotNil(t, button)
		assert.Equal(t, "Escalate to platform", button.Text.Text)
	})

	t.Run("no button", func(t *testing.T) {
		t.Parallel()

		tests := map[string]func(issue *models.Issue){
			"no handoff channel": func(issue *models.Issue) { issue.LastAlert.HandoffChannelID = "" },
			"disabled":           func(issue *models.Issue) { issue.LastAlert.Handoff = &types.Handoff{Disabled: true} },
			"resolved":           func(issue *models.Issue) { issue.LastAlert.Severity = types.AlertResolved },
			"follow-up disabled": func(issue *models.Issue) { issue.LastAlert.IssueFollowUpEnabled = false },
			"archived":           func(issue *models.Issue) { issue.Archived = true },
			"handed off": func(issue *models.Issue) {
				issue.RegisterMoveRequest(models.MoveIssueReasonHandoff, "user", handoffTestChannel, "team")
			},
		}

		for name, modify := range tests {
			issue := newHandoffTestIssue()
			modify(issue)
			assert.Nil(t, c.getHandoffButton(issue), name)
		}
	})
}

func TestClient_GetMessageBlocks_Handoff(t *testing.T) {
	t.Parallel()

	c := newUpdateTestClient(t, &fakeSlackAPI{})
	issue := newHandoffTestIssue()

	blocks, err := json.Marshal(c.getMessageBlocks(issue, models.ActionAlert, postUpdateMethodUpdate))
	require.NoError(t, err)
	assert.Contains(t, string(blocks), `"action_id":"issue_handoff"`, "the button is in the issue actions block")

	deleted, err := json.Marshal(c.getMessageBlocks(issue, models.ActionAlert, postUpdateMethodUpdateDeleted))
	require.NoError(t, err)
	assert.NotContains(t, string(deleted), `"action_id":"issue_handoff"`, "deleted posts have no buttons")
}

func TestClient_PostHandoffNotice(t *testing.T) {
	t.Parallel()

	t.Run("posts a notice with the escaped header", func(t *testing.T) {
		t.Parallel()

		api := &fakeSlackAPI{}
		c := newUpdateTestClient(t, api)

		issue := newHandoffTestIssue()
		issue.LastAlert.Header = "Disk <!channel> & co"
		issue.RegisterMoveRequest(models.MoveIssueReasonHandoff, "user", handoffTestChannel, "team")

		require.NoError(t, c.PostHandoffNotice(context.Background(), issue, "D0123456789", "U1"))

		require.Len(t, api.posts, 1)
		assert.Equal(t, ":outbox_tray: <@U1> handed off *Disk &lt;!channel&gt; &amp; co* to <#"+handoffTestChannel+">", api.posts[0])
		assert.Empty(t, api.metadata[0], "the notice is not an issue post")
	})

	t.Run("without header", func(t *testing.T) {
		t.Parallel()

		api := &fakeSlackAPI{}
		c := newUpdateTestClient(t, api)

		issue := newHandoffTestIssue()
		issue.LastAlert.Header = ""
		issue.LastAlert.FallbackText = ""
		issue.RegisterMoveRequest(models.MoveIssueReasonHandoff, "user", handoffTestChannel, "team")

		require.NoError(t, c.PostHandoffNotice(context.Background(), issue, "D0123456789", "U1"))

		require.Len(t, api.posts, 1)
		assert.Equal(t, ":outbox_tray: <@U1> handed off this issue to <#"+handoffTestChannel+">", api.posts[0])
	})

	t.Run(":status: placeholder is removed from the title", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name         string
			header       string
			fallbackText string
			wantTitle    string
		}{
			{name: "placeholder first", header: ":status: Disk full", wantTitle: "*Disk full*"},
			{name: "placeholder only uses the fallback text", header: ":status:", fallbackText: ":status: Disk full", wantTitle: "*Disk full*"},
			{name: "placeholder only, without fallback text", header: ":status:"},
			{name: "placeholder only in both", header: ":status:", fallbackText: " :status: "},
			{name: "placeholder in the middle", header: "Disk :status:  full\tnow", wantTitle: "*Disk full now*"},
			{name: "fallback text with placeholder", fallbackText: ":status: Disk full", wantTitle: "*Disk full*"},
			{name: "repeated placeholders", header: ":status::status: Disk full :status:", wantTitle: "*Disk full*"},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				api := &fakeSlackAPI{}
				c := newUpdateTestClient(t, api)

				issue := newHandoffTestIssue()
				issue.LastAlert.Header = tt.header
				issue.LastAlert.FallbackText = tt.fallbackText
				issue.RegisterMoveRequest(models.MoveIssueReasonHandoff, "user", handoffTestChannel, "team")

				require.NoError(t, c.PostHandoffNotice(context.Background(), issue, "D0123456789", "U1"))
				require.Len(t, api.posts, 1)

				if tt.wantTitle == "" {
					assert.Equal(t, ":outbox_tray: <@U1> handed off this issue to <#"+handoffTestChannel+">", api.posts[0])
					return
				}

				assert.Equal(t, ":outbox_tray: <@U1> handed off "+tt.wantTitle+" to <#"+handoffTestChannel+">", api.posts[0])
			})
		}
	})

	t.Run("post error", func(t *testing.T) {
		t.Parallel()

		api := &fakeSlackAPI{postErr: func(string) error { return errors.New("slack down") }}
		c := newUpdateTestClient(t, api)

		err := c.PostHandoffNotice(context.Background(), newHandoffTestIssue(), "D0123456789", "U1")
		require.ErrorContains(t, err, "slack down")
	})
}

func TestGetIssueOptionButtons_HandedOff(t *testing.T) {
	t.Parallel()

	issue := newHandoffTestIssue()
	assert.Len(t, getIssueOptionButtons(issue), 2, "move and details")

	issue.RegisterMoveRequest(models.MoveIssueReasonHandoff, "user", handoffTestChannel, "team")
	buttons := getIssueOptionButtons(issue)
	require.Len(t, buttons, 1, "handed off issues cannot be moved again")

	button, ok := buttons[0].(*slackapi.ButtonBlockElement)
	require.True(t, ok)
	assert.Equal(t, controllers.ViewIssueAction, button.Value)
}

func TestClient_RemoveArchivedButtons_Handoff(t *testing.T) {
	t.Parallel()

	api := &fakeSlackAPI{}
	c := newUpdateTestClient(t, api)

	// A post rendered while the issue was active shows the handoff button, and no webhook buttons.
	issue := newHandoffTestIssue()
	issue.SlackPostLastAction = models.ActionAlert
	issue.SlackAlertSentAtLeastOnce = true

	active, err := json.Marshal(c.getMessageBlocks(issue, models.ActionAlert, postUpdateMethodUpdate))
	require.NoError(t, err)
	require.Contains(t, string(active), `"action_id":"issue_handoff"`)

	issue.Archived = true
	require.True(t, issue.HasArchivedWebhookButtons(), "the archived post must be re-rendered")

	require.NoError(t, c.RemoveArchivedButtons(context.Background(), issue))
	assert.Equal(t, []string{"ts-a"}, api.noWaitUpdates, "the post is updated")

	// RemoveArchivedButtons renders the post with the last action (see getMessageOptionsBlocks). slack-go does not
	// expose the blocks of the update, so the same rendering is checked here.
	archived, err := json.Marshal(c.getMessageBlocks(issue, issue.SlackPostLastAction, postUpdateMethodUpdate))
	require.NoError(t, err)
	assert.NotContains(t, string(archived), `"action_id":"issue_handoff"`, "the re-rendered post has no handoff button")
	assert.Contains(t, string(archived), "Header a", "the rest of the post is unchanged")
}
