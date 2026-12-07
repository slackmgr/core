package controllers

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/types"
)

func sendCommand(ctx context.Context, fifoQueue FifoQueueProducer, cmd *models.Command) error {
	body, err := json.Marshal(cmd)
	if err != nil {
		return fmt.Errorf("failed to marshal command: %w", err)
	}

	return fifoQueue.Send(ctx, cmd.SlackChannelID, cmd.DedupID(), string(body))
}

// userIsChannelAdmin reports whether the user is an admin of the channel: a global admin, an admin of the channel
// in the manager settings, or the user of a direct message between the bot and that user (alerts routed to a single
// user). A failed direct message lookup is logged, and the settings are used.
func userIsChannelAdmin(ctx context.Context, managerSettings *models.ManagerSettingsWrapper, apiClient SlackAPIClient, channelID, userID string, logger types.Logger) bool {
	if userID != "" {
		dmUser, err := apiClient.DirectMessageUser(ctx, channelID)

		switch {
		case err != nil:
			logger.Errorf("Failed to check if channel %s is a direct message: %s", channelID, err)
		case dmUser != "" && dmUser == userID:
			return true
		}
	}

	return managerSettings.GetSettings().UserIsChannelAdmin(ctx, channelID, userID, apiClient.UserIsInGroup)
}
