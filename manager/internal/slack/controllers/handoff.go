package controllers

import (
	"context"
	"fmt"

	"github.com/slack-go/slack"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/types"
)

// handoffClickID is the ID used for the double click check of handoff buttons (see isWebhookClickAllowed). It cannot
// collide with webhook IDs, which are unique per alert, since the click check is per post.
const handoffClickID = "\x00handoff"

// handleHandoffRequest handles a click on the handoff button of an issue in a direct message (see types.Handoff).
// The button has a confirmation dialog, so the click is the confirmed request. It checks that the issue can still be
// handed off, and that the handoff channel is a valid alert channel, and then sends a move issue command with the
// handoff parameter. The user is told (ephemerally) if the issue cannot be handed off.
func (c *interactiveController) handleHandoffRequest(ctx context.Context, interaction slack.InteractionCallback, logger types.Logger) {
	respond := func(msg string) {
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", msg); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
	}

	dmUser, err := c.apiClient.DirectMessageUser(ctx, interaction.Channel.ID)
	if err != nil {
		logger.Errorf("Failed to check if channel %s is a direct message: %s", interaction.Channel.ID, err)
		respond("Sorry, but something went wrong. Please try again.")

		return
	}

	// Only the recipient can see the button, but the check is cheap.
	if dmUser == "" || dmUser != interaction.User.ID {
		respond("Sorry, but only the recipient of the issue can hand it off.")
		return
	}

	issue := c.issueFinder.FindIssueBySlackPost(ctx, interaction.Channel.ID, interaction.Message.Timestamp, true)

	if issue == nil {
		respond("Sorry, but no issue was found for this Slack message.")
		return
	}

	if !issue.CanBeHandedOff() {
		respond("Sorry, but this issue can no longer be handed off.")
		return
	}

	targetChannelID := issue.LastAlert.HandoffChannelID

	isAlertChannel, _, err := c.apiClient.IsAlertChannel(ctx, targetChannelID)
	if err != nil {
		logger.Errorf("Failed to verify if channel %s is a valid alert channel: %s", targetChannelID, err)
		respond("Sorry, but something went wrong. Please try again.")

		return
	}

	if !isAlertChannel {
		logger.WithField("handoff_channel_id", targetChannelID).Info("Handoff channel is not a valid alert channel")
		respond(fmt.Sprintf("Sorry, but the issue cannot be handed off: <#%s> is not managed by %s.", targetChannelID, c.managerSettings.GetSettings().AppFriendlyName))

		return
	}

	// The channel manager refuses the move too, but the user is only told here.
	hasOpenIssue, err := c.issueFinder.HasOpenIssue(ctx, targetChannelID, issue.CorrelationID)
	if err != nil {
		logger.Errorf("Failed to check for open issues in channel %s: %s", targetChannelID, err)
		respond("Sorry, but something went wrong. Please try again.")

		return
	}

	if hasOpenIssue {
		respond(fmt.Sprintf("Sorry, but the issue cannot be handed off: <#%s> already has an open issue for the same alert (correlation ID).", targetChannelID))
		return
	}

	// Ignore accidental double clicks. Repeated commands would be skipped anyway, since the issue is moved.
	if !c.isWebhookClickAllowed(interaction.Channel.ID, interaction.Message.Timestamp, handoffClickID) {
		return
	}

	userInfo, err := c.apiClient.GetUserInfo(ctx, interaction.User.ID)
	if err != nil {
		logger.Errorf("Failed to get user info: %s", err)
		respond("Sorry, but something went wrong. Please try again.")

		return
	}

	params := map[string]any{models.MoveIssueParamHandoff: true}
	cmd := models.NewCommand(interaction.Channel.ID, interaction.Message.Timestamp, "", userInfo.ID, userInfo.RealName, models.CommandActionMoveIssue, params)

	if err := sendCommand(ctx, c.commandQueue, cmd); err != nil {
		logger.Errorf("Failed to send command '%s': %s", models.CommandActionMoveIssue, err)
		respond("Sorry, but something went wrong. Please try again.")
	}
}
