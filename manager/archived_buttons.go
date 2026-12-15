package manager

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/core/manager/internal/slack"
	"github.com/slackmgr/types"
)

const (
	// maxArchivedButtonRemovalsPerRun is the maximum number of remove archived buttons commands sent per channel per
	// processing run. It limits the extra Slack updates (and command queue messages) when many issues with webhook
	// buttons are archived at once. Posts beyond the limit keep their buttons, which then reply that the issue is
	// archived when clicked.
	maxArchivedButtonRemovalsPerRun = 10

	// archivedButtonsSendTimeout is the maximum time spent sending one remove archived buttons command to the
	// command queue.
	archivedButtonsSendTimeout = 5 * time.Second

	// archivedButtonsUpdateTimeout is the maximum time spent updating the Slack post when removing archived buttons.
	// The update runs under the channel lock, so it is kept short.
	archivedButtonsUpdateTimeout = 10 * time.Second

	// maxArchivedButtonsAttempts is the maximum number of attempts to remove the buttons from one post. After a
	// retryable failure, the command is sent to the command queue again, so that commands already queued for the
	// channel run first. After a rate limit, the rate limit gate also pauses the channel until the window has passed.
	maxArchivedButtonsAttempts = 3
)

// sendRemoveArchivedButtonsCommands sends a [models.CommandActionRemoveArchivedButtons] command for each of the given
// archived issues, up to [maxArchivedButtonRemovalsPerRun]. It must only be called after the issues have been saved
// as archived, so that the command finds them as such.
//
// Failures are logged, never returned: removing the buttons is cosmetic, and must never affect the archiving. Sending
// stops at the first failure, since the queue is then likely unavailable, so that the channel lock is not held for
// one timeout per issue.
func (c *channelManager) sendRemoveArchivedButtonsCommands(ctx context.Context, issues []*models.Issue) {
	if c.commandQueue == nil || len(issues) == 0 {
		return
	}

	if len(issues) > maxArchivedButtonRemovalsPerRun {
		c.logger.WithField("count", len(issues)).WithField("limit", maxArchivedButtonRemovalsPerRun).Info("Too many archived issues with webhook buttons, some posts keep their buttons")
		issues = issues[:maxArchivedButtonRemovalsPerRun]
	}

	for _, issue := range issues {
		if err := c.sendRemoveArchivedButtonsCommand(ctx, issue, 1); err != nil {
			c.logger.WithFields(issue.LogFields()).Infof("Failed to queue command to remove webhook buttons from archived issue post: %s", err)
			return
		}
	}
}

func (c *channelManager) sendRemoveArchivedButtonsCommand(ctx context.Context, issue *models.Issue, attempt int) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), archivedButtonsSendTimeout)
	defer cancel()

	cmd := models.NewRemoveArchivedButtonsCommand(issue, attempt)

	body, err := json.Marshal(cmd)
	if err != nil {
		return err
	}

	return c.commandQueue.Send(ctx, cmd.SlackChannelID, cmd.DedupID(), string(body))
}

// removeArchivedButtons handles a [models.CommandActionRemoveArchivedButtons] command, by removing the webhook buttons
// from the Slack post of the archived issue. It runs under the channel lock.
//
// It never fails the command, and never changes the issue, so the issue is not saved. The Slack update never waits for
// rate limits, and is limited by [archivedButtonsUpdateTimeout], so that it never holds up other commands or alerts
// in the channel. After a retryable failure (rate limit, transient error or timeout), the command is sent to the queue
// again, up to [maxArchivedButtonsAttempts] attempts. If all attempts fail, the post keeps its buttons, which reply
// that the issue is archived when clicked.
func (c *channelManager) removeArchivedButtons(ctx context.Context, issue *models.Issue, cmd *models.Command, logger types.Logger) (bool, error) {
	if !issue.Archived || issue.SlackPostID == slack.PostIDInvalidChannel {
		logger.Debug("Ignoring remove archived buttons command for issue that is not archived, or has no Slack post")
		return false, nil
	}

	ctx, cancel := context.WithTimeout(ctx, archivedButtonsUpdateTimeout)
	defer cancel()

	err := c.slackClient.RemoveArchivedButtons(ctx, issue)
	if err == nil {
		return false, nil
	}

	attempt := max(cmd.Attempt, 1)

	if !isRetryableArchivedButtonsError(err) || attempt >= maxArchivedButtonsAttempts || c.commandQueue == nil {
		logger.Infof("Failed to remove webhook buttons from archived issue post, giving up: %s", err)
		return false, nil
	}

	logger.Infof("Failed to remove webhook buttons from archived issue post, retrying later: %s", err)

	if err := c.sendRemoveArchivedButtonsCommand(ctx, issue, attempt+1); err != nil {
		logger.Infof("Failed to queue command to remove webhook buttons from archived issue post: %s", err)
	}

	return false, nil
}

// isRetryableArchivedButtonsError reports whether removing archived buttons may succeed if attempted again later.
func isRetryableArchivedButtonsError(err error) bool {
	return internal.IsRateLimitError(err) || internal.IsTransientError(err) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}
