//go:build integration

package manager

import (
	"context"
	"testing"
	"time"

	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/core/postgres"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// postIDSlackClient is a stubSlackClient that gives the issues the post ID returned by postID.
type postIDSlackClient struct {
	stubSlackClient

	postID func(issue *models.Issue) string
}

func (s *postIDSlackClient) UpdateSingleIssue(_ context.Context, issue *models.Issue, _ string) error {
	issue.SlackPostID = s.postID(issue)

	return nil
}

// newPostgresDB returns a client for the local database in docker-compose.yml, with empty tables that are only used by
// this package and are dropped when the test ends.
func newPostgresDB(t *testing.T) *postgres.Client {
	t.Helper()

	db := postgres.New(
		&types.NoopLogger{},
		postgres.WithHost("localhost"),
		postgres.WithPort(5432),
		postgres.WithUser("postgres"),
		postgres.WithPassword("qwerty"),
		postgres.WithDatabase("slack_manager"),
		postgres.WithSSLMode(postgres.SSLModeDisable),
		postgres.WithIssuesTable("__manager_issues_integration_test"),
		postgres.WithAlertsTable("__manager_alerts_integration_test"),
		postgres.WithMoveMappingsTable("__manager_move_mappings_integration_test"),
		postgres.WithChannelProcessingStateTable("__manager_channel_state_integration_test"),
		postgres.WithSchemaMigrationsTable("__manager_migrations_integration_test"),
		postgres.WithInsightsEventsTable("__manager_insights_integration_test"),
		postgres.WithTTLCleanupDisabled(),
	)

	require.NoError(t, db.Connect(t.Context()))
	require.NoError(t, db.DropAllData(t.Context()))
	require.NoError(t, db.Init(t.Context(), false))

	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())

		assert.NoError(t, db.DropAllData(ctx))
		assert.NoError(t, db.Close(ctx))
	})

	return db
}

func postgresTestAlert(correlationID string, severity types.AlertSeverity) types.Alert {
	data := validInsightsAlert(severity, time.Now().UTC())
	data.CorrelationID = correlationID

	return data
}

// The subtests share the database tables, and cannot run in parallel.
func TestChannelManager_Postgres(t *testing.T) { //nolint:paralleltest,tparallel
	db := newPostgresDB(t)

	process := func(t *testing.T, cm *channelManager, data types.Alert) {
		t.Helper()

		alert, _, _ := newTestAlertFromData(t, data)
		alert.OriginalSlackChannelID = data.SlackChannelID // set by the coordinator

		require.NoError(t, cm.processAlert(t.Context(), alert))
	}

	t.Run("several issues in a channel that does not accept posts", func(t *testing.T) {
		client := &postIDSlackClient{postID: func(*models.Issue) string { return models.PostIDInvalidChannel }}
		cm := newTestChannelManager(t, insightsTestChannel, db, client, &NoopChannelLocker{})

		process(t, cm, postgresTestAlert("unavailable-1", types.AlertError))
		process(t, cm, postgresTestAlert("unavailable-2", types.AlertError))

		// Saves all the issues in one batch.
		openIssues, err := cm.processActiveIssues(t.Context(), 0)
		require.NoError(t, err)
		assert.Equal(t, 2, openIssues)

		saved, err := db.LoadOpenIssuesInChannel(t.Context(), insightsTestChannel)
		require.NoError(t, err)
		assert.Len(t, saved, 2)

		_, body, err := db.FindIssueBySlackPostID(t.Context(), insightsTestChannel, models.PostIDInvalidChannel)
		require.NoError(t, err)
		assert.Nil(t, body, "the placeholder is not a post ID")
	})

	t.Run("alerts with the same correlation ID are grouped", func(t *testing.T) {
		const channel = "C888888"

		client := &postIDSlackClient{postID: func(*models.Issue) string { return "1234.5678" }}
		cm := newTestChannelManager(t, channel, db, client, &NoopChannelLocker{})

		first := postgresTestAlert("grouped", types.AlertWarning)
		first.SlackChannelID = channel
		process(t, cm, first)

		second := postgresTestAlert("grouped", types.AlertError)
		second.SlackChannelID = channel
		process(t, cm, second)

		issue, err := cm.findIssueBySlackPost(t.Context(), "1234.5678", false)
		require.NoError(t, err)
		require.NotNil(t, issue)
		assert.Equal(t, 2, issue.AlertCount)
		assert.Equal(t, types.AlertError, issue.LastAlert.Severity)

		channels, err := db.FindActiveChannels(t.Context())
		require.NoError(t, err)
		assert.Contains(t, channels, channel)
	})
}
