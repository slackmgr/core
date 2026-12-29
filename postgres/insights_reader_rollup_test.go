package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pashagolub/pgxmock/v4"
	"github.com/slackmgr/core/postgres"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	rollupPart = "SELECT hour AS occurred_at, type, reason, channel_id, client, count AS n FROM ins_hourly"
	rawPart    = "SELECT occurred_at, type, reason, channel_id, client, 1::bigint AS n FROM ins"
)

func expectCoverage(mock pgxmock.PgxPoolIface, from, to time.Time) {
	mock.ExpectQuery(coverageSQL).WillReturnRows(pgxmock.NewRows([]string{"covered_from", "covered_to"}).AddRow(from, to))
}

func at(day, hour, minute int) time.Time {
	return time.Date(2026, 3, day, hour, minute, 0, 0, time.UTC)
}

// recordingLogger records Info messages.
type recordingLogger struct {
	types.NoopLogger

	mu    sync.Mutex
	infos []string
}

func (l *recordingLogger) Infof(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.infos = append(l.infos, fmt.Sprintf(format, args...))
}

//nolint:ireturn // interface mandated by types.Logger
func (l *recordingLogger) WithField(string, any) types.Logger { return l }

func (l *recordingLogger) messages() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]string(nil), l.infos...)
}

func TestCountInsightsEvents_Rollups(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("covered hours from the hourly counts, the rest from the events", func(t *testing.T) {
		t.Parallel()

		reader, mock := newReader(t)
		expectCoverage(mock, at(1, 0, 0), at(1, 18, 0))

		mock.ExpectQuery("SELECT type, COALESCE(SUM(n), 0)::bigint FROM ("+
			rollupPart+" WHERE hour >= $3 AND hour < $4 AND channel_id = ANY($1) AND type = $2 UNION ALL "+
			rawPart+" WHERE occurred_at >= $5 AND occurred_at < $6 AND channel_id = ANY($1) AND type = $2 UNION ALL "+
			rawPart+" WHERE occurred_at >= $7 AND occurred_at < $8 AND channel_id = ANY($1) AND type = $2"+
			") AS e GROUP BY 1 ORDER BY 2 DESC, 1 LIMIT $9").
			WithArgs([]string{"C1", "C2"}, "alert.queued", at(1, 1, 0), at(1, 18, 0), at(1, 0, 30), at(1, 1, 0), at(1, 18, 0), qTo, 6).
			WillReturnRows(pgxmock.NewRows([]string{"type", "n"}).AddRow("alert.queued", int64(7)))

		rows, err := reader.CountInsightsEvents(ctx, &storage.InsightsCountQuery{
			InsightsFilter: storage.InsightsFilter{
				From: at(1, 0, 30), To: qTo, ChannelIDs: []string{"C1", "C2"},
				Types: []storage.InsightsEventType{storage.InsightsEventAlertQueued},
			},
			InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionType}, Limit: 5},
			OrderByCountDesc: true,
		})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, int64(7), rows[0].Count)
		assert.Equal(t, storage.InsightsEventAlertQueued, rows[0].Type)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("fully covered range with hour buckets reads only the hourly counts", func(t *testing.T) {
		t.Parallel()

		reader, mock := newReader(t)
		expectCoverage(mock, at(1, 0, 0).AddDate(0, -1, 0), at(5, 0, 0))

		mock.ExpectQuery("SELECT to_timestamp(floor(extract(epoch FROM occurred_at)::float8 / $1::float8) * $1::float8), type, reason, channel_id, client, COALESCE(SUM(n), 0)::bigint FROM ("+
			rollupPart+" WHERE hour >= $2 AND hour < $3) AS e GROUP BY 1, 2, 3, 4, 5 ORDER BY 1, 2, 3, 4, 5 LIMIT $4").
			WithArgs(21600.0, qFrom, qTo, 10001).
			WillReturnRows(pgxmock.NewRows([]string{"b", "type", "reason", "channel", "client", "n"}).AddRow(qFrom, "issue.created", "", "C1", "prometheus", int64(3)))

		rows, err := reader.CountInsightsEvents(ctx, &storage.InsightsCountQuery{
			InsightsFilter: filter(),
			InsightsGrouping: storage.InsightsGrouping{
				GroupBy: []storage.InsightsDimension{
					storage.InsightsDimensionBucket, storage.InsightsDimensionType, storage.InsightsDimensionReason,
					storage.InsightsDimensionChannel, storage.InsightsDimensionClient,
				},
				Bucket: 6 * time.Hour,
			},
		})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, storage.InsightsCountRow{
			InsightsGroupKey: storage.InsightsGroupKey{Bucket: qFrom, Type: storage.InsightsEventIssueCreated, ChannelID: "C1", Client: "prometheus"},
			Count:            3,
		}, *rows[0])
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("events only", func(t *testing.T) {
		t.Parallel()

		tests := map[string]struct {
			from, to         time.Time
			coverFrom, cover time.Time
		}{
			"range before the covered hours": {qFrom, qTo, at(5, 0, 0), at(6, 0, 0)},
			"range after the covered hours":  {qFrom, qTo, at(1, 0, 0).AddDate(0, -1, 0), qFrom},
			"range within one hour":          {at(1, 0, 10), at(1, 0, 50), at(1, 0, 0).AddDate(0, -1, 0), at(5, 0, 0)},
		}

		for name, tt := range tests {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				reader, mock := newReader(t)
				expectCoverage(mock, tt.coverFrom, tt.cover)
				mock.ExpectQuery("SELECT COUNT(*)"+baseWhere).WithArgs(tt.from, tt.to).WillReturnRows(pgxmock.NewRows([]string{"n"}).AddRow(int64(1)))

				_, err := reader.CountInsightsEvents(ctx, &storage.InsightsCountQuery{InsightsFilter: storage.InsightsFilter{From: tt.from, To: tt.to}})
				require.NoError(t, err)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("queries the hourly counts cannot answer do not read their state", func(t *testing.T) {
		t.Parallel()

		withFilter := func(mod func(*storage.InsightsFilter)) storage.InsightsFilter {
			f := filter()
			mod(&f)

			return f
		}

		tests := map[string]struct {
			query *storage.InsightsCountQuery
			sql   string
			args  []any
		}{
			"route key dimension": {
				&storage.InsightsCountQuery{InsightsFilter: filter(), InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionRouteKey}}},
				"SELECT route_key, COUNT(*)" + baseWhere + " GROUP BY 1 ORDER BY 1 LIMIT $3",
				[]any{qFrom, qTo, 10001},
			},
			"bucket that is not whole hours": {
				&storage.InsightsCountQuery{InsightsFilter: filter(), InsightsGrouping: storage.InsightsGrouping{
					GroupBy: []storage.InsightsDimension{storage.InsightsDimensionBucket}, Bucket: 90 * time.Minute,
				}},
				"SELECT to_timestamp(floor(extract(epoch FROM occurred_at)::float8 / $1::float8) * $1::float8), COUNT(*) FROM ins WHERE occurred_at >= $2 AND occurred_at < $3 GROUP BY 1 ORDER BY 1 LIMIT $4",
				[]any{5400.0, qFrom, qTo, 10001},
			},
			"severity filter": {
				&storage.InsightsCountQuery{InsightsFilter: withFilter(func(f *storage.InsightsFilter) { f.Severities = []types.AlertSeverity{types.AlertError} })},
				"SELECT COUNT(*)" + baseWhere + " AND severity = $3",
				[]any{qFrom, qTo, "error"},
			},
			"issue filter": {
				&storage.InsightsCountQuery{InsightsFilter: withFilter(func(f *storage.InsightsFilter) { f.IssueID = "i" })},
				"SELECT COUNT(*)" + baseWhere + " AND issue_id = $3",
				[]any{qFrom, qTo, "i"},
			},
		}

		for name, tt := range tests {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				reader, mock := newReader(t)
				mock.ExpectQuery(tt.sql).WithArgs(tt.args...).WillReturnRows(pgxmock.NewRows([]string{"n"}))

				_, err := reader.CountInsightsEvents(ctx, tt.query)
				require.NoError(t, err)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("state is cached for a minute", func(t *testing.T) {
		t.Parallel()

		var now atomic.Int64

		now.Store(insightsTestNow.UnixNano())

		client, mock := newInsightsClient(t, postgres.SetNow(func() time.Time { return time.Unix(0, now.Load()).UTC() }))
		reader := client.InsightsReader()

		count := func() {
			t.Helper()

			mock.ExpectQuery("SELECT COUNT(*)"+baseWhere).WithArgs(qFrom, qTo).WillReturnRows(pgxmock.NewRows([]string{"n"}).AddRow(int64(1)))

			_, err := reader.CountInsightsEvents(ctx, &storage.InsightsCountQuery{InsightsFilter: filter()})
			require.NoError(t, err)
		}

		expectNoRollups(mock)
		count()

		now.Add(int64(59 * time.Second))
		count()

		now.Add(int64(time.Second))
		expectNoRollups(mock)
		count()

		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("missing table or privilege falls back to the events and is logged once", func(t *testing.T) {
		t.Parallel()

		for _, code := range []string{"42P01", "42501"} {
			t.Run(code, func(t *testing.T) {
				t.Parallel()

				var now atomic.Int64

				now.Store(insightsTestNow.UnixNano())

				mock, err := pgxmock.NewPool(pgxmock.QueryMatcherOption(pgxmock.QueryMatcherEqual))
				require.NoError(t, err)

				logger := &recordingLogger{}
				reader := postgres.NewInsightsReader(logger, postgres.WithInsightsEventsTable("ins"),
					postgres.SetNow(func() time.Time { return time.Unix(0, now.Load()).UTC() }))
				reader.SetPool(mock)

				for range 2 {
					mock.ExpectQuery(coverageSQL).WillReturnError(&pgconn.PgError{Code: code, Message: "nope"})
					mock.ExpectQuery("SELECT COUNT(*)"+baseWhere).WithArgs(qFrom, qTo).WillReturnRows(pgxmock.NewRows([]string{"n"}).AddRow(int64(1)))

					_, err = reader.CountInsightsEvents(ctx, &storage.InsightsCountQuery{InsightsFilter: filter()})
					require.NoError(t, err)

					now.Add(int64(time.Minute))
				}

				require.NoError(t, mock.ExpectationsWereMet())

				msgs := logger.messages()
				require.Len(t, msgs, 1)
				assert.Contains(t, msgs[0], "insights hourly counts are not readable")
			})
		}
	})

	t.Run("other state errors fail the query", func(t *testing.T) {
		t.Parallel()

		reader, mock := newReader(t)
		mock.ExpectQuery(coverageSQL).WillReturnError(errors.New("connection lost"))

		_, err := reader.CountInsightsEvents(ctx, &storage.InsightsCountQuery{InsightsFilter: filter()})
		require.ErrorContains(t, err, "failed to read insights rollup state: connection lost")
	})

	t.Run("distinct counts never use the hourly counts", func(t *testing.T) {
		t.Parallel()

		reader, mock := newReader(t)
		mock.ExpectQuery("SELECT COUNT(d) FILTER (WHERE d <> '') FROM (SELECT DISTINCT issue_id AS d"+baseWhere+" AND type = $3) AS e").
			WithArgs(qFrom, qTo, "issue.updated").
			WillReturnRows(pgxmock.NewRows([]string{"n"}).AddRow(int64(4)))

		rows, err := reader.CountInsightsEvents(ctx, &storage.InsightsCountQuery{
			InsightsFilter: storage.InsightsFilter{From: qFrom, To: qTo, Types: []storage.InsightsEventType{storage.InsightsEventIssueUpdated}},
			Distinct:       storage.InsightsDimensionIssue,
		})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, int64(4), rows[0].Count)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("invalid distinct dimension", func(t *testing.T) {
		t.Parallel()

		reader, _ := newReader(t)

		_, err := reader.CountInsightsEvents(ctx, &storage.InsightsCountQuery{InsightsFilter: filter(), Distinct: "bogus"})
		require.Error(t, err)
	})
}
