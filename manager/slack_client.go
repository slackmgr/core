package manager

import (
	"context"

	"github.com/slackmgr/core/internal/models"
)

// SlackClient is the internal Slack API interface used by the coordinator and channel
// managers to query channel state and post or update Slack messages. It is implemented
// by the internal slack.Client and is exposed here to allow injection of test doubles.
type SlackClient interface {
	// GetChannelName returns the human-readable name of the given Slack channel, or an
	// empty string if the name cannot be resolved.
	GetChannelName(ctx context.Context, channelID string) string

	// IsAlertChannel reports whether channelID is a valid target for alerts.
	// Returns the channel name and any lookup error alongside the boolean result.
	IsAlertChannel(ctx context.Context, channelID string) (bool, string, error)

	// IsDirectMessage reports whether channelID is a direct message between the bot and a user, used for alerts
	// routed to a single user. Issues in direct messages cannot be moved, except by a handoff (see [github.com/slackmgr/types.Handoff]).
	IsDirectMessage(ctx context.Context, channelID string) (bool, error)

	// DirectMessageRecipient returns the Slack user ID and the name (real name, else display name) of the user
	// that the bot has the given direct message with. The user ID is empty if the channel is not a direct message.
	// If the name lookup fails, the user ID is returned with an empty name and the error.
	DirectMessageRecipient(ctx context.Context, channelID string) (userID, name string, err error)

	// Update rebuilds and posts the consolidated issue summary message for all open
	// issues in the given channel.
	Update(ctx context.Context, channelID string, allChannelIssues []*models.Issue) error

	// UpdateSingleIssue creates or updates the Slack message for one issue, if needed. Frequent updates of the same
	// message are throttled, unless the update has a significant change (e.g. status, severity, header or buttons).
	// A throttled update is posted by a later [SlackClient.Update] call.
	UpdateSingleIssue(ctx context.Context, issue *models.Issue, reason string) error

	// Delete removes an issue's Slack message. When updateIfMessageHasReplies is true
	// and the post already has thread replies, the message is replaced with a tombstone
	// instead of being deleted outright. To delete an arbitrary post use [SlackClient.DeletePost].
	Delete(ctx context.Context, issue *models.Issue, reason string, updateIfMessageHasReplies bool) error

	// RemoveArchivedButtons updates the Slack post of an archived issue, so that it no longer shows webhook buttons.
	// It never creates or deletes a post, never changes the issue, and never waits for rate limits.
	RemoveArchivedButtons(ctx context.Context, issue *models.Issue) error

	// DeletePost deletes an arbitrary Slack message identified by channelID and timestamp.
	DeletePost(ctx context.Context, channelID, ts string) error

	// PostHandoffNotice posts a short message in the direct message that the issue was handed off from (see
	// [github.com/slackmgr/types.Handoff]), telling that the user handed it off to the channel the issue is in now.
	PostHandoffNotice(ctx context.Context, issue *models.Issue, directMessageChannelID, userID string) error

	// NotifyWebhookOutcome informs the user who clicked a webhook button about the outcome, either by updating the
	// confirmation modal or with an ephemeral message. Errors are logged, not returned.
	NotifyWebhookOutcome(ctx context.Context, outcome *models.WebhookOutcome)
}
