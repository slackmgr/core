package models //nolint:testpackage // Internal test to access unexported fields

import (
	"testing"
	"time"

	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
)

func TestIssue_IsWebhookVisible(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		displayMode types.WebhookDisplayMode
		resolved    bool
		archived    bool
		hidden      bool
		want        bool
	}{
		{name: "default mode, open issue", want: true},
		{name: "default mode, resolved issue", resolved: true, want: false},
		{name: "open_issue mode, open issue", displayMode: types.WebhookDisplayModeOpenIssue, want: true},
		{name: "open_issue mode, resolved issue", displayMode: types.WebhookDisplayModeOpenIssue, resolved: true, want: false},
		{name: "resolved_issue mode, open issue", displayMode: types.WebhookDisplayModeResolvedIssue, want: false},
		{name: "resolved_issue mode, resolved issue", displayMode: types.WebhookDisplayModeResolvedIssue, resolved: true, want: true},
		{name: "always mode, open issue", displayMode: types.WebhookDisplayModeAlways, want: true},
		{name: "always mode, resolved issue", displayMode: types.WebhookDisplayModeAlways, resolved: true, want: true},
		{name: "hidden by post-click state", displayMode: types.WebhookDisplayModeAlways, hidden: true, want: false},
		{name: "always mode, archived open issue", displayMode: types.WebhookDisplayModeAlways, archived: true, want: false},
		{name: "always mode, archived resolved issue", displayMode: types.WebhookDisplayModeAlways, resolved: true, archived: true, want: false},
		{name: "default mode, archived open issue", archived: true, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			hook := &types.Webhook{ID: "refresh", DisplayMode: tt.displayMode}
			issue := webhookVisibilityIssue(hook, tt.resolved)
			issue.Archived = tt.archived

			if tt.hidden {
				issue.PostClick = &PostClickState{WebhookID: "refresh", AfterClick: types.WebhookAfterClick{HideButtons: types.WebhookHideButtonsAll}}
			}

			assert.Equal(t, tt.want, issue.IsWebhookVisible(hook))
		})
	}

	t.Run("nil webhook is not visible", func(t *testing.T) {
		t.Parallel()

		issue := webhookVisibilityIssue(nil, false)
		assert.False(t, issue.IsWebhookVisible(nil))
	})
}

func TestIssue_HasArchivedWebhookButtons(t *testing.T) {
	t.Parallel()

	always := &types.Webhook{ID: "refresh", DisplayMode: types.WebhookDisplayModeAlways}
	openOnly := &types.Webhook{ID: "restart"}

	tests := []struct {
		name     string
		hook     *types.Webhook
		resolved bool
		mutate   func(issue *Issue)
		want     bool
	}{
		{name: "always button on resolved issue", hook: always, resolved: true, want: true},
		{name: "always button on open issue", hook: always, want: true},
		{name: "open_issue button on open (fire-and-forget) issue", hook: openOnly, want: true},
		{name: "open_issue button on resolved issue", hook: openOnly, resolved: true, want: false},
		{name: "no webhooks", want: false},
		{name: "not archived", hook: always, resolved: true, mutate: func(issue *Issue) { issue.Archived = false }, want: false},
		{name: "no Slack post", hook: always, resolved: true, mutate: func(issue *Issue) { issue.SlackPostID = "" }, want: false},
		{name: "pending Slack post", hook: always, resolved: true, mutate: func(issue *Issue) { issue.SlackPostPendingSince = time.Now() }, want: false},
		{name: "terminated by emoji", hook: always, resolved: true, mutate: func(issue *Issue) { issue.IsEmojiTerminated = true }, want: false},
		{
			name: "hidden by post-click state",
			hook: always,
			mutate: func(issue *Issue) {
				issue.PostClick = &PostClickState{WebhookID: "refresh", AfterClick: types.WebhookAfterClick{HideButtons: types.WebhookHideButtonsAll}}
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			issue := webhookVisibilityIssue(tt.hook, tt.resolved)
			issue.Archived = true
			issue.SlackPostID = "1700000000.000100"

			if tt.mutate != nil {
				tt.mutate(issue)
			}

			assert.Equal(t, tt.want, issue.HasArchivedWebhookButtons())
		})
	}
}

// webhookVisibilityIssue returns an issue with the given webhook (if any), resolved or open.
func webhookVisibilityIssue(hook *types.Webhook, resolved bool) *Issue {
	alert := &Alert{Alert: types.Alert{Severity: types.AlertError, IssueFollowUpEnabled: true, SlackChannelID: "C12345"}}

	if hook != nil {
		alert.Webhooks = []*types.Webhook{hook}
	}

	issue := &Issue{LastAlert: alert, ResolveTime: time.Now().Add(time.Hour)}

	if resolved {
		issue.LastAlert.Severity = types.AlertResolved
	}

	return issue
}

func TestIssue_HasArchivedWebhookButtons_Handoff(t *testing.T) {
	t.Parallel()

	always := &types.Webhook{ID: "refresh", DisplayMode: types.WebhookDisplayModeAlways}
	openOnly := &types.Webhook{ID: "restart"}

	tests := []struct {
		name     string
		hook     *types.Webhook
		resolved bool
		mutate   func(issue *Issue)
		want     bool
	}{
		{name: "handoff only", want: true},
		{name: "handoff and webhook", hook: openOnly, want: true},
		{name: "handoff and webhook on resolved issue", hook: always, resolved: true, want: true},
		{name: "handoff only on resolved issue", resolved: true, want: false},
		{name: "no handoff channel", mutate: func(i *Issue) { i.LastAlert.HandoffChannelID = "" }, want: false},
		{name: "handed off", mutate: func(i *Issue) { i.RegisterMoveRequest(MoveIssueReasonHandoff, "user", "C99999", "team") }, want: false},
		{name: "moved by user command", mutate: func(i *Issue) { i.RegisterMoveRequest(MoveIssueReasonUserCommand, "user", "C99999", "team") }, want: false},
		{name: "disabled", mutate: func(i *Issue) { i.LastAlert.Handoff = &types.Handoff{Disabled: true} }, want: false},
		{name: "follow-up disabled", mutate: func(i *Issue) { i.LastAlert.IssueFollowUpEnabled = false }, want: false},
		{name: "terminated by emoji", mutate: func(i *Issue) { i.IsEmojiTerminated = true }, want: false},
		{name: "not archived", mutate: func(i *Issue) { i.Archived = false }, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			issue := webhookVisibilityIssue(tt.hook, tt.resolved)
			issue.LastAlert.OriginalSlackChannelID = issue.LastAlert.SlackChannelID
			issue.LastAlert.HandoffChannelID = "C67890"
			issue.Archived = true
			issue.SlackPostID = "1700000000.000100"

			if tt.mutate != nil {
				tt.mutate(issue)
			}

			assert.Equal(t, tt.want, issue.HasArchivedWebhookButtons())
		})
	}
}
