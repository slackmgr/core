package manager

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newHandoffTestIssue returns an open issue in dmTestChannel that can be handed off to dmTestAlertsChan.
func newHandoffTestIssue(t *testing.T) *models.Issue {
	t.Helper()

	alert, _, _ := newTestAlertFromData(t, types.Alert{
		SlackChannelID:       dmTestChannel,
		CorrelationID:        "corr-123",
		Header:               "header",
		Severity:             types.AlertError,
		Timestamp:            time.Now(),
		IssueFollowUpEnabled: true,
		AutoResolveSeconds:   3600,
	})
	alert.OriginalSlackChannelID = dmTestChannel
	alert.HandoffChannelID = dmTestAlertsChan

	return models.NewIssue(alert, &mockLogger{})
}

// newHandoffCmd returns a move issue command with the handoff parameter, as sent by the handoff button.
func newHandoffCmd() *models.Command {
	return models.NewCommand(dmTestChannel, "ts", "", "URECIPIENT", "Recipient", models.CommandActionMoveIssue, map[string]any{models.MoveIssueParamHandoff: true})
}

// newHandoffTestChannelManager returns a channel manager for dmTestChannel, which is a direct message, with Slack
// and DB doubles that record their calls.
func newHandoffTestChannelManager(t *testing.T, calls *[]string) (*channelManager, *moveRecordingSlackClient) {
	t.Helper()

	slackClient := &moveRecordingSlackClient{calls: calls}
	slackClient.directMessages = map[string]bool{dmTestChannel: true}

	return newTestChannelManager(t, dmTestChannel, &moveRecordingDB{calls: calls}, slackClient, &NoopChannelLocker{}), slackClient
}

func TestChannelManager_Handoff(t *testing.T) {
	t.Parallel()

	t.Run("moves the issue to the handoff channel and posts a notice", func(t *testing.T) {
		t.Parallel()

		var calls []string

		cm, slackClient := newHandoffTestChannelManager(t, &calls)
		recorder, sink := newTestRecorder(t)
		cm.insights = recorder

		issue := newHandoffTestIssue(t)

		save, err := cm.handleMoveIssueCmd(context.Background(), issue, newHandoffCmd(), &mockLogger{})

		require.NoError(t, err)
		assert.False(t, save, "moveIssue saves the issue")
		assert.Equal(t, dmTestAlertsChan, issue.LastAlert.SlackChannelID)
		assert.True(t, issue.IsHandedOff())
		assert.Equal(t, "Recipient", issue.MovedByUser)
		assert.Equal(t, []string{"db.FindOpenIssueByCorrelationID:" + dmTestAlertsChan, "slack.Delete", "db.SaveMoveMapping", "db.MoveIssue:pending=true", "slack.UpdateSingleIssue:" + dmTestAlertsChan + ":pending=false", "db.SaveIssue"}, calls)
		assert.Equal(t, []string{dmTestChannel + ":URECIPIENT:" + dmTestAlertsChan}, slackClient.handoffNotices)

		flush(recorder)

		moved := sink.ofType(storage.InsightsEventIssueMoved)
		require.Len(t, moved, 1)
		assert.Equal(t, storage.InsightsReasonHandoff, moved[0].Reason)
		assert.Equal(t, dmTestChannel, moved[0].ChannelID)
		assert.Equal(t, dmTestAlertsChan, moved[0].RelatedChannelID)
		assert.Equal(t, "Recipient", moved[0].ActorName)
	})

	t.Run("notice error is logged, the move succeeds", func(t *testing.T) {
		t.Parallel()

		var calls []string

		cm, slackClient := newHandoffTestChannelManager(t, &calls)
		slackClient.handoffNoticeErr = errors.New("slack down")

		issue := newHandoffTestIssue(t)

		_, err := cm.handleMoveIssueCmd(context.Background(), issue, newHandoffCmd(), &mockLogger{})

		require.NoError(t, err)
		assert.True(t, issue.IsHandedOff())
	})

	t.Run("issue that can no longer be handed off is skipped", func(t *testing.T) {
		t.Parallel()

		var calls []string

		cm, slackClient := newHandoffTestChannelManager(t, &calls)

		issue := newHandoffTestIssue(t)
		issue.LastAlert.Severity = types.AlertResolved

		_, err := cm.handleMoveIssueCmd(context.Background(), issue, newHandoffCmd(), &mockLogger{})

		require.NoError(t, err)
		assert.Empty(t, calls)
		assert.Empty(t, slackClient.handoffNotices)
		assert.Equal(t, dmTestChannel, issue.LastAlert.SlackChannelID)
	})

	t.Run("issue without follow-up is skipped", func(t *testing.T) {
		t.Parallel()

		var calls []string

		cm, slackClient := newHandoffTestChannelManager(t, &calls)

		issue := newHandoffTestIssue(t)
		issue.LastAlert.IssueFollowUpEnabled = false

		_, err := cm.handleMoveIssueCmd(context.Background(), issue, newHandoffCmd(), &mockLogger{})

		require.NoError(t, err)
		assert.Empty(t, calls)
		assert.Empty(t, slackClient.handoffNotices)
		assert.Equal(t, dmTestChannel, issue.LastAlert.SlackChannelID)
	})

	t.Run("not a direct message", func(t *testing.T) {
		t.Parallel()

		var calls []string

		cm, slackClient := newHandoffTestChannelManager(t, &calls)
		slackClient.directMessages = nil

		_, err := cm.handleMoveIssueCmd(context.Background(), newHandoffTestIssue(t), newHandoffCmd(), &mockLogger{})

		require.ErrorContains(t, err, "is not a direct message")
		assert.Empty(t, calls)
	})

	t.Run("direct message check fails", func(t *testing.T) {
		t.Parallel()

		var calls []string

		cm, slackClient := newHandoffTestChannelManager(t, &calls)
		slackClient.directMessageErr = errors.New("slack down")

		_, err := cm.handleMoveIssueCmd(context.Background(), newHandoffTestIssue(t), newHandoffCmd(), &mockLogger{})

		require.ErrorContains(t, err, "slack down")
		assert.Empty(t, calls)
	})

	t.Run("handoff channel is not an alert channel", func(t *testing.T) {
		t.Parallel()

		var calls []string

		cm, slackClient := newHandoffTestChannelManager(t, &calls)
		slackClient.isAlertChannelFn = func(context.Context, string) (bool, string, error) { return false, "bot is not in channel", nil }

		issue := newHandoffTestIssue(t)

		_, err := cm.handleMoveIssueCmd(context.Background(), issue, newHandoffCmd(), &mockLogger{})

		require.ErrorContains(t, err, "bot is not in channel")
		assert.Empty(t, calls)
		assert.Equal(t, dmTestChannel, issue.LastAlert.SlackChannelID)
	})

	t.Run("alert channel check fails", func(t *testing.T) {
		t.Parallel()

		var calls []string

		cm, slackClient := newHandoffTestChannelManager(t, &calls)
		slackClient.isAlertChannelFn = func(context.Context, string) (bool, string, error) { return false, "", errors.New("slack down") }

		_, err := cm.handleMoveIssueCmd(context.Background(), newHandoffTestIssue(t), newHandoffCmd(), &mockLogger{})

		require.ErrorContains(t, err, "slack down")
		assert.Empty(t, calls)
	})

	t.Run("failed move posts no notice", func(t *testing.T) {
		t.Parallel()

		var calls []string

		cm, slackClient := newHandoffTestChannelManager(t, &calls)
		slackClient.deleteErr = errors.New("slack down")

		issue := newHandoffTestIssue(t)

		_, err := cm.handleMoveIssueCmd(context.Background(), issue, newHandoffCmd(), &mockLogger{})

		require.ErrorContains(t, err, "slack down")
		assert.False(t, issue.IsHandedOff())
		assert.Empty(t, slackClient.handoffNotices)
	})
}

func TestChannelManager_MoveIssue_HandedOffIssueIsNotMoved(t *testing.T) {
	t.Parallel()

	for _, reason := range []models.MoveIssueReason{models.MoveIssueReasonUserCommand, models.MoveIssueReasonEscalation, models.MoveIssueReasonHandoff} {
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()

			var calls []string

			cm := newTestChannelManager(t, dmTestAlertsChan, &moveRecordingDB{calls: &calls}, &moveRecordingSlackClient{calls: &calls}, &NoopChannelLocker{})

			issue := newHandoffTestIssue(t)
			issue.RegisterMoveRequest(models.MoveIssueReasonHandoff, "Recipient", dmTestAlertsChan, "alerts")

			require.NoError(t, cm.moveIssue(context.Background(), issue, "C-OTHER", reason, "user", &mockLogger{}))

			assert.Empty(t, calls)
			assert.Equal(t, dmTestAlertsChan, issue.LastAlert.SlackChannelID)
			assert.True(t, issue.IsHandedOff())
		})
	}
}

// archiveMappingDB returns a move mapping with the given reason, and records deleted move mappings.
type archiveMappingDB struct {
	stubDB

	reason  models.MoveIssueReason
	deleted []string
}

func (d *archiveMappingDB) FindMoveMapping(_ context.Context, channelID, correlationID string) (json.RawMessage, error) {
	return json.Marshal(models.NewMoveMapping(correlationID, channelID, dmTestAlertsChan, d.reason))
}

func (d *archiveMappingDB) DeleteMoveMapping(_ context.Context, channelID, correlationID string) error {
	d.deleted = append(d.deleted, channelID+":"+correlationID)
	return nil
}

func TestChannelManager_RegisterIssueAsArchived_MoveMappings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		reason      models.MoveIssueReason
		wantDeleted []string
	}{
		{reason: models.MoveIssueReasonHandoff, wantDeleted: []string{dmTestChannel + ":corr-123"}},
		{reason: models.MoveIssueReasonEscalation, wantDeleted: []string{dmTestChannel + ":corr-123"}},
		{reason: models.MoveIssueReasonUserCommand},
	}

	for _, tt := range tests {
		t.Run(string(tt.reason), func(t *testing.T) {
			t.Parallel()

			db := &archiveMappingDB{reason: tt.reason}
			cm := newTestChannelManager(t, dmTestAlertsChan, db, &stubSlackClient{}, &NoopChannelLocker{})

			issue := newHandoffTestIssue(t)
			issue.RegisterMoveRequest(tt.reason, "user", dmTestAlertsChan, "alerts")

			require.NoError(t, cm.registerIssueAsArchived(context.Background(), issue))

			assert.True(t, issue.Archived)
			assert.Equal(t, tt.wantDeleted, db.deleted)
		})
	}
}

// escalationSavingDB stores saved issues back as open issues, so that later processing cycles load them, and
// counts the saves.
type escalationSavingDB struct {
	insightsStubDB

	mu    sync.Mutex
	saves int
}

func (d *escalationSavingDB) LoadOpenIssuesInChannel(_ context.Context, _ string) (map[string]json.RawMessage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	return maps.Clone(d.openIssues), nil
}

func (d *escalationSavingDB) SaveIssues(_ context.Context, issues ...storage.Issue) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	for _, issue := range issues {
		body, err := json.Marshal(issue)
		if err != nil {
			return err
		}

		d.openIssues[issue.UniqueID()] = body
		d.saves++
	}

	return nil
}

func TestChannelManager_ProcessActiveIssues_HandedOffIssueEscalationIsNotMoved(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()

	// A handed off issue whose latest alert, sent straight to the channel, has an escalation with a move.
	body := existingIssueJSON(t, types.AlertError, now, func(issue *models.Issue) {
		issue.Created = now.Add(-time.Minute)
		issue.LastAlert.OriginalSlackChannelID = dmTestChannel
		issue.LastAlert.SlackChannelID = dmTestChannel
		issue.RegisterMoveRequest(models.MoveIssueReasonHandoff, "Recipient", insightsTestChannel, insightsTestChannel)
		issue.LastAlert.Escalation = []*types.Escalation{{DelaySeconds: 0, Severity: types.AlertPanic, MoveToChannel: "C-TARGET"}}
	})

	var issue models.Issue
	require.NoError(t, json.Unmarshal(body, &issue))

	db := &escalationSavingDB{insightsStubDB: insightsStubDB{openIssues: map[string]json.RawMessage{issue.UniqueID(): body}}}
	slackClient := &updateRecordingSlackClient{}
	metrics := newRecordingMetrics()
	recorder, sink := newTestRecorder(t)

	cm := newTestChannelManager(t, insightsTestChannel, db, slackClient, &NoopChannelLocker{})
	cm.metrics = metrics
	cm.insights = recorder

	// Two processing cycles: the escalation is applied once, and the issue is never moved.
	for range 2 {
		openIssues, err := cm.processActiveIssues(context.Background(), time.Second)
		require.NoError(t, err)
		assert.Equal(t, 1, openIssues, "the issue stays open in this channel")
	}

	require.Len(t, slackClient.updated, 2, "the issue is updated in Slack every cycle")

	for _, updated := range slackClient.updated {
		assert.Equal(t, insightsTestChannel, updated.LastAlert.SlackChannelID)
		assert.Equal(t, types.AlertPanic, updated.LastAlert.Severity, "the severity is escalated")
		assert.True(t, updated.IsHandedOff())
	}

	assert.Equal(t, 2, db.saves, "the issue is saved every cycle")

	escalatedMoves := 0.0

	metrics.mu.Lock()
	for key, value := range metrics.counters {
		if strings.HasPrefix(key, issuesEscalatedTotalMetric+"{") {
			escalatedMoves += value
		}
	}
	metrics.mu.Unlock()

	assert.Zero(t, escalatedMoves, "issues_escalated_total counts escalation moves, and the issue is not moved")

	flush(recorder)

	assert.Len(t, sink.ofType(storage.InsightsEventIssueEscalated), 1, "the escalation is recorded once")
	assert.Empty(t, sink.ofType(storage.InsightsEventIssueMoved))
}

func TestChannelManager_MoveIssue_TargetHasOpenIssue(t *testing.T) {
	t.Parallel()

	t.Run("move is refused before anything is changed", func(t *testing.T) {
		t.Parallel()

		for _, reason := range []models.MoveIssueReason{models.MoveIssueReasonUserCommand, models.MoveIssueReasonEscalation, models.MoveIssueReasonHandoff} {
			var calls []string

			db := &moveRecordingDB{calls: &calls, targetOpenIssueID: "other-issue"}
			cm := newTestChannelManager(t, "C-SOURCE", db, &moveRecordingSlackClient{calls: &calls}, &NoopChannelLocker{})
			issue := newMoveTestIssue(t)

			err := cm.moveIssue(context.Background(), issue, "C-TARGET", reason, "user", &mockLogger{})

			require.ErrorIs(t, err, errMoveTargetHasOpenIssue, reason)
			assert.Equal(t, []string{"db.FindOpenIssueByCorrelationID:C-TARGET"}, calls, reason)
			assert.Equal(t, "C-SOURCE", issue.LastAlert.SlackChannelID, reason)
			assert.False(t, issue.IsMoved, reason)
		}
	})

	t.Run("lookup error is returned", func(t *testing.T) {
		t.Parallel()

		var calls []string

		db := &moveRecordingDB{calls: &calls, findOpenErr: errors.New("multiple open issues found")}
		cm := newTestChannelManager(t, "C-SOURCE", db, &moveRecordingSlackClient{calls: &calls}, &NoopChannelLocker{})

		err := cm.moveIssue(context.Background(), newMoveTestIssue(t), "C-TARGET", models.MoveIssueReasonUserCommand, "user", &mockLogger{})

		require.ErrorContains(t, err, "multiple open issues found")
		require.NotErrorIs(t, err, errMoveTargetHasOpenIssue)
		assert.Equal(t, []string{"db.FindOpenIssueByCorrelationID:C-TARGET"}, calls)
	})

	t.Run("refused user move command is not an error", func(t *testing.T) {
		t.Parallel()

		var calls []string

		db := &moveRecordingDB{calls: &calls, targetOpenIssueID: "other-issue"}
		cm := newTestChannelManager(t, "C-SOURCE", db, &moveRecordingSlackClient{calls: &calls}, &NoopChannelLocker{})
		issue := newMoveTestIssue(t)
		cmd := models.NewCommand("C-SOURCE", "ts", "", "U1", "User", models.CommandActionMoveIssue, map[string]any{"targetChannelId": "C-TARGET"})

		_, err := cm.handleMoveIssueCmd(context.Background(), issue, cmd, &mockLogger{})

		require.NoError(t, err)
		assert.Equal(t, "C-SOURCE", issue.LastAlert.SlackChannelID)
	})

	t.Run("refused handoff is not an error, and posts no notice", func(t *testing.T) {
		t.Parallel()

		var calls []string

		slackClient := &moveRecordingSlackClient{calls: &calls}
		slackClient.directMessages = map[string]bool{dmTestChannel: true}
		db := &moveRecordingDB{calls: &calls, targetOpenIssueID: "other-issue"}
		cm := newTestChannelManager(t, dmTestChannel, db, slackClient, &NoopChannelLocker{})
		issue := newHandoffTestIssue(t)

		_, err := cm.handleMoveIssueCmd(context.Background(), issue, newHandoffCmd(), &mockLogger{})

		require.NoError(t, err)
		assert.False(t, issue.IsHandedOff())
		assert.Equal(t, dmTestChannel, issue.LastAlert.SlackChannelID)
		assert.Empty(t, slackClient.handoffNotices)
		assert.True(t, issue.CanBeHandedOff(), "the button stays, so that the recipient can try again later")
	})
}

// targetOpenIssueDB is an insights stub DB where the escalation target channel has an open issue with the same
// correlation ID.
type targetOpenIssueDB struct {
	insightsStubDB
}

func (d *targetOpenIssueDB) FindOpenIssueByCorrelationID(_ context.Context, channelID, _ string) (string, json.RawMessage, error) {
	if channelID == "C-TARGET" {
		return "other-issue", json.RawMessage(`{}`), nil
	}

	return "", nil, nil
}

func TestChannelManager_ProcessActiveIssues_EscalationMoveRefused(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()

	body := existingIssueJSON(t, types.AlertError, now, func(issue *models.Issue) {
		issue.Created = now.Add(-time.Minute)
		issue.LastAlert.Escalation = []*types.Escalation{{DelaySeconds: 0, Severity: types.AlertPanic, MoveToChannel: "C-TARGET"}}
	})

	slackClient := &updateRecordingSlackClient{}
	metrics := newRecordingMetrics()
	cm := newTestChannelManager(t, insightsTestChannel, &targetOpenIssueDB{insightsStubDB{openIssues: map[string]json.RawMessage{"i1": body}}}, slackClient, &NoopChannelLocker{})
	cm.metrics = metrics

	openIssues, err := cm.processActiveIssues(context.Background(), time.Second)

	require.NoError(t, err)
	assert.Equal(t, 1, openIssues, "the issue stays open in this channel")
	require.Len(t, slackClient.updated, 1, "the issue is updated in this channel")
	assert.Equal(t, insightsTestChannel, slackClient.updated[0].LastAlert.SlackChannelID)
	assert.Equal(t, types.AlertPanic, slackClient.updated[0].LastAlert.Severity, "the escalation still applies its severity")

	metrics.mu.Lock()
	defer metrics.mu.Unlock()

	for key := range metrics.counters {
		assert.False(t, strings.HasPrefix(key, issuesEscalatedTotalMetric+"{"), "no escalation move is counted")
	}
}
