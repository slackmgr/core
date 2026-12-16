package models

import (
	"slices"

	"github.com/slackmgr/types"
)

// IsWebhookVisible returns true if the button of the given webhook is shown in the issue's Slack post.
// Archived issues show no webhook buttons, since the buttons no longer work (see [Issue.HasArchivedWebhookButtons]).
// Otherwise, the button depends on the webhook's display mode, and on whether it is hidden by an active
// post-click state.
func (issue *Issue) IsWebhookVisible(hook *types.Webhook) bool {
	if issue.Archived {
		return false
	}

	return issue.isWebhookVisibleIfActive(hook)
}

// HasArchivedWebhookButtons returns true if the issue is archived, and its Slack post may still show webhook buttons
// or the handoff button (see [Issue.CanBeHandedOff]), which no longer work. The post was last rendered before the
// issue was archived, so the buttons are those that were visible when the issue was still active.
//
// It returns false if the issue has no (known) Slack post, or if the post was terminated (deleted) by emoji.
func (issue *Issue) HasArchivedWebhookButtons() bool {
	if !issue.Archived || !issue.HasSlackPost() || issue.HasPendingSlackPost() || issue.IsEmojiTerminated {
		return false
	}

	return issue.isHandoffVisibleIfActive() || slices.ContainsFunc(issue.LastAlert.Webhooks, issue.isWebhookVisibleIfActive)
}

// isWebhookVisibleIfActive returns true if the button of the given webhook is shown, ignoring whether the issue
// is archived.
func (issue *Issue) isWebhookVisibleIfActive(hook *types.Webhook) bool {
	if hook == nil {
		return false
	}

	resolved := issue.IsResolved()

	if resolved && (hook.DisplayMode == "" || hook.DisplayMode == types.WebhookDisplayModeOpenIssue) {
		return false
	}

	if !resolved && hook.DisplayMode == types.WebhookDisplayModeResolvedIssue {
		return false
	}

	return !issue.IsWebhookHidden(hook.ID)
}

// isHandoffVisibleIfActive returns true if the handoff button is shown in the issue's Slack post, ignoring whether
// the issue is archived: the last alert has a handoff channel (set by the API for alerts routed to a recipient),
// the handoff is not disabled, the alert has follow-up enabled, and the issue has not been moved, and is not
// resolved. Issues without follow-up are fire-and-forget, and archived shortly after the alert is received (see
// fireAndForgetArchiveDelay), so they are never offered a handoff.
func (issue *Issue) isHandoffVisibleIfActive() bool {
	return issue.LastAlert.HandoffChannelID != "" && !issue.LastAlert.Handoff.IsDisabled() &&
		issue.LastAlert.IssueFollowUpEnabled && !issue.IsMoved && !issue.IsResolved()
}
