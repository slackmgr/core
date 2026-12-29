package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	slackapi "github.com/slack-go/slack"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// archivedButtonsStubDB records saved issues, and fails SaveIssues with saveIssuesErr, if set.
type archivedButtonsStubDB struct {
	postClickStubDB

	saveIssuesErr error
}

func (d *archivedButtonsStubDB) SaveIssues(ctx context.Context, issues ...storage.Issue) error {
	if d.saveIssuesErr != nil {
		return d.saveIssuesErr
	}

	return d.postClickStubDB.SaveIssues(ctx, issues...)
}

// archivableIssueJSON returns the JSON of a resolved issue that is ready for archiving, with a Slack post and the given
// webhooks.
func archivableIssueJSON(t *testing.T, id string, webhooks ...*types.Webhook) json.RawMessage {
	t.Helper()

	now := time.Now().UTC()

	return existingIssueJSON(t, types.AlertResolved, now.Add(-2*time.Hour), func(issue *models.Issue) {
		issue.ID = id
		issue.CorrelationID = "corr-" + id
		issue.SlackPostID = "ts-" + id
		issue.SlackPostLastAction = models.ActionResolve
		issue.ArchiveTime = now.Add(-time.Minute)
		issue.LastAlert.Webhooks = webhooks
	})
}

func alwaysWebhook() *types.Webhook {
	return &types.Webhook{ID: "refresh", URL: "https://example.com", ButtonText: "Refresh", DisplayMode: types.WebhookDisplayModeAlways}
}

// sentCommands drains and decodes all commands sent so far.
func sentCommands(t *testing.T, queue *recordingCommandSender) []*models.Command {
	t.Helper()

	var cmds []*models.Command

	for {
		select {
		case sent := <-queue.sent:
			cmd := decodeCommand(t, sent.body)
			assert.Equal(t, cmd.SlackChannelID, sent.channelID)
			assert.Equal(t, cmd.DedupID(), sent.dedupID)
			require.NoError(t, sent.ctxErr)
			cmds = append(cmds, cmd)
		default:
			return cmds
		}
	}
}

func TestChannelManager_ProcessActiveIssues_SendsRemoveArchivedButtons(t *testing.T) {
	t.Parallel()

	t.Run("archived issues with visible webhook buttons get a command after they are saved", func(t *testing.T) {
		t.Parallel()

		db := &archivedButtonsStubDB{postClickStubDB: postClickStubDB{insightsStubDB: insightsStubDB{openIssues: map[string]json.RawMessage{
			"with-always":   archivableIssueJSON(t, "with-always", alwaysWebhook()),
			"with-open":     archivableIssueJSON(t, "with-open", &types.Webhook{ID: "restart", URL: "https://example.com", ButtonText: "Restart"}),
			"without-hooks": archivableIssueJSON(t, "without-hooks"),
		}}}}
		queue := &recordingCommandSender{sent: make(chan sentCommand, 10)}

		cm := newTestChannelManager(t, insightsTestChannel, db, &stubSlackClient{}, &NoopChannelLocker{})
		cm.commandQueue = queue

		_, err := cm.processActiveIssues(context.Background(), time.Second)
		require.NoError(t, err)

		saved := db.savedIssues()
		require.Len(t, saved, 3)

		for _, issue := range saved {
			assert.True(t, issue.Archived, issue.ID)
		}

		// Only the issue with a button shown on its resolved post. The open_issue button was hidden when resolved.
		cmds := sentCommands(t, queue)
		require.Len(t, cmds, 1)
		assert.Equal(t, models.CommandActionRemoveArchivedButtons, cmds[0].Action)
		assert.Equal(t, "ts-with-always", cmds[0].SlackPostID)
		assert.Equal(t, insightsTestChannel, cmds[0].SlackChannelID)
		assert.True(t, cmds[0].IncludeArchivedIssues)
		assert.Equal(t, 1, cmds[0].Attempt)
	})

	t.Run("no command when saving fails", func(t *testing.T) {
		t.Parallel()

		db := &archivedButtonsStubDB{
			postClickStubDB: postClickStubDB{insightsStubDB: insightsStubDB{openIssues: map[string]json.RawMessage{
				"a": archivableIssueJSON(t, "a", alwaysWebhook()),
			}}},
			saveIssuesErr: errors.New("db down"),
		}
		queue := &recordingCommandSender{sent: make(chan sentCommand, 10)}

		cm := newTestChannelManager(t, insightsTestChannel, db, &stubSlackClient{}, &NoopChannelLocker{})
		cm.commandQueue = queue

		_, err := cm.processActiveIssues(context.Background(), time.Second)
		require.Error(t, err)
		assert.Empty(t, sentCommands(t, queue))
	})

	t.Run("commands are limited per run", func(t *testing.T) {
		t.Parallel()

		openIssues := map[string]json.RawMessage{}

		for i := range maxArchivedButtonRemovalsPerRun + 5 {
			id := fmt.Sprintf("i%d", i)
			openIssues[id] = archivableIssueJSON(t, id, alwaysWebhook())
		}

		db := &archivedButtonsStubDB{postClickStubDB: postClickStubDB{insightsStubDB: insightsStubDB{openIssues: openIssues}}}
		queue := &recordingCommandSender{sent: make(chan sentCommand, 2*maxArchivedButtonRemovalsPerRun)}

		cm := newTestChannelManager(t, insightsTestChannel, db, &stubSlackClient{}, &NoopChannelLocker{})
		cm.commandQueue = queue

		_, err := cm.processActiveIssues(context.Background(), time.Second)
		require.NoError(t, err)

		assert.Len(t, db.savedIssues(), maxArchivedButtonRemovalsPerRun+5, "all issues are archived")
		assert.Len(t, sentCommands(t, queue), maxArchivedButtonRemovalsPerRun)
	})

	t.Run("queue failure never affects the archiving, and stops sending", func(t *testing.T) {
		t.Parallel()

		db := &archivedButtonsStubDB{postClickStubDB: postClickStubDB{insightsStubDB: insightsStubDB{openIssues: map[string]json.RawMessage{
			"a": archivableIssueJSON(t, "a", alwaysWebhook()),
			"b": archivableIssueJSON(t, "b", alwaysWebhook()),
		}}}}
		queue := &recordingCommandSender{sent: make(chan sentCommand, 10), err: errors.New("queue down")}

		cm := newTestChannelManager(t, insightsTestChannel, db, &stubSlackClient{}, &NoopChannelLocker{})
		cm.commandQueue = queue

		_, err := cm.processActiveIssues(context.Background(), time.Second)
		require.NoError(t, err)

		assert.Len(t, db.savedIssues(), 2)
		assert.Len(t, sentCommands(t, queue), 1, "sending stops at the first failure")
	})

	t.Run("nil queue", func(t *testing.T) {
		t.Parallel()

		db := &archivedButtonsStubDB{postClickStubDB: postClickStubDB{insightsStubDB: insightsStubDB{openIssues: map[string]json.RawMessage{
			"a": archivableIssueJSON(t, "a", alwaysWebhook()),
		}}}}

		cm := newTestChannelManager(t, insightsTestChannel, db, &stubSlackClient{}, &NoopChannelLocker{})
		cm.commandQueue = nil

		_, err := cm.processActiveIssues(context.Background(), time.Second)
		require.NoError(t, err)
		assert.Len(t, db.savedIssues(), 1)
	})
}

// archivedIssueJSON returns the JSON of an archived issue with an always shown webhook button.
func archivedIssueJSON(t *testing.T, archived bool) json.RawMessage {
	t.Helper()

	return existingIssueJSON(t, types.AlertResolved, time.Now().Add(-time.Hour), func(issue *models.Issue) {
		issue.ID = "issue-1"
		issue.SlackPostID = "1234.5678"
		issue.SlackPostLastAction = models.ActionResolve
		issue.Archived = archived
		issue.LastAlert.Webhooks = []*types.Webhook{alwaysWebhook()}
	})
}

func TestChannelManager_RemoveArchivedButtonsCommand(t *testing.T) {
	t.Parallel()

	rateLimited := fmt.Errorf("failed to call Slack API chat.update: rate limit error: %w", &slackapi.RateLimitedError{})
	timeout := &url.Error{Op: "Post", URL: "https://slack.com/api/chat.update", Err: context.DeadlineExceeded}

	tests := []struct {
		name        string
		archived    bool
		attempt     int
		slackErr    error
		wantRemoved bool
		wantRetry   int // Attempt of the command sent again, 0 if none
	}{
		{name: "success", archived: true, attempt: 1, wantRemoved: true},
		{name: "issue not archived", archived: false, attempt: 1},
		{name: "rate limit is retried", archived: true, attempt: 1, slackErr: rateLimited, wantRemoved: true, wantRetry: 2},
		{name: "timeout is retried", archived: true, attempt: 2, slackErr: timeout, wantRemoved: true, wantRetry: 3},
		{name: "deadline is retried", archived: true, attempt: 1, slackErr: context.DeadlineExceeded, wantRemoved: true, wantRetry: 2},
		{name: "last attempt is not retried", archived: true, attempt: maxArchivedButtonsAttempts, slackErr: rateLimited, wantRemoved: true},
		{name: "other error is not retried", archived: true, attempt: 1, slackErr: errors.New("invalid_blocks"), wantRemoved: true},
		{name: "missing attempt counts as the first", archived: true, attempt: 0, slackErr: rateLimited, wantRemoved: true, wantRetry: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			db := &archivedButtonsStubDB{postClickStubDB: postClickStubDB{insightsStubDB: insightsStubDB{postIssue: archivedIssueJSON(t, tt.archived)}}}
			slackClient := &stubSlackClient{removeArchivedButtonsErr: tt.slackErr}
			queue := &recordingCommandSender{sent: make(chan sentCommand, 10)}
			recorder, sink := newTestRecorder(t)
			metrics := newRecordingMetrics()

			cm := newTestChannelManager(t, insightsTestChannel, db, slackClient, &NoopChannelLocker{})
			cm.commandQueue = queue
			cm.insights = recorder
			cm.metrics = metrics

			issue := &models.Issue{SlackPostID: "1234.5678", LastAlert: &models.Alert{Alert: types.Alert{SlackChannelID: insightsTestChannel}}}
			cmd := models.NewRemoveArchivedButtonsCommand(issue, tt.attempt)

			require.NoError(t, cm.processCmd(t.Context(), cmd), "the command never fails")

			if tt.wantRemoved {
				assert.Equal(t, []string{"1234.5678"}, slackClient.removedArchivedButtonPosts())
				assert.True(t, slackClient.removeArchivedButtonsDeadline, "the Slack update has a deadline")
			} else {
				assert.Empty(t, slackClient.removedArchivedButtonPosts())
			}

			assert.Empty(t, db.savedIssues(), "the issue is never saved")

			cmds := sentCommands(t, queue)

			if tt.wantRetry > 0 {
				require.Len(t, cmds, 1)
				assert.Equal(t, models.CommandActionRemoveArchivedButtons, cmds[0].Action)
				assert.Equal(t, "1234.5678", cmds[0].SlackPostID)
				assert.True(t, cmds[0].IncludeArchivedIssues)
				assert.Equal(t, tt.wantRetry, cmds[0].Attempt)
			} else {
				assert.Empty(t, cmds)
			}

			flush(recorder)
			assert.Empty(t, sink.ofType(storage.InsightsEventCommandExecuted), "internal commands are not insights command events")
			assert.Empty(t, sink.ofType(storage.InsightsEventCommandFailed))
			assert.Empty(t, sink.ofType(storage.InsightsEventCommandSkipped))
		})
	}

	t.Run("retry is not sent without a queue", func(t *testing.T) {
		t.Parallel()

		db := &archivedButtonsStubDB{postClickStubDB: postClickStubDB{insightsStubDB: insightsStubDB{postIssue: archivedIssueJSON(t, true)}}}
		slackClient := &stubSlackClient{removeArchivedButtonsErr: rateLimited}

		cm := newTestChannelManager(t, insightsTestChannel, db, slackClient, &NoopChannelLocker{})
		cm.commandQueue = nil

		issue := &models.Issue{SlackPostID: "1234.5678", LastAlert: &models.Alert{Alert: types.Alert{SlackChannelID: insightsTestChannel}}}
		require.NoError(t, cm.processCmd(t.Context(), models.NewRemoveArchivedButtonsCommand(issue, 1)))
		assert.Len(t, slackClient.removedArchivedButtonPosts(), 1)
	})
}
