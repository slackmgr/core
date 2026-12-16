package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const handoffTestPostTs = "1700000000.000100"

// newHandoffControllerTestIssue returns an open issue with follow-up in dmChannel that can be handed off to
// dmTeamChannel.
func newHandoffControllerTestIssue() *models.Issue {
	alert := &models.Alert{
		Alert:                  types.Alert{SlackChannelID: dmChannel, Header: "h", Severity: types.AlertError, CorrelationID: "corr", Timestamp: time.Now(), IssueFollowUpEnabled: true, AutoResolveSeconds: 3600},
		OriginalSlackChannelID: dmChannel,
		HandoffChannelID:       dmTeamChannel,
	}

	return models.NewIssue(alert, &types.NoopLogger{})
}

func newHandoffInteraction(userID string) slack.InteractionCallback {
	return slack.InteractionCallback{
		Channel:     slack.Channel{GroupConversation: slack.GroupConversation{Conversation: slack.Conversation{ID: dmChannel}}},
		User:        slack.User{ID: userID},
		Message:     slack.Message{Msg: slack.Msg{Timestamp: handoffTestPostTs}},
		ResponseURL: "https://response",
	}
}

func TestInteractiveController_handleHandoffRequest(t *testing.T) {
	t.Parallel()

	t.Run("sends a move issue command with the handoff parameter", func(t *testing.T) {
		t.Parallel()

		apiClient := &mockSlackAPIClient{directMessageUsers: map[string]string{dmChannel: dmUser}}
		apiClient.On("IsAlertChannel", mock.Anything, dmTeamChannel).Return(true, "", nil).Twice()
		apiClient.On("GetUserInfo", mock.Anything, dmUser).Return(&slack.User{ID: dmUser, RealName: "Recipient"}, nil).Once()

		issueFinder := &mockIssueFinder{}
		issueFinder.On("FindIssueBySlackPost", mock.Anything, dmChannel, handoffTestPostTs, true).Return(newHandoffControllerTestIssue())
		issueFinder.On("HasOpenIssue", mock.Anything, dmTeamChannel, "corr").Return(false, nil)

		var body string

		queue := &mockFifoQueueProducer{}
		queue.On("Send", mock.Anything, dmChannel, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
			body = args.String(3)
		}).Return(nil).Once()

		controller := newInteractiveController(nil, apiClient, queue, issueFinder, &mockLogger{}, newDirectMessageTestSettings(t))
		controller.handleHandoffRequest(context.Background(), newHandoffInteraction(dmUser), &mockLogger{})

		queue.AssertExpectations(t)

		var cmd models.Command
		require.NoError(t, json.Unmarshal([]byte(body), &cmd))
		assert.Equal(t, models.CommandActionMoveIssue, cmd.Action)
		assert.Equal(t, handoffTestPostTs, cmd.SlackPostID)
		assert.Equal(t, dmUser, cmd.UserID)
		assert.Equal(t, "Recipient", cmd.UserRealName)
		assert.Equal(t, map[string]any{models.MoveIssueParamHandoff: true}, cmd.Parameters, "the target channel is not in the command")

		// A double click is ignored.
		controller.handleHandoffRequest(context.Background(), newHandoffInteraction(dmUser), &mockLogger{})
		queue.AssertNumberOfCalls(t, "Send", 1)
		apiClient.AssertExpectations(t)
	})

	tests := []struct {
		name         string
		userID       string
		issue        func() *models.Issue
		alertChannel bool
		dmErr        error
		channelErr   error
		hasOpenIssue bool
		openErr      error
		userErr      error
		sendErr      error
		wantResponse string
		wantErrorLog bool
		wantInfoLog  bool
	}{
		{name: "other user", userID: dmOtherUser, wantResponse: "Sorry, but only the recipient of the issue can hand it off."},
		{name: "direct message lookup fails", userID: dmUser, dmErr: errors.New("slack down"), wantResponse: "Sorry, but something went wrong. Please try again.", wantErrorLog: true},
		{name: "no issue", userID: dmUser, issue: func() *models.Issue { return nil }, wantResponse: "Sorry, but no issue was found for this Slack message."},
		{
			name: "issue already handed off", userID: dmUser,
			issue: func() *models.Issue {
				issue := newHandoffControllerTestIssue()
				issue.RegisterMoveRequest(models.MoveIssueReasonHandoff, "Recipient", dmTeamChannel, "team")

				return issue
			},
			wantResponse: "Sorry, but this issue can no longer be handed off.",
		},
		{
			name: "issue resolved", userID: dmUser,
			issue: func() *models.Issue {
				issue := newHandoffControllerTestIssue()
				issue.LastAlert.Severity = types.AlertResolved

				return issue
			},
			wantResponse: "Sorry, but this issue can no longer be handed off.",
		},
		{
			name: "issue without follow-up", userID: dmUser,
			issue: func() *models.Issue {
				issue := newHandoffControllerTestIssue()
				issue.LastAlert.IssueFollowUpEnabled = false

				return issue
			},
			wantResponse: "Sorry, but this issue can no longer be handed off.",
		},
		{name: "channel check fails", userID: dmUser, channelErr: errors.New("slack down"), wantResponse: "Sorry, but something went wrong. Please try again.", wantErrorLog: true},
		{name: "not an alert channel", userID: dmUser, wantResponse: "Sorry, but the issue cannot be handed off: <#" + dmTeamChannel + "> is not managed by TestApp.", wantInfoLog: true},
		{name: "open issue check fails", userID: dmUser, alertChannel: true, openErr: errors.New("db down"), wantResponse: "Sorry, but something went wrong. Please try again.", wantErrorLog: true},
		{name: "channel has an open issue with the same correlation ID", userID: dmUser, alertChannel: true, hasOpenIssue: true, wantResponse: "Sorry, but the issue cannot be handed off: <#" + dmTeamChannel + "> already has an open issue for the same alert (correlation ID)."},
		{name: "user lookup fails", userID: dmUser, alertChannel: true, userErr: errors.New("slack down"), wantResponse: "Sorry, but something went wrong. Please try again.", wantErrorLog: true},
		{name: "send fails", userID: dmUser, alertChannel: true, sendErr: errors.New("queue down"), wantResponse: "Sorry, but something went wrong. Please try again.", wantErrorLog: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			logger := &mockLogger{}
			if tt.wantErrorLog {
				logger.On("Errorf", mock.Anything, mock.Anything).Once()
			}

			if tt.wantInfoLog {
				logger.On("Info", "Handoff channel is not a valid alert channel").Once()
			}

			apiClient := &mockSlackAPIClient{directMessageUsers: map[string]string{dmChannel: dmUser}, directMessageErr: tt.dmErr}
			apiClient.On("SendResponse", mock.Anything, dmChannel, "https://response", "ephemeral", tt.wantResponse).Return(nil).Once()
			apiClient.On("IsAlertChannel", mock.Anything, dmTeamChannel).Return(tt.alertChannel, "", tt.channelErr).Maybe()
			apiClient.On("GetUserInfo", mock.Anything, dmUser).Return(&slack.User{ID: dmUser}, tt.userErr).Maybe()

			issue := newHandoffControllerTestIssue()
			if tt.issue != nil {
				issue = tt.issue()
			}

			issueFinder := &mockIssueFinder{}
			issueFinder.On("FindIssueBySlackPost", mock.Anything, dmChannel, handoffTestPostTs, true).Return(issue).Maybe()
			issueFinder.On("HasOpenIssue", mock.Anything, dmTeamChannel, "corr").Return(tt.hasOpenIssue, tt.openErr).Maybe()

			queue := &mockFifoQueueProducer{}
			queue.On("Send", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(tt.sendErr).Maybe()

			controller := newInteractiveController(nil, apiClient, queue, issueFinder, logger, newDirectMessageTestSettings(t))
			controller.handleHandoffRequest(context.Background(), newHandoffInteraction(tt.userID), logger)

			apiClient.AssertExpectations(t)
			logger.AssertExpectations(t)

			if tt.sendErr == nil {
				queue.AssertNotCalled(t, "Send", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
			}
		})
	}
}

func TestInteractiveController_handleMoveIssueRequest_HandedOff(t *testing.T) {
	t.Parallel()

	issue := newHandoffControllerTestIssue()
	issue.RegisterMoveRequest(models.MoveIssueReasonHandoff, "Recipient", dmTeamChannel, "team")

	apiClient := &mockSlackAPIClient{}
	apiClient.On("IsAlertChannel", mock.Anything, dmTeamChannel).Return(true, "", nil).Once()
	apiClient.On("SendResponse", mock.Anything, dmTeamChannel, "https://response", "ephemeral", "Sorry, but the issue was handed off from a direct message, and cannot be moved again.").Return(nil).Once()

	issueFinder := &mockIssueFinder{}
	issueFinder.On("FindIssueBySlackPost", mock.Anything, dmTeamChannel, handoffTestPostTs, true).Return(issue)

	controller := newInteractiveController(nil, apiClient, nil, issueFinder, &mockLogger{}, newDirectMessageTestSettings(t))

	interaction := slack.InteractionCallback{
		Channel:     slack.Channel{GroupConversation: slack.GroupConversation{Conversation: slack.Conversation{ID: dmTeamChannel}}},
		User:        slack.User{ID: dmGlobalAdmin},
		Message:     slack.Message{Msg: slack.Msg{Timestamp: handoffTestPostTs}},
		ResponseURL: "https://response",
	}

	controller.handleMoveIssueRequest(context.Background(), interaction, &mockLogger{})

	apiClient.AssertExpectations(t)
}

func TestInteractiveController_moveIssueViewSubmission_TargetHasOpenIssue(t *testing.T) {
	t.Parallel()

	newInteraction := func() slack.InteractionCallback {
		return slack.InteractionCallback{
			View: slack.View{
				PrivateMetadata: `{"values":{"channelId":"` + dmChannel + `","messageTs":"` + handoffTestPostTs + `"}}`,
				State: &slack.ViewState{Values: map[string]map[string]slack.BlockAction{
					"select_channel": {"select_channel_input": {SelectedConversation: dmTeamChannel}},
				}},
			},
		}
	}

	t.Run("refused with a field error", func(t *testing.T) {
		t.Parallel()

		req := &socketmode.Request{EnvelopeID: "env"}
		evt := &socketmode.Event{Request: req}

		client := newMockSocketModeClient()
		client.On("AckWithFieldErrorMsg", evt, "select_channel", "The channel already has an open issue for the same alert (correlation ID)").Once()

		apiClient := &mockSlackAPIClient{}
		apiClient.On("IsAlertChannel", mock.Anything, dmTeamChannel).Return(true, "", nil).Once()

		issueFinder := &mockIssueFinder{}
		issueFinder.On("FindIssueBySlackPost", mock.Anything, dmChannel, handoffTestPostTs, false).Return(newHandoffControllerTestIssue()).Once()
		issueFinder.On("HasOpenIssue", mock.Anything, dmTeamChannel, "corr").Return(true, nil).Once()

		controller := newInteractiveController(client, apiClient, nil, issueFinder, &mockLogger{}, newDirectMessageTestSettings(t))
		controller.moveIssueViewSubmission(context.Background(), evt, newInteraction(), &mockLogger{})

		client.AssertExpectations(t)
		issueFinder.AssertExpectations(t)
	})

	t.Run("check fails", func(t *testing.T) {
		t.Parallel()

		req := &socketmode.Request{EnvelopeID: "env"}
		evt := &socketmode.Event{Request: req}

		client := newMockSocketModeClient()
		client.On("Ack", req).Once()

		logger := &mockLogger{}
		logger.On("Errorf", mock.Anything, mock.Anything).Once()

		apiClient := &mockSlackAPIClient{}
		apiClient.On("IsAlertChannel", mock.Anything, dmTeamChannel).Return(true, "", nil).Once()

		issueFinder := &mockIssueFinder{}
		issueFinder.On("FindIssueBySlackPost", mock.Anything, dmChannel, handoffTestPostTs, false).Return(newHandoffControllerTestIssue()).Once()
		issueFinder.On("HasOpenIssue", mock.Anything, dmTeamChannel, "corr").Return(false, errors.New("db down")).Once()

		controller := newInteractiveController(client, apiClient, nil, issueFinder, logger, newDirectMessageTestSettings(t))
		controller.moveIssueViewSubmission(context.Background(), evt, newInteraction(), logger)

		client.AssertExpectations(t)
		logger.AssertExpectations(t)
	})
}
