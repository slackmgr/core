package postgres_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pashagolub/pgxmock/v4"
	"github.com/slackmgr/core/postgres"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	missingIndexSQL = "SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid WHERE i.inhparent = $1::regclass " +
		"AND NOT EXISTS (SELECT 1 FROM pg_inherits ii JOIN pg_index x ON x.indexrelid = ii.inhrelid WHERE ii.inhparent = $2::regclass AND x.indrelid = c.oid) " +
		"ORDER BY c.relname"
	stateSQL         = "SELECT covered_from, covered_to FROM ins_hourly_state WHERE id = 1"
	setStmtTimeout   = "SET LOCAL statement_timeout = '60s'"
	rollupDeleteSQL  = "DELETE FROM ins_hourly WHERE hour >= $1 AND hour < $2"
	rollupInsertSQL  = "INSERT INTO ins_hourly (hour, type, reason, channel_id, client, count) SELECT to_timestamp(floor(extract(epoch FROM occurred_at)::float8 / 3600) * 3600), type, reason, channel_id, client, COUNT(*) FROM ins WHERE occurred_at >= $1 AND occurred_at < $2 GROUP BY 1, 2, 3, 4, 5"
	rollupCoveredSQL = "UPDATE ins_hourly_state SET covered_to = GREATEST(covered_to, $1) WHERE id = 1"
)

// Relative to insightsTestNow (2026-03-10 15:00 UTC) with the 7 day retention of newInsightsClient.
var (
	rollupRetentionStart = time.Date(2026, 3, 3, 0, 0, 0, 0, time.UTC)
	rollupEnd            = time.Date(2026, 3, 10, 14, 0, 0, 0, time.UTC)
)

func expectLocked(mock pgxmock.PgxPoolIface) {
	expectLock(mock, true)
	mock.ExpectExec(setLockSQL).WillReturnResult(pgxmock.NewResult("SET", 0))
}

const issueIndexDef = "(type, occurred_at) INCLUDE (issue_id, channel_id, correlation_id, route_key, client, reason) " +
	"WHERE type IN ('issue.created', 'issue.resolved', 'issue.reopened', 'issue.archived', 'issue.escalated', 'issue.moved')"

func expectMissing(mock pgxmock.PgxPoolIface, parent string, names ...string) {
	expectLocked(mock)

	rows := pgxmock.NewRows([]string{"relname"})
	for _, n := range names {
		rows.AddRow(n)
	}

	mock.ExpectQuery(missingIndexSQL).WithArgs("ins", parent).WillReturnRows(rows)
	mock.ExpectCommit()
}

// expectMissingIndexes expects the listing of the partitions without the type index.
func expectMissingIndexes(mock pgxmock.PgxPoolIface, names ...string) {
	expectMissing(mock, "ins_type_time_idx", names...)
}

// expectMissingIssueIndexes expects the listing of the partitions without the issue index.
func expectMissingIssueIndexes(mock pgxmock.PgxPoolIface, names ...string) {
	expectMissing(mock, "ins_issue_events_idx", names...)
}

// expectNoMissingIndexes expects the listings of both partition indexes, with nothing to build.
func expectNoMissingIndexes(mock pgxmock.PgxPoolIface) {
	expectMissingIndexes(mock)
	expectMissingIssueIndexes(mock)
}

func expectBuildIndex(mock pgxmock.PgxPoolIface, partition string) {
	expectLocked(mock)
	mock.ExpectExec(setStmtTimeout).WillReturnResult(pgxmock.NewResult("SET", 0))
	mock.ExpectExec("CREATE INDEX IF NOT EXISTS " + partition + "_type_idx ON " + partition + " (type, occurred_at) INCLUDE (issue_id)").
		WillReturnResult(pgxmock.NewResult("CREATE INDEX", 0))
	mock.ExpectExec("ALTER INDEX ins_type_time_idx ATTACH PARTITION " + partition + "_type_idx").WillReturnResult(pgxmock.NewResult("ALTER INDEX", 0))
	mock.ExpectCommit()
}

func expectBuildIssueIndex(mock pgxmock.PgxPoolIface, partition string) {
	expectLocked(mock)
	mock.ExpectExec(setStmtTimeout).WillReturnResult(pgxmock.NewResult("SET", 0))
	mock.ExpectExec("CREATE INDEX IF NOT EXISTS " + partition + "_issue_idx ON " + partition + " " + issueIndexDef).
		WillReturnResult(pgxmock.NewResult("CREATE INDEX", 0))
	mock.ExpectExec("ALTER INDEX ins_issue_events_idx ATTACH PARTITION " + partition + "_issue_idx").WillReturnResult(pgxmock.NewResult("ALTER INDEX", 0))
	mock.ExpectCommit()
}

func expectState(mock pgxmock.PgxPoolIface, from, to time.Time) {
	expectLocked(mock)
	mock.ExpectQuery(stateSQL).WillReturnRows(pgxmock.NewRows([]string{"covered_from", "covered_to"}).AddRow(from, to))
	mock.ExpectCommit()
}

func expectChunk(mock pgxmock.PgxPoolIface, start, end time.Time) {
	expectLocked(mock)
	mock.ExpectExec(setStmtTimeout).WillReturnResult(pgxmock.NewResult("SET", 0))
	mock.ExpectExec(rollupDeleteSQL).WithArgs(start, end).WillReturnResult(pgxmock.NewResult("DELETE", 0))
	mock.ExpectExec(rollupInsertSQL).WithArgs(start, end).WillReturnResult(pgxmock.NewResult("INSERT", 0))
	mock.ExpectExec(rollupCoveredSQL).WithArgs(end).WillReturnResult(pgxmock.NewResult("UPDATE", 1))
	mock.ExpectCommit()
}

func TestRunInsightsRollup_NotConnected(t *testing.T) {
	t.Parallel()

	client := postgres.New(&types.NoopLogger{}, postgres.WithInsightsEnabled())
	require.ErrorContains(t, client.RunInsightsRollup(context.Background()), "not connected")
}

func TestRunInsightsRollup_PartitionIndexes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("builds the index on each partition without it", func(t *testing.T) {
		t.Parallel()

		client, mock := newInsightsClient(t)
		expectMissingIndexes(mock, "ins_p20260309", "not_ours", "ins_p20260310")
		expectBuildIndex(mock, "ins_p20260309")
		expectBuildIndex(mock, "ins_p20260310")
		expectMissingIssueIndexes(mock, "ins_p20260309")
		expectBuildIssueIndex(mock, "ins_p20260309")
		expectState(mock, rollupRetentionStart, rollupEnd)
		expectChunk(mock, rollupEnd.Add(-2*time.Hour), rollupEnd)

		require.NoError(t, client.RunInsightsRollup(ctx))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("a busy partition is skipped", func(t *testing.T) {
		t.Parallel()

		client, mock := newInsightsClient(t)
		expectMissingIndexes(mock, "ins_p20260310", "ins_p20260311")
		expectLocked(mock)
		mock.ExpectExec(setStmtTimeout).WillReturnResult(pgxmock.NewResult("SET", 0))
		mock.ExpectExec("CREATE INDEX IF NOT EXISTS ins_p20260310_type_idx ON ins_p20260310 (type, occurred_at) INCLUDE (issue_id)").
			WillReturnError(&pgconn.PgError{Code: "55P03", Message: "lock timeout"})
		mock.ExpectRollback()
		expectBuildIndex(mock, "ins_p20260311")
		expectMissingIssueIndexes(mock)
		expectState(mock, rollupRetentionStart, rollupEnd)
		expectChunk(mock, rollupEnd.Add(-2*time.Hour), rollupEnd)

		require.NoError(t, client.RunInsightsRollup(ctx))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("errors stop the index build, but not the rollup", func(t *testing.T) {
		t.Parallel()

		client, mock := newInsightsClient(t)
		expectMissingIndexes(mock, "ins_p20260310", "ins_p20260311")
		expectLocked(mock)
		mock.ExpectExec(setStmtTimeout).WillReturnResult(pgxmock.NewResult("SET", 0))
		mock.ExpectExec("CREATE INDEX IF NOT EXISTS ins_p20260310_type_idx ON ins_p20260310 (type, occurred_at) INCLUDE (issue_id)").
			WillReturnError(errors.New("disk full"))
		mock.ExpectRollback()
		expectState(mock, rollupRetentionStart, rollupEnd)
		expectChunk(mock, rollupEnd.Add(-2*time.Hour), rollupEnd)

		err := client.RunInsightsRollup(ctx)
		require.ErrorContains(t, err, "failed to build insights index ins_type_time_idx on ins_p20260310: disk full")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("listing errors", func(t *testing.T) {
		t.Parallel()

		client, mock := newInsightsClient(t)
		expectLocked(mock)
		mock.ExpectQuery(missingIndexSQL).WithArgs("ins", "ins_type_time_idx").WillReturnError(errors.New("no such index"))
		mock.ExpectRollback()
		expectState(mock, rollupRetentionStart, rollupEnd)
		expectChunk(mock, rollupEnd.Add(-2*time.Hour), rollupEnd)

		require.ErrorContains(t, client.RunInsightsRollup(ctx), "failed to list insights partitions without index ins_type_time_idx: no such index")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("another instance holds the lock", func(t *testing.T) {
		t.Parallel()

		client, mock := newInsightsClient(t)

		for range 3 { // two index listings and the rollup state
			expectLock(mock, false)
			mock.ExpectCommit()
		}

		require.NoError(t, client.RunInsightsRollup(ctx))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestRunInsightsRollup_HourlyCounts(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("first run starts at the retention and counts in chunks up to the settled hours", func(t *testing.T) {
		t.Parallel()

		client, mock := newInsightsClient(t)
		expectNoMissingIndexes(mock)
		expectLocked(mock)
		mock.ExpectQuery(stateSQL).WillReturnRows(pgxmock.NewRows([]string{"covered_from", "covered_to"}))
		mock.ExpectExec("INSERT INTO ins_hourly_state (id, covered_from, covered_to) VALUES (1, $1, $2)").
			WithArgs(rollupRetentionStart, rollupRetentionStart).WillReturnResult(pgxmock.NewResult("INSERT", 1))
		mock.ExpectCommit()

		chunks := 0

		for start := rollupRetentionStart; start.Before(rollupEnd); start = start.Add(6 * time.Hour) {
			expectChunk(mock, start, minTime(start.Add(6*time.Hour), rollupEnd))

			chunks++
		}

		require.Equal(t, 7*4+3, chunks)
		require.NoError(t, client.RunInsightsRollup(ctx))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("later runs count again the last two covered hours", func(t *testing.T) {
		t.Parallel()

		client, mock := newInsightsClient(t)
		expectNoMissingIndexes(mock)
		expectState(mock, rollupRetentionStart, rollupEnd.Add(-time.Hour))
		expectChunk(mock, rollupEnd.Add(-3*time.Hour), rollupEnd)

		require.NoError(t, client.RunInsightsRollup(ctx))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("counts before the retention are deleted", func(t *testing.T) {
		t.Parallel()

		client, mock := newInsightsClient(t)
		expectNoMissingIndexes(mock)
		expectLocked(mock)
		mock.ExpectQuery(stateSQL).WillReturnRows(pgxmock.NewRows([]string{"covered_from", "covered_to"}).AddRow(rollupRetentionStart.AddDate(0, 0, -2), rollupRetentionStart.AddDate(0, 0, -1)))
		mock.ExpectExec("DELETE FROM ins_hourly WHERE hour < $1").WithArgs(rollupRetentionStart).WillReturnResult(pgxmock.NewResult("DELETE", 10))
		mock.ExpectExec("UPDATE ins_hourly_state SET covered_from = $1, covered_to = $2 WHERE id = 1").
			WithArgs(rollupRetentionStart, rollupRetentionStart).WillReturnResult(pgxmock.NewResult("UPDATE", 1))
		mock.ExpectCommit()

		for start := rollupRetentionStart; start.Before(rollupEnd); start = start.Add(6 * time.Hour) {
			expectChunk(mock, start, minTime(start.Add(6*time.Hour), rollupEnd))
		}

		require.NoError(t, client.RunInsightsRollup(ctx))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("errors", func(t *testing.T) {
		t.Parallel()

		boom := errors.New("boom")

		tests := map[string]struct {
			expect  func(mock pgxmock.PgxPoolIface)
			wantErr string
		}{
			"read state": {func(mock pgxmock.PgxPoolIface) {
				expectLocked(mock)
				mock.ExpectQuery(stateSQL).WillReturnError(boom)
				mock.ExpectRollback()
			}, "failed to read insights rollup state: boom"},
			"initialise state": {func(mock pgxmock.PgxPoolIface) {
				expectLocked(mock)
				mock.ExpectQuery(stateSQL).WillReturnRows(pgxmock.NewRows([]string{"covered_from", "covered_to"}))
				mock.ExpectExec("INSERT INTO ins_hourly_state (id, covered_from, covered_to) VALUES (1, $1, $2)").WithArgs(pgxmock.AnyArg(), pgxmock.AnyArg()).WillReturnError(boom)
				mock.ExpectRollback()
			}, "failed to initialise insights rollup state: boom"},
			"delete expired": {func(mock pgxmock.PgxPoolIface) {
				expectLocked(mock)
				mock.ExpectQuery(stateSQL).WillReturnRows(pgxmock.NewRows([]string{"covered_from", "covered_to"}).AddRow(rollupRetentionStart.AddDate(0, 0, -1), rollupEnd))
				mock.ExpectExec("DELETE FROM ins_hourly WHERE hour < $1").WithArgs(rollupRetentionStart).WillReturnError(boom)
				mock.ExpectRollback()
			}, "failed to delete expired insights rollups: boom"},
			"update state": {func(mock pgxmock.PgxPoolIface) {
				expectLocked(mock)
				mock.ExpectQuery(stateSQL).WillReturnRows(pgxmock.NewRows([]string{"covered_from", "covered_to"}).AddRow(rollupRetentionStart.AddDate(0, 0, -1), rollupEnd))
				mock.ExpectExec("DELETE FROM ins_hourly WHERE hour < $1").WithArgs(rollupRetentionStart).WillReturnResult(pgxmock.NewResult("DELETE", 0))
				mock.ExpectExec("UPDATE ins_hourly_state SET covered_from = $1, covered_to = $2 WHERE id = 1").WithArgs(rollupRetentionStart, rollupEnd).WillReturnError(boom)
				mock.ExpectRollback()
			}, "failed to update insights rollup state: boom"},
			"commit state": {func(mock pgxmock.PgxPoolIface) {
				expectLocked(mock)
				mock.ExpectQuery(stateSQL).WillReturnRows(pgxmock.NewRows([]string{"covered_from", "covered_to"}).AddRow(rollupRetentionStart, rollupEnd))
				mock.ExpectCommit().WillReturnError(boom)
			}, "failed to commit insights rollup state: boom"},
			"count chunk": {func(mock pgxmock.PgxPoolIface) {
				expectState(mock, rollupRetentionStart, rollupEnd)
				expectLocked(mock)
				mock.ExpectExec(setStmtTimeout).WillReturnResult(pgxmock.NewResult("SET", 0))
				mock.ExpectExec(rollupDeleteSQL).WithArgs(rollupEnd.Add(-2*time.Hour), rollupEnd).WillReturnResult(pgxmock.NewResult("DELETE", 0))
				mock.ExpectExec(rollupInsertSQL).WithArgs(rollupEnd.Add(-2*time.Hour), rollupEnd).WillReturnError(boom)
				mock.ExpectRollback()
			}, "failed to roll up insights events from 2026-03-10T12:00:00Z to 2026-03-10T14:00:00Z: boom"},
			"commit chunk": {func(mock pgxmock.PgxPoolIface) {
				expectState(mock, rollupRetentionStart, rollupEnd)
				expectLocked(mock)
				mock.ExpectExec(setStmtTimeout).WillReturnResult(pgxmock.NewResult("SET", 0))
				mock.ExpectExec(rollupDeleteSQL).WithArgs(pgxmock.AnyArg(), pgxmock.AnyArg()).WillReturnResult(pgxmock.NewResult("DELETE", 0))
				mock.ExpectExec(rollupInsertSQL).WithArgs(pgxmock.AnyArg(), pgxmock.AnyArg()).WillReturnResult(pgxmock.NewResult("INSERT", 0))
				mock.ExpectExec(rollupCoveredSQL).WithArgs(pgxmock.AnyArg()).WillReturnResult(pgxmock.NewResult("UPDATE", 1))
				mock.ExpectCommit().WillReturnError(boom)
			}, "failed to commit insights rollup: boom"},
		}

		for name, tt := range tests {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				client, mock := newInsightsClient(t)
				expectNoMissingIndexes(mock)
				tt.expect(mock)

				require.ErrorContains(t, client.RunInsightsRollup(ctx), tt.wantErr)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("another instance holds the lock during counting", func(t *testing.T) {
		t.Parallel()

		client, mock := newInsightsClient(t)
		expectNoMissingIndexes(mock)
		expectState(mock, rollupRetentionStart, rollupEnd.Add(-12*time.Hour))
		expectLock(mock, false)
		mock.ExpectCommit()

		require.NoError(t, client.RunInsightsRollup(ctx))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestInit_InsightsRollupGoroutine(t *testing.T) {
	t.Parallel()

	main, err := pgxmock.NewPool()
	require.NoError(t, err)

	insights, err := pgxmock.NewPool(pgxmock.QueryMatcherOption(pgxmock.QueryMatcherEqual))
	require.NoError(t, err)

	client := postgres.New(&types.NoopLogger{},
		postgres.WithUser("testuser"), postgres.WithDatabase("testdb"),
		postgres.WithTTLCleanupDisabled(), postgres.WithInsightsEnabled(), postgres.WithInsightsEventsTable("ins"),
		postgres.WithInsightsRetention(7*24*time.Hour),
		postgres.SetNow(func() time.Time { return insightsTestNow }),
		postgres.SetRollupTiming(time.Millisecond, time.Hour),
	)
	client.SetPool(main)
	client.SetInsightsPool(insights)

	expectMigrations(main)
	expectCreatePartitionsAt(insights, "ins", insightsTestNow)
	insights.ExpectCommit()
	expectListPartitions(insights)
	insights.ExpectCommit()

	// The first rollup run, shortly after Init.
	expectNoMissingIndexes(insights)
	expectState(insights, rollupRetentionStart, rollupEnd)
	expectChunk(insights, rollupEnd.Add(-2*time.Hour), rollupEnd)

	// Expectations cannot be added while the goroutine uses the mock, so Close is expected up front.
	main.ExpectClose()
	insights.ExpectClose()

	require.NoError(t, client.Init(context.Background(), false))

	// The rollup run is done when only Close remains.
	assert.Eventually(t, func() bool {
		err := insights.ExpectationsWereMet()
		return err != nil && strings.Contains(err.Error(), "ExpectedClose")
	}, 2*time.Second, 5*time.Millisecond)

	require.NoError(t, client.Close(context.Background()))
	require.NoError(t, insights.ExpectationsWereMet())
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}

	return b
}
