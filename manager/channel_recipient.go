package manager

import (
	"context"
	"time"

	"github.com/slackmgr/core/internal/models"
)

// currentRecipient returns the Slack user ID and name of the recipient of a direct message channel, or empty strings
// if the channel is not a direct message (or not yet known to be one), or the recipient was never looked up. Like
// the channel name (see currentSlackChannelName), the recipient is looked up at most once per channel info cache
// TTL (and once per [channelNameRetryInterval] after a failed lookup), and the last known values are kept when a
// lookup fails. The name is personal data, and is never logged.
// Must only be called from the channel manager goroutine, after currentSlackChannelName (which detects direct
// messages).
func (c *channelManager) currentRecipient(ctx context.Context) (string, string) {
	if !c.directMessageKnown || !c.isDirectMessage {
		return "", ""
	}

	now := time.Now()

	if now.Before(c.recipientNextRefresh) {
		return c.recipientUserID, c.recipientName
	}

	lookupCtx, cancel := context.WithTimeout(ctx, channelNameLookupTimeout)
	defer cancel()

	interval := channelNameRefreshInterval(c.cfg)
	userID, name, err := c.slackClient.DirectMessageRecipient(lookupCtx, c.channelID)

	if userID != "" {
		c.recipientUserID = userID
	}

	if err != nil || userID == "" || name == "" {
		if err != nil {
			c.logger.WithField("error", err.Error()).Debug("Failed to look up the recipient of the direct message")
		}

		c.recipientNextRefresh = now.Add(min(channelNameRetryInterval, interval))

		return c.recipientUserID, c.recipientName
	}

	c.recipientName = name
	c.recipientNextRefresh = now.Add(interval)

	return c.recipientUserID, c.recipientName
}

// setRecipient sets the recipient of an alert in a direct message channel (see currentRecipient).
// Must only be called from the channel manager goroutine, after currentSlackChannelName.
func (c *channelManager) setRecipient(ctx context.Context, alert *models.Alert) {
	userID, name := c.currentRecipient(ctx)
	applyRecipient(alert, userID, name)
}

// applyRecipient sets the recipient of an alert, if known. An unknown recipient or name never blanks a known one,
// but the name of another user is never kept.
func applyRecipient(alert *models.Alert, userID, name string) {
	if alert == nil || userID == "" {
		return
	}

	if alert.RecipientUserID != userID {
		alert.RecipientName = ""
	}

	alert.RecipientUserID = userID

	if name != "" {
		alert.RecipientName = name
	}
}
