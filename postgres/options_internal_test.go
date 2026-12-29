package postgres

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateTableName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "valid simple name", input: "users", wantErr: false},
		{name: "valid with underscore", input: "user_accounts", wantErr: false},
		{name: "valid starting with underscore", input: "_private", wantErr: false},
		{name: "valid with numbers", input: "table123", wantErr: false},
		{name: "valid mixed", input: "_my_table_v2", wantErr: false},
		{name: "valid uppercase", input: "MyTable", wantErr: false},
		{name: "invalid with hyphen", input: "my-table", wantErr: true},
		{name: "invalid with space", input: "my table", wantErr: true},
		{name: "invalid starting with number", input: "123table", wantErr: true},
		{name: "invalid with semicolon", input: "table;drop", wantErr: true},
		{name: "invalid with quotes", input: "table\"name", wantErr: true},
		{name: "invalid with dot", input: "schema.table", wantErr: true},
		{name: "invalid empty", input: "", wantErr: true},
		{name: "invalid SQL injection attempt", input: "table; DROP TABLE users;--", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := validateTableName(tt.input)

			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "contains invalid characters")
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestMigrations(t *testing.T) {
	t.Parallel()

	t.Run("versions are strictly ascending", func(t *testing.T) {
		t.Parallel()

		o := newOptions()
		migrations := o.migrations()

		require.NotEmpty(t, migrations)

		for i := 1; i < len(migrations); i++ {
			assert.Greater(t, migrations[i].version, migrations[i-1].version,
				"migration at index %d has version %d which is not greater than previous version %d",
				i, migrations[i].version, migrations[i-1].version)
		}
	})

	t.Run("each migration has at least one statement", func(t *testing.T) {
		t.Parallel()

		o := newOptions()

		for _, m := range o.migrations() {
			assert.NotEmpty(t, m.stmts, "migration version %d has no statements", m.version)
		}
	})

	t.Run("all versions are positive", func(t *testing.T) {
		t.Parallel()

		o := newOptions()

		for _, m := range o.migrations() {
			assert.Positive(t, m.version, "migration version must be positive, got %d", m.version)
		}
	})

	t.Run("migration 1 contains all four table names", func(t *testing.T) {
		t.Parallel()

		o := newOptions()
		migrations := o.migrations()

		require.NotEmpty(t, migrations)
		require.Equal(t, 1, migrations[0].version)

		var sb strings.Builder
		for _, stmt := range migrations[0].stmts {
			sb.WriteString(stmt)
		}
		combined := sb.String()

		assert.Contains(t, combined, o.issuesTable)
		assert.Contains(t, combined, o.alertsTable)
		assert.Contains(t, combined, o.moveMappingsTable)
		assert.Contains(t, combined, o.channelProcessingStateTable)
	})

	t.Run("custom table names are reflected in migration SQL", func(t *testing.T) {
		t.Parallel()

		o := &options{
			issuesTable:                 "custom_issues",
			alertsTable:                 "custom_alerts",
			moveMappingsTable:           "custom_move",
			channelProcessingStateTable: "custom_state",
		}

		migrations := o.migrations()
		require.NotEmpty(t, migrations)

		var sb strings.Builder
		for _, stmt := range migrations[0].stmts {
			sb.WriteString(stmt)
		}
		combined := sb.String()

		assert.Contains(t, combined, "custom_issues")
		assert.Contains(t, combined, "custom_alerts")
		assert.Contains(t, combined, "custom_move")
		assert.Contains(t, combined, "custom_state")
	})

	t.Run("migration 1 has 10 statements", func(t *testing.T) {
		t.Parallel()

		o := newOptions()
		migrations := o.migrations()

		require.NotEmpty(t, migrations)
		assert.Len(t, migrations[0].stmts, 10)
	})

	t.Run("migration 3 adds full channel processing state columns", func(t *testing.T) {
		t.Parallel()

		o := newOptions()
		migrations := o.migrations()

		require.GreaterOrEqual(t, len(migrations), 3)
		assert.Equal(t, 3, migrations[2].version)

		combined := strings.Join(migrations[2].stmts, "\n")
		assert.Contains(t, combined, "channel_processing_state ADD COLUMN IF NOT EXISTS last_channel_activity")
		assert.Contains(t, combined, "channel_processing_state ADD COLUMN IF NOT EXISTS open_issues")
	})
}

func TestMigration8_DropRedundantIndexes(t *testing.T) {
	t.Parallel()

	o := newOptions()
	o.issuesTable = "my_issues"
	o.moveMappingsTable = "my_mappings"

	migrations := o.migrations()
	require.GreaterOrEqual(t, len(migrations), 8)
	require.Equal(t, 8, migrations[7].version)
	assert.Equal(t, []string{
		"DROP INDEX IF EXISTS my_issues_channel_correlation_idx;",
		"DROP INDEX IF EXISTS my_issues_channel_slack_post_idx;",
		"DROP INDEX IF EXISTS my_issues_is_open_idx;",
		"DROP INDEX IF EXISTS my_mappings_channel_correlation_idx;",
	}, migrations[7].stmts)
}

func TestMigration4_InsightsEvents(t *testing.T) {
	t.Parallel()

	o := newOptions()
	o.insightsEventsTable = "my_events"

	migrations := o.migrations()
	require.GreaterOrEqual(t, len(migrations), 4)
	require.Equal(t, 4, migrations[3].version)
	require.Len(t, migrations[3].stmts, 4)

	create := migrations[3].stmts[0]
	assert.Contains(t, create, "CREATE TABLE IF NOT EXISTS my_events (id BIGINT GENERATED ALWAYS AS IDENTITY, version SMALLINT NOT NULL, occurred_at TIMESTAMPTZ NOT NULL")
	assert.Contains(t, create, "attrs JSONB NULL) PARTITION BY RANGE (occurred_at);")

	assert.Equal(t, "CREATE INDEX IF NOT EXISTS my_events_time_brin ON my_events USING BRIN (occurred_at);", migrations[3].stmts[1])
	assert.Equal(t, "CREATE INDEX IF NOT EXISTS my_events_chan_type_time_idx ON my_events (channel_id, type, occurred_at);", migrations[3].stmts[2])
	assert.Equal(t, "CREATE INDEX IF NOT EXISTS my_events_issue_time_idx ON my_events (issue_id, occurred_at) WHERE issue_id <> '';", migrations[3].stmts[3])
}

func TestMigration5_InsightsClient(t *testing.T) {
	t.Parallel()

	o := newOptions()
	o.insightsEventsTable = "my_events"

	migrations := o.migrations()
	require.GreaterOrEqual(t, len(migrations), 5)
	require.Equal(t, 5, migrations[4].version)
	assert.Equal(t, []string{
		"ALTER TABLE my_events ADD COLUMN IF NOT EXISTS client TEXT NOT NULL DEFAULT '';",
		"CREATE INDEX IF NOT EXISTS my_events_client_time_idx ON my_events (client, occurred_at);",
	}, migrations[4].stmts)
}

func TestMigration6_InsightsTypeIndexAndRollups(t *testing.T) {
	t.Parallel()

	o := newOptions()
	o.insightsEventsTable = "my_events"

	migrations := o.migrations()
	require.GreaterOrEqual(t, len(migrations), 6)
	require.Equal(t, 6, migrations[5].version)

	stmts := migrations[5].stmts
	require.Len(t, stmts, 7)
	assert.Equal(t, "CREATE INDEX IF NOT EXISTS my_events_type_time_idx ON ONLY my_events (type, occurred_at) INCLUDE (issue_id);", stmts[0])
	assert.Equal(t, "CREATE TABLE IF NOT EXISTS my_events_hourly (hour TIMESTAMPTZ NOT NULL, type TEXT NOT NULL, reason TEXT NOT NULL, channel_id TEXT NOT NULL, client TEXT NOT NULL, count BIGINT NOT NULL);", stmts[1])
	assert.Equal(t, "CREATE INDEX IF NOT EXISTS my_events_hourly_type_idx ON my_events_hourly (type, hour);", stmts[2])
	assert.Equal(t, "CREATE INDEX IF NOT EXISTS my_events_hourly_chan_idx ON my_events_hourly (channel_id, type, hour);", stmts[3])
	assert.Equal(t, "CREATE INDEX IF NOT EXISTS my_events_hourly_hour_idx ON my_events_hourly (hour);", stmts[4])
	assert.Equal(t, "CREATE TABLE IF NOT EXISTS my_events_hourly_state (id SMALLINT PRIMARY KEY CHECK (id = 1), covered_from TIMESTAMPTZ NOT NULL, covered_to TIMESTAMPTZ NOT NULL);", stmts[5])
	assert.Contains(t, stmts[6], "WHERE c.oid = 'my_events'::regclass AND a.privilege_type = 'SELECT'")
	assert.Contains(t, stmts[6], "GRANT SELECT ON my_events_hourly, my_events_hourly_state TO %s")

	// Every name derived from the longest allowed table name fits in PostgreSQL's identifier limit.
	o.insightsEventsTable = strings.Repeat("t", maxInsightsTableNameLen)
	partition := o.insightsPartitionName(time.Now())

	for _, name := range []string{
		o.insightsIssueIndex(), partition + "_issue_idx",
		o.insightsTypeIndex(), o.insightsHourlyStateTable(), o.insightsHourlyTable() + "_type_idx", o.insightsHourlyTable() + "_chan_idx", partition + "_type_idx",
	} {
		assert.LessOrEqual(t, len(name), 63, name)
	}
}

func TestMigration7_InsightsIssueIndex(t *testing.T) {
	t.Parallel()

	o := newOptions()
	o.insightsEventsTable = "my_events"

	migrations := o.migrations()
	require.GreaterOrEqual(t, len(migrations), 7)
	require.Equal(t, 7, migrations[6].version)
	assert.Equal(t, []string{
		"CREATE INDEX IF NOT EXISTS my_events_issue_events_idx ON ONLY my_events (type, occurred_at) INCLUDE (issue_id, channel_id, correlation_id, route_key, client, reason) " +
			"WHERE type IN ('issue.created', 'issue.resolved', 'issue.reopened', 'issue.archived', 'issue.escalated', 'issue.moved');",
	}, migrations[6].stmts)

	// Each partition index is built with the definition of its parent index.
	indexes := o.insightsPartitionIndexes()
	require.Len(t, indexes, 2)
	assert.Equal(t, insightsPartitionIndex{parent: "my_events_type_time_idx", suffix: "type_idx", definition: "(type, occurred_at) INCLUDE (issue_id)"}, indexes[0])
	assert.Equal(t, "my_events_issue_events_idx", indexes[1].parent)
	assert.Contains(t, migrations[6].stmts[0], indexes[1].definition)
	assert.Contains(t, migrations[5].stmts[0], indexes[0].definition)
}

func TestMigrations_VersionsAreSequential(t *testing.T) {
	t.Parallel()

	for i, m := range newOptions().migrations() {
		assert.Equal(t, i+1, m.version)
	}
}

func TestInsightsDefaults(t *testing.T) {
	t.Parallel()

	o := newOptions()

	assert.False(t, o.insightsEnabled)
	assert.Equal(t, "insights_events", o.insightsEventsTable)
	assert.Equal(t, 30*24*time.Hour, o.insightsRetention)
	assert.Equal(t, int32(2), o.insightsPoolMaxConnections)
	assert.Equal(t, 5*time.Second, o.insightsStatementTimeout)
	assert.Equal(t, 15*time.Second, o.insightsReadStatementTimeout)
	assert.Equal(t, time.Minute, o.insightsRollupFirstDelay)
	assert.Equal(t, 5*time.Minute, o.insightsRollupInterval)
	assert.WithinDuration(t, time.Now(), o.now(), time.Minute)
}

func TestMarshalInsightsAttrs(t *testing.T) {
	t.Parallel()

	t.Run("empty attributes are NULL", func(t *testing.T) {
		t.Parallel()

		attrs, err := marshalInsightsAttrs(&storage.InsightsEvent{Type: storage.InsightsEventAlertQueued, ChannelID: "C1", Reason: "r", Severity: types.AlertError, ActorID: "U"})
		require.NoError(t, err)
		assert.Nil(t, attrs)
	})

	for name, e := range map[string]storage.InsightsEvent{
		"prevSeverity": {PrevSeverity: types.AlertInfo},
		"alertType":    {AlertType: "x"},
		"host":         {Host: "x"},
		"author":       {Author: "x"},
		"actorName":    {ActorName: "x"},
		"count":        {Count: 1},
		"detail":       {Detail: "x"},
		"values":       {Values: map[string]float64{"a": 1}},
	} {
		t.Run("only "+name, func(t *testing.T) {
			t.Parallel()

			attrs, err := marshalInsightsAttrs(&e)
			require.NoError(t, err)

			var m map[string]any
			require.NoError(t, json.Unmarshal(attrs, &m))
			assert.Len(t, m, 1)
			assert.Contains(t, m, name)
		})
	}

	t.Run("empty values map is NULL", func(t *testing.T) {
		t.Parallel()

		attrs, err := marshalInsightsAttrs(&storage.InsightsEvent{Values: map[string]float64{}})
		require.NoError(t, err)
		assert.Nil(t, attrs)
	})
}

func TestInsightsPartitionHelpers(t *testing.T) {
	t.Parallel()

	o := newOptions()
	o.insightsEventsTable = "Ev"

	assert.Equal(t, "Ev_p20260102", o.insightsPartitionName(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)))
	assert.Equal(t, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), utcDay(time.Date(2026, 1, 2, 23, 59, 0, 0, time.UTC)))
	assert.Equal(t, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), utcDay(time.Date(2026, 1, 3, 1, 0, 0, 0, time.FixedZone("x", 7200))))

	re := insightsPartitionRegex("Ev")
	assert.NotNil(t, re.FindStringSubmatch("ev_p20260102"))
	assert.Nil(t, re.FindStringSubmatch("evxp20260102"))
	assert.Nil(t, re.FindStringSubmatch("ev_p20260102_x"))
}

func TestInsightsSQLWhitelists(t *testing.T) {
	t.Parallel()

	assert.Empty(t, dimensionExpr("bogus", ""))
	assert.Empty(t, aggregateExpr("bogus", "v"))

	var args sqlArgs

	_, err := groupBy([]storage.InsightsDimension{"bogus"}, 0, &args)
	require.ErrorContains(t, err, "invalid dimension")
}
