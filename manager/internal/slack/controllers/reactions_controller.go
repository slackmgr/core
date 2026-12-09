package controllers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/core/manager/internal/slack/views"
	"github.com/slackmgr/types"
)

var (
	errUnmanagedChannel      = errors.New("channel is not managed by the manager")
	errUserIsNotChannelAdmin = errors.New("user is not channel admin")
)

type reactionsController struct {
	clt             SocketModeClient
	apiClient       SlackAPIClient
	commandQueue    FifoQueueProducer
	cache           *internal.Cache
	logger          types.Logger
	cfg             *config.ManagerConfig
	managerSettings *models.ManagerSettingsWrapper
}

func newReactionsController(clt SocketModeClient, apiClient SlackAPIClient, commandQueue FifoQueueProducer, cache *internal.Cache, logger types.Logger, cfg *config.ManagerConfig, managerSettings *models.ManagerSettingsWrapper) *reactionsController {
	return &reactionsController{
		clt:             clt,
		apiClient:       apiClient,
		commandQueue:    commandQueue,
		cache:           cache,
		logger:          logger,
		cfg:             cfg,
		managerSettings: managerSettings,
	}
}

func (c *reactionsController) reactionAdded(ctx context.Context, evt *socketmode.Event) {
	c.clt.Ack(ctx, evt.Request)

	apiEvent, ok := evt.Data.(slackevents.EventsAPIEvent)
	if !ok {
		// This should never happen
		c.logger.Errorf("Failed to cast event data to EventsAPIEvent, got: %T", evt.Data)
		return
	}

	reactionAddedEvent, ok := apiEvent.InnerEvent.Data.(*slackevents.ReactionAddedEvent)
	if !ok {
		c.logger.Errorf("Failed to cast event data to ReactionAddedEvent, got: %T", apiEvent.InnerEvent.Data)
		return
	}

	if c.isForeignPost(reactionAddedEvent.Item.Channel, reactionAddedEvent.Item.Timestamp, reactionAddedEvent.Reaction, reactionAddedEvent.ItemUser) {
		return
	}

	reaction := c.managerSettings.GetSettings().MapSlackPostReaction(reactionAddedEvent.Reaction)

	c.logger.Debugf("Registered added reaction '%s', mapped to '%s'", reactionAddedEvent.Reaction, reaction)

	switch reaction {
	case config.IssueReactionTerminate:
		c.sendReactionAddedCommand(ctx, reactionAddedEvent, models.CommandActionTerminateIssue, true)
	case config.IssueReactionResolve:
		c.sendReactionAddedCommand(ctx, reactionAddedEvent, models.CommandActionResolveIssue, true)
	case config.IssueReactionInvestigate:
		c.sendReactionAddedCommand(ctx, reactionAddedEvent, models.CommandActionInvestigateIssue, false)
	case config.IssueReactionMute:
		c.sendReactionAddedCommand(ctx, reactionAddedEvent, models.CommandActionMuteIssue, true)
	case config.IssueReactionShowOptionButtons:
		c.sendReactionAddedCommand(ctx, reactionAddedEvent, models.CommandActionShowIssueOptionButtons, true)
	default:
	}
}

func (c *reactionsController) reactionRemoved(ctx context.Context, evt *socketmode.Event) {
	c.clt.Ack(ctx, evt.Request)

	apiEvent, ok := evt.Data.(slackevents.EventsAPIEvent)
	if !ok {
		// This should never happen
		c.logger.Errorf("Failed to cast event data to EventsAPIEvent, got: %T", evt.Data)
		return
	}

	reactionRemovedEvent, ok := apiEvent.InnerEvent.Data.(*slackevents.ReactionRemovedEvent)
	if !ok {
		c.logger.Errorf("Failed to cast event data to ReactionRemovedEvent, got: %T", apiEvent.InnerEvent.Data)
		return
	}

	if c.isForeignPost(reactionRemovedEvent.Item.Channel, reactionRemovedEvent.Item.Timestamp, reactionRemovedEvent.Reaction, reactionRemovedEvent.ItemUser) {
		return
	}

	reaction := c.managerSettings.GetSettings().MapSlackPostReaction(reactionRemovedEvent.Reaction)

	c.logger.Debugf("Registered removed reaction '%s', mapped to '%s'", reactionRemovedEvent.Reaction, reaction)

	switch reaction {
	case config.IssueReactionResolve:
		c.sendReactionRemovedCommand(ctx, reactionRemovedEvent, models.CommandActionUnresolveIssue, true)
	case config.IssueReactionInvestigate:
		c.sendReactionRemovedCommand(ctx, reactionRemovedEvent, models.CommandActionUninvestigateIssue, false)
	case config.IssueReactionMute:
		c.sendReactionRemovedCommand(ctx, reactionRemovedEvent, models.CommandActionUnmuteIssue, true)
	case config.IssueReactionShowOptionButtons:
		c.sendReactionRemovedCommand(ctx, reactionRemovedEvent, models.CommandActionHideIssueOptionButtons, true)
	case config.IssueReactionTerminate:
		// This can't really happen (we can't un-terminate an issue)
	default:
	}
}

// isForeignPost reports whether the reacted-to post was created by someone other than this app's bot user
// (e.g. another Slack app). Reactions on such posts are ignored, since the app can't manage them. An empty itemUser
// (Slack omits item_user for some messages, such as incoming webhook posts) is not treated as foreign.
func (c *reactionsController) isForeignPost(channelID, postTS, reaction, itemUser string) bool {
	if itemUser == "" || itemUser == c.apiClient.BotUserID() {
		return false
	}

	c.logger.WithField("channel_id", channelID).WithField("slack_post_id", postTS).WithField("reaction", reaction).
		WithField("item_user", itemUser).Debug("Ignoring reaction to post not owned by this app")

	return true
}

func (c *reactionsController) sendReactionAddedCommand(ctx context.Context, evt *slackevents.ReactionAddedEvent, action models.CommandAction, requireChannelAdmin bool) {
	logger := c.logger.WithField("channel_id", evt.Item.Channel).WithField("user_id", evt.User).WithField("action_type", "added").
		WithField("reaction", evt.Reaction).WithField("slack_post_id", evt.Item.Timestamp)

	userInfo, err := c.getUserInfo(ctx, evt.Item.Channel, evt.User, requireChannelAdmin, logger)
	if err != nil {
		if !errors.Is(err, errUnmanagedChannel) && !errors.Is(err, errUserIsNotChannelAdmin) {
			logger.Errorf("Failed to get user info: %s", err)
		}
		return
	}

	if userInfo == nil {
		return
	}

	cmd := models.NewCommand(evt.Item.Channel, evt.Item.Timestamp, evt.Reaction, userInfo.ID, userInfo.RealName, action, nil)

	if action == models.CommandActionTerminateIssue {
		cmd.IncludeArchivedIssues = true
		cmd.ExecuteWhenNoIssueFound = true
	}

	if err := sendCommand(ctx, c.commandQueue, cmd); err != nil {
		logger.Errorf("Failed to send command '%s': %s", action, err)
	}
}

func (c *reactionsController) sendReactionRemovedCommand(ctx context.Context, evt *slackevents.ReactionRemovedEvent, action models.CommandAction, requireChannelAdmin bool) {
	logger := c.logger.WithField("channel_id", evt.Item.Channel).WithField("user_id", evt.User).WithField("action_type", "removed").
		WithField("reaction", evt.Reaction).WithField("slack_post_id", evt.Item.Timestamp)

	userInfo, err := c.getUserInfo(ctx, evt.Item.Channel, evt.User, requireChannelAdmin, logger)
	if err != nil {
		if !errors.Is(err, errUnmanagedChannel) && !errors.Is(err, errUserIsNotChannelAdmin) {
			logger.Errorf("Failed to get user info: %s", err)
		}
		return
	}

	if userInfo == nil {
		return
	}

	cmd := models.NewCommand(evt.Item.Channel, evt.Item.Timestamp, evt.Reaction, userInfo.ID, userInfo.RealName, action, nil)

	if err := sendCommand(ctx, c.commandQueue, cmd); err != nil {
		logger.Errorf("Failed to send command '%s': %s", action, err)
	}
}

func (c *reactionsController) getUserInfo(ctx context.Context, channel, userID string, requireChannelAdmin bool, logger types.Logger) (*slack.User, error) {
	isAlertChannel, _, err := c.apiClient.IsAlertChannel(ctx, channel)
	if err != nil {
		return nil, fmt.Errorf("failed to verify if channel %s is a valid alert channel: %w", channel, err)
	}

	if !isAlertChannel {
		logger.Debug("User reaction to message in un-managed channel")
		return nil, errUnmanagedChannel
	}

	userInfo, err := c.apiClient.GetUserInfo(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to read user info for %s: %w", userID, err)
	}

	logger = logger.WithField("user_name", userInfo.RealName)

	logger.Info("User reaction to message in managed channel")

	// In channels where all members can handle issues, the admin-only reactions are open to everyone.
	if requireChannelAdmin && !c.managerSettings.GetSettings().AllMembersCanHandleIssues(channel) {
		userIsChannelAdmin := userIsChannelAdmin(ctx, c.managerSettings, c.apiClient, channel, userInfo.ID, logger)

		if !userIsChannelAdmin {
			logger.Info("User is not admin in channel")
			c.postNotAdminAlert(ctx, channel, userInfo.ID, userInfo.RealName, logger)
			return nil, errUserIsNotChannelAdmin
		}
	}

	return userInfo, nil
}

func (c *reactionsController) postNotAdminAlert(ctx context.Context, channel, userID, userRealName string, logger types.Logger) {
	cacheKey := fmt.Sprintf("ReactionsController:userNotAdmin:%s:%s", channel, userID)

	if _, ok := c.cache.Get(ctx, cacheKey); ok {
		return
	}

	blocks, err := views.NotAdminView(userRealName, c.managerSettings.GetSettings())
	if err != nil {
		logger.Errorf("Failed to generate view: %s", err)
		return
	}

	_, err = c.apiClient.PostEphemeral(ctx, channel, userID, slack.MsgOptionBlocks(blocks...))
	if err != nil {
		logger.Errorf("Failed to post ephemeral message: %s", err)
		return
	}

	logger.WithField("reason", "User is not admin in channel").Info("Post ephemeral message")

	c.cache.Set(ctx, cacheKey, "", 30*time.Minute)
}
