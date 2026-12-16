package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/core/manager/internal/slack/views"
	"github.com/slackmgr/types"
)

const (
	CreateIssueAction          = "issue_create"
	CreateIssueModal           = "issue_create_modal"
	MoveIssueAction            = "issue_move"
	MoveIssueModal             = "issue_move_modal"
	HandoffAction              = "issue_handoff"
	ViewIssueAction            = "view_issue_details"
	ViewIssueActionModal       = "view_issue_details_modal" // #nosec G101
	ConfirmWebhookModal        = "confirm_webhook_modal"
	WebhookActionIDPrefix      = "webhook_action"
	OptionButtonActionIDPrefix = "option_button_action"

	// MinWebhookClickInterval defines the minimum allowed interval between two clicks on the same webhook.
	// This is to prevent accidental double clicks and potential issues caused by them.
	MinWebhookClickInterval = 2 * time.Second

	// WebhookSubmissionDispatchTimeout is the maximum time spent dispatching a webhook command after the confirmation
	// modal is submitted. Slack requires the submission to be acked within 3 seconds.
	WebhookSubmissionDispatchTimeout = 2 * time.Second
)

// archivedIssueButtonResponse is the reply to a click on a webhook button of an archived issue.
const archivedIssueButtonResponse = "This issue has been archived, so its buttons no longer work."

type IssueFinder interface {
	FindIssueBySlackPost(ctx context.Context, channelID string, slackPostID string, includeArchived bool) *models.Issue

	// HasOpenIssue reports whether the channel has an open issue with the given correlation ID.
	HasOpenIssue(ctx context.Context, channelID, correlationID string) (bool, error)
}

type privateModalMetadata struct {
	Values map[string]string `json:"values,omitempty"`
}

type interactiveController struct {
	clt             SocketModeClient
	apiClient       SlackAPIClient
	commandQueue    FifoQueueProducer
	issueFinder     IssueFinder
	logger          types.Logger
	managerSettings *models.ManagerSettingsWrapper
	lastWebhook     map[string]time.Time
	lastWebhookLock sync.Mutex
}

func newInteractiveController(clt SocketModeClient, apiClient SlackAPIClient, commandQueue FifoQueueProducer, issueFinder IssueFinder, logger types.Logger, managerSettings *models.ManagerSettingsWrapper) *interactiveController {
	return &interactiveController{
		clt:             clt,
		apiClient:       apiClient,
		commandQueue:    commandQueue,
		issueFinder:     issueFinder,
		logger:          logger,
		managerSettings: managerSettings,
		lastWebhook:     make(map[string]time.Time),
	}
}

// globalShortcutHandler handles all incoming interaction messages of type 'shortcut'
func (c *interactiveController) globalShortcutHandler(ctx context.Context, evt *socketmode.Event) {
	// No need to customize the ack in this context, so we send it immediately
	c.clt.Ack(ctx, evt.Request)

	interaction, logger, err := getInteractionAndLoggerFromEvent(evt, c.logger)
	if err != nil {
		c.logger.Errorf("Failed to get interaction from event: %s", err)
		return
	}

	switch interaction.CallbackID {
	case CreateIssueAction:
		c.handleCreateIssueRequest(ctx, interaction, logger)
	default:
		logger.Errorf("Unknown callback ID '%s' in global shortcut event", interaction.CallbackID)
	}
}

// messageActionHandler handles all incoming interaction messages of type 'message_action'
func (c *interactiveController) messageActionHandler(ctx context.Context, evt *socketmode.Event) {
	// No need to customize the ack in this context, so we send it immediately
	c.clt.Ack(ctx, evt.Request)

	interaction, logger, err := getInteractionAndLoggerFromEvent(evt, c.logger)
	if err != nil {
		c.logger.Errorf("Failed to get interaction from event: %s", err)
		return
	}

	switch interaction.CallbackID {
	case MoveIssueAction:
		c.handleMoveIssueRequest(ctx, interaction, logger)
	case ViewIssueAction:
		c.handleViewIssueDetailsRequest(ctx, interaction, logger)
	default:
		logger.Errorf("Unknown callback ID '%s' in message action event", interaction.CallbackID)
	}
}

// viewSubmissionHandler handles all incoming interaction messages of type 'view_submission'
func (c *interactiveController) viewSubmissionHandler(ctx context.Context, evt *socketmode.Event) {
	interaction, logger, err := getInteractionAndLoggerFromEvent(evt, c.logger)
	if err != nil {
		c.clt.Ack(ctx, evt.Request)
		c.logger.Errorf("Failed to get interaction from event: %s", err)
		return
	}

	// We can't ack just yet, the ack response may need to be customized with an error message

	switch interaction.View.CallbackID {
	case MoveIssueModal:
		c.moveIssueViewSubmission(ctx, evt, interaction, logger)
	case CreateIssueModal:
		c.createIssueViewSubmission(ctx, evt, interaction, logger)
	case ConfirmWebhookModal:
		c.webhookViewSubmission(ctx, evt, interaction, logger)
	default:
		c.clt.Ack(ctx, evt.Request)
		logger.Errorf("Unknown callback ID '%s' in view submission event", interaction.View.CallbackID)
	}
}

// blockActionsHandler handles all incoming interaction messages of type 'block_actions'
func (c *interactiveController) blockActionsHandler(ctx context.Context, evt *socketmode.Event) {
	// No need to customize the ack in this context, so we send it immediately
	c.clt.Ack(ctx, evt.Request)

	interaction, logger, err := getInteractionAndLoggerFromEvent(evt, c.logger)
	if err != nil {
		c.logger.Errorf("Failed to get interaction from event: %s", err)
		return
	}

	if len(interaction.ActionCallback.BlockActions) == 0 {
		logger.Error("Block actions callback without any actions")
		return
	}

	if len(interaction.ActionCallback.BlockActions) > 1 {
		logger.Error("Block actions callback with more than one action")
		return
	}

	actionID := interaction.ActionCallback.BlockActions[0].ActionID

	switch {
	case strings.HasPrefix(actionID, WebhookActionIDPrefix):
		c.handleWebhookRequest(ctx, interaction, interaction.ActionCallback.BlockActions[0], logger)
	case strings.HasPrefix(actionID, OptionButtonActionIDPrefix):
		c.handleIssueOptionsButtonRequest(ctx, interaction, interaction.ActionCallback.BlockActions[0], logger)
	case actionID == HandoffAction:
		c.handleHandoffRequest(ctx, interaction, logger)
	default:
		logger.Errorf("Unknown action ID %s in block action event", interaction.ActionCallback.BlockActions[0].ActionID)
	}
}

// defaultInteractiveHandler handles all incoming interaction messages not matched by any of the explicit handlers
func (c *interactiveController) defaultInteractiveHandler(ctx context.Context, evt *socketmode.Event) {
	c.clt.Ack(ctx, evt.Request)

	_, logger, err := getInteractionAndLoggerFromEvent(evt, c.logger)
	if err != nil {
		c.logger.Errorf("Failed to get interaction from event: %s", err)
		return
	}

	logger.Error("Unhandled interactive event")
}

// handleMoveIssueRequest handles a request to move an issue from one channel to another. It is triggered by a message shortcut.
// It opens a modal view with options to move the issue, IF the user is allowed to perform this action AND the issue state allows it.
// https://api.slack.com/interactivity/shortcuts/using#message_shortcuts
func (c *interactiveController) handleMoveIssueRequest(ctx context.Context, interaction slack.InteractionCallback, logger types.Logger) {
	userIsGlobalAdmin := c.managerSettings.GetSettings().UserIsGlobalAdmin(interaction.User.ID)

	if !userIsGlobalAdmin {
		msg := fmt.Sprintf("Sorry, but this feature is currently only available to %s global admins.", c.managerSettings.GetSettings().AppFriendlyName)
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", msg); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	managedChannel, _, err := c.apiClient.IsAlertChannel(ctx, interaction.Channel.ID)
	if err != nil {
		logger.Errorf("Failed to verify if channel %s is a valid alert channel: %s", interaction.Channel.ID, err)
		return
	}

	if !managedChannel {
		msg := fmt.Sprintf("Sorry, but you can only move messages in channels managed by %s.", c.managerSettings.GetSettings().AppFriendlyName)
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", msg); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	if dmUser, err := c.apiClient.DirectMessageUser(ctx, interaction.Channel.ID); err != nil {
		logger.Errorf("Failed to check if channel %s is a direct message: %s", interaction.Channel.ID, err)
		return
	} else if dmUser != "" {
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", "Sorry, but issues in direct messages cannot be moved."); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	issue := c.issueFinder.FindIssueBySlackPost(ctx, interaction.Channel.ID, interaction.Message.Timestamp, true)

	if issue == nil {
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", "Sorry, but no issue was found for this Slack message."); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	if issue.Archived {
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", "Sorry, but the issue is archived and cannot be moved."); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	if issue.IsHandedOff() {
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", "Sorry, but the issue was handed off from a direct message, and cannot be moved again."); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	if len(issue.LastAlert.Escalation) > 0 {
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", "Sorry, but issues with escalation rules cannot be moved."); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	metadata, err := newPrivateModalMetadata().Set("channelId", interaction.Channel.ID).Set("messageTs", interaction.Message.Timestamp).ToJSON()
	if err != nil {
		logger.Errorf("Failed to create modal metadata: %s", err)
		return
	}

	blocks, err := views.MoveIssueModal(c.managerSettings.GetSettings())
	if err != nil {
		logger.Errorf("Failed to generate view: %s", err)
		return
	}

	request := slack.ModalViewRequest{
		Type:            "modal",
		CallbackID:      MoveIssueModal,
		Title:           slack.NewTextBlockObject("plain_text", "Move issue", false, false),
		NotifyOnClose:   false,
		Close:           slack.NewTextBlockObject("plain_text", "Cancel", false, false),
		Submit:          slack.NewTextBlockObject("plain_text", "Move", false, false),
		ClearOnClose:    true,
		Blocks:          blocks,
		PrivateMetadata: metadata,
	}

	if err := c.apiClient.OpenModal(ctx, interaction.TriggerID, request); err != nil {
		logger.Errorf("failed to open modal view for move issue action: %s", err)
	}
}

// moveIssueViewSubmission handles the callback from the modal move issue dialog (created by handleMoveIssueRequest).
// It dispatches an async command with info about the move request, IF the Slack App integration is in the receiving channel.
func (c *interactiveController) moveIssueViewSubmission(ctx context.Context, evt *socketmode.Event, interaction slack.InteractionCallback, logger types.Logger) {
	targetChannelID, err := getSelectedValue(interaction, "select_channel", "select_channel_input")
	if err != nil {
		c.clt.Ack(ctx, evt.Request)
		logger.Errorf("Move issue view failed: %s", err)
		return
	}

	if interaction.View.PrivateMetadata == "" {
		c.clt.Ack(ctx, evt.Request)
		logger.Error("Missing value in private_metadata field of move issue view submission callback")
		return
	}

	isAlertChannel, _, err := c.apiClient.IsAlertChannel(ctx, targetChannelID)
	if err != nil {
		c.clt.Ack(ctx, evt.Request)
		logger.Errorf("Failed to verify if channel %s is a valid alert channel: %s", targetChannelID, err)
		return
	}

	// Receiving channel is not a managed alert channel - send ack with error message
	if !isAlertChannel {
		errMsg := "The channel must be managed by " + c.managerSettings.GetSettings().AppFriendlyName
		c.clt.AckWithFieldErrorMsg(ctx, evt, "select_channel", errMsg)
		return
	}

	// Issues cannot be moved to direct messages
	if dmUser, err := c.apiClient.DirectMessageUser(ctx, targetChannelID); err != nil {
		c.clt.Ack(ctx, evt.Request)
		logger.Errorf("Failed to check if channel %s is a direct message: %s", targetChannelID, err)
		return
	} else if dmUser != "" {
		c.clt.AckWithFieldErrorMsg(ctx, evt, "select_channel", "Issues cannot be moved to direct messages")
		return
	}

	// Parse the incoming metadata
	metadata := c.parsePrivateModalMetadata(interaction.View.PrivateMetadata)

	currentChannelID := metadata.Get("channelId")

	// Check that the target channel is not the same as the current channel
	if strings.EqualFold(targetChannelID, currentChannelID) {
		errMsg := "You cannot move an issue to the same channel"
		c.clt.AckWithFieldErrorMsg(ctx, evt, "select_channel", errMsg)
		return
	}

	// A channel cannot have two open issues with the same correlation ID. The channel manager refuses the move too,
	// but the user is only told here. If the issue is not found, the move command is skipped anyway.
	if issue := c.issueFinder.FindIssueBySlackPost(ctx, currentChannelID, metadata.Get("messageTs"), false); issue != nil {
		hasOpenIssue, err := c.issueFinder.HasOpenIssue(ctx, targetChannelID, issue.CorrelationID)
		if err != nil {
			c.clt.Ack(ctx, evt.Request)
			logger.Errorf("Failed to check for open issues in channel %s: %s", targetChannelID, err)

			return
		}

		if hasOpenIssue {
			c.clt.AckWithFieldErrorMsg(ctx, evt, "select_channel", "The channel already has an open issue for the same alert (correlation ID)")
			return
		}
	}

	// All is good - send normal ack and clear the modal view
	c.clt.AckWithPayload(ctx, evt.Request, slack.NewClearViewSubmissionResponse())

	// Fetch info about the user
	userInfo, err := c.apiClient.GetUserInfo(ctx, interaction.User.ID)
	if err != nil {
		logger.Errorf("Failed to get user info: %s", err)
		return
	}

	params := map[string]any{
		"targetChannelId": targetChannelID,
	}

	// Send an async command to move the issue
	action := models.CommandActionMoveIssue
	cmd := models.NewCommand(metadata.Get("channelId"), metadata.Get("messageTs"), "", userInfo.ID, userInfo.RealName, action, params)

	if err := sendCommand(ctx, c.commandQueue, cmd); err != nil {
		logger.Errorf("Failed to send command '%s': %s", action, err)
	}
}

// handleCreateIssueRequest handles a request to create a new issue in the current channel. It is triggered by a global shortcut.
// It opens a modal view with options to create the issue.
func (c *interactiveController) handleCreateIssueRequest(ctx context.Context, interaction slack.InteractionCallback, logger types.Logger) {
	blocks, err := views.CreateIssueModal(c.managerSettings.GetSettings())
	if err != nil {
		logger.Errorf("Failed to generate view: %s", err)
		return
	}

	request := slack.ModalViewRequest{
		Type:          "modal",
		CallbackID:    CreateIssueModal,
		Title:         slack.NewTextBlockObject("plain_text", "Create issue", false, false),
		NotifyOnClose: false,
		Close:         slack.NewTextBlockObject("plain_text", "Cancel", false, false),
		Submit:        slack.NewTextBlockObject("plain_text", "Create", false, false),
		ClearOnClose:  true,
		Blocks:        blocks,
	}

	if err := c.apiClient.OpenModal(ctx, interaction.TriggerID, request); err != nil {
		logger.Errorf("failed to open modal view for move issue action: %s", err)
	}
}

// createIssueViewSubmission handles the callback from the modal create issue dialog (created by handleCreateIssueRequest).
// It dispatches an async command with info about the create request, IF the Slack App integration is in the receiving channel.
func (c *interactiveController) createIssueViewSubmission(ctx context.Context, evt *socketmode.Event, interaction slack.InteractionCallback, logger types.Logger) {
	targetChannelID, err := getSelectedValue(interaction, "select_channel", "select_channel_input")
	if err != nil {
		c.clt.Ack(ctx, evt.Request)
		logger.Errorf("Create issue view failed: %s", err)
		return
	}

	isAlertChannel, _, err := c.apiClient.IsAlertChannel(ctx, targetChannelID)
	if err != nil {
		c.clt.Ack(ctx, evt.Request)
		logger.Errorf("Failed to verify if channel %s is a valid alert channel: %s", targetChannelID, err)
		return
	}

	// Receiving channel is not managed - send ack with error message
	if !isAlertChannel {
		errMsg := "The channel must be managed by " + c.managerSettings.GetSettings().AppFriendlyName
		c.clt.AckWithFieldErrorMsg(ctx, evt, "select_channel", errMsg)
		return
	}

	// Fetch info about the user
	userInfo, err := c.apiClient.GetUserInfo(ctx, interaction.User.ID)
	if err != nil {
		logger.Errorf("Failed to get user info: %s", err)
		return
	}

	isAdminInTargetChannel := c.managerSettings.GetSettings().UserIsChannelAdmin(ctx, targetChannelID, userInfo.ID, c.apiClient.UserIsInGroup)

	if !isAdminInTargetChannel {
		c.clt.AckWithFieldErrorMsg(ctx, evt, "select_channel", fmt.Sprintf("You need to be %s admin in the selected channel", c.managerSettings.GetSettings().AppFriendlyName))
		return
	}

	header, err := getInputValue(interaction, "issue_header", "issue_header_input")
	if err != nil {
		c.clt.Ack(ctx, evt.Request)
		logger.Errorf("Create issue view failed: %s", err)
		return
	}

	text, err := getInputValue(interaction, "issue_text", "issue_text_input")
	if err != nil {
		c.clt.Ack(ctx, evt.Request)
		logger.Errorf("Create issue view failed: %s", err)
		return
	}

	iconEmoji, err := getInputValue(interaction, "issue_emoji", "issue_emoji_input")
	if err != nil {
		c.clt.Ack(ctx, evt.Request)
		logger.Errorf("Create issue view failed: %s", err)
		return
	}

	if header == "" && text == "" {
		c.clt.AckWithFieldErrorMsg(ctx, evt, "issue_text", "Both header and text cannot be empty")
		return
	}

	severity, err := getSelectedValue(interaction, "issue_severity", "issue_severity_input")
	if err != nil {
		c.clt.Ack(ctx, evt.Request)
		logger.Errorf("Create issue view failed: %s", err)
		return
	}

	followUpEnabled, err := getCheckboxSelected(interaction, "issue_follow_up_enabled", "issue_follow_up_enabled_input", "enabled")
	if err != nil {
		c.clt.Ack(ctx, evt.Request)
		logger.Errorf("Create issue view failed: %s", err)
		return
	}

	autoResolveHoursString, err := getInputValue(interaction, "issue_auto_resolve", "issue_auto_resolve_input")
	if err != nil {
		c.clt.Ack(ctx, evt.Request)
		logger.Errorf("Create issue view failed: %s", err)
		return
	}

	autoResolveHours, err := strconv.Atoi(autoResolveHoursString)
	if err != nil || autoResolveHours < 0 || autoResolveHours > 8760 {
		c.clt.AckWithFieldErrorMsg(ctx, evt, "issue_auto_resolve", "Value must be integer 0-8760")
		return
	}

	// All is good - send normal ack and clear the modal view
	c.clt.AckWithPayload(ctx, evt.Request, slack.NewClearViewSubmissionResponse())

	params := map[string]any{
		"targetChannelId":    targetChannelID,
		"severity":           severity,
		"followUpEnabled":    followUpEnabled,
		"header":             header,
		"text":               text,
		"autoResolveSeconds": autoResolveHours * 3600,
		"iconEmoji":          iconEmoji,
	}

	// Send an async command to create the issue
	action := models.CommandActionCreateIssue
	cmd := models.NewCommand(targetChannelID, "", "", userInfo.ID, userInfo.RealName, action, params)

	if err := sendCommand(ctx, c.commandQueue, cmd); err != nil {
		logger.Errorf("Failed to send command '%s': %s", action, err)
	}
}

// handleViewIssueDetailsRequest handles a request to view issue details. It is triggered by a message shortcut.
// It opens a modal view with the issue details.
func (c *interactiveController) handleViewIssueDetailsRequest(ctx context.Context, interaction slack.InteractionCallback, logger types.Logger) {
	isAlertChannel, _, err := c.apiClient.IsAlertChannel(ctx, interaction.Channel.ID)
	if err != nil {
		logger.Errorf("Failed to verify if channel %s is a valid alert channel: %s", interaction.Channel.ID, err)
		return
	}

	if !isAlertChannel {
		msg := fmt.Sprintf("Sorry, but you can only view issue details in channels managed by %s.", c.managerSettings.GetSettings().AppFriendlyName)
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", msg); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	issue := c.issueFinder.FindIssueBySlackPost(ctx, interaction.Channel.ID, interaction.Message.Timestamp, true)

	if issue == nil {
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", "Sorry, but no issue was found for this Slack message."); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	blocks, err := views.IssueDetailsAssets(issue)
	if err != nil {
		logger.Errorf("Failed to generate view: %s", err)
		return
	}

	request := slack.ModalViewRequest{
		Type:          "modal",
		CallbackID:    ViewIssueActionModal,
		Title:         slack.NewTextBlockObject("plain_text", "Issue details", false, false),
		NotifyOnClose: false,
		Close:         slack.NewTextBlockObject("plain_text", "Close", false, false),
		ClearOnClose:  true,
		Blocks:        blocks,
	}

	if err := c.apiClient.OpenModal(ctx, interaction.TriggerID, request); err != nil {
		logger.Errorf("failed to open modal view for issue details action: %s", err)
	}
}

func (c *interactiveController) handleIssueOptionsButtonRequest(ctx context.Context, interaction slack.InteractionCallback, action *slack.BlockAction, logger types.Logger) {
	switch action.Value {
	case MoveIssueAction:
		c.handleMoveIssueRequest(ctx, interaction, logger)
	case ViewIssueAction:
		c.handleViewIssueDetailsRequest(ctx, interaction, logger)
	default:
		logger.Errorf("Unknown action value %s in issue options button event", action.Value)
	}
}

// handleWebhookRequest handles a request to post to a webhook. It is triggered by an action button in a message.
// It opens a modal view IF the user is allowed to perform this action.
func (c *interactiveController) handleWebhookRequest(ctx context.Context, interaction slack.InteractionCallback, action *slack.BlockAction, logger types.Logger) {
	// Archived issues are included, so that the user is told why the button no longer works. Buttons are removed from
	// the posts of archived issues, but that may fail, or not have happened yet.
	issue := c.issueFinder.FindIssueBySlackPost(ctx, interaction.Channel.ID, interaction.Message.Timestamp, true)

	if issue == nil {
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", "Sorry, but no active issue was found for this Slack message."); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	if issue.Archived {
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", archivedIssueButtonResponse); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	if len(issue.LastAlert.Webhooks) == 0 {
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", "Sorry, but the issue doesn't have any webhooks."); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	var webhook *types.Webhook

	for _, hook := range issue.LastAlert.Webhooks {
		if hook.ID == action.Value {
			webhook = hook
			break
		}
	}

	if webhook == nil {
		if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", fmt.Sprintf("Sorry, but the issue doesn't contain a webhook with ID '%s'.", action.Value)); err != nil {
			logger.Errorf("Failed to send interactive response: %s", err)
		}
		return
	}

	if userHasAccess := c.verifyWebhookAccess(ctx, interaction, webhook, logger); !userHasAccess {
		return
	}

	// Check if the user is clicking the same webhook too frequently, which may indicate accidental double clicks. If so, ignore the click.
	if !c.isWebhookClickAllowed(interaction.Channel.ID, interaction.Message.Timestamp, webhook.ID) {
		return
	}

	// Special case for webhooks with skipConfirmationDialog=true - we trigger them immediately without showing the confirmation modal.
	// Only failures are reported back to the user (as ephemeral messages), since these webhooks are meant to be lightweight.
	if webhook.SkipConfirmationDialog {
		params := &models.WebhookCommandParams{WebhookID: webhook.ID}

		if reason := c.dispatchWebhookCommand(ctx, interaction.Channel.ID, interaction.Message.Timestamp, interaction.User.ID, params, logger); reason != "" {
			outcome := &models.WebhookOutcome{ButtonText: webhook.ButtonText}
			outcome = outcome.Failed(reason, true)

			if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", views.WebhookStatusText(outcome)); err != nil {
				logger.Errorf("Failed to send interactive response: %s", err)
			}
		}

		return
	}

	// Normal case - show the confirmation modal
	metadata, err := newPrivateModalMetadata().
		Set("channelId", interaction.Channel.ID).
		Set("messageTs", interaction.Message.Timestamp).
		Set("webhookId", webhook.ID).
		Set("buttonText", webhook.ButtonText).ToJSON()
	if err != nil {
		logger.Errorf("Failed to create modal metadata: %s", err)
		return
	}

	request := slack.ModalViewRequest{
		Type:            "modal",
		CallbackID:      ConfirmWebhookModal,
		Title:           slack.NewTextBlockObject("plain_text", "Confirm webhook", false, false),
		NotifyOnClose:   false,
		Close:           slack.NewTextBlockObject("plain_text", "Cancel", false, false),
		Submit:          slack.NewTextBlockObject("plain_text", "Send", false, false),
		ClearOnClose:    true,
		Blocks:          slack.Blocks{BlockSet: views.WebhookInputView(webhook)},
		PrivateMetadata: metadata,
	}

	if err := c.apiClient.OpenModal(ctx, interaction.TriggerID, request); err != nil {
		logger.Errorf("failed to open modal view for confirm webhook action: %s", err)
	}
}

func (c *interactiveController) verifyWebhookAccess(ctx context.Context, interaction slack.InteractionCallback, webhook *types.Webhook, logger types.Logger) bool {
	if webhook.AccessLevel == types.WebhookAccessLevelGlobalAdmins || webhook.AccessLevel == "" {
		userIsGlobalAdmin := c.managerSettings.GetSettings().UserIsGlobalAdmin(interaction.User.ID)

		if !userIsGlobalAdmin {
			msg := fmt.Sprintf("Sorry, but this webhook is available only to %s global admins.", c.managerSettings.GetSettings().AppFriendlyName)
			if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", msg); err != nil {
				logger.Errorf("Failed to send interactive response: %s", err)
			}
			return false
		}

		return true
	}

	if webhook.AccessLevel == types.WebhookAccessLevelChannelAdmins {
		userIsChannelAdmin := userIsChannelAdmin(ctx, c.managerSettings, c.apiClient, interaction.Channel.ID, interaction.User.ID, logger)

		if !userIsChannelAdmin {
			if err := c.apiClient.SendResponse(ctx, interaction.Channel.ID, interaction.ResponseURL, "ephemeral", "Sorry, but this webhook is available only to channel admins and above."); err != nil {
				logger.Errorf("Failed to send interactive response: %s", err)
			}
			return false
		}
	}

	return true
}

// webhookViewSubmission handles the callback from the modal confirm webhook dialog (created by handleWebhookRequest).
// It dispatches an async command with info about the webhook.
//
// The modal is kept open: the ack replaces it with a status view, which the channel manager later updates with the
// webhook outcome (via the view ID in the command). If the command can't be dispatched, the ack shows the failure instead.
//
// The command is queued before the ack is sent, so that dispatch failures can be shown in the ack. The ack is sent over
// the already open socket immediately after, so it reaches Slack well before the channel manager's outcome update.
func (c *interactiveController) webhookViewSubmission(ctx context.Context, evt *socketmode.Event, interaction slack.InteractionCallback, logger types.Logger) {
	metadata := c.parsePrivateModalMetadata(interaction.View.PrivateMetadata)

	params := &models.WebhookCommandParams{
		WebhookID:      metadata.Get("webhookId"),
		PlainTextInput: getViewStatePlainTextValues(interaction.View),
		CheckboxInput:  getViewStateCheckboxSelectedValues(interaction.View),
		ViewID:         interaction.View.ID,
	}

	outcome := &models.WebhookOutcome{
		ChannelID:  metadata.Get("channelId"),
		UserID:     interaction.User.ID,
		ViewID:     interaction.View.ID,
		ButtonText: metadata.Get("buttonText"),
		Status:     models.WebhookOutcomeSending,
	}

	// Slack requires the ack within 3 seconds, so the dispatch must complete well before that.
	dispatchCtx, cancel := context.WithTimeout(ctx, WebhookSubmissionDispatchTimeout)
	defer cancel()

	if reason := c.dispatchWebhookCommand(dispatchCtx, outcome.ChannelID, metadata.Get("messageTs"), interaction.User.ID, params, logger); reason != "" {
		outcome = outcome.Failed(reason, true)
	}

	view := views.WebhookStatusModal(outcome)
	c.clt.AckWithPayload(ctx, evt.Request, slack.NewUpdateViewSubmissionResponse(&view))
}

// dispatchWebhookCommand looks up the clicking user and queues an async command to send the webhook.
// On failure, the error is logged and a user-facing failure reason is returned. An empty string means success.
func (c *interactiveController) dispatchWebhookCommand(ctx context.Context, channelID, messageTs, userID string, params *models.WebhookCommandParams, logger types.Logger) string {
	userInfo, err := c.apiClient.GetUserInfo(ctx, userID)
	if err != nil {
		logger.Errorf("Failed to get user info: %s", err)
		return models.WebhookReasonUserLookupFailed
	}

	cmdAction := models.CommandActionWebhook
	cmd := models.NewCommand(channelID, messageTs, "", userInfo.ID, userInfo.RealName, cmdAction, nil)
	cmd.WebhookParameters = params

	if err := sendCommand(ctx, c.commandQueue, cmd); err != nil {
		logger.Errorf("Failed to send command '%s': %s", cmdAction, err)
		return models.WebhookReasonQueueFailed
	}

	return ""
}

func (c *interactiveController) isWebhookClickAllowed(channelID, messageTs, webhookID string) bool {
	c.lastWebhookLock.Lock()
	defer c.lastWebhookLock.Unlock()

	key := fmt.Sprintf("%s::%s::%s", channelID, messageTs, webhookID)
	lastClickTime, exists := c.lastWebhook[key]

	if !exists || time.Since(lastClickTime) > MinWebhookClickInterval {
		c.lastWebhook[key] = time.Now()
		return true
	}

	return false
}

func getInputValue(interaction slack.InteractionCallback, key1, key2 string) (string, error) {
	blockAction := getViewStateValue(interaction.View, key1, key2)

	if blockAction == nil {
		return "", fmt.Errorf("missing state value %s/%s", key1, key2)
	}

	return blockAction.Value, nil
}

func getSelectedValue(interaction slack.InteractionCallback, key1, key2 string) (string, error) {
	blockAction := getViewStateValue(interaction.View, key1, key2)

	if blockAction == nil {
		return "", fmt.Errorf("missing state value %s/%s", key1, key2)
	}

	if blockAction.SelectedConversation != "" {
		return blockAction.SelectedConversation, nil
	}

	if blockAction.SelectedOption.Value != "" {
		return blockAction.SelectedOption.Value, nil
	}

	return "", fmt.Errorf("missing selected value in %s/%s field", key1, key2)
}

func getCheckboxSelected(interaction slack.InteractionCallback, key1, key2, value string) (bool, error) {
	blockAction := getViewStateValue(interaction.View, key1, key2)

	if blockAction == nil {
		return false, fmt.Errorf("missing state value %s/%s", key1, key2)
	}

	for _, option := range blockAction.SelectedOptions {
		if option.Value == value {
			return true, nil
		}
	}

	return false, nil
}

// getViewStateValue gets a view state value, two levels down in the view state dictionary structure
func getViewStateValue(view slack.View, key1, key2 string) *slack.BlockAction {
	if view.State == nil || view.State.Values == nil {
		return nil
	}

	v1, ok := view.State.Values[key1]
	if !ok {
		return nil
	}

	v2, ok := v1[key2]
	if !ok {
		return nil
	}

	return &v2
}

// getViewStatePlainTextValues gets all plain_text_input values in the view state
func getViewStatePlainTextValues(view slack.View) map[string]string {
	values := make(map[string]string)

	if view.State == nil || view.State.Values == nil {
		return values
	}

	for _, innerValues := range view.State.Values {
		for key, value := range innerValues {
			if value.Type != slack.ActionType(slack.METPlainTextInput) {
				continue
			}

			values[key] = value.Value
		}
	}

	return values
}

// getViewStatePlainTextValues gets all plain_text_input values in the view state
func getViewStateCheckboxSelectedValues(view slack.View) map[string][]string {
	values := make(map[string][]string)

	if view.State == nil || view.State.Values == nil {
		return values
	}

	for _, innerValues := range view.State.Values {
		for key, value := range innerValues {
			if value.Type != slack.ActionType(slack.METCheckboxGroups) {
				continue
			}

			selectedOptions := []string{}

			for _, s := range value.SelectedOptions {
				selectedOptions = append(selectedOptions, s.Value)
			}

			values[key] = selectedOptions
		}
	}

	return values
}

// getInteractionAndLoggerFromEvent casts the event data to interaction callback, and creates a log entry with suitable fields
func getInteractionAndLoggerFromEvent(evt *socketmode.Event, logger types.Logger) (slack.InteractionCallback, types.Logger, error) {
	interaction, ok := evt.Data.(slack.InteractionCallback)
	if !ok {
		return slack.InteractionCallback{}, logger, fmt.Errorf("failed to cast InteractionCallback")
	}

	logger = logger.
		WithField("operation", "slack").
		WithField("event", evt.Type).
		WithField("envelope_id", evt.Request.EnvelopeID).
		WithField("type", interaction.Type).
		WithField("callback_id", interaction.CallbackID).
		WithField("channel_id", interaction.Channel.ID)

	logger.Debug("Interactive event")

	return interaction, logger, nil
}

// parsePrivateModalMetadata parses the private metadata object from a modal view
func (c *interactiveController) parsePrivateModalMetadata(data string) privateModalMetadata {
	var p privateModalMetadata

	if err := json.Unmarshal([]byte(data), &p); err != nil {
		c.logger.Errorf("Failed to unmarshal private modal metadata: %s", err)
	}

	return p
}

func newPrivateModalMetadata() *privateModalMetadata {
	return &privateModalMetadata{
		Values: make(map[string]string),
	}
}

func (p *privateModalMetadata) ToJSON() (string, error) {
	s, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("failed to marshal modal metadata: %w", err)
	}
	return string(s), nil
}

func (p *privateModalMetadata) Set(key, value string) *privateModalMetadata {
	if p.Values == nil {
		p.Values = make(map[string]string)
	}

	p.Values[key] = value

	return p
}

func (p *privateModalMetadata) Get(key string) string {
	if p.Values == nil {
		return ""
	}

	return p.Values[key]
}
