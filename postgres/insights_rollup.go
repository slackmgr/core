package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PostgreSQL error codes (SQLSTATE).
const (
	sqlStateLockNotAvailable      = "55P03"
	sqlStateUndefinedTable        = "42P01"
	sqlStateInsufficientPrivilege = "42501"
)

const (
	// insightsRollupFirstDelay is the delay of the first rollup and index run after Init, so that it does not
	// compete with startup.
	insightsRollupFirstDelay = time.Minute

	// insightsRollupInterval is how often the hourly counts are brought up to date (and missing partition
	// indexes are built).
	insightsRollupInterval = 5 * time.Minute

	// insightsRollupSettle is how long after the end of an hour it is first counted.
	insightsRollupSettle = 5 * time.Minute

	// insightsRollupRecount is how far back each run counts already covered hours again, to include events written
	// late (e.g. after the recorder's write retries).
	insightsRollupRecount = 2 * time.Hour

	// insightsRollupChunk is the time range counted per statement. A chunk is counted in its own transaction.
	insightsRollupChunk = 6 * time.Hour

	// insightsRollupBudget bounds a run: no new chunk or partition index is started after it. A run that falls
	// behind (e.g. the initial backfill of the existing events) continues in the next run.
	insightsRollupBudget = 30 * time.Second

	// insightsRollupStatementTimeout is the statement_timeout of the rollup and index statements, which may take
	// longer than the writer pool's statement timeout.
	insightsRollupStatementTimeout = "60s"
)

// runInsightsRollup builds missing partition indexes and brings the hourly counts up to date. Both steps always
// run; their errors are joined.
func (c *Client) runInsightsRollup(ctx context.Context) error {
	if c.insightsConn == nil {
		return errNotConnected
	}

	indexErr := c.ensureInsightsPartitionIndexes(ctx)
	rollupErr := c.rollupInsights(ctx)

	return errors.Join(indexErr, rollupErr)
}

// ensureInsightsPartitionIndexes builds the indexes that migrations created on the parent table only (the type index
// of migration 6 and the issue index of migration 7) on the partitions that do not have them yet, and attaches them
// to the parent index. Each partition is indexed in its own transaction, so a build locks only that partition against
// writes, and only for its own duration. Only today's partition gets writes, so only those are briefly delayed.
// Partitions created after a migration get its index automatically.
func (c *Client) ensureInsightsPartitionIndexes(ctx context.Context) error {
	started := time.Now()

	for _, index := range c.opts.insightsPartitionIndexes() {
		if err := c.ensureInsightsPartitionIndex(ctx, index, started); err != nil {
			return err
		}
	}

	return nil
}

func (c *Client) ensureInsightsPartitionIndex(ctx context.Context, index insightsPartitionIndex, started time.Time) error {
	missing, err := c.partitionsWithoutIndex(ctx, index.parent)
	if err != nil {
		return err
	}

	partitionRegex := insightsPartitionRegex(c.opts.insightsEventsTable)

	for _, name := range missing {
		if time.Since(started) > insightsRollupBudget {
			return nil // Continue in the next run.
		}

		if !partitionRegex.MatchString(name) {
			continue // Not a partition managed by us
		}

		if err := c.buildInsightsPartitionIndex(ctx, index, name); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == sqlStateLockNotAvailable {
				// Busy with writes (today's partition). Retried in the next run.
				c.logger.Infof("insights index %s on %s skipped: partition busy", index.parent, name)
				continue
			}

			return err
		}
	}

	return nil
}

// partitionsWithoutIndex returns the partitions that have no index attached to the parent index, oldest first.
func (c *Client) partitionsWithoutIndex(ctx context.Context, parentIndex string) ([]string, error) {
	tx, acquired, err := c.beginInsightsMaintenanceTx(ctx)
	if err != nil || !acquired {
		return nil, err
	}

	defer func() { _ = tx.Rollback(ctx) }() // No-op if committed

	rows, err := tx.Query(ctx,
		"SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid WHERE i.inhparent = $1::regclass "+
			"AND NOT EXISTS (SELECT 1 FROM pg_inherits ii JOIN pg_index x ON x.indexrelid = ii.inhrelid WHERE ii.inhparent = $2::regclass AND x.indrelid = c.oid) "+
			"ORDER BY c.relname",
		c.opts.insightsEventsTable, parentIndex)
	if err != nil {
		return nil, fmt.Errorf("failed to list insights partitions without index %s: %w", parentIndex, err)
	}

	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("failed to list insights partitions without index %s: %w", parentIndex, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("failed to commit insights partition listing: %w", err)
	}

	return names, nil
}

// buildInsightsPartitionIndex builds the index on one partition and attaches it to the parent index. Both statements
// are idempotent. The partition name must match the partition regex (it is interpolated).
func (c *Client) buildInsightsPartitionIndex(ctx context.Context, index insightsPartitionIndex, partition string) error {
	tx, acquired, err := c.beginInsightsMaintenanceTx(ctx)
	if err != nil || !acquired {
		return err
	}

	defer func() { _ = tx.Rollback(ctx) }() // No-op if committed

	name := partition + "_" + index.suffix

	for _, stmt := range []string{
		"SET LOCAL statement_timeout = '" + insightsRollupStatementTimeout + "'",
		"CREATE INDEX IF NOT EXISTS " + name + " ON " + partition + " " + index.definition,
		"ALTER INDEX " + index.parent + " ATTACH PARTITION " + name,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("failed to build insights index %s on %s: %w", index.parent, partition, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("failed to commit insights index %s on %s: %w", index.parent, partition, err)
	}

	return nil
}

// hourBucketExpr is the SQL expression for the start of the UTC hour of occurred_at. It does not depend on the
// session time zone.
const hourBucketExpr = "to_timestamp(floor(extract(epoch FROM occurred_at)::float8 / 3600) * 3600)"

// rollupInsights brings the hourly counts up to date: it applies the retention to them, then counts every complete
// hour from the end of the covered range (going back [insightsRollupRecount] to include late events) up to the
// last hour that ended at least [insightsRollupSettle] ago. Each chunk replaces the counts of its hours and extends
// the covered range in one transaction, so readers always see complete hours.
func (c *Client) rollupInsights(ctx context.Context) error {
	now := c.opts.now().UTC()
	end := now.Add(-insightsRollupSettle).Truncate(time.Hour)

	from, to, ok, err := c.prepareInsightsRollup(ctx, utcDay(now.Add(-c.opts.insightsRetention)))
	if err != nil || !ok {
		return err
	}

	started := time.Now()

	for start := maxTime(from, to.Add(-insightsRollupRecount)); start.Before(end); start = start.Add(insightsRollupChunk) {
		if time.Since(started) > insightsRollupBudget {
			return nil // Continue in the next run.
		}

		chunkEnd := start.Add(insightsRollupChunk)
		if chunkEnd.After(end) {
			chunkEnd = end
		}

		if ok, err := c.rollupInsightsChunk(ctx, start, chunkEnd); err != nil || !ok {
			return err
		}
	}

	return nil
}

// prepareInsightsRollup reads the covered range (initialising it at retentionStart if there is none), and applies
// the retention: counts before retentionStart are deleted and the range starts there at the earliest. It returns
// ok=false if another instance holds the maintenance lock.
func (c *Client) prepareInsightsRollup(ctx context.Context, retentionStart time.Time) (time.Time, time.Time, bool, error) {
	tx, acquired, err := c.beginInsightsMaintenanceTx(ctx)
	if err != nil || !acquired {
		return time.Time{}, time.Time{}, false, err
	}

	defer func() { _ = tx.Rollback(ctx) }() // No-op if committed

	var from, to time.Time

	err = tx.QueryRow(ctx, "SELECT covered_from, covered_to FROM "+c.opts.insightsHourlyStateTable()+" WHERE id = 1").Scan(&from, &to)

	switch {
	case errors.Is(err, pgx.ErrNoRows):
		from, to = retentionStart, retentionStart

		if _, err := tx.Exec(ctx, "INSERT INTO "+c.opts.insightsHourlyStateTable()+" (id, covered_from, covered_to) VALUES (1, $1, $2)", from, to); err != nil {
			return time.Time{}, time.Time{}, false, fmt.Errorf("failed to initialise insights rollup state: %w", err)
		}
	case err != nil:
		return time.Time{}, time.Time{}, false, fmt.Errorf("failed to read insights rollup state: %w", err)
	case from.Before(retentionStart):
		from = retentionStart
		to = maxTime(to, retentionStart)

		if _, err := tx.Exec(ctx, "DELETE FROM "+c.opts.insightsHourlyTable()+" WHERE hour < $1", retentionStart); err != nil {
			return time.Time{}, time.Time{}, false, fmt.Errorf("failed to delete expired insights rollups: %w", err)
		}

		if _, err := tx.Exec(ctx, "UPDATE "+c.opts.insightsHourlyStateTable()+" SET covered_from = $1, covered_to = $2 WHERE id = 1", from, to); err != nil {
			return time.Time{}, time.Time{}, false, fmt.Errorf("failed to update insights rollup state: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, time.Time{}, false, fmt.Errorf("failed to commit insights rollup state: %w", err)
	}

	return from.UTC(), to.UTC(), true, nil
}

// rollupInsightsChunk replaces the hourly counts of [start, end) and extends the covered range to end. It returns
// ok=false if another instance holds the maintenance lock.
func (c *Client) rollupInsightsChunk(ctx context.Context, start, end time.Time) (bool, error) {
	tx, acquired, err := c.beginInsightsMaintenanceTx(ctx)
	if err != nil || !acquired {
		return false, err
	}

	defer func() { _ = tx.Rollback(ctx) }() // No-op if committed

	hourly := c.opts.insightsHourlyTable()

	stmts := []struct {
		sql  string
		args []any
	}{
		{"SET LOCAL statement_timeout = '" + insightsRollupStatementTimeout + "'", nil},
		{"DELETE FROM " + hourly + " WHERE hour >= $1 AND hour < $2", []any{start, end}},
		{
			"INSERT INTO " + hourly + " (hour, type, reason, channel_id, client, count) SELECT " + hourBucketExpr +
				", type, reason, channel_id, client, COUNT(*) FROM " + c.opts.insightsEventsTable +
				" WHERE occurred_at >= $1 AND occurred_at < $2 GROUP BY 1, 2, 3, 4, 5",
			[]any{start, end},
		},
		{"UPDATE " + c.opts.insightsHourlyStateTable() + " SET covered_to = GREATEST(covered_to, $1) WHERE id = 1", []any{end}},
	}

	for _, s := range stmts {
		if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
			return false, fmt.Errorf("failed to roll up insights events from %s to %s: %w", start.Format(time.RFC3339), end.Format(time.RFC3339), err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("failed to commit insights rollup: %w", err)
	}

	return true, nil
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}

	return b
}
