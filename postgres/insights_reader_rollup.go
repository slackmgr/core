package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/slackmgr/core/storage"
)

// rollupCoverageTTL is how long a reader caches the time range covered by the hourly counts. The range only grows
// at the end (and moves forward with the retention), so a stale range is always safe to use.
const rollupCoverageTTL = time.Minute

// rollupCoverage is the time range [from, to) covered by the hourly counts, as cached by a reader.
type rollupCoverage struct {
	from, to  time.Time
	available bool
	fetched   time.Time
}

// isRollupDimension returns true if the hourly counts keep the dimension.
func isRollupDimension(d storage.InsightsDimension) bool {
	switch d { //nolint:exhaustive // All other dimensions are not kept
	case storage.InsightsDimensionBucket, storage.InsightsDimensionType, storage.InsightsDimensionReason,
		storage.InsightsDimensionChannel, storage.InsightsDimensionClient:
		return true
	default:
		return false
	}
}

// countStatement builds the statement and arguments of a count query. Plain counts that only use the dimensions
// and filters of the hourly counts read the complete hours covered by them, and the events outside those hours.
// Distinct counts deduplicate with a hash aggregate before counting, which is much faster than COUNT(DISTINCT).
func (q *insightsQueries) countStatement(ctx context.Context, conn pool, query *storage.InsightsCountQuery) (string, []any, error) {
	var args sqlArgs

	exprs, err := groupBy(query.GroupBy, query.Bucket, &args)
	if err != nil {
		return "", nil, err
	}

	tail := func() string { return groupTail(len(exprs), query.OrderByCountDesc, query.EffectiveLimit(), &args) }

	if query.Distinct != "" {
		expr := dimensionExpr(query.Distinct, "")
		if expr == "" {
			return "", nil, fmt.Errorf("invalid distinct dimension %q", query.Distinct)
		}

		inner := make([]string, 0, len(exprs)+1)
		outer := make([]string, 0, len(exprs)+1)

		for i, e := range exprs {
			alias := "g" + strconv.Itoa(i+1)
			inner = append(inner, e+" AS "+alias)
			outer = append(outer, alias)
		}

		inner = append(inner, expr+" AS d")
		outer = append(outer, "COUNT(d) FILTER (WHERE d <> '')")

		conds := whereClause(&query.InsightsFilter, &args)

		stmt := "SELECT " + strings.Join(outer, ", ") + " FROM (SELECT DISTINCT " + strings.Join(inner, ", ") +
			" FROM " + q.opts.insightsEventsTable + " WHERE " + strings.Join(conds, " AND ") + ") AS e" + tail()

		return stmt, args, nil
	}

	if rollupEligible(query) {
		from, to, ok, err := q.rollupRange(ctx, conn, &query.InsightsFilter)
		if err != nil {
			return "", nil, err
		}

		if ok {
			return q.rollupCountStatement(query, exprs, from, to, &args) + tail(), args, nil
		}
	}

	conds := whereClause(&query.InsightsFilter, &args)

	stmt := "SELECT " + strings.Join(append(exprs, "COUNT(*)"), ", ") + " FROM " + q.opts.insightsEventsTable +
		" WHERE " + strings.Join(conds, " AND ") + tail()

	return stmt, args, nil
}

// rollupEligible returns true if the hourly counts can answer the query: it groups and filters only by their
// dimensions, and its buckets are whole hours.
func rollupEligible(query *storage.InsightsCountQuery) bool {
	for _, d := range query.GroupBy {
		if !isRollupDimension(d) {
			return false
		}
	}

	if slices.Contains(query.GroupBy, storage.InsightsDimensionBucket) && (query.Bucket <= 0 || query.Bucket%time.Hour != 0) {
		return false
	}

	f := &query.InsightsFilter

	return len(f.RelatedChannelIDs) == 0 && len(f.Severities) == 0 && len(f.RouteKeys) == 0 &&
		f.IssueID == "" && f.CorrelationID == "" && f.ActorID == ""
}

// rollupCountStatement builds a count over the hourly counts for [from, to) and the events in the rest of the
// filter time range, without the group tail.
func (q *insightsQueries) rollupCountStatement(query *storage.InsightsCountQuery, exprs []string, from, to time.Time, args *sqlArgs) string {
	f := &query.InsightsFilter
	conds := filterConds(f, args)

	where := func(timeColumn string, start, end time.Time) string {
		return " WHERE " + strings.Join(append(timeConds(timeColumn, start, end, args), conds...), " AND ")
	}

	const columns = "type, reason, channel_id, client"

	parts := []string{
		"SELECT hour AS occurred_at, " + columns + ", count AS n FROM " + q.opts.insightsHourlyTable() + where("hour", from, to),
	}

	if f.From.Before(from) {
		parts = append(parts, "SELECT occurred_at, "+columns+", 1::bigint AS n FROM "+q.opts.insightsEventsTable+where("occurred_at", f.From, from))
	}

	if to.Before(f.To) {
		parts = append(parts, "SELECT occurred_at, "+columns+", 1::bigint AS n FROM "+q.opts.insightsEventsTable+where("occurred_at", to, f.To))
	}

	return "SELECT " + strings.Join(append(exprs, "COALESCE(SUM(n), 0)::bigint"), ", ") +
		" FROM (" + strings.Join(parts, " UNION ALL ") + ") AS e"
}

// rollupRange returns the complete hours [from, to) of the filter time range that the hourly counts cover, and
// ok=false if there are none.
func (q *insightsQueries) rollupRange(ctx context.Context, conn pool, f *storage.InsightsFilter) (time.Time, time.Time, bool, error) {
	cov, err := q.rollupCoverage(ctx, conn)
	if err != nil || !cov.available {
		return time.Time{}, time.Time{}, false, err
	}

	from := maxTime(ceilHour(f.From), cov.from)

	to := f.To.Truncate(time.Hour)
	if cov.to.Before(to) {
		to = cov.to
	}

	return from, to, from.Before(to), nil
}

// rollupCoverage returns the (cached) time range covered by the hourly counts. The counts are unavailable if the
// schema predates them, the reader may not read them, or they have not been computed yet.
func (q *insightsQueries) rollupCoverage(ctx context.Context, conn pool) (rollupCoverage, error) {
	q.coverageMu.Lock()
	defer q.coverageMu.Unlock()

	now := q.opts.now()
	if !q.coverage.fetched.IsZero() && now.Sub(q.coverage.fetched) < rollupCoverageTTL {
		return q.coverage, nil
	}

	cov := rollupCoverage{fetched: now}

	err := conn.QueryRow(ctx, "SELECT covered_from, covered_to FROM "+q.opts.insightsHourlyStateTable()+" WHERE id = 1").Scan(&cov.from, &cov.to)

	var pgErr *pgconn.PgError

	switch {
	case err == nil:
		cov.available = true
		cov.from, cov.to = cov.from.UTC(), cov.to.UTC()
	case errors.Is(err, pgx.ErrNoRows):
	case errors.As(err, &pgErr) && (pgErr.Code == sqlStateUndefinedTable || pgErr.Code == sqlStateInsufficientPrivilege):
		if !q.coverageWarned && q.logger != nil {
			q.coverageWarned = true
			q.logger.Infof("insights hourly counts are not readable, so counts read all events (slower): %v", err)
		}
	default:
		return rollupCoverage{}, fmt.Errorf("failed to read insights rollup state: %w", err)
	}

	q.coverage = cov

	return cov, nil
}

// ceilHour returns the start of the first whole UTC hour at or after t.
func ceilHour(t time.Time) time.Time {
	h := t.Truncate(time.Hour)
	if h.Before(t) {
		h = h.Add(time.Hour)
	}

	return h.UTC()
}
