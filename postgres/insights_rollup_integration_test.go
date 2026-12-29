//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/slackmgr/core/postgres"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const integrationDSN = "postgres://postgres:qwerty@localhost:5432/slack_manager?sslmode=disable"

func adminPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	pool, err := pgxpool.New(context.Background(), integrationDSN)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	return pool
}

// TestInsightsRollupIntegration verifies that counts read with the hourly counts equal the counts read from the events.
func TestInsightsRollupIntegration(t *testing.T) {
	ctx := context.Background()
	admin := adminPool(t)

	resetRollups := func() {
		_, err := admin.Exec(ctx, "DELETE FROM "+integrationInsightsTable+"_hourly_state")
		require.NoError(t, err)
		_, err = admin.Exec(ctx, "DELETE FROM "+integrationInsightsTable+"_hourly")
		require.NoError(t, err)
	}

	// Other tests write events in the covered hours, which the hourly counts would miss.
	resetRollups()
	t.Cleanup(resetRollups)

	now := time.Now().UTC()
	hour := now.Truncate(time.Hour)
	c1, c2 := "C_ROLLUP_1", "C_ROLLUP_2"

	var events []storage.InsightsEvent

	// Events in the past five hours and the current hour, in two channels, with different types, reasons and clients.
	for h := -5; h <= 0; h++ {
		for i := range 3 {
			at := hour.Add(time.Duration(h)*time.Hour + time.Duration(i*13)*time.Minute)
			if at.After(now) {
				at = now.Add(-time.Second)
			}

			events = append(events,
				storage.InsightsEvent{Time: at, Type: storage.InsightsEventAlertQueued, ChannelID: c1, Client: "prometheus"},
				storage.InsightsEvent{Time: at, Type: storage.InsightsEventIssueCreated, ChannelID: c2, Client: "grafana", IssueID: fmt.Sprintf("i%d", i)},
				storage.InsightsEvent{Time: at, Type: storage.InsightsEventAlertRejected, Reason: "rate_limited", ChannelID: c1},
			)
		}
	}

	require.NoError(t, client.InsightsSink().WriteInsightsEvents(ctx, events))

	channels := []string{c1, c2}
	from, to := hour.Add(-5*time.Hour-17*time.Minute), now.Add(time.Minute)

	queries := map[string]*storage.InsightsCountQuery{
		"total": {InsightsFilter: storage.InsightsFilter{From: from, To: to, ChannelIDs: channels}},
		"by type and reason": {
			InsightsFilter:   storage.InsightsFilter{From: from, To: to, ChannelIDs: channels},
			InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionType, storage.InsightsDimensionReason}},
		},
		"by 2 hour bucket and type": {
			InsightsFilter:   storage.InsightsFilter{From: from, To: to, ChannelIDs: channels},
			InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionBucket, storage.InsightsDimensionType}, Bucket: 2 * time.Hour},
		},
		"top channel of one type": {
			InsightsFilter:   storage.InsightsFilter{From: from, To: to, ChannelIDs: channels, Types: []storage.InsightsEventType{storage.InsightsEventAlertRejected}, Reasons: []string{"rate_limited"}},
			InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionChannel}, Limit: 1},
			OrderByCountDesc: true,
		},
		"by client within hours": {
			InsightsFilter:   storage.InsightsFilter{From: hour.Add(-4*time.Hour + 5*time.Minute), To: hour.Add(-time.Hour - 5*time.Minute), ChannelIDs: channels, Clients: []string{"prometheus", "grafana"}},
			InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionClient}},
		},
	}

	count := func(q *storage.InsightsCountQuery) []*storage.InsightsCountRow {
		t.Helper()

		// A new reader, so that the covered range is not cached.
		rows, err := newIntegrationInsightsReader(t).CountInsightsEvents(ctx, q)
		require.NoError(t, err)

		return rows
	}

	raw := map[string][]*storage.InsightsCountRow{}
	for name, q := range queries {
		raw[name] = count(q)
	}

	require.Equal(t, int64(len(events)), raw["total"][0].Count)

	require.NoError(t, client.RunInsightsRollup(ctx))

	var coveredTo time.Time
	require.NoError(t, admin.QueryRow(ctx, "SELECT covered_to FROM "+integrationInsightsTable+"_hourly_state").Scan(&coveredTo))
	require.True(t, coveredTo.After(hour.Add(-2*time.Hour)), "the hourly counts cover the past hours")

	var hourly int
	require.NoError(t, admin.QueryRow(ctx, "SELECT COALESCE(SUM(count), 0) FROM "+integrationInsightsTable+"_hourly WHERE channel_id = ANY($1)", channels).Scan(&hourly))
	require.Positive(t, hourly)

	for name, q := range queries {
		assert.Equal(t, raw[name], count(q), name)
	}

	// A late event in a covered hour is counted by the next run.
	late := storage.InsightsEvent{Time: coveredTo.Add(-90 * time.Minute), Type: storage.InsightsEventAlertQueued, ChannelID: c1, Client: "prometheus"}
	require.NoError(t, client.InsightsSink().WriteInsightsEvents(ctx, []storage.InsightsEvent{late}))
	require.NoError(t, client.RunInsightsRollup(ctx))

	assert.Equal(t, int64(len(events)+1), count(queries["total"])[0].Count)
}

// TestInsightsTypeIndexMigrationIntegration verifies migrations 6 and 7 on a version 5 events table with existing
// partitions: the type and issue indexes are built on them by the rollup run, and roles that can read the events can
// read the hourly counts.
func TestInsightsTypeIndexMigrationIntegration(t *testing.T) {
	ctx := context.Background()
	admin := adminPool(t)

	table := "__insights_upgrade6_integration_test"
	role := "__insights_upgrade6_reader"
	opts := []postgres.Option{postgres.WithInsightsEventsTable(table)}

	drop := func() {
		_, _ = admin.Exec(ctx, "DROP TABLE IF EXISTS "+table+", "+table+"_hourly, "+table+"_hourly_state CASCADE")
		_, _ = admin.Exec(ctx, "DROP OWNED BY "+role)
		_, _ = admin.Exec(ctx, "DROP ROLE IF EXISTS "+role)
	}

	drop()
	t.Cleanup(drop)

	for _, version := range []int{4, 5} {
		for _, stmt := range postgres.ExportMigrationStatements(version, opts...) {
			_, err := admin.Exec(ctx, stmt)
			require.NoError(t, err)
		}
	}

	today := time.Now().UTC().Truncate(24 * time.Hour)

	for _, day := range []time.Time{today.AddDate(0, 0, -1), today} {
		_, err := admin.Exec(ctx, fmt.Sprintf("CREATE TABLE %s_p%s PARTITION OF %s FOR VALUES FROM ('%s 00:00:00+00') TO ('%s 00:00:00+00')",
			table, day.Format("20060102"), table, day.Format("2006-01-02"), day.AddDate(0, 0, 1).Format("2006-01-02")))
		require.NoError(t, err)
	}

	// Events in yesterday's partition (complete hours at any time of day).
	yesterday := today.AddDate(0, 0, -1).Format("2006-01-02")
	_, err := admin.Exec(ctx, fmt.Sprintf("INSERT INTO %s (version, occurred_at, type) VALUES (1, '%s 00:30:00+00', 'alert.queued'), (1, '%s 12:30:00+00', 'issue.created')", table, yesterday, yesterday))
	require.NoError(t, err)

	_, err = admin.Exec(ctx, "CREATE ROLE "+role)
	require.NoError(t, err)
	_, err = admin.Exec(ctx, "GRANT SELECT ON "+table+" TO "+role)
	require.NoError(t, err)

	// Migrations 6 and 7, twice to verify that they are idempotent.
	for range 2 {
		for _, version := range []int{6, 7} {
			for _, stmt := range postgres.ExportMigrationStatements(version, opts...) {
				_, err = admin.Exec(ctx, stmt)
				require.NoError(t, err)
			}
		}
	}

	for _, rel := range []string{table + "_hourly", table + "_hourly_state"} {
		var ok bool
		require.NoError(t, admin.QueryRow(ctx, "SELECT has_table_privilege($1, $2, 'SELECT')", role, rel).Scan(&ok))
		assert.True(t, ok, "the reader role can read %s", rel)
	}

	parents := []string{table + "_type_time_idx", table + "_issue_events_idx"}

	valid := func() bool {
		all := true

		for _, parent := range parents {
			var v bool
			require.NoError(t, admin.QueryRow(ctx, "SELECT indisvalid FROM pg_index WHERE indexrelid = $1::regclass", parent).Scan(&v))
			all = all && v
		}

		return all
	}

	assert.False(t, valid(), "the parent indexes are invalid until they are built on all partitions")

	// A partition created after the migration gets the index right away.
	tomorrow := today.AddDate(0, 0, 1)
	_, err = admin.Exec(ctx, fmt.Sprintf("CREATE TABLE %s_p%s PARTITION OF %s FOR VALUES FROM ('%s 00:00:00+00') TO ('%s 00:00:00+00')",
		table, tomorrow.Format("20060102"), table, tomorrow.Format("2006-01-02"), tomorrow.AddDate(0, 0, 1).Format("2006-01-02")))
	require.NoError(t, err)

	upgraded := postgres.New(&types.NoopLogger{}, append(integrationOptions(), postgres.WithInsightsEnabled(), postgres.WithInsightsEventsTable(table), postgres.WithTTLCleanupDisabled())...)
	require.NoError(t, upgraded.Connect(ctx))
	t.Cleanup(func() { _ = upgraded.Close(ctx) })

	require.NoError(t, upgraded.RunInsightsRollup(ctx))
	assert.True(t, valid(), "the parent indexes are valid once built on all partitions")

	for _, parent := range parents {
		var indexed int
		require.NoError(t, admin.QueryRow(ctx, "SELECT COUNT(*) FROM pg_inherits WHERE inhparent = $1::regclass", parent).Scan(&indexed))
		assert.Equal(t, 3, indexed, parent)
	}

	// The rollup run counted the existing events.
	var counted int
	require.NoError(t, admin.QueryRow(ctx, "SELECT COALESCE(SUM(count), 0) FROM "+table+"_hourly").Scan(&counted))
	assert.Equal(t, 2, counted)

	// A second run finds nothing to build.
	require.NoError(t, upgraded.RunInsightsRollup(ctx))
}

// TestInsightsPlanCacheModeIntegration verifies that the insights pools always plan with the parameter values, so
// that the partial issue index is used for queries with a bound event type.
func TestInsightsPlanCacheModeIntegration(t *testing.T) {
	ctx := context.Background()

	var mode string
	require.NoError(t, newIntegrationInsightsReader(t).QueryRowOnReaderPool(ctx, "SHOW plan_cache_mode", &mode))
	assert.Equal(t, "force_custom_plan", mode)
}
