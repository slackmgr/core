package manager

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Channels of the direct message tests.
const (
	dmTestChannel    = "D0123456789"
	dmTestChannel2   = "D0987654321"
	dmTestAlertsChan = "C0123456789"
)

// newDirectMessageChannelManager returns a channel manager for the given channel, with a naming Slack client whose
// direct messages are dmTestChannel and dmTestChannel2.
func newDirectMessageChannelManager(t *testing.T, channelID string, metrics *recordingMetrics) (*channelManager, *namingSlackClient) {
	t.Helper()

	slackClient := newNamingSlackClient("alerts")
	slackClient.directMessages = map[string]bool{dmTestChannel: true, dmTestChannel2: true}

	cm := newTestChannelManager(t, channelID, nil, slackClient, &NoopChannelLocker{})
	cm.metrics = metrics

	return cm, slackClient
}

func TestChannelManager_DirectMessage_Label(t *testing.T) {
	t.Parallel()

	t.Run("direct message gets the shared label without name lookups", func(t *testing.T) {
		t.Parallel()

		metrics := newRecordingMetrics()
		cm, slackClient := newDirectMessageChannelManager(t, dmTestChannel, metrics)

		cm.initChannelName(context.Background())

		assert.Equal(t, directMessageMetricsLabel, cm.channelName)
		assert.Equal(t, channelLabelName, cm.labelState)
		assert.True(t, cm.isDirectMessage)
		assert.Empty(t, cm.slackChannelName)

		for _, name := range perChannelCounters {
			assert.True(t, metrics.hasCounter(name, directMessageMetricsLabel), "%s is pre-warmed with the direct message label", name)
		}

		cm.channelNameNextRefresh = time.Time{}
		assert.Empty(t, cm.currentSlackChannelName(context.Background()))
		assert.Zero(t, slackClient.lookups.Load(), "the name of a direct message is never looked up")
		assert.Equal(t, int32(1), slackClient.directMessageLookups.Load(), "the direct message check is done once")
	})

	t.Run("channel keeps its name", func(t *testing.T) {
		t.Parallel()

		metrics := newRecordingMetrics()
		cm, slackClient := newDirectMessageChannelManager(t, dmTestAlertsChan, metrics)

		cm.initChannelName(context.Background())

		assert.Equal(t, "alerts", cm.channelName)
		assert.False(t, cm.isDirectMessage)
		assert.True(t, cm.directMessageKnown)

		cm.channelNameNextRefresh = time.Time{}
		assert.Equal(t, "alerts", cm.currentSlackChannelName(context.Background()))
		assert.Equal(t, int32(1), slackClient.directMessageLookups.Load(), "the direct message check is done once")
	})

	t.Run("failed check is repeated on first use", func(t *testing.T) {
		t.Parallel()

		metrics := newRecordingMetrics()
		cm, slackClient := newDirectMessageChannelManager(t, dmTestChannel, metrics)
		slackClient.directMessageErr = errors.New("slack down")
		slackClient.name.Store("")

		cm.initChannelName(context.Background())

		assert.Equal(t, channelLabelPending, cm.labelState)
		assert.False(t, cm.directMessageKnown)

		slackClient.directMessageErr = nil

		assert.Empty(t, cm.currentSlackChannelName(context.Background()))
		assert.Equal(t, directMessageMetricsLabel, cm.channelName)
		assert.True(t, cm.isDirectMessage)
	})

	t.Run("detected after the channel ID became the label", func(t *testing.T) {
		t.Parallel()

		metrics := newRecordingMetrics()
		cm, slackClient := newDirectMessageChannelManager(t, dmTestChannel, metrics)
		slackClient.directMessageErr = errors.New("slack down")
		slackClient.name.Store("")

		cm.initChannelName(context.Background())

		cm.labelDeadline = time.Now().Add(-time.Second)
		cm.setOpenIssues(2)

		open, ok := metrics.openIssuesGauge(dmTestChannel)
		require.True(t, ok)
		assert.InDelta(t, 2, open, 0)

		slackClient.directMessageErr = nil
		cm.channelNameNextRefresh = time.Time{}
		cm.currentSlackChannelName(context.Background())

		open, _ = metrics.openIssuesGauge(dmTestChannel)
		assert.InDelta(t, 0, open, 0, "the gauge under the channel ID is reset")

		open, _ = metrics.openIssuesGauge(directMessageMetricsLabel)
		assert.InDelta(t, 2, open, 0, "the open issues are carried over to the direct message label")
	})
}

func TestChannelManager_DirectMessage_OpenIssuesGauge(t *testing.T) {
	t.Parallel()

	metrics := newRecordingMetrics()
	cm1, _ := newDirectMessageChannelManager(t, dmTestChannel, metrics)
	cm2, _ := newDirectMessageChannelManager(t, dmTestChannel2, metrics)

	cm1.initChannelName(context.Background())
	cm2.initChannelName(context.Background())

	cm1.setOpenIssues(2)
	cm2.setOpenIssues(3)

	open, ok := metrics.openIssuesGauge(directMessageMetricsLabel)
	require.True(t, ok)
	assert.InDelta(t, 5, open, 0, "the open issues of all direct messages are summed")

	cm1.setOpenIssues(1)
	cm2.setOpenIssues(0)

	open, _ = metrics.openIssuesGauge(directMessageMetricsLabel)
	assert.InDelta(t, 1, open, 0)
}

func TestChannelManager_DirectMessage_Escalations(t *testing.T) {
	t.Parallel()

	newAlert := func(t *testing.T, moveToChannel string) *models.Alert {
		t.Helper()

		data := validInsightsAlert(types.AlertError, time.Now())
		data.Escalation = []*types.Escalation{
			{Severity: types.AlertPanic, DelaySeconds: 60, MoveToChannel: moveToChannel},
			{Severity: types.AlertPanic, DelaySeconds: 120},
		}

		alert, _, _ := newTestAlertFromData(t, data)

		return alert
	}

	t.Run("moves of issues in a direct message are removed", func(t *testing.T) {
		t.Parallel()

		cm, _ := newDirectMessageChannelManager(t, dmTestChannel, newRecordingMetrics())
		alert := newAlert(t, dmTestAlertsChan)

		require.NoError(t, cm.cleanAlertEscalations(context.Background(), alert, cm.logger))
		assert.Empty(t, alert.Escalation[0].MoveToChannel)
	})

	t.Run("moves to a direct message are removed", func(t *testing.T) {
		t.Parallel()

		cm, _ := newDirectMessageChannelManager(t, dmTestAlertsChan, newRecordingMetrics())
		alert := newAlert(t, dmTestChannel)

		require.NoError(t, cm.cleanAlertEscalations(context.Background(), alert, cm.logger))
		assert.Empty(t, alert.Escalation[0].MoveToChannel)
	})

	t.Run("moves between channels are kept", func(t *testing.T) {
		t.Parallel()

		cm, _ := newDirectMessageChannelManager(t, dmTestAlertsChan, newRecordingMetrics())
		alert := newAlert(t, "C0000000001")

		require.NoError(t, cm.cleanAlertEscalations(context.Background(), alert, cm.logger))
		assert.Equal(t, "C0000000001", alert.Escalation[0].MoveToChannel)
	})

	t.Run("alerts without moves need no lookup", func(t *testing.T) {
		t.Parallel()

		cm, slackClient := newDirectMessageChannelManager(t, dmTestChannel, newRecordingMetrics())
		slackClient.directMessageErr = errors.New("slack down")
		alert := newAlert(t, "")

		require.NoError(t, cm.cleanAlertEscalations(context.Background(), alert, cm.logger))
		assert.Zero(t, slackClient.directMessageLookups.Load())
	})

	t.Run("lookup error is returned", func(t *testing.T) {
		t.Parallel()

		cm, slackClient := newDirectMessageChannelManager(t, dmTestAlertsChan, newRecordingMetrics())
		slackClient.directMessageErr = errors.New("slack down")
		alert := newAlert(t, "C0000000001")

		require.ErrorContains(t, cm.cleanAlertEscalations(context.Background(), alert, cm.logger), "direct message")
	})
}

func TestChannelManager_MoveTargetIsValid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		channelID      string
		notAlert       bool
		dmErr          error
		wantValid      bool
		wantReasonPart string
		wantErr        bool
	}{
		{name: "alert channel", channelID: dmTestAlertsChan, wantValid: true},
		{name: "direct message", channelID: dmTestChannel, wantReasonPart: "direct messages"},
		{name: "not an alert channel", channelID: dmTestAlertsChan, notAlert: true, wantReasonPart: "not in channel"},
		{name: "direct message lookup error", channelID: dmTestAlertsChan, dmErr: errors.New("slack down"), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			slackClient := &stubSlackClient{directMessages: map[string]bool{dmTestChannel: true}, directMessageErr: tt.dmErr}
			if tt.notAlert {
				slackClient.isAlertChannelFn = func(context.Context, string) (bool, string, error) {
					return false, "not in channel", nil
				}
			}

			cm := newTestChannelManager(t, dmTestAlertsChan, nil, slackClient, &NoopChannelLocker{})

			valid, reason, err := cm.moveTargetIsValid(context.Background(), tt.channelID)

			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.wantValid, valid)
			assert.Contains(t, reason, tt.wantReasonPart)
		})
	}
}
