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

func integrationOptions() []postgres.Option {
	return []postgres.Option{
		postgres.WithHost("localhost"),
		postgres.WithPort(5432),
		postgres.WithUser("postgres"),
		postgres.WithPassword("qwerty"),
		postgres.WithDatabase("slack_manager"),
		postgres.WithSSLMode(postgres.SSLModeDisable),
		postgres.WithIssuesTable("__issues_integration_test"),
		postgres.WithSchemaMigrationsTable("__schema_migrations_integration_test"),
		postgres.WithInsightsEventsTable(integrationInsightsTable),
	}
}

func newIntegrationInsightsReader(t *testing.T) *postgres.InsightsReader {
	t.Helper()

	reader := postgres.NewInsightsReader(&types.NoopLogger{}, integrationOptions()...)
	require.NoError(t, reader.Connect(context.Background()))
	t.Cleanup(reader.Close)

	return reader
}

func TestInsightsIntegration(t *testing.T) {
	require.NotNil(t, client.InsightsSink())
	require.NotNil(t, client.InsightsReader())

	runInsightsTests(t, client.InsightsReader())
}

func TestInsightsStandaloneReaderIntegration(t *testing.T) {
	reader := newIntegrationInsightsReader(t)

	require.NoError(t, reader.CheckSchema(context.Background()))

	runInsightsTests(t, reader)
}

func TestInsightsReaderIsReadOnlyIntegration(t *testing.T) {
	reader := newIntegrationInsightsReader(t)

	err := reader.ExecOnReaderPool(context.Background(), "DELETE FROM "+integrationInsightsTable)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read-only transaction")
}

func TestInsightsCheckSchemaTooOldIntegration(t *testing.T) {
	opts := append(integrationOptions(), postgres.WithSchemaMigrationsTable("__no_such_migrations_table"))
	reader := postgres.NewInsightsReader(&types.NoopLogger{}, opts...)
	require.NoError(t, reader.Connect(context.Background()))
	t.Cleanup(reader.Close)

	require.Error(t, reader.CheckSchema(context.Background()))
}

func partitionNames(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()

	rows, err := pool.Query(context.Background(),
		"SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid WHERE i.inhparent = $1::regclass ORDER BY 1", integrationInsightsTable)
	require.NoError(t, err)
	defer rows.Close()

	var names []string

	for rows.Next() {
		var n string
		require.NoError(t, rows.Scan(&n))
		names = append(names, n)
	}

	require.NoError(t, rows.Err())

	return names
}

func TestInsightsPartitionMaintenanceIntegration(t *testing.T) {
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, "postgres://postgres:qwerty@localhost:5432/slack_manager?sslmode=disable")
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	oldPartition := integrationInsightsTable + "_p20200101"
	_, err = pool.Exec(ctx, fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('2020-01-01 00:00:00+00') TO ('2020-01-02 00:00:00+00')", oldPartition, integrationInsightsTable))
	require.NoError(t, err)

	// Unrelated child tables must be left alone.
	foreign := integrationInsightsTable + "_pfoo"
	_, err = pool.Exec(ctx, fmt.Sprintf("CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('2020-02-01 00:00:00+00') TO ('2020-02-02 00:00:00+00')", foreign, integrationInsightsTable))
	require.NoError(t, err)

	require.NoError(t, client.MaintainInsightsPartitions(ctx))
	// Idempotent
	require.NoError(t, client.MaintainInsightsPartitions(ctx))

	names := partitionNames(t, pool)

	today := time.Now().UTC()
	for i := -1; i <= 3; i++ {
		assert.Contains(t, names, integrationInsightsTable+"_p"+today.AddDate(0, 0, i).Format("20060102"))
	}

	assert.NotContains(t, names, oldPartition)
	assert.Contains(t, names, foreign)
	assert.Len(t, names, 6)

	_, err = pool.Exec(ctx, "DROP TABLE "+foreign)
	require.NoError(t, err)
}

// TestInsightsParentOnlyGrantIntegration verifies that a role with SELECT on the parent table only can read
// events stored in partitions created after the grant.
func TestInsightsParentOnlyGrantIntegration(t *testing.T) {
	ctx := context.Background()

	admin, err := pgxpool.New(ctx, "postgres://postgres:qwerty@localhost:5432/slack_manager?sslmode=disable")
	require.NoError(t, err)
	t.Cleanup(admin.Close)

	role := "__insights_reader_integration_test"

	for _, stmt := range []string{
		"DROP OWNED BY " + role,
		"DROP ROLE IF EXISTS " + role,
	} {
		_, _ = admin.Exec(ctx, stmt) // The first statement fails if the role does not exist.
	}

	_, err = admin.Exec(ctx, fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD 'readerpw'", role))
	require.NoError(t, err)

	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, "DROP OWNED BY "+role)
		_, _ = admin.Exec(ctx, "DROP ROLE IF EXISTS "+role)
	})

	for _, stmt := range []string{
		fmt.Sprintf("GRANT SELECT ON %s, %s, %s TO %s", "__issues_integration_test", integrationInsightsTable, "__schema_migrations_integration_test", role),
	} {
		_, err = admin.Exec(ctx, stmt)
		require.NoError(t, err)
	}

	// A partition created after the grant: drop and recreate today's partition, then write an event.
	sink := client.InsightsSink()
	channel := "C_GRANT_TEST"
	now := time.Now().UTC().Truncate(time.Microsecond)
	require.NoError(t, sink.WriteInsightsEvents(ctx, []storage.InsightsEvent{{Time: now, Type: storage.InsightsEventAlertQueued, ChannelID: channel}}))

	opts := append(integrationOptions(), postgres.WithUser(role), postgres.WithPassword("readerpw"))
	reader := postgres.NewInsightsReader(&types.NoopLogger{}, opts...)
	require.NoError(t, reader.Connect(ctx))
	t.Cleanup(reader.Close)

	require.NoError(t, reader.CheckSchema(ctx))

	page, err := reader.ListInsightsEvents(ctx, &storage.InsightsListQuery{InsightsFilter: storage.InsightsFilter{From: now.Add(-time.Hour), To: now.Add(time.Hour), ChannelIDs: []string{channel}}})
	require.NoError(t, err)
	assert.Len(t, page.Events, 1)

	// Creating a new partition after the grant needs no new grant.
	future := time.Now().UTC().AddDate(0, 0, 10)
	partition := integrationInsightsTable + "_p" + future.Format("20060102")
	_, err = admin.Exec(ctx, fmt.Sprintf("CREATE TABLE %s PARTITION OF %s FOR VALUES FROM ('%s 00:00:00+00') TO ('%s 00:00:00+00')",
		partition, integrationInsightsTable, future.Format("2006-01-02"), future.AddDate(0, 0, 1).Format("2006-01-02")))
	require.NoError(t, err)

	_, err = admin.Exec(ctx, fmt.Sprintf("INSERT INTO %s (version, occurred_at, type, channel_id) VALUES (1, '%s 12:00:00+00', 'alert.queued', '%s')", integrationInsightsTable, future.Format("2006-01-02"), channel))
	require.NoError(t, err)

	page, err = reader.ListInsightsEvents(ctx, &storage.InsightsListQuery{InsightsFilter: storage.InsightsFilter{From: future.Add(-24 * time.Hour), To: future.AddDate(0, 0, 2), ChannelIDs: []string{channel}}})
	require.NoError(t, err)
	assert.Len(t, page.Events, 1, "role with SELECT on the parent only can read a partition created after the grant")

	// The role cannot write.
	require.Error(t, reader.ExecOnReaderPool(ctx, "DELETE FROM "+integrationInsightsTable))

	_, err = admin.Exec(ctx, "DROP TABLE "+partition)
	require.NoError(t, err)
}

// TestInsightsClientMigrationOnExistingPartitionsIntegration verifies that migration 5 adds the client column and
// index to a version 4 events table that already has partitions with data.
func TestInsightsClientMigrationOnExistingPartitionsIntegration(t *testing.T) {
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, "postgres://postgres:qwerty@localhost:5432/slack_manager?sslmode=disable")
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	table := "__insights_upgrade_integration_test"
	partition := table + "_p20260101"
	opts := []postgres.Option{postgres.WithInsightsEventsTable(table)}

	_, err = pool.Exec(ctx, "DROP TABLE IF EXISTS "+table+" CASCADE")
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = pool.Exec(ctx, "DROP TABLE IF EXISTS "+table+" CASCADE") })

	// Version 4 schema with an existing partition and event.
	for _, stmt := range postgres.ExportMigrationStatements(4, opts...) {
		_, err = pool.Exec(ctx, stmt)
		require.NoError(t, err)
	}

	_, err = pool.Exec(ctx, fmt.Sprintf("CREATE TABLE %s PARTITION OF %s FOR VALUES FROM ('2026-01-01 00:00:00+00') TO ('2026-01-02 00:00:00+00')", partition, table))
	require.NoError(t, err)

	_, err = pool.Exec(ctx, fmt.Sprintf("INSERT INTO %s (version, occurred_at, type) VALUES (1, '2026-01-01 12:00:00+00', 'alert.queued')", table))
	require.NoError(t, err)

	// Migration 5, applied twice to verify that it is idempotent.
	for range 2 {
		for _, stmt := range postgres.ExportMigrationStatements(5, opts...) {
			_, err = pool.Exec(ctx, stmt)
			require.NoError(t, err)
		}
	}

	// The existing event gets an empty client, read through both the parent and the partition.
	for _, rel := range []string{table, partition} {
		var client string
		require.NoError(t, pool.QueryRow(ctx, "SELECT client FROM "+rel).Scan(&client))
		assert.Empty(t, client, rel)
	}

	// The index exists on the existing partition.
	var indexes int
	require.NoError(t, pool.QueryRow(ctx, "SELECT COUNT(*) FROM pg_indexes WHERE tablename = $1 AND indexdef LIKE '%(client, occurred_at)%'", partition).Scan(&indexes))
	assert.Equal(t, 1, indexes, "the client index must be created on existing partitions")

	// New partitions inherit the column and the index.
	newPartition := table + "_p20260102"
	_, err = pool.Exec(ctx, fmt.Sprintf("CREATE TABLE %s PARTITION OF %s FOR VALUES FROM ('2026-01-02 00:00:00+00') TO ('2026-01-03 00:00:00+00')", newPartition, table))
	require.NoError(t, err)

	_, err = pool.Exec(ctx, fmt.Sprintf("INSERT INTO %s (version, occurred_at, type, client) VALUES (1, '2026-01-02 12:00:00+00', 'alert.queued', 'prometheus')", table))
	require.NoError(t, err)

	var client string
	require.NoError(t, pool.QueryRow(ctx, "SELECT client FROM "+newPartition).Scan(&client))
	assert.Equal(t, "prometheus", client)

	require.NoError(t, pool.QueryRow(ctx, "SELECT COUNT(*) FROM pg_indexes WHERE tablename = $1 AND indexdef LIKE '%(client, occurred_at)%'", newPartition).Scan(&indexes))
	assert.Equal(t, 1, indexes, "the client index must be created on new partitions")
}
