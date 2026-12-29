package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/core/internal/models"
	slack "github.com/slackmgr/core/manager/internal/slack"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubSlackClient is a minimal stub implementing SlackClient for channelManager tests.
type stubSlackClient struct {
	isAlertChannelFn func(ctx context.Context, channelID string) (bool, string, error)

	// directMessages are the channels that are direct messages. directMessageErr, if set, is returned by
	// IsDirectMessage. directMessageLookups counts the IsDirectMessage calls.
	directMessages       map[string]bool
	directMessageErr     error
	directMessageLookups atomic.Int32

	// recipients maps direct message channels to their recipient. recipientErr, if set, is returned by
	// DirectMessageRecipient, with the user ID but no name. recipientLookups counts the DirectMessageRecipient calls.
	recipients       map[string]stubRecipient
	recipientErr     error
	recipientLookups atomic.Int32

	// webhookOutcomes receives all webhook outcomes, if non-nil.
	webhookOutcomes chan *models.WebhookOutcome

	mu sync.Mutex

	// singleIssueUpdates records the reasons of all UpdateSingleIssue calls.
	singleIssueUpdates []string

	// removeArchivedButtonsErr, if set, is returned by RemoveArchivedButtons. removedArchivedButtons records the
	// Slack post IDs of all RemoveArchivedButtons calls, and removeArchivedButtonsDeadline whether the last call
	// had a context deadline.
	removeArchivedButtonsErr      error
	removedArchivedButtons        []string
	removeArchivedButtonsDeadline bool

	// handoffNoticeErr, if set, is returned by PostHandoffNotice. handoffNotices records the calls, as
	// "<direct message channel>:<user>:<issue channel>".
	handoffNoticeErr error
	handoffNotices   []string
}

func (s *stubSlackClient) PostHandoffNotice(_ context.Context, issue *models.Issue, directMessageChannelID, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.handoffNotices = append(s.handoffNotices, directMessageChannelID+":"+userID+":"+issue.LastAlert.SlackChannelID)

	return s.handoffNoticeErr
}

func (s *stubSlackClient) RemoveArchivedButtons(ctx context.Context, issue *models.Issue) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.removedArchivedButtons = append(s.removedArchivedButtons, issue.SlackPostID)
	_, s.removeArchivedButtonsDeadline = ctx.Deadline()

	return s.removeArchivedButtonsErr
}

func (s *stubSlackClient) NotifyWebhookOutcome(_ context.Context, outcome *models.WebhookOutcome) {
	if s.webhookOutcomes != nil {
		s.webhookOutcomes <- outcome
	}
}

func (s *stubSlackClient) GetChannelName(_ context.Context, _ string) string { return "" }

func (s *stubSlackClient) IsAlertChannel(ctx context.Context, channelID string) (bool, string, error) {
	if s.isAlertChannelFn != nil {
		return s.isAlertChannelFn(ctx, channelID)
	}

	return true, "", nil
}

func (s *stubSlackClient) IsDirectMessage(_ context.Context, channelID string) (bool, error) {
	s.directMessageLookups.Add(1)

	if s.directMessageErr != nil {
		return false, s.directMessageErr
	}

	return s.directMessages[channelID], nil
}

// stubRecipient is the recipient of a direct message in stubSlackClient.
type stubRecipient struct {
	userID string
	name   string
}

func (s *stubSlackClient) DirectMessageRecipient(_ context.Context, channelID string) (string, string, error) {
	s.recipientLookups.Add(1)

	s.mu.Lock()
	r := s.recipients[channelID]
	err := s.recipientErr
	s.mu.Unlock()

	if err != nil {
		return r.userID, "", err
	}

	return r.userID, r.name, nil
}

func (s *stubSlackClient) Update(_ context.Context, _ string, _ []*models.Issue) error { return nil }

func (s *stubSlackClient) UpdateSingleIssue(_ context.Context, _ *models.Issue, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.singleIssueUpdates = append(s.singleIssueUpdates, reason)

	return nil
}

func (s *stubSlackClient) Delete(_ context.Context, _ *models.Issue, _ string, _ bool) error {
	return nil
}

func (s *stubSlackClient) DeletePost(_ context.Context, _, _ string) error { return nil }

func (s *stubSlackClient) removedArchivedButtonPosts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.removedArchivedButtons)
}

func (s *stubSlackClient) singleIssueUpdateReasons() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.singleIssueUpdates)
}

// alwaysFailLocker is a ChannelLocker that immediately returns an error, simulating a lock that can never be obtained.
type alwaysFailLocker struct{}

func (a *alwaysFailLocker) Obtain(_ context.Context, _ string, _ time.Duration, _ time.Duration) (ChannelLock, error) {
	return nil, ErrChannelLockUnavailable
}

// customStubDB wraps stubDB with configurable overrides for specific methods.
type customStubDB struct {
	stubDB

	findOpenIssueFn   func(ctx context.Context, channelID, correlationID string) (string, json.RawMessage, error)
	findMoveMappingFn func(ctx context.Context, channelID, correlationID string) (json.RawMessage, error)
	saveAlertFn       func(ctx context.Context, alert *types.Alert) error
}

func (c *customStubDB) FindOpenIssueByCorrelationID(ctx context.Context, channelID, correlationID string) (string, json.RawMessage, error) {
	if c.findOpenIssueFn != nil {
		return c.findOpenIssueFn(ctx, channelID, correlationID)
	}

	return "", nil, nil
}

func (c *customStubDB) FindMoveMapping(ctx context.Context, channelID, correlationID string) (json.RawMessage, error) {
	if c.findMoveMappingFn != nil {
		return c.findMoveMappingFn(ctx, channelID, correlationID)
	}

	return nil, nil
}

func (c *customStubDB) SaveAlert(ctx context.Context, alert *types.Alert) error {
	if c.saveAlertFn != nil {
		return c.saveAlertFn(ctx, alert)
	}

	return nil
}

// newTestChannelManager creates a minimal channelManager for use in unit tests.
func newTestChannelManager(t *testing.T, channelID string, db DB, slackClient SlackClient, locker ChannelLocker) *channelManager {
	t.Helper()

	settings := models.NewManagerSettingsWrapper(&config.ManagerSettings{
		DefaultAlertSeverity:              types.AlertError,
		DefaultPostUsername:               "testbot",
		DefaultPostIconEmoji:              ":robot:",
		DefaultIssueArchivingDelaySeconds: 600,
	})

	return newChannelManager(
		channelID,
		slackClient,
		db,
		locker,
		&mockLogger{},
		&types.NoopMetrics{},
		nil, // webhook handlers — tests that need one set cm.webhookHandlers
		&config.ManagerConfig{SlackClient: config.NewDefaultSlackClientConfig()},
		settings,
		&NoopRateLimitGate{},
	)
}

// newTestAlertFromData creates a *models.Alert from a types.Alert value, wiring ack/nack tracking.
// Returns the alert and pointers to boolean flags that are set when Ack or Nack is called.
func newTestAlertFromData(t *testing.T, data types.Alert) (*models.Alert, *bool, *bool) {
	t.Helper()

	ackCalled := false
	nackCalled := false

	jsonBody, err := json.Marshal(data)
	require.NoError(t, err)

	msg, err := models.NewAlertFromQueueItem(&types.FifoQueueItem{
		Body: string(jsonBody),
		Ack:  func() { ackCalled = true },
		Nack: func() { nackCalled = true },
	})
	require.NoError(t, err)

	alert, ok := msg.(*models.Alert)
	require.True(t, ok)

	return alert, &ackCalled, &nackCalled
}

func TestChannelManager_ProcessAlert_AckNack(t *testing.T) {
	t.Parallel()

	const channelID = "C123456"

	// validAlert is the base alert used by most test cases. It passes all validation checks.
	validAlert := types.Alert{
		SlackChannelID: channelID,
		Header:         "Test Alert",
		Severity:       types.AlertError,
		CorrelationID:  "corr-123",
	}

	tests := []struct {
		name         string
		db           DB
		slackClient  SlackClient
		locker       ChannelLocker
		alertData    types.Alert
		alertSetupFn func(alert *models.Alert)
		assertFn     func(t *testing.T)
		expectedAck  bool
		expectedNack bool
	}{
		{
			name:         "success",
			db:           &stubDB{},
			slackClient:  &stubSlackClient{},
			locker:       &NoopChannelLocker{},
			alertData:    validAlert,
			expectedAck:  true,
			expectedNack: false,
		},
		{
			name:         "lock_failure",
			db:           &stubDB{},
			slackClient:  &stubSlackClient{},
			locker:       &alwaysFailLocker{},
			alertData:    validAlert,
			expectedAck:  false,
			expectedNack: true,
		},
		{
			name:        "validation_failure",
			db:          &stubDB{},
			slackClient: &stubSlackClient{},
			locker:      &NoopChannelLocker{},
			alertData: types.Alert{
				SlackChannelID: channelID,
				Severity:       types.AlertError,
				CorrelationID:  "corr-123",
				// Header and Text both empty → ValidateHeaderAndText() fails.
			},
			expectedAck:  true,
			expectedNack: false,
		},
		{
			name: "db_find_error",
			db: &customStubDB{
				findOpenIssueFn: func(_ context.Context, _, _ string) (string, json.RawMessage, error) {
					return "", nil, errors.New("db error")
				},
			},
			slackClient:  &stubSlackClient{},
			locker:       &NoopChannelLocker{},
			alertData:    validAlert,
			expectedAck:  false,
			expectedNack: true,
		},
		{
			name: "unmarshal_error",
			db: &customStubDB{
				findOpenIssueFn: func(_ context.Context, _, _ string) (string, json.RawMessage, error) {
					return "issue-1", json.RawMessage("invalid json"), nil
				},
			},
			slackClient:  &stubSlackClient{},
			locker:       &NoopChannelLocker{},
			alertData:    validAlert,
			expectedAck:  true,
			expectedNack: false,
		},
		{
			name: "nil_last_alert",
			db: &customStubDB{
				findOpenIssueFn: func(_ context.Context, _, _ string) (string, json.RawMessage, error) {
					body := json.RawMessage(`{"id":"issue-1","correlationId":"corr-123","lastAlert":null}`)
					return "issue-1", body, nil
				},
			},
			slackClient:  &stubSlackClient{},
			locker:       &NoopChannelLocker{},
			alertData:    validAlert,
			expectedAck:  true,
			expectedNack: false,
		},
		{
			name: "clean_escalations_error",
			db:   &stubDB{},
			slackClient: &stubSlackClient{
				isAlertChannelFn: func(_ context.Context, _ string) (bool, string, error) {
					return false, "", errors.New("slack api error")
				},
			},
			locker: &NoopChannelLocker{},
			alertData: types.Alert{
				SlackChannelID: channelID,
				Header:         "Test Alert",
				Severity:       types.AlertError,
				CorrelationID:  "corr-123",
				Escalation: []*types.Escalation{
					{
						DelaySeconds:  60,
						Severity:      types.AlertError,
						MoveToChannel: "CMOVE123",
					},
				},
			},
			expectedAck:  false,
			expectedNack: true,
		},
		{
			// The issue is already saved, so a failure to save the alert record is logged and the alert is acked.
			name: "save_alert_error_acks_alert",
			db: &customStubDB{
				saveAlertFn: func(_ context.Context, _ *types.Alert) error {
					return errors.New("save alert error")
				},
			},
			slackClient:  &stubSlackClient{},
			locker:       &NoopChannelLocker{},
			alertData:    validAlert,
			expectedAck:  true,
			expectedNack: false,
		},
		{
			name: "find_move_mapping_error_nacks_alert",
			db: &customStubDB{
				findMoveMappingFn: func(_ context.Context, _, _ string) (json.RawMessage, error) {
					return nil, errors.New("db error")
				},
			},
			slackClient:  &stubSlackClient{},
			locker:       &NoopChannelLocker{},
			alertData:    validAlert,
			alertSetupFn: func(alert *models.Alert) { alert.OriginalSlackChannelID = channelID },
			expectedAck:  false,
			expectedNack: true,
		},
		{
			name: "misrouted_alert_nacked_when_move_mapping_points_elsewhere",
			db: &customStubDB{
				findMoveMappingFn: func(_ context.Context, _, _ string) (json.RawMessage, error) {
					m := models.NewMoveMapping("corr-123", channelID, "C-ESCALATED", models.MoveIssueReasonEscalation)
					b, err := json.Marshal(m)
					if err != nil {
						return nil, err
					}
					return b, nil
				},
			},
			slackClient:  &stubSlackClient{},
			locker:       &NoopChannelLocker{},
			alertData:    validAlert,
			alertSetupFn: func(alert *models.Alert) { alert.OriginalSlackChannelID = channelID },
			expectedAck:  false,
			expectedNack: true,
		},
		{
			// Retrying hits the same corrupt data, so the alert is discarded.
			name: "corrupt_move_mapping_acks_alert",
			db: &customStubDB{
				findMoveMappingFn: func(_ context.Context, _, _ string) (json.RawMessage, error) {
					return json.RawMessage("invalid json"), nil
				},
			},
			slackClient:  &stubSlackClient{},
			locker:       &NoopChannelLocker{},
			alertData:    validAlert,
			alertSetupFn: func(alert *models.Alert) { alert.OriginalSlackChannelID = channelID },
			expectedAck:  true,
			expectedNack: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			alert, ackCalled, nackCalled := newTestAlertFromData(t, tt.alertData)
			if tt.alertSetupFn != nil {
				tt.alertSetupFn(alert)
			}
			cm := newTestChannelManager(t, channelID, tt.db, tt.slackClient, tt.locker)

			_ = cm.processAlert(context.Background(), alert)

			assert.Equal(t, tt.expectedAck, *ackCalled, "ack called mismatch")
			assert.Equal(t, tt.expectedNack, *nackCalled, "nack called mismatch")
			if tt.assertFn != nil {
				tt.assertFn(t)
			}
		})
	}
}

func TestChannelManager_ProcessAlert_LegacyDeletionDelay(t *testing.T) {
	t.Parallel()

	const channelID = "C123456"

	tests := []struct {
		name                  string
		legacyEnabled         bool
		archivingDelaySeconds int
		deletionDelaySeconds  int
		expectedArchiveDelay  int
	}{
		{name: "legacy_disabled_ignores_deletion_delay", legacyEnabled: false, deletionDelaySeconds: 3600, expectedArchiveDelay: 600},
		{name: "legacy_enabled_uses_deletion_delay", legacyEnabled: true, deletionDelaySeconds: 3600, expectedArchiveDelay: 3600},
		{name: "legacy_enabled_prefers_archiving_delay", legacyEnabled: true, archivingDelaySeconds: 120, deletionDelaySeconds: 3600, expectedArchiveDelay: 120},
		{name: "legacy_enabled_without_deletion_delay_uses_default", legacyEnabled: true, expectedArchiveDelay: 600},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			savedArchiveDelay := -1
			db := &customStubDB{
				saveAlertFn: func(_ context.Context, alert *types.Alert) error {
					savedArchiveDelay = alert.ArchivingDelaySeconds
					return nil
				},
			}

			cm := newTestChannelManager(t, channelID, db, &stubSlackClient{}, &NoopChannelLocker{})
			cm.cfg.EnableLegacyFeatures = tt.legacyEnabled

			alert, _, _ := newTestAlertFromData(t, types.Alert{
				SlackChannelID:        channelID,
				Header:                "Test Alert",
				Severity:              types.AlertError,
				CorrelationID:         "corr-123",
				ArchivingDelaySeconds: tt.archivingDelaySeconds,
				DeletionDelaySeconds:  tt.deletionDelaySeconds, //nolint:staticcheck // legacy compatibility
			})

			require.NoError(t, cm.processAlert(t.Context(), alert))
			assert.Equal(t, tt.expectedArchiveDelay, savedArchiveDelay)
		})
	}
}

// captureWebhookHandler is a WebhookHandler that forwards the callback data to a channel.
type captureWebhookHandler struct {
	ch chan *types.WebhookCallback
}

func (h *captureWebhookHandler) ShouldHandleWebhook(_ context.Context, _ string) bool { return true }

func (h *captureWebhookHandler) HandleWebhook(_ context.Context, _ string, data *types.WebhookCallback, _ types.Logger) error {
	h.ch <- data
	return nil
}

func TestChannelManager_HandleWebhook_LegacyInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		legacyEnabled bool
		expectedInput map[string]string
	}{
		{name: "legacy_disabled_omits_input", legacyEnabled: false, expectedInput: nil},
		{name: "legacy_enabled_copies_plain_text_input", legacyEnabled: true, expectedInput: map[string]string{"reason": "because"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			handler := &captureWebhookHandler{ch: make(chan *types.WebhookCallback, 1)}

			cm := newTestChannelManager(t, "C123456", &stubDB{}, &stubSlackClient{}, &NoopChannelLocker{})
			cm.webhookHandlers = []WebhookHandler{handler}
			cm.cfg.EnableLegacyFeatures = tt.legacyEnabled

			alert, _, _ := newTestAlertFromData(t, types.Alert{
				SlackChannelID: "C123456",
				Header:         "Test Alert",
				Webhooks:       []*types.Webhook{{ID: "hook1", URL: "https://example.com/hook", ButtonText: "Go"}},
			})

			issue := models.NewIssue(alert, &mockLogger{})
			cmd := &models.Command{
				WebhookParameters: &models.WebhookCommandParams{
					WebhookID:      "hook1",
					PlainTextInput: map[string]string{"reason": "because"},
				},
			}

			_, err := cm.handleWebhook(t.Context(), issue, cmd, &mockLogger{})
			require.NoError(t, err)

			select {
			case data := <-handler.ch:
				assert.Equal(t, map[string]string{"reason": "because"}, data.PlainTextInput)
				assert.Equal(t, tt.expectedInput, data.Input) //nolint:staticcheck // legacy compatibility
			case <-time.After(time.Second):
				t.Fatal("webhook handler was not called")
			}
		})
	}
}

func TestChannelManager_ProcessAlert_ResolvedWithoutIssue(t *testing.T) {
	t.Parallel()

	const channelID = "C654321"

	var savedAlerts atomic.Int32

	db := &customStubDB{
		saveAlertFn: func(_ context.Context, _ *types.Alert) error {
			savedAlerts.Add(1)
			return nil
		},
	}

	cm := newTestChannelManager(t, channelID, db, newNamingSlackClient("alerts"), &NoopChannelLocker{})
	metrics := newRecordingMetrics()
	cm.metrics = metrics

	alert, ackCalled, nackCalled := newTestAlertFromData(t, types.Alert{
		SlackChannelID:       channelID,
		Header:               "Resolved",
		Severity:             types.AlertResolved,
		CorrelationID:        "corr-resolved",
		IssueFollowUpEnabled: true,
		AutoResolveSeconds:   3600,
	})

	require.NoError(t, cm.processAlert(context.Background(), alert))

	assert.True(t, *ackCalled)
	assert.False(t, *nackCalled)
	assert.Equal(t, int32(1), savedAlerts.Load(), "the alert is still saved to the alerts table")
	assert.InDelta(t, 1.0, metrics.counter(alertsResolvedWithoutIssueTotalMetric, "alerts"), 0)
	assert.InDelta(t, 0.0, metrics.counter(issuesCreatedTotalMetric, "alerts"), 0)
}

// moveRecordingDB records the DB calls made when moving an issue.
type moveRecordingDB struct {
	stubDB

	calls      *[]string
	moveErr    error
	mappingErr error
	saveErr    error

	// targetOpenIssueID and findOpenErr are returned by FindOpenIssueByCorrelationID.
	targetOpenIssueID string
	findOpenErr       error

	// movedPendingSince is the pending Slack post time of the issue passed to MoveIssue.
	movedPendingSince time.Time
}

func (m *moveRecordingDB) MoveIssue(_ context.Context, issue storage.Issue, _, _ string) error {
	issueModel, ok := issue.(*models.Issue)
	if !ok {
		return fmt.Errorf("unexpected issue type %T", issue)
	}

	*m.calls = append(*m.calls, fmt.Sprintf("db.MoveIssue:pending=%t", issueModel.HasPendingSlackPost()))
	m.movedPendingSince = issueModel.SlackPostPendingSince

	return m.moveErr
}

func (m *moveRecordingDB) FindOpenIssueByCorrelationID(_ context.Context, channelID, _ string) (string, json.RawMessage, error) {
	*m.calls = append(*m.calls, "db.FindOpenIssueByCorrelationID:"+channelID)

	if m.targetOpenIssueID == "" {
		return "", nil, m.findOpenErr
	}

	return m.targetOpenIssueID, json.RawMessage(`{}`), m.findOpenErr
}

func (m *moveRecordingDB) SaveMoveMapping(_ context.Context, _ storage.MoveMapping) error {
	*m.calls = append(*m.calls, "db.SaveMoveMapping")
	return m.mappingErr
}

func (m *moveRecordingDB) DeleteMoveMapping(_ context.Context, _, _ string) error {
	*m.calls = append(*m.calls, "db.DeleteMoveMapping")
	return m.mappingErr
}

func (m *moveRecordingDB) SaveIssue(_ context.Context, _ storage.Issue) error {
	*m.calls = append(*m.calls, "db.SaveIssue")
	return m.saveErr
}

// moveRecordingSlackClient records the Slack client calls made when moving an issue.
type moveRecordingSlackClient struct {
	stubSlackClient

	calls     *[]string
	deleteErr error
}

func (m *moveRecordingSlackClient) Delete(_ context.Context, _ *models.Issue, _ string, _ bool) error {
	*m.calls = append(*m.calls, "slack.Delete")
	return m.deleteErr
}

func (m *moveRecordingSlackClient) UpdateSingleIssue(_ context.Context, issue *models.Issue, _ string) error {
	*m.calls = append(*m.calls, fmt.Sprintf("slack.UpdateSingleIssue:%s:pending=%t", issue.LastAlert.SlackChannelID, issue.HasPendingSlackPost()))
	return nil
}

func TestChannelManager_MoveIssue_MovesInDatabaseBeforePosting(t *testing.T) {
	t.Parallel()

	var calls []string

	db := &moveRecordingDB{calls: &calls}
	cm := newTestChannelManager(t, "C-SOURCE", db, &moveRecordingSlackClient{calls: &calls}, &NoopChannelLocker{})

	alert, _, _ := newTestAlertFromData(t, types.Alert{
		SlackChannelID: "C-SOURCE",
		CorrelationID:  "corr-123",
		Header:         "header",
		Severity:       types.AlertError,
		Timestamp:      time.Now(),
	})
	alert.OriginalSlackChannelID = "C-SOURCE"
	issue := models.NewIssue(alert, &mockLogger{})

	movedAt := time.Now()

	err := cm.moveIssue(context.Background(), issue, "C-TARGET", models.MoveIssueReasonUserCommand, "user", &mockLogger{})

	require.NoError(t, err)

	// The pending time covers the max Slack call duration, so that the target channel keeps waiting while the post is created
	assert.False(t, db.movedPendingSince.Before(movedAt.Add(internal.MaxCallDuration(cm.cfg.SlackClient))))

	// The issue is moved as pending, so that the target channel waits for the post rather than creating its own,
	// but the pending state is cleared before the post is created here.
	assert.Equal(t, []string{"db.FindOpenIssueByCorrelationID:C-TARGET", "slack.Delete", "db.SaveMoveMapping", "db.MoveIssue:pending=true", "slack.UpdateSingleIssue:C-TARGET:pending=false", "db.SaveIssue"}, calls)
}

func TestChannelManager_MoveIssue_DatabaseErrorRestoresIssue(t *testing.T) {
	t.Parallel()

	var calls []string

	cm := newTestChannelManager(t, "C-SOURCE", &moveRecordingDB{calls: &calls, moveErr: errors.New("db down")}, &moveRecordingSlackClient{calls: &calls}, &NoopChannelLocker{})

	alert, _, _ := newTestAlertFromData(t, types.Alert{
		SlackChannelID: "C-SOURCE",
		CorrelationID:  "corr-123",
		Header:         "header",
		Severity:       types.AlertError,
		Timestamp:      time.Now(),
	})
	alert.OriginalSlackChannelID = "C-SOURCE"
	issue := models.NewIssue(alert, &mockLogger{})

	err := cm.moveIssue(context.Background(), issue, "C-TARGET", models.MoveIssueReasonUserCommand, "user", &mockLogger{})

	require.ErrorContains(t, err, "db down")
	assert.False(t, issue.HasPendingSlackPost())
	assert.Equal(t, "C-SOURCE", issue.LastAlert.SlackChannelID, "the issue stays in the source channel")
	assert.False(t, issue.IsMoved)
	assert.Empty(t, issue.MovedByUser)
	assert.Equal(t, []string{"db.FindOpenIssueByCorrelationID:C-TARGET", "slack.Delete", "db.SaveMoveMapping", "db.MoveIssue:pending=true"}, calls)
}

// newMoveTestIssue returns an issue in channel C-SOURCE, which is also its original channel.
func newMoveTestIssue(t *testing.T) *models.Issue {
	t.Helper()

	alert, _, _ := newTestAlertFromData(t, types.Alert{
		SlackChannelID: "C-SOURCE",
		CorrelationID:  "corr-123",
		Header:         "header",
		Severity:       types.AlertError,
		Timestamp:      time.Now(),
	})
	alert.OriginalSlackChannelID = "C-SOURCE"

	return models.NewIssue(alert, &mockLogger{})
}

func TestChannelManager_MoveIssue_FinalSaveErrorStillMoved(t *testing.T) {
	t.Parallel()

	var calls []string

	cm := newTestChannelManager(t, "C-SOURCE", &moveRecordingDB{calls: &calls, saveErr: errors.New("db down")}, &moveRecordingSlackClient{calls: &calls}, &NoopChannelLocker{})
	issue := newMoveTestIssue(t)

	err := cm.moveIssue(context.Background(), issue, "C-TARGET", models.MoveIssueReasonUserCommand, "user", &mockLogger{})

	require.NoError(t, err, "the issue is already moved in the database, so the move has succeeded")
	assert.Equal(t, "C-TARGET", issue.LastAlert.SlackChannelID)
	assert.Equal(t, []string{"db.FindOpenIssueByCorrelationID:C-TARGET", "slack.Delete", "db.SaveMoveMapping", "db.MoveIssue:pending=true", "slack.UpdateSingleIssue:C-TARGET:pending=false", "db.SaveIssue"}, calls)
}

func TestChannelManager_MoveIssue_MoveMappingErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		targetChannel string
		originalSlack string
		expectedCalls []string
	}{
		{
			name:          "save move mapping fails",
			targetChannel: "C-TARGET",
			originalSlack: "C-SOURCE",
			expectedCalls: []string{"db.FindOpenIssueByCorrelationID:C-TARGET", "slack.Delete", "db.SaveMoveMapping"},
		},
		{
			name:          "delete move mapping fails when moving back to the original channel",
			targetChannel: "C-ORIGINAL",
			originalSlack: "C-ORIGINAL",
			expectedCalls: []string{"db.FindOpenIssueByCorrelationID:C-ORIGINAL", "slack.Delete", "db.DeleteMoveMapping"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var calls []string

			cm := newTestChannelManager(t, "C-SOURCE", &moveRecordingDB{calls: &calls, mappingErr: errors.New("db down")}, &moveRecordingSlackClient{calls: &calls}, &NoopChannelLocker{})
			issue := newMoveTestIssue(t)
			issue.LastAlert.OriginalSlackChannelID = tt.originalSlack

			err := cm.moveIssue(context.Background(), issue, tt.targetChannel, models.MoveIssueReasonUserCommand, "user", &mockLogger{})

			require.ErrorContains(t, err, "db down")
			assert.Equal(t, "C-SOURCE", issue.LastAlert.SlackChannelID, "the issue stays in the source channel")
			assert.Equal(t, tt.expectedCalls, calls)
		})
	}
}

func TestChannelManager_MoveIssue_PostponedForUnresolvedPendingPost(t *testing.T) {
	t.Parallel()

	var calls []string

	slackClient := &moveRecordingSlackClient{calls: &calls, deleteErr: slack.ErrPendingPostUnresolved}
	cm := newTestChannelManager(t, "C-SOURCE", &moveRecordingDB{calls: &calls}, slackClient, &NoopChannelLocker{})

	alert, _, _ := newTestAlertFromData(t, types.Alert{
		SlackChannelID: "C-SOURCE",
		CorrelationID:  "corr-123",
		Header:         "header",
		Severity:       types.AlertError,
		Timestamp:      time.Now(),
	})
	alert.OriginalSlackChannelID = "C-SOURCE"
	issue := models.NewIssue(alert, &mockLogger{})

	err := cm.moveIssue(context.Background(), issue, "C-TARGET", models.MoveIssueReasonEscalation, "N/A", &mockLogger{})

	require.ErrorIs(t, err, slack.ErrPendingPostUnresolved)
	assert.Equal(t, []string{"db.FindOpenIssueByCorrelationID:C-TARGET", "slack.Delete"}, calls, "nothing is changed before the post is deleted, e.g. the move mapping")
	assert.Equal(t, "C-SOURCE", issue.LastAlert.SlackChannelID)
}

// postponingSlackClient is a Slack client where every delete is postponed for an unresolved pending post,
// and that records the issues passed to Update.
type postponingSlackClient struct {
	stubSlackClient

	updated []*models.Issue
}

func (p *postponingSlackClient) Delete(_ context.Context, _ *models.Issue, _ string, _ bool) error {
	return slack.ErrPendingPostUnresolved
}

func (p *postponingSlackClient) Update(_ context.Context, _ string, issues []*models.Issue) error {
	p.updated = append(p.updated, issues...)
	return nil
}

// updateRecordingSlackClient is a Slack client that records the issues passed to Update.
type updateRecordingSlackClient struct {
	stubSlackClient

	updated []*models.Issue
}

func (u *updateRecordingSlackClient) Update(_ context.Context, _ string, issues []*models.Issue) error {
	u.updated = append(u.updated, issues...)
	return nil
}

func TestChannelManager_ProcessActiveIssues_EscalationMoveFinalSaveError(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()

	body := existingIssueJSON(t, types.AlertError, now, func(issue *models.Issue) {
		issue.Created = now.Add(-time.Minute)
		issue.LastAlert.Escalation = []*types.Escalation{{DelaySeconds: 0, Severity: types.AlertPanic, MoveToChannel: "C-TARGET"}}
	})

	db := &insightsStubDB{
		openIssues:  map[string]json.RawMessage{"i1": body},
		saveIssueFn: func() error { return errors.New("db down") },
	}

	slackClient := &updateRecordingSlackClient{}
	cm := newTestChannelManager(t, insightsTestChannel, db, slackClient, &NoopChannelLocker{})

	_, err := cm.processActiveIssues(context.Background(), time.Second)

	require.NoError(t, err)
	assert.Empty(t, slackClient.updated, "the moved issue is not updated in the source channel")
}

func TestChannelManager_ProcessActiveIssues_EscalationMovePostponed(t *testing.T) {
	t.Parallel()

	now := time.Now().UTC()

	body := existingIssueJSON(t, types.AlertError, now, func(issue *models.Issue) {
		issue.SlackPostID = ""
		issue.SlackPostPendingSince = now
		issue.Created = now.Add(-time.Minute)
		issue.LastAlert.Escalation = []*types.Escalation{{DelaySeconds: 0, Severity: types.AlertPanic, MoveToChannel: "C-TARGET"}}
	})

	slackClient := &postponingSlackClient{}
	cm := newTestChannelManager(t, insightsTestChannel, &insightsStubDB{openIssues: map[string]json.RawMessage{"i1": body}}, slackClient, &NoopChannelLocker{})

	openIssues, err := cm.processActiveIssues(context.Background(), time.Second)

	require.NoError(t, err)
	assert.Equal(t, 1, openIssues, "the issue is still open in this channel")
	require.Len(t, slackClient.updated, 1, "the issue is updated in this channel, since it was not moved")
	assert.Equal(t, insightsTestChannel, slackClient.updated[0].LastAlert.SlackChannelID)
}
