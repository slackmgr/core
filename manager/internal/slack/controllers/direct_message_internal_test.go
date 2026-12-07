package controllers

import (
	"context"
	"errors"
	"testing"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"
	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// Channels and users of the direct message tests.
const (
	dmChannel     = "D0123456789"
	dmUser        = "URECIPIENT"
	dmOtherUser   = "UOTHER"
	dmGlobalAdmin = "UADMIN"
	dmTeamChannel = "C0123456789"
)

// newDirectMessageTestSettings returns initialized manager settings with dmGlobalAdmin as global admin.
func newDirectMessageTestSettings(t *testing.T) *models.ManagerSettingsWrapper {
	t.Helper()

	settings := &config.ManagerSettings{AppFriendlyName: "TestApp", GlobalAdmins: []string{dmGlobalAdmin}}
	require.NoError(t, settings.InitAndValidate())

	return models.NewManagerSettingsWrapper(settings)
}

func TestUserIsChannelAdmin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		channelID string
		userID    string
		dmErr     error
		want      bool
	}{
		{name: "recipient in own direct message", channelID: dmChannel, userID: dmUser, want: true},
		{name: "other user in direct message", channelID: dmChannel, userID: dmOtherUser, want: false},
		{name: "global admin in direct message", channelID: dmChannel, userID: dmGlobalAdmin, want: true},
		{name: "recipient in channel", channelID: dmTeamChannel, userID: dmUser, want: false},
		{name: "global admin in channel", channelID: dmTeamChannel, userID: dmGlobalAdmin, want: true},
		{name: "empty user", channelID: dmChannel, userID: "", want: false},
		{name: "lookup error falls back to settings", channelID: dmChannel, userID: dmUser, dmErr: errors.New("slack down"), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			logger := &mockLogger{}
			if tt.dmErr != nil {
				logger.On("Errorf", mock.Anything, mock.Anything).Once()
			}

			apiClient := &mockSlackAPIClient{directMessageUsers: map[string]string{dmChannel: dmUser}, directMessageErr: tt.dmErr}
			apiClient.On("UserIsInGroup", mock.Anything, mock.Anything, mock.Anything).Return(false).Maybe()

			got := userIsChannelAdmin(context.Background(), newDirectMessageTestSettings(t), apiClient, tt.channelID, tt.userID, logger)

			assert.Equal(t, tt.want, got)
			logger.AssertExpectations(t)
		})
	}
}

func TestReactionsController_getUserInfo_DirectMessage(t *testing.T) {
	t.Parallel()

	logger := &mockLogger{}
	logger.On("Info", "User reaction to message in managed channel").Once()

	recipient := &slack.User{ID: dmUser, RealName: "Recipient"}

	apiClient := &mockSlackAPIClient{directMessageUsers: map[string]string{dmChannel: dmUser}}
	apiClient.On("IsAlertChannel", mock.Anything, dmChannel).Return(true, "", nil).Once()
	apiClient.On("GetUserInfo", mock.Anything, dmUser).Return(recipient, nil).Once()

	controller := newReactionsController(nil, apiClient, nil, nil, logger, nil, newDirectMessageTestSettings(t))

	user, err := controller.getUserInfo(context.Background(), dmChannel, dmUser, true, logger)

	require.NoError(t, err, "the recipient is admin of their direct message")
	assert.Same(t, recipient, user)
	apiClient.AssertExpectations(t)
	logger.AssertExpectations(t)
}

func TestInteractiveController_verifyWebhookAccess_DirectMessage(t *testing.T) {
	t.Parallel()

	apiClient := &mockSlackAPIClient{directMessageUsers: map[string]string{dmChannel: dmUser}}
	controller := newInteractiveController(nil, apiClient, nil, nil, &mockLogger{}, newDirectMessageTestSettings(t))

	interaction := slack.InteractionCallback{
		Channel: slack.Channel{GroupConversation: slack.GroupConversation{Conversation: slack.Conversation{ID: dmChannel}}},
		User:    slack.User{ID: dmUser},
	}

	webhook := &types.Webhook{AccessLevel: types.WebhookAccessLevelChannelAdmins}

	assert.True(t, controller.verifyWebhookAccess(context.Background(), interaction, webhook, &mockLogger{}))
}

func TestInteractiveController_handleMoveIssueRequest_DirectMessage(t *testing.T) {
	t.Parallel()

	t.Run("issues in direct messages cannot be moved", func(t *testing.T) {
		t.Parallel()

		apiClient := &mockSlackAPIClient{directMessageUsers: map[string]string{dmChannel: dmGlobalAdmin}}
		apiClient.On("IsAlertChannel", mock.Anything, dmChannel).Return(true, "", nil).Once()
		apiClient.On("SendResponse", mock.Anything, dmChannel, "https://response", "ephemeral", "Sorry, but issues in direct messages cannot be moved.").Return(nil).Once()

		controller := newInteractiveController(nil, apiClient, nil, nil, &mockLogger{}, newDirectMessageTestSettings(t))

		interaction := slack.InteractionCallback{
			Channel:     slack.Channel{GroupConversation: slack.GroupConversation{Conversation: slack.Conversation{ID: dmChannel}}},
			User:        slack.User{ID: dmGlobalAdmin},
			ResponseURL: "https://response",
		}

		controller.handleMoveIssueRequest(context.Background(), interaction, &mockLogger{})

		apiClient.AssertExpectations(t)
	})

	t.Run("lookup error", func(t *testing.T) {
		t.Parallel()

		logger := &mockLogger{}
		logger.On("Errorf", mock.Anything, mock.Anything).Once()

		apiClient := &mockSlackAPIClient{directMessageErr: errors.New("slack down")}
		apiClient.On("IsAlertChannel", mock.Anything, dmChannel).Return(true, "", nil).Once()

		controller := newInteractiveController(nil, apiClient, nil, nil, logger, newDirectMessageTestSettings(t))

		interaction := slack.InteractionCallback{
			Channel: slack.Channel{GroupConversation: slack.GroupConversation{Conversation: slack.Conversation{ID: dmChannel}}},
			User:    slack.User{ID: dmGlobalAdmin},
		}

		controller.handleMoveIssueRequest(context.Background(), interaction, logger)

		apiClient.AssertExpectations(t)
		logger.AssertExpectations(t)
	})
}

func TestInteractiveController_moveIssueViewSubmission_DirectMessageTarget(t *testing.T) {
	t.Parallel()

	newInteraction := func() slack.InteractionCallback {
		return slack.InteractionCallback{
			View: slack.View{
				PrivateMetadata: "channelId=" + dmTeamChannel,
				State: &slack.ViewState{Values: map[string]map[string]slack.BlockAction{
					"select_channel": {"select_channel_input": {SelectedConversation: dmChannel}},
				}},
			},
		}
	}

	t.Run("issues cannot be moved to direct messages", func(t *testing.T) {
		t.Parallel()

		req := &socketmode.Request{EnvelopeID: "env"}
		evt := &socketmode.Event{Request: req}

		client := newMockSocketModeClient()
		client.On("AckWithFieldErrorMsg", evt, "select_channel", "Issues cannot be moved to direct messages").Once()

		apiClient := &mockSlackAPIClient{directMessageUsers: map[string]string{dmChannel: dmUser}}
		apiClient.On("IsAlertChannel", mock.Anything, dmChannel).Return(true, "", nil).Once()

		controller := newInteractiveController(client, apiClient, nil, nil, &mockLogger{}, newDirectMessageTestSettings(t))

		controller.moveIssueViewSubmission(context.Background(), evt, newInteraction(), &mockLogger{})

		client.AssertExpectations(t)
		apiClient.AssertExpectations(t)
	})

	t.Run("lookup error", func(t *testing.T) {
		t.Parallel()

		req := &socketmode.Request{EnvelopeID: "env"}
		evt := &socketmode.Event{Request: req}

		client := newMockSocketModeClient()
		client.On("Ack", req).Once()

		logger := &mockLogger{}
		logger.On("Errorf", mock.Anything, mock.Anything).Once()

		apiClient := &mockSlackAPIClient{directMessageErr: errors.New("slack down")}
		apiClient.On("IsAlertChannel", mock.Anything, dmChannel).Return(true, "", nil).Once()

		controller := newInteractiveController(client, apiClient, nil, nil, logger, newDirectMessageTestSettings(t))

		controller.moveIssueViewSubmission(context.Background(), evt, newInteraction(), logger)

		client.AssertExpectations(t)
		logger.AssertExpectations(t)
	})
}
