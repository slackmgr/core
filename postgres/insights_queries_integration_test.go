//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runInsightsTests runs the tests of all insights queries with the given reader. The events are written with the sink
// of the shared client.
//
// Each test uses unique channel IDs, so the tests can run against a database that already contains other events.
// Events are written with timestamps within the last two hours.
func runInsightsTests(t *testing.T, reader storage.InsightsReader) {
	t.Helper()

	t.Run("InsightsWriteAndList", func(t *testing.T) { testInsightsWriteAndList(t, reader) })
	t.Run("InsightsListPagination", func(t *testing.T) { testInsightsListPagination(t, reader) })
	t.Run("InsightsCount", func(t *testing.T) { testInsightsCount(t, reader) })
	t.Run("InsightsCountFilters", func(t *testing.T) { testInsightsCountFilters(t, reader) })
	t.Run("InsightsValueStats", func(t *testing.T) { testInsightsValueStats(t, reader) })
	t.Run("InsightsTooManyRows", func(t *testing.T) { testInsightsTooManyRows(t, reader) })
	t.Run("InsightsLoadOpenIssues", func(t *testing.T) { testInsightsLoadOpenIssues(t, reader) })
}

// insightsTestBase returns an hour-aligned base time, one hour before the current hour, for deterministic buckets.
func insightsTestBase() time.Time {
	return time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
}

func uniqueChannelID() string {
	return "C" + uuid.New().String()[:12]
}

// testInsightsWriteAndList verifies that all event fields round-trip through the sink and reader.
func testInsightsWriteAndList(t *testing.T, reader storage.InsightsReader) {
	sink := client.InsightsSink()
	ctx := context.Background()
	base := insightsTestBase()
	channel := uniqueChannelID()

	full := storage.InsightsEvent{
		Time:             base.Add(5*time.Minute + 123456*time.Microsecond),
		Type:             storage.InsightsEventIssueArchived,
		Reason:           storage.InsightsReasonUserResolved,
		ChannelID:        channel,
		RelatedChannelID: "C_RELATED",
		IssueID:          "issue-1",
		CorrelationID:    "corr/with special chars æøå",
		Severity:         types.AlertResolved,
		PrevSeverity:     types.AlertError,
		RouteKey:         "route-1",
		AlertType:        "type-1",
		Host:             "host-1",
		Author:           "author-1",
		Client:           "client-1",
		ActorID:          "U123",
		ActorName:        "Jane Doe",
		Count:            42,
		Detail:           "some detail",
		Values:           map[string]float64{storage.InsightsValueOpenSeconds: 3600.5, storage.InsightsValueNotified: 1},
	}
	minimal := storage.InsightsEvent{
		Time:      base.Add(10 * time.Minute),
		Type:      storage.InsightsEventAlertNewIssue,
		ChannelID: channel,
	}

	require.NoError(t, sink.WriteInsightsEvents(ctx, []storage.InsightsEvent{minimal, full}))

	query := &storage.InsightsListQuery{InsightsFilter: storage.InsightsFilter{From: base, To: base.Add(time.Hour), ChannelIDs: []string{channel}}}
	require.NoError(t, query.Validate())

	page, err := reader.ListInsightsEvents(ctx, query)
	require.NoError(t, err)
	require.Len(t, page.Events, 2)
	assert.Empty(t, page.NextCursor)

	got := page.Events[0]
	assert.True(t, full.Time.Equal(got.Time), "time should round-trip with microsecond precision: want %s, got %s", full.Time, got.Time)
	got.Time = full.Time
	assert.Equal(t, full, *got)

	gotMinimal := page.Events[1]
	assert.True(t, minimal.Time.Equal(gotMinimal.Time))
	assert.Equal(t, minimal.Type, gotMinimal.Type)
	assert.Equal(t, minimal.ChannelID, gotMinimal.ChannelID)
	assert.Empty(t, gotMinimal.Reason)
	assert.Empty(t, gotMinimal.Values)
	assert.Empty(t, gotMinimal.Client)

	// Descending order
	query.Descending = true
	page, err = reader.ListInsightsEvents(ctx, query)
	require.NoError(t, err)
	require.Len(t, page.Events, 2)
	assert.Equal(t, storage.InsightsEventAlertNewIssue, page.Events[0].Type)

	// Time range is [From, To)
	query = &storage.InsightsListQuery{InsightsFilter: storage.InsightsFilter{From: base, To: minimal.Time, ChannelIDs: []string{channel}}}
	page, err = reader.ListInsightsEvents(ctx, query)
	require.NoError(t, err)
	require.Len(t, page.Events, 1)
	assert.Equal(t, storage.InsightsEventIssueArchived, page.Events[0].Type)

	// Issue filter (timeline)
	query = &storage.InsightsListQuery{InsightsFilter: storage.InsightsFilter{From: base, To: base.Add(time.Hour), IssueID: "issue-1"}}
	page, err = reader.ListInsightsEvents(ctx, query)
	require.NoError(t, err)
	require.NotEmpty(t, page.Events)

	for _, e := range page.Events {
		assert.Equal(t, "issue-1", e.IssueID)
	}
}

// testInsightsListPagination verifies cursor-based pagination in both directions.
func testInsightsListPagination(t *testing.T, reader storage.InsightsReader) {
	sink := client.InsightsSink()
	ctx := context.Background()
	base := insightsTestBase()
	channel := uniqueChannelID()

	// 7 events, two of them with identical timestamps to exercise tie-breaking.
	events := make([]storage.InsightsEvent, 0, 7)
	for i := range 6 {
		events = append(events, storage.InsightsEvent{Time: base.Add(time.Duration(i) * time.Minute), Type: storage.InsightsEventAlertGrouped, ChannelID: channel, Count: i})
	}
	events = append(events, storage.InsightsEvent{Time: base.Add(5 * time.Minute), Type: storage.InsightsEventAlertGrouped, ChannelID: channel, Count: 6})

	require.NoError(t, sink.WriteInsightsEvents(ctx, events))

	for _, descending := range []bool{false, true} {
		query := &storage.InsightsListQuery{
			InsightsFilter: storage.InsightsFilter{From: base, To: base.Add(time.Hour), ChannelIDs: []string{channel}},
			Limit:          3,
			Descending:     descending,
		}

		seen := map[int]bool{}
		pages := 0
		var prev time.Time

		for {
			page, err := reader.ListInsightsEvents(ctx, query)
			require.NoError(t, err)
			pages++

			for _, e := range page.Events {
				assert.False(t, seen[e.Count], "event %d returned twice", e.Count)
				seen[e.Count] = true

				if !prev.IsZero() {
					if descending {
						assert.False(t, e.Time.After(prev), "events must be ordered newest first")
					} else {
						assert.False(t, e.Time.Before(prev), "events must be ordered oldest first")
					}
				}

				prev = e.Time
			}

			if page.NextCursor == "" {
				break
			}

			require.Less(t, pages, 10, "pagination does not terminate")
			query.Cursor = page.NextCursor
		}

		assert.Len(t, seen, 7, "descending=%v", descending)
	}
}

// testInsightsCount verifies grouping, time buckets, distinct counts and top-N ordering.
func testInsightsCount(t *testing.T, reader storage.InsightsReader) {
	sink := client.InsightsSink()
	ctx := context.Background()
	base := insightsTestBase()
	channel1 := uniqueChannelID()
	channel2 := uniqueChannelID()

	ev := func(offset time.Duration, typ storage.InsightsEventType, reason, channel, issue string) storage.InsightsEvent {
		return storage.InsightsEvent{Time: base.Add(offset), Type: typ, Reason: reason, ChannelID: channel, IssueID: issue}
	}

	require.NoError(t, sink.WriteInsightsEvents(ctx, []storage.InsightsEvent{
		ev(1*time.Minute, storage.InsightsEventAlertIgnored, storage.InsightsReasonNotNewer, channel1, "i1"),
		ev(2*time.Minute, storage.InsightsEventAlertIgnored, storage.InsightsReasonNotNewer, channel1, "i1"),
		ev(3*time.Minute, storage.InsightsEventAlertIgnored, storage.InsightsReasonAlreadyResolved, channel1, "i2"),
		ev(16*time.Minute, storage.InsightsEventIssueUpdated, "", channel1, "i1"),
		ev(17*time.Minute, storage.InsightsEventIssueUpdated, "", channel1, "i1"),
		ev(18*time.Minute, storage.InsightsEventIssueUpdated, "", channel1, "i2"),
		ev(31*time.Minute, storage.InsightsEventIssueUpdated, "", channel2, "i3"),
	}))

	filter := storage.InsightsFilter{From: base, To: base.Add(time.Hour), ChannelIDs: []string{channel1, channel2}}

	t.Run("total", func(t *testing.T) {
		rows := countRows(t, reader, &storage.InsightsCountQuery{InsightsFilter: filter})
		require.Len(t, rows, 1)
		assert.Equal(t, int64(7), rows[0].Count)
	})

	t.Run("group by type and reason", func(t *testing.T) {
		rows := countRows(t, reader, &storage.InsightsCountQuery{
			InsightsFilter:   filter,
			InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionType, storage.InsightsDimensionReason}},
		})

		counts := map[string]int64{}
		for _, r := range rows {
			assert.Empty(t, r.ChannelID, "non-grouped dimensions must be empty")
			counts[string(r.Type)+"/"+r.Reason] = r.Count
		}

		assert.Equal(t, map[string]int64{
			"alert.ignored/not_newer":        2,
			"alert.ignored/already_resolved": 1,
			"issue.updated/":                 4,
		}, counts)
	})

	t.Run("group by 15 minute bucket and channel", func(t *testing.T) {
		rows := countRows(t, reader, &storage.InsightsCountQuery{
			InsightsFilter: filter,
			InsightsGrouping: storage.InsightsGrouping{
				GroupBy: []storage.InsightsDimension{storage.InsightsDimensionBucket, storage.InsightsDimensionChannel},
				Bucket:  15 * time.Minute,
			},
		})

		counts := map[string]int64{}
		for _, r := range rows {
			counts[r.Bucket.UTC().Format("15:04")+"/"+r.ChannelID] = r.Count
		}

		assert.Equal(t, map[string]int64{
			base.Format("15:04") + "/" + channel1:                     3,
			base.Add(15*time.Minute).Format("15:04") + "/" + channel1: 3,
			base.Add(30*time.Minute).Format("15:04") + "/" + channel2: 1,
		}, counts)
	})

	t.Run("distinct issues per channel", func(t *testing.T) {
		rows := countRows(t, reader, &storage.InsightsCountQuery{
			InsightsFilter:   storage.InsightsFilter{From: filter.From, To: filter.To, ChannelIDs: filter.ChannelIDs, Types: []storage.InsightsEventType{storage.InsightsEventIssueUpdated}},
			InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionChannel}},
			Distinct:         storage.InsightsDimensionIssue,
		})

		counts := map[string]int64{}
		for _, r := range rows {
			counts[r.ChannelID] = r.Count
		}

		assert.Equal(t, map[string]int64{channel1: 2, channel2: 1}, counts)
	})

	t.Run("top N by count", func(t *testing.T) {
		rows := countRows(t, reader, &storage.InsightsCountQuery{
			InsightsFilter:   filter,
			InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionIssue}, Limit: 2},
			OrderByCountDesc: true,
		})

		require.Len(t, rows, 2)
		assert.Equal(t, "i1", rows[0].IssueID)
		assert.Equal(t, int64(4), rows[0].Count)
		assert.Equal(t, "i2", rows[1].IssueID)
		assert.Equal(t, int64(2), rows[1].Count)
	})

	t.Run("no matches returns no rows or a zero total", func(t *testing.T) {
		rows := countRows(t, reader, &storage.InsightsCountQuery{
			InsightsFilter:   storage.InsightsFilter{From: base, To: base.Add(time.Hour), ChannelIDs: []string{uniqueChannelID()}},
			InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionType}},
		})
		assert.Empty(t, rows)
	})
}

// testInsightsCountFilters verifies every filter field.
func testInsightsCountFilters(t *testing.T, reader storage.InsightsReader) {
	sink := client.InsightsSink()
	ctx := context.Background()
	base := insightsTestBase()
	channel := uniqueChannelID()

	matching := storage.InsightsEvent{
		Time: base.Add(time.Minute), Type: storage.InsightsEventIssueMoved, Reason: storage.InsightsReasonUser, ChannelID: channel,
		RelatedChannelID: "C_TARGET", IssueID: "issue-x", CorrelationID: "corr-x", Severity: types.AlertWarning,
		RouteKey: "rk-x", ActorID: "U_X", Host: "h", Author: "a", AlertType: "t", Client: "client-x",
	}
	other := storage.InsightsEvent{Time: base.Add(2 * time.Minute), Type: storage.InsightsEventIssueCreated, ChannelID: channel, Severity: types.AlertError}

	require.NoError(t, sink.WriteInsightsEvents(ctx, []storage.InsightsEvent{matching, other}))

	baseFilter := func() storage.InsightsFilter {
		return storage.InsightsFilter{From: base, To: base.Add(time.Hour), ChannelIDs: []string{channel}}
	}

	tests := []struct {
		name   string
		modify func(f *storage.InsightsFilter)
	}{
		{"types", func(f *storage.InsightsFilter) {
			f.Types = []storage.InsightsEventType{storage.InsightsEventIssueMoved}
		}},
		{"reasons", func(f *storage.InsightsFilter) { f.Reasons = []string{storage.InsightsReasonUser} }},
		{"related channels", func(f *storage.InsightsFilter) { f.RelatedChannelIDs = []string{"C_TARGET"} }},
		{"severities", func(f *storage.InsightsFilter) { f.Severities = []types.AlertSeverity{types.AlertWarning} }},
		{"route keys", func(f *storage.InsightsFilter) { f.RouteKeys = []string{"rk-x"} }},
		{"clients", func(f *storage.InsightsFilter) { f.Clients = []string{"client-x", "client-other"} }},
		{"issue ID", func(f *storage.InsightsFilter) { f.IssueID = "issue-x" }},
		{"correlation ID", func(f *storage.InsightsFilter) { f.CorrelationID = "corr-x" }},
		{"actor ID", func(f *storage.InsightsFilter) { f.ActorID = "U_X" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := baseFilter()
			tt.modify(&f)

			rows := countRows(t, reader, &storage.InsightsCountQuery{InsightsFilter: f})
			require.Len(t, rows, 1)
			assert.Equal(t, int64(1), rows[0].Count)
		})
	}

	t.Run("group by attribute dimensions", func(t *testing.T) {
		f := baseFilter()
		f.Types = []storage.InsightsEventType{storage.InsightsEventIssueMoved}

		rows := countRows(t, reader, &storage.InsightsCountQuery{
			InsightsFilter: f,
			InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{
				storage.InsightsDimensionRelatedChannel, storage.InsightsDimensionSeverity, storage.InsightsDimensionRouteKey,
				storage.InsightsDimensionAlertType, storage.InsightsDimensionHost, storage.InsightsDimensionAuthor,
				storage.InsightsDimensionClient, storage.InsightsDimensionActor, storage.InsightsDimensionCorrelationID,
			}},
		})

		require.Len(t, rows, 1)
		assert.Equal(t, storage.InsightsGroupKey{
			RelatedChannelID: "C_TARGET", Severity: types.AlertWarning, RouteKey: "rk-x", AlertType: "t",
			Host: "h", Author: "a", Client: "client-x", ActorID: "U_X", CorrelationID: "corr-x",
		}, rows[0].InsightsGroupKey)
	})

	t.Run("group by client includes events without a client", func(t *testing.T) {
		rows := countRows(t, reader, &storage.InsightsCountQuery{
			InsightsFilter:   baseFilter(),
			InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionClient}},
		})

		counts := map[string]int64{}
		for _, r := range rows {
			counts[r.Client] = r.Count
		}

		assert.Equal(t, map[string]int64{"client-x": 1, "": 1}, counts)
	})

	t.Run("list with clients filter", func(t *testing.T) {
		f := baseFilter()
		f.Clients = []string{"client-x"}

		page, err := reader.ListInsightsEvents(ctx, &storage.InsightsListQuery{InsightsFilter: f})
		require.NoError(t, err)
		require.Len(t, page.Events, 1)
		assert.Equal(t, "client-x", page.Events[0].Client)
	})
}

// testInsightsValueStats verifies numeric value aggregates.
func testInsightsValueStats(t *testing.T, reader storage.InsightsReader) {
	sink := client.InsightsSink()
	ctx := context.Background()
	base := insightsTestBase()
	channel := uniqueChannelID()

	events := make([]storage.InsightsEvent, 0, 11)
	for i := 1; i <= 10; i++ {
		events = append(events, storage.InsightsEvent{
			Time: base.Add(time.Duration(i) * time.Minute), Type: storage.InsightsEventIssueArchived, ChannelID: channel,
			Reason: storage.InsightsReasonAutoResolved,
			Values: map[string]float64{storage.InsightsValueOpenSeconds: float64(i * 10)},
		})
	}
	// Event without the value is ignored.
	events = append(events, storage.InsightsEvent{Time: base.Add(30 * time.Minute), Type: storage.InsightsEventIssueArchived, ChannelID: channel, Reason: storage.InsightsReasonTerminated})

	require.NoError(t, sink.WriteInsightsEvents(ctx, events))

	query := &storage.InsightsStatsQuery{
		InsightsFilter: storage.InsightsFilter{From: base, To: base.Add(time.Hour), ChannelIDs: []string{channel}},
		ValueKey:       storage.InsightsValueOpenSeconds,
		Aggregates: []storage.InsightsAggregate{
			storage.InsightsAggregateSum, storage.InsightsAggregateAvg, storage.InsightsAggregateMin, storage.InsightsAggregateMax,
			storage.InsightsAggregateP50, storage.InsightsAggregateP90, storage.InsightsAggregateP99,
		},
	}
	require.NoError(t, query.Validate())

	rows, err := reader.InsightsValueStats(ctx, query)
	require.NoError(t, err)
	require.Len(t, rows, 1)

	r := rows[0]
	assert.Equal(t, int64(10), r.Count)
	assert.InDelta(t, 550, r.Values[storage.InsightsAggregateSum], 0.001)
	assert.InDelta(t, 55, r.Values[storage.InsightsAggregateAvg], 0.001)
	assert.InDelta(t, 10, r.Values[storage.InsightsAggregateMin], 0.001)
	assert.InDelta(t, 100, r.Values[storage.InsightsAggregateMax], 0.001)
	assert.InDelta(t, 55, r.Values[storage.InsightsAggregateP50], 0.001)
	assert.InDelta(t, 91, r.Values[storage.InsightsAggregateP90], 0.001)
	assert.InDelta(t, 99.1, r.Values[storage.InsightsAggregateP99], 0.001)

	// Grouped by reason: the terminated event has no value and produces no row.
	query.GroupBy = []storage.InsightsDimension{storage.InsightsDimensionReason}
	query.Aggregates = []storage.InsightsAggregate{storage.InsightsAggregateMax}

	rows, err = reader.InsightsValueStats(ctx, query)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, storage.InsightsReasonAutoResolved, rows[0].Reason)
	assert.InDelta(t, 100, rows[0].Values[storage.InsightsAggregateMax], 0.001)
}

// testInsightsTooManyRows verifies that count and stats queries without an explicit limit fail with
// [storage.ErrInsightsTooManyRows] instead of returning a truncated result, and that an explicit limit truncates.
func testInsightsTooManyRows(t *testing.T, reader storage.InsightsReader) {
	sink := client.InsightsSink()
	ctx := context.Background()
	base := insightsTestBase()
	channel := uniqueChannelID()

	events := make([]storage.InsightsEvent, storage.MaxInsightsRows+1)
	for i := range events {
		events[i] = storage.InsightsEvent{
			Time: base.Add(time.Minute), Type: storage.InsightsEventIssueArchived, ChannelID: channel,
			IssueID: fmt.Sprintf("issue-%05d", i), Values: map[string]float64{storage.InsightsValueAlertCount: 1},
		}
	}

	// One event of another type, so that filtering on the archived type matches exactly the maximum.
	events[storage.MaxInsightsRows].Type = storage.InsightsEventIssueCreated

	require.NoError(t, sink.WriteInsightsEvents(ctx, events))

	filter := storage.InsightsFilter{From: base, To: base.Add(time.Hour), ChannelIDs: []string{channel}}
	grouping := storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionIssue}}

	t.Run("count without limit", func(t *testing.T) {
		_, err := reader.CountInsightsEvents(ctx, &storage.InsightsCountQuery{InsightsFilter: filter, InsightsGrouping: grouping})
		require.ErrorIs(t, err, storage.ErrInsightsTooManyRows)
	})

	t.Run("stats without limit", func(t *testing.T) {
		_, err := reader.InsightsValueStats(ctx, &storage.InsightsStatsQuery{
			InsightsFilter: filter, InsightsGrouping: grouping,
			ValueKey: storage.InsightsValueAlertCount, Aggregates: []storage.InsightsAggregate{storage.InsightsAggregateSum},
		})
		require.ErrorIs(t, err, storage.ErrInsightsTooManyRows)
	})

	t.Run("count with explicit limit truncates", func(t *testing.T) {
		limited := grouping
		limited.Limit = storage.MaxInsightsRows

		rows := countRows(t, reader, &storage.InsightsCountQuery{InsightsFilter: filter, InsightsGrouping: limited})
		assert.Len(t, rows, storage.MaxInsightsRows)
	})

	t.Run("exactly the maximum without limit", func(t *testing.T) {
		rows := countRows(t, reader, &storage.InsightsCountQuery{
			InsightsFilter: withTypes(filter, storage.InsightsEventIssueArchived), InsightsGrouping: grouping,
		})
		assert.Len(t, rows, storage.MaxInsightsRows)
	})
}

// testInsightsLoadOpenIssues verifies loading open issues across channels.
func testInsightsLoadOpenIssues(t *testing.T, reader storage.InsightsReader) {
	ctx := context.Background()
	channel1 := uniqueChannelID()
	channel2 := uniqueChannelID()

	open1 := newTestIssue(newTestAlert(channel1, uuid.New().String()), "")
	open2 := newTestIssue(newTestAlert(channel2, uuid.New().String()), "")
	archived := newTestIssue(newTestAlert(channel1, uuid.New().String()), "")
	archived.Archived = true

	require.NoError(t, client.SaveIssues(ctx, open1, open2, archived))

	issues, err := reader.LoadOpenIssues(ctx, []string{channel1, channel2})
	require.NoError(t, err)
	assert.Len(t, issues, 2)
	assert.Contains(t, issues, open1.ID)
	assert.Contains(t, issues, open2.ID)

	issues, err = reader.LoadOpenIssues(ctx, []string{channel2})
	require.NoError(t, err)
	assert.Len(t, issues, 1)
	assert.Equal(t, open2.CorrelationID, testIssueFromJSON(issues[open2.ID]).CorrelationID)

	// Empty channel list means all channels.
	issues, err = reader.LoadOpenIssues(ctx, nil)
	require.NoError(t, err)
	assert.Contains(t, issues, open1.ID)
	assert.Contains(t, issues, open2.ID)
	assert.NotContains(t, issues, archived.ID)
}

func withTypes(f storage.InsightsFilter, eventTypes ...storage.InsightsEventType) storage.InsightsFilter {
	f.Types = eventTypes
	return f
}

func countRows(t *testing.T, reader storage.InsightsReader, query *storage.InsightsCountQuery) []*storage.InsightsCountRow {
	t.Helper()

	require.NoError(t, query.Validate())

	rows, err := reader.CountInsightsEvents(context.Background(), query)
	require.NoError(t, err)

	return rows
}
