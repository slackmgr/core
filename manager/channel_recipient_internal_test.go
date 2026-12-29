package manager

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newRecipientTestSlackClient returns a stub Slack client whose direct message dmTestChannel has the recipient
// URECIPIENT ("Ada Lovelace").
func newRecipientTestSlackClient() *updateRecordingSlackClient {
	slackClient := &updateRecordingSlackClient{}
	slackClient.directMessages = map[string]bool{dmTestChannel: true}
	slackClient.recipients = map[string]stubRecipient{dmTestChannel: {userID: "URECIPIENT", name: "Ada Lovelace"}}

	return slackClient
}

func TestChannelManager_CurrentRecipient(t *testing.T) {
	t.Parallel()

	t.Run("direct message recipient is looked up once per refresh interval", func(t *testing.T) {
		t.Parallel()

		slackClient := newRecipientTestSlackClient()
		cm := newTestChannelManager(t, dmTestChannel, nil, slackClient, &NoopChannelLocker{})
		cm.currentSlackChannelName(context.Background())

		userID, name := cm.currentRecipient(context.Background())
		assert.Equal(t, "URECIPIENT", userID)
		assert.Equal(t, "Ada Lovelace", name)

		userID, name = cm.currentRecipient(context.Background())
		assert.Equal(t, "URECIPIENT", userID)
		assert.Equal(t, "Ada Lovelace", name)
		assert.Equal(t, int32(1), slackClient.recipientLookups.Load())

		// A renamed user is picked up at the next refresh.
		slackClient.mu.Lock()
		slackClient.recipients[dmTestChannel] = stubRecipient{userID: "URECIPIENT", name: "Ada King"}
		slackClient.mu.Unlock()
		cm.recipientNextRefresh = time.Time{}

		_, name = cm.currentRecipient(context.Background())
		assert.Equal(t, "Ada King", name)
		assert.Equal(t, int32(2), slackClient.recipientLookups.Load())
	})

	t.Run("channel has no recipient", func(t *testing.T) {
		t.Parallel()

		slackClient := newRecipientTestSlackClient()
		cm := newTestChannelManager(t, dmTestAlertsChan, nil, slackClient, &NoopChannelLocker{})
		cm.currentSlackChannelName(context.Background())

		userID, name := cm.currentRecipient(context.Background())
		assert.Empty(t, userID)
		assert.Empty(t, name)
		assert.Zero(t, slackClient.recipientLookups.Load())
	})

	t.Run("unknown channel type has no recipient", func(t *testing.T) {
		t.Parallel()

		slackClient := newRecipientTestSlackClient()
		cm := newTestChannelManager(t, dmTestChannel, nil, slackClient, &NoopChannelLocker{})

		userID, _ := cm.currentRecipient(context.Background())
		assert.Empty(t, userID)
		assert.Zero(t, slackClient.recipientLookups.Load())
	})

	t.Run("failed name lookup keeps the user ID and is retried", func(t *testing.T) {
		t.Parallel()

		slackClient := newRecipientTestSlackClient()
		slackClient.recipientErr = errors.New("users.info failed")
		cm := newTestChannelManager(t, dmTestChannel, nil, slackClient, &NoopChannelLocker{})
		cm.currentSlackChannelName(context.Background())

		userID, name := cm.currentRecipient(context.Background())
		assert.Equal(t, "URECIPIENT", userID)
		assert.Empty(t, name)
		assert.WithinDuration(t, time.Now().Add(channelNameRetryInterval), cm.recipientNextRefresh, 5*time.Second)

		slackClient.mu.Lock()
		slackClient.recipientErr = nil
		slackClient.mu.Unlock()
		cm.recipientNextRefresh = time.Time{}

		_, name = cm.currentRecipient(context.Background())
		assert.Equal(t, "Ada Lovelace", name)
	})

	t.Run("failed refresh keeps the known recipient", func(t *testing.T) {
		t.Parallel()

		slackClient := newRecipientTestSlackClient()
		cm := newTestChannelManager(t, dmTestChannel, nil, slackClient, &NoopChannelLocker{})
		cm.currentSlackChannelName(context.Background())
		cm.currentRecipient(context.Background())

		slackClient.mu.Lock()
		slackClient.recipients = nil
		slackClient.recipientErr = errors.New("conversations.info failed")
		slackClient.mu.Unlock()
		cm.recipientNextRefresh = time.Time{}

		userID, name := cm.currentRecipient(context.Background())
		assert.Equal(t, "URECIPIENT", userID)
		assert.Equal(t, "Ada Lovelace", name)
	})
}

func TestApplyRecipient(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		alert              models.Alert
		userID, recipient  string
		wantUser, wantName string
	}{
		{name: "sets the recipient", userID: "U1", recipient: "Ada", wantUser: "U1", wantName: "Ada"},
		{name: "unknown recipient keeps the known one", alert: models.Alert{RecipientUserID: "U1", RecipientName: "Ada"}, wantUser: "U1", wantName: "Ada"},
		{name: "unknown name keeps the known one", alert: models.Alert{RecipientUserID: "U1", RecipientName: "Ada"}, userID: "U1", wantUser: "U1", wantName: "Ada"},
		{name: "name of another user is dropped", alert: models.Alert{RecipientUserID: "U1", RecipientName: "Ada"}, userID: "U2", wantUser: "U2"},
		{name: "new name replaces the old one", alert: models.Alert{RecipientUserID: "U1", RecipientName: "Ada"}, userID: "U1", recipient: "Ada King", wantUser: "U1", wantName: "Ada King"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			alert := tt.alert
			applyRecipient(&alert, tt.userID, tt.recipient)

			assert.Equal(t, tt.wantUser, alert.RecipientUserID)
			assert.Equal(t, tt.wantName, alert.RecipientName)
		})
	}

	assert.NotPanics(t, func() { applyRecipient(nil, "U1", "Ada") })
}

func TestChannelManager_ProcessAlert_SetsRecipient(t *testing.T) {
	t.Parallel()

	slackClient := newRecipientTestSlackClient()
	cm := newTestChannelManager(t, dmTestChannel, &insightsStubDB{}, slackClient, &NoopChannelLocker{})

	alert, ackCalled, _ := newTestAlertFromData(t, types.Alert{
		SlackChannelID:       dmTestChannel,
		Header:               "Disk full",
		Severity:             types.AlertError,
		CorrelationID:        "corr-1",
		Timestamp:            time.Now(),
		IssueFollowUpEnabled: true,
		AutoResolveSeconds:   3600,
	})

	require.NoError(t, cm.processAlert(context.Background(), alert))

	assert.True(t, *ackCalled)
	assert.Equal(t, "URECIPIENT", alert.RecipientUserID)
	assert.Equal(t, "Ada Lovelace", alert.RecipientName)
}

func TestChannelManager_ProcessActiveIssues_Recipient(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()

	t.Run("issues in a direct message get the recipient", func(t *testing.T) {
		t.Parallel()

		body := existingIssueJSON(t, types.AlertError, now, func(issue *models.Issue) {
			issue.LastAlert.SlackChannelID = dmTestChannel
			issue.LastAlert.SlackChannelName = ""
		})

		slackClient := newRecipientTestSlackClient()
		cm := newTestChannelManager(t, dmTestChannel, &insightsStubDB{openIssues: map[string]json.RawMessage{"i1": body}}, slackClient, &NoopChannelLocker{})

		_, err := cm.processActiveIssues(context.Background(), time.Second)

		require.NoError(t, err)
		require.Len(t, slackClient.updated, 1)
		assert.Equal(t, "URECIPIENT", slackClient.updated[0].LastAlert.RecipientUserID)
		assert.Equal(t, "Ada Lovelace", slackClient.updated[0].LastAlert.RecipientName)
	})

	t.Run("issues handed off to a channel keep the recipient", func(t *testing.T) {
		t.Parallel()

		body := existingIssueJSON(t, types.AlertError, now, func(issue *models.Issue) {
			issue.LastAlert.RecipientUserID = "URECIPIENT"
			issue.LastAlert.RecipientName = "Ada Lovelace"
		})

		slackClient := newRecipientTestSlackClient()
		cm := newTestChannelManager(t, insightsTestChannel, &insightsStubDB{openIssues: map[string]json.RawMessage{"i1": body}}, slackClient, &NoopChannelLocker{})

		_, err := cm.processActiveIssues(context.Background(), time.Second)

		require.NoError(t, err)
		require.Len(t, slackClient.updated, 1)
		assert.Equal(t, "URECIPIENT", slackClient.updated[0].LastAlert.RecipientUserID)
		assert.Equal(t, "Ada Lovelace", slackClient.updated[0].LastAlert.RecipientName)
		assert.Zero(t, slackClient.recipientLookups.Load())
	})
}

func TestChannelManager_RecordChannelStats_DirectMessage(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()

	tests := []struct {
		name       string
		recipients map[string]stubRecipient
		wantActor  string
		wantName   string
		wantDetail string
	}{
		{name: "recipient known", recipients: map[string]stubRecipient{dmTestChannel: {userID: "URECIPIENT", name: "Ada Lovelace"}}, wantActor: "URECIPIENT", wantName: "Ada Lovelace", wantDetail: "Ada Lovelace"},
		{name: "name unknown", recipients: map[string]stubRecipient{dmTestChannel: {userID: "URECIPIENT"}}, wantActor: "URECIPIENT", wantDetail: dmTestChannel},
		{name: "recipient unknown", wantDetail: dmTestChannel},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			body := existingIssueJSON(t, types.AlertError, now, func(issue *models.Issue) {
				issue.LastAlert.SlackChannelID = dmTestChannel
				issue.LastAlert.SlackChannelName = ""
			})

			slackClient := newRecipientTestSlackClient()
			slackClient.recipients = tt.recipients
			cm := newTestChannelManager(t, dmTestChannel, &insightsStubDB{openIssues: map[string]json.RawMessage{"i1": body}}, slackClient, &NoopChannelLocker{})
			recorder, sink := newTestRecorder(t)
			cm.insights = recorder

			_, err := cm.processActiveIssues(context.Background(), time.Second)
			require.NoError(t, err)

			flush(recorder)

			stats := sink.ofType(storage.InsightsEventChannelStats)
			require.Len(t, stats, 1)
			assert.Equal(t, dmTestChannel, stats[0].ChannelID)
			assert.Equal(t, tt.wantActor, stats[0].ActorID)
			assert.Equal(t, tt.wantName, stats[0].ActorName)
			assert.Equal(t, tt.wantDetail, stats[0].Detail)
		})
	}
}
