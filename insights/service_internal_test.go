package insights

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeReader is a storage.InsightsReader returning canned results and recording queries.
type fakeReader struct {
	countFn func(q *storage.InsightsCountQuery) []*storage.InsightsCountRow
	statsFn func(q *storage.InsightsStatsQuery) []*storage.InsightsStatsRow
	listFn  func(q *storage.InsightsListQuery) *storage.InsightsEventPage
	issues  map[string]json.RawMessage
	err     error

	countQueries []*storage.InsightsCountQuery
	statsQueries []*storage.InsightsStatsQuery
	loads        atomic.Int32
}

func (f *fakeReader) CountInsightsEvents(_ context.Context, q *storage.InsightsCountQuery) ([]*storage.InsightsCountRow, error) {
	f.countQueries = append(f.countQueries, q)
	if f.err != nil {
		return nil, f.err
	}

	if f.countFn == nil {
		return nil, nil
	}

	return f.countFn(q), nil
}

func (f *fakeReader) InsightsValueStats(_ context.Context, q *storage.InsightsStatsQuery) ([]*storage.InsightsStatsRow, error) {
	f.statsQueries = append(f.statsQueries, q)
	if f.err != nil {
		return nil, f.err
	}

	if f.statsFn == nil {
		return nil, nil
	}

	return f.statsFn(q), nil
}

func (f *fakeReader) ListInsightsEvents(_ context.Context, q *storage.InsightsListQuery) (*storage.InsightsEventPage, error) {
	if f.err != nil {
		return nil, f.err
	}

	if f.listFn == nil {
		return &storage.InsightsEventPage{}, nil
	}

	return f.listFn(q), nil
}

func (f *fakeReader) LoadOpenIssues(_ context.Context, _ []string) (map[string]json.RawMessage, error) {
	f.loads.Add(1)

	if f.err != nil {
		return nil, f.err
	}

	return f.issues, nil
}

var (
	testFrom = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	testTo   = testFrom.Add(24 * time.Hour)
)

func testFilter() Filter {
	return Filter{From: testFrom, To: testTo, ChannelIDs: []string{"C1"}}
}

func row(t storage.InsightsEventType, reason string, n int64) *storage.InsightsCountRow {
	return &storage.InsightsCountRow{InsightsGroupKey: storage.InsightsGroupKey{Type: t, Reason: reason}, Count: n}
}

func TestService_NotSupported(t *testing.T) {
	t.Parallel()

	s := New(nil)
	ctx := context.Background()
	f := testFilter()

	assert.False(t, s.Supported())

	_, err := s.Summary(ctx, f)
	require.ErrorIs(t, err, storage.ErrInsightsNotSupported)
	_, err = s.Series(ctx, SeriesQuery{Filter: f, Bucket: time.Hour, Metrics: []Metric{{Type: storage.InsightsEventIssueCreated}}})
	require.ErrorIs(t, err, storage.ErrInsightsNotSupported)
	_, err = s.OpenIssuesSeries(ctx, f, time.Hour)
	require.ErrorIs(t, err, storage.ErrInsightsNotSupported)
	_, err = s.AlertingIssuesSeries(ctx, f, time.Hour)
	require.ErrorIs(t, err, storage.ErrInsightsNotSupported)
	_, err = s.Breakdown(ctx, f, Metric{Type: storage.InsightsEventIssueCreated}, storage.InsightsDimensionRouteKey, 0)
	require.ErrorIs(t, err, storage.ErrInsightsNotSupported)
	_, err = s.Lifecycle(ctx, f)
	require.ErrorIs(t, err, storage.ErrInsightsNotSupported)
	_, err = s.Flapping(ctx, f, 2, 0)
	require.ErrorIs(t, err, storage.ErrInsightsNotSupported)
	_, err = s.MoveFlows(ctx, f)
	require.ErrorIs(t, err, storage.ErrInsightsNotSupported)
	_, err = s.IssueTimeline(ctx, TimelineQuery{IssueID: "i"})
	require.ErrorIs(t, err, storage.ErrInsightsNotSupported)
	_, err = s.Events(ctx, &storage.InsightsListQuery{})
	require.ErrorIs(t, err, storage.ErrInsightsNotSupported)
	_, err = s.CurrentState(ctx, CurrentStateQuery{})
	require.ErrorIs(t, err, storage.ErrInsightsNotSupported)
}

func TestService_Summary(t *testing.T) {
	t.Parallel()

	reader := &fakeReader{
		countFn: func(q *storage.InsightsCountQuery) []*storage.InsightsCountRow {
			if q.Distinct == storage.InsightsDimensionIssue {
				return []*storage.InsightsCountRow{{Count: 3}}
			}

			return []*storage.InsightsCountRow{
				row(storage.InsightsEventAlertNewIssue, "", 5),
				row(storage.InsightsEventAlertFireAndForget, "", 3),
				row(storage.InsightsEventAlertGrouped, "", 7),
				row(storage.InsightsEventAlertIgnored, storage.InsightsReasonNotNewer, 2),
				row(storage.InsightsEventAlertDropped, storage.InsightsReasonInvalid, 1),
				row(storage.InsightsEventAlertRetried, storage.InsightsReasonDBError, 4),
				row(storage.InsightsEventAlertQueued, "", 20),
				row(storage.InsightsEventAlertFiltered, storage.InsightsReasonIgnoreTerm, 1),
				row(storage.InsightsEventAlertRejected, "rate_limited", 6),
				row(storage.InsightsEventIssueCreated, "", 5),
				row(storage.InsightsEventIssueUpdated, "", 7),
				row(storage.InsightsEventIssueResolved, storage.InsightsReasonUser, 2),
				row(storage.InsightsEventIssueReopened, storage.InsightsReasonAlert, 1),
				row(storage.InsightsEventIssueEscalated, "", 1),
				row(storage.InsightsEventIssueMoved, storage.InsightsReasonEscalation, 1),
				row(storage.InsightsEventIssueArchived, storage.InsightsReasonAutoResolved, 4),
				row(storage.InsightsEventCommandExecuted, "resolve_issue", 2),
				row(storage.InsightsEventCommandFailed, "resolve_issue", 1),
				row(storage.InsightsEventCommandSkipped, "mute_issue", 1),
				row(storage.InsightsEventWebhookSucceeded, "", 3),
				row(storage.InsightsEventWebhookFailed, "", 1),
				row(storage.InsightsEventSlackPostCreated, "alert", 5),
				row(storage.InsightsEventSlackPostUpdated, "alert", 9),
				row(storage.InsightsEventSlackPostDeleted, "", 2),
				row(storage.InsightsEventSlackPostThrottled, "alert", 8),
				row(storage.InsightsEventSlackPostFailed, storage.InsightsReasonInvalidBlocks, 1),
				row(storage.InsightsEventChannelStats, "", 100),
				row("future.type", "", 1),
			}
		},
		statsFn: func(_ *storage.InsightsStatsQuery) []*storage.InsightsStatsRow {
			return []*storage.InsightsStatsRow{{Count: 2, Values: map[storage.InsightsAggregate]float64{storage.InsightsAggregateSum: 42}}}
		},
	}

	sum, err := New(reader).Summary(context.Background(), testFilter())
	require.NoError(t, err)

	assert.Equal(t, int64(17), sum.Alerts.Accepted)
	assert.Equal(t, int64(3), sum.Alerts.FireAndForget)
	assert.Equal(t, int64(2), sum.Alerts.IgnoredByReason[storage.InsightsReasonNotNewer])
	assert.Equal(t, int64(1), sum.Alerts.DroppedByReason[storage.InsightsReasonInvalid])
	assert.Equal(t, int64(4), sum.Alerts.RetriedByReason[storage.InsightsReasonDBError])
	assert.Equal(t, int64(20), sum.Alerts.Queued)
	assert.Equal(t, int64(1), sum.Alerts.FilteredByReason[storage.InsightsReasonIgnoreTerm])
	assert.Equal(t, int64(6), sum.Alerts.RejectedByReason["rate_limited"])

	assert.Equal(t, int64(5), sum.Issues.Created)
	assert.Equal(t, int64(7), sum.Issues.Updates)
	assert.Equal(t, int64(3), sum.Issues.UpdatedIssues)
	assert.Equal(t, int64(2), sum.Issues.ResolvedByReason[storage.InsightsReasonUser])
	assert.Equal(t, int64(1), sum.Issues.ReopenedByReason[storage.InsightsReasonAlert])
	assert.Equal(t, int64(1), sum.Issues.Escalated)
	assert.Equal(t, int64(1), sum.Issues.MovedByReason[storage.InsightsReasonEscalation])
	assert.Equal(t, int64(4), sum.Issues.ArchivedByReason[storage.InsightsReasonAutoResolved])

	assert.Equal(t, CommandCounts{Executed: 2, Failed: 1}, sum.Commands["resolve_issue"])
	assert.Equal(t, CommandCounts{Skipped: 1}, sum.Commands["mute_issue"])
	assert.Equal(t, WebhookSummary{Succeeded: 3, Failed: 1}, sum.Webhooks)
	assert.Equal(t, int64(8), sum.SlackPosts.Throttled)
	assert.Equal(t, int64(1), sum.SlackPosts.FailedByReason[storage.InsightsReasonInvalidBlocks])
	assert.Equal(t, int64(42), sum.LostEvents)

	// The gap query must not be restricted to the selected channels.
	require.Len(t, reader.statsQueries, 1)
	assert.Empty(t, reader.statsQueries[0].ChannelIDs)
	assert.Equal(t, []storage.InsightsEventType{storage.InsightsEventGap}, reader.statsQueries[0].Types)
}

func TestService_Series(t *testing.T) {
	t.Parallel()

	reader := &fakeReader{countFn: func(_ *storage.InsightsCountQuery) []*storage.InsightsCountRow {
		return []*storage.InsightsCountRow{
			{InsightsGroupKey: storage.InsightsGroupKey{Bucket: testFrom, Type: storage.InsightsEventAlertIgnored, Reason: storage.InsightsReasonNotNewer, ChannelID: "C1"}, Count: 2},
			{InsightsGroupKey: storage.InsightsGroupKey{Bucket: testFrom, Type: storage.InsightsEventAlertIgnored, Reason: storage.InsightsReasonAlreadyResolved, ChannelID: "C1"}, Count: 1},
			{InsightsGroupKey: storage.InsightsGroupKey{Bucket: testFrom.Add(2 * time.Hour), Type: storage.InsightsEventIssueCreated, ChannelID: "C2"}, Count: 5},
			{InsightsGroupKey: storage.InsightsGroupKey{Bucket: testTo.Add(time.Hour), Type: storage.InsightsEventIssueCreated}, Count: 9}, // outside range: ignored
		}
	}}

	s := New(reader)
	ctx := context.Background()

	_, err := s.Series(ctx, SeriesQuery{Filter: testFilter(), Bucket: time.Hour})
	require.Error(t, err, "metrics are required")

	series, err := s.Series(ctx, SeriesQuery{
		Filter: testFilter(),
		Bucket: time.Hour,
		Metrics: []Metric{
			{Type: storage.InsightsEventAlertIgnored},
			{Type: storage.InsightsEventAlertIgnored, Reason: storage.InsightsReasonNotNewer},
			{Type: storage.InsightsEventIssueCreated},
			{Type: storage.InsightsEventIssueArchived},
		},
	})
	require.NoError(t, err)

	require.Len(t, series.Buckets, 24)
	assert.Equal(t, testFrom, series.Buckets[0])
	assert.InDelta(t, 3, series.Values["alert.ignored"][0], 0)
	assert.InDelta(t, 2, series.Values["alert.ignored/not_newer"][0], 0)
	assert.InDelta(t, 5, series.Values["issue.created"][2], 0)
	assert.Len(t, series.Values["issue.archived"], 24, "metrics without data are zero-filled")

	q := reader.countQueries[len(reader.countQueries)-1]
	assert.ElementsMatch(t, []storage.InsightsEventType{storage.InsightsEventAlertIgnored, storage.InsightsEventIssueCreated, storage.InsightsEventIssueArchived}, q.Types)
	assert.Equal(t, []storage.InsightsDimension{storage.InsightsDimensionBucket, storage.InsightsDimensionType, storage.InsightsDimensionReason}, q.GroupBy)

	// Without reason metrics, the query is not grouped by reason.
	series, err = s.Series(ctx, SeriesQuery{Filter: testFilter(), Bucket: time.Hour, ByChannel: true, Metrics: []Metric{{Type: storage.InsightsEventIssueCreated}}})
	require.NoError(t, err)
	assert.InDelta(t, 5, series.Values["issue.created@C2"][2], 0)
	assert.Equal(t, []storage.InsightsDimension{storage.InsightsDimensionBucket, storage.InsightsDimensionType, storage.InsightsDimensionChannel},
		reader.countQueries[len(reader.countQueries)-1].GroupBy)
}

func TestService_TooManyRows(t *testing.T) {
	t.Parallel()

	s := New(&fakeReader{err: fmt.Errorf("%w: more than 10000 groups", storage.ErrInsightsTooManyRows)})
	ctx := context.Background()

	_, err := s.Series(ctx, SeriesQuery{Filter: testFilter(), Bucket: time.Minute, ByChannel: true, Metrics: []Metric{{Type: storage.InsightsEventIssueCreated}}})
	require.ErrorIs(t, err, storage.ErrInsightsTooManyRows)

	_, err = s.OpenIssuesSeries(ctx, testFilter(), time.Minute)
	require.ErrorIs(t, err, storage.ErrInsightsTooManyRows)

	_, err = s.AlertingIssuesSeries(ctx, testFilter(), time.Minute)
	require.ErrorIs(t, err, storage.ErrInsightsTooManyRows)
}

func TestAlignBucket(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, 10, 1, 10, 47, 13, 0, time.FixedZone("X", 3600))
	assert.Equal(t, time.Date(2026, 10, 1, 9, 45, 0, 0, time.UTC), alignBucket(ts, 15*time.Minute))
	assert.Equal(t, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), alignBucket(ts, 24*time.Hour))
	assert.Equal(t, ts.UTC(), alignBucket(ts, time.Millisecond))
}

func TestService_ChannelStatsSeries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		valueKey string
		call     func(s *Service, ctx context.Context, f Filter, bucket time.Duration) (*Series, error)
	}{
		{name: "OpenIssuesSeries", valueKey: storage.InsightsValueOpen, call: (*Service).OpenIssuesSeries},
		{name: "AlertingIssuesSeries", valueKey: storage.InsightsValueAlerting, call: (*Service).AlertingIssuesSeries},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reader := &fakeReader{statsFn: func(q *storage.InsightsStatsQuery) []*storage.InsightsStatsRow {
				assert.Equal(t, tt.valueKey, q.ValueKey)
				assert.Equal(t, []storage.InsightsEventType{storage.InsightsEventChannelStats}, q.Types)
				assert.Equal(t, []storage.InsightsDimension{storage.InsightsDimensionBucket, storage.InsightsDimensionChannel}, q.GroupBy)
				assert.Equal(t, time.Hour, q.Bucket)
				assert.Equal(t, []storage.InsightsAggregate{storage.InsightsAggregateMax}, q.Aggregates)
				return []*storage.InsightsStatsRow{
					{InsightsGroupKey: storage.InsightsGroupKey{Bucket: testFrom.Add(time.Hour), ChannelID: "C1"}, Values: map[storage.InsightsAggregate]float64{storage.InsightsAggregateMax: 4}},
					{InsightsGroupKey: storage.InsightsGroupKey{Bucket: testFrom.Add(3 * time.Hour), ChannelID: "C2"}, Values: map[storage.InsightsAggregate]float64{storage.InsightsAggregateMax: 2}},
				}
			}}

			series, err := tt.call(New(reader), context.Background(), testFilter(), time.Hour)
			require.NoError(t, err)
			assert.Len(t, series.Buckets, 24)
			assert.Len(t, series.Values, 2, "one series per channel")
			assert.InDelta(t, 4, series.Values["C1"][1], 0)
			assert.InDelta(t, 0, series.Values["C1"][0], 0)
			assert.InDelta(t, 2, series.Values["C2"][3], 0)
			assert.InDelta(t, 0, series.Values["C2"][1], 0)

			// Channel snapshots have no client, so a clients filter is rejected rather than returning empty series.
			f := testFilter()
			f.Clients = []string{"prometheus"}
			_, err = tt.call(New(reader), context.Background(), f, time.Hour)
			require.ErrorIs(t, err, errClientsFilterNotSupported)
			assert.Len(t, reader.statsQueries, 1, "no query is run")
		})
	}
}

func TestService_ClientsFilterIsPassedToQueries(t *testing.T) {
	t.Parallel()

	f := testFilter()
	f.Clients = []string{"prometheus", "grafana"}

	reader := &fakeReader{}
	s := New(reader)

	_, err := s.Summary(context.Background(), f)
	require.NoError(t, err)
	_, err = s.Series(context.Background(), SeriesQuery{Filter: f, Bucket: time.Hour, Metrics: []Metric{{Type: storage.InsightsEventIssueCreated}}})
	require.NoError(t, err)
	_, err = s.Breakdown(context.Background(), f, Metric{Type: storage.InsightsEventIssueCreated}, storage.InsightsDimensionClient, 0)
	require.NoError(t, err)
	_, err = s.Lifecycle(context.Background(), f)
	require.NoError(t, err)
	_, err = s.Flapping(context.Background(), f, 1, 0)
	require.NoError(t, err)
	_, err = s.MoveFlows(context.Background(), f)
	require.NoError(t, err)

	require.NotEmpty(t, reader.countQueries)

	for _, q := range reader.countQueries {
		if slices.Equal(q.Types, []storage.InsightsEventType{storage.InsightsEventGap}) {
			continue // gap events are not client specific
		}

		assert.Equal(t, f.Clients, q.Clients, "count query for %v", q.Types)
	}

	for _, q := range reader.statsQueries {
		if slices.Equal(q.Types, []storage.InsightsEventType{storage.InsightsEventGap}) {
			assert.Empty(t, q.Clients, "gap events are counted across all clients")
			continue
		}

		assert.Equal(t, f.Clients, q.Clients, "stats query for %v", q.Types)
	}
}

func TestService_Breakdown(t *testing.T) {
	t.Parallel()

	dims := []storage.InsightsDimension{
		storage.InsightsDimensionChannel, storage.InsightsDimensionRelatedChannel, storage.InsightsDimensionType,
		storage.InsightsDimensionReason, storage.InsightsDimensionSeverity, storage.InsightsDimensionRouteKey,
		storage.InsightsDimensionAlertType, storage.InsightsDimensionHost, storage.InsightsDimensionAuthor, storage.InsightsDimensionClient,
		storage.InsightsDimensionActor, storage.InsightsDimensionCorrelationID, storage.InsightsDimensionIssue,
	}

	key := storage.InsightsGroupKey{
		ChannelID: "channel", RelatedChannelID: "related_channel", Type: "type", Reason: "reason", Severity: "severity",
		RouteKey: "route_key", AlertType: "alert_type", Host: "host", Author: "author", Client: "client", ActorID: "actor",
		CorrelationID: "correlation_id", IssueID: "issue",
	}

	reader := &fakeReader{countFn: func(_ *storage.InsightsCountQuery) []*storage.InsightsCountRow {
		return []*storage.InsightsCountRow{{InsightsGroupKey: key, Count: 7}}
	}}
	s := New(reader)

	for _, d := range dims {
		counts, err := s.Breakdown(context.Background(), testFilter(), Metric{Type: storage.InsightsEventAlertDropped, Reason: "x"}, d, 0)
		require.NoError(t, err)
		require.Len(t, counts, 1)
		assert.Equal(t, Count{Key: string(d), Count: 7}, counts[0])

		q := reader.countQueries[len(reader.countQueries)-1]
		assert.Equal(t, DefaultTopN, q.Limit)
		assert.True(t, q.OrderByCountDesc)
		assert.Equal(t, []string{"x"}, q.Reasons)
	}

	_, err := s.Breakdown(context.Background(), testFilter(), Metric{Type: storage.InsightsEventAlertDropped}, storage.InsightsDimensionBucket, 5)
	require.Error(t, err)
	assert.Empty(t, groupKeyValue(key, storage.InsightsDimensionBucket))
}

func TestService_Lifecycle(t *testing.T) {
	t.Parallel()

	reader := &fakeReader{
		countFn: func(_ *storage.InsightsCountQuery) []*storage.InsightsCountRow {
			return []*storage.InsightsCountRow{
				row("", storage.InsightsReasonAutoResolved, 6),
				row("", storage.InsightsReasonUserResolved, 4),
			}
		},
		statsFn: func(q *storage.InsightsStatsQuery) []*storage.InsightsStatsRow {
			if q.ValueKey == storage.InsightsValueNotified {
				return []*storage.InsightsStatsRow{{Count: 10, Values: map[storage.InsightsAggregate]float64{storage.InsightsAggregateSum: 8}}}
			}

			if q.ValueKey == storage.InsightsValueTimeToFirstInvestigationSeconds {
				return nil
			}

			return []*storage.InsightsStatsRow{{Count: 10, Values: map[storage.InsightsAggregate]float64{
				storage.InsightsAggregateAvg: 1, storage.InsightsAggregateP50: 2, storage.InsightsAggregateP90: 3,
				storage.InsightsAggregateP99: 4, storage.InsightsAggregateMax: 5,
			}}}
		},
	}

	stats, err := New(reader).Lifecycle(context.Background(), testFilter())
	require.NoError(t, err)

	assert.Equal(t, int64(10), stats.Archived)
	assert.Equal(t, int64(6), stats.ByResolution[storage.InsightsReasonAutoResolved])
	assert.Equal(t, ValueStats{Count: 10, Avg: 1, P50: 2, P90: 3, P99: 4, Max: 5}, stats.OpenSeconds)
	assert.Equal(t, ValueStats{Count: 10, Avg: 1, P50: 2, P90: 3, P99: 4, Max: 5}, stats.TimeToResolveSeconds)
	assert.Equal(t, ValueStats{}, stats.TimeToFirstInvestigationSeconds)
	assert.Equal(t, int64(8), stats.Notified)

	for _, q := range reader.statsQueries {
		assert.Equal(t, []storage.InsightsEventType{storage.InsightsEventIssueArchived}, q.Types)
	}
}

func TestService_Flapping(t *testing.T) {
	t.Parallel()

	reader := &fakeReader{countFn: func(q *storage.InsightsCountQuery) []*storage.InsightsCountRow {
		assert.Equal(t, []storage.InsightsEventType{storage.InsightsEventIssueReopened}, q.Types)
		return []*storage.InsightsCountRow{
			{InsightsGroupKey: storage.InsightsGroupKey{IssueID: "a", ChannelID: "C1", CorrelationID: "ca"}, Count: 5},
			{InsightsGroupKey: storage.InsightsGroupKey{IssueID: "b"}, Count: 2},
			{InsightsGroupKey: storage.InsightsGroupKey{IssueID: "c"}, Count: 1},
		}
	}}

	result, err := New(reader).Flapping(context.Background(), testFilter(), 2, 3)
	require.NoError(t, err)
	assert.Equal(t, []IssueCount{{IssueID: "a", ChannelID: "C1", CorrelationID: "ca", Count: 5}, {IssueID: "b", Count: 2}}, result)

	result, err = New(reader).Flapping(context.Background(), testFilter(), 0, 0)
	require.NoError(t, err)
	assert.Len(t, result, 3, "minimum is at least one reopen")
}

func TestService_MoveFlows(t *testing.T) {
	t.Parallel()

	reader := &fakeReader{countFn: func(q *storage.InsightsCountQuery) []*storage.InsightsCountRow {
		if len(q.RelatedChannelIDs) > 0 {
			// Incoming moves to C1, including the C1 -> C1-like duplicate between selected channels.
			return []*storage.InsightsCountRow{
				{InsightsGroupKey: storage.InsightsGroupKey{ChannelID: "C9", RelatedChannelID: "C1", Reason: storage.InsightsReasonUser}, Count: 1},
			}
		}

		return []*storage.InsightsCountRow{
			{InsightsGroupKey: storage.InsightsGroupKey{ChannelID: "C1", RelatedChannelID: "C2", Reason: storage.InsightsReasonEscalation}, Count: 3},
			{InsightsGroupKey: storage.InsightsGroupKey{ChannelID: "C9", RelatedChannelID: "C1", Reason: storage.InsightsReasonUser}, Count: 1},
		}
	}}

	flows, err := New(reader).MoveFlows(context.Background(), testFilter())
	require.NoError(t, err)
	assert.Equal(t, []MoveFlow{
		{SourceChannelID: "C1", TargetChannelID: "C2", Reason: storage.InsightsReasonEscalation, Count: 3},
		{SourceChannelID: "C9", TargetChannelID: "C1", Reason: storage.InsightsReasonUser, Count: 1},
	}, flows)
	assert.Len(t, reader.countQueries, 2)

	// Without channel filter, only one query is needed.
	reader.countQueries = nil
	_, err = New(reader).MoveFlows(context.Background(), Filter{From: testFrom, To: testTo})
	require.NoError(t, err)
	assert.Len(t, reader.countQueries, 1)

	// The clients filter also applies to incoming moves.
	reader.countQueries = nil
	f := testFilter()
	f.Clients = []string{"prometheus"}
	_, err = New(reader).MoveFlows(context.Background(), f)
	require.NoError(t, err)
	require.Len(t, reader.countQueries, 2)
	assert.Equal(t, []string{"prometheus"}, reader.countQueries[1].Clients)
	assert.Equal(t, []string{"C1"}, reader.countQueries[1].RelatedChannelIDs)
}

func TestService_IssueTimelineAndEvents(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)

	var got *storage.InsightsListQuery

	reader := &fakeReader{listFn: func(q *storage.InsightsListQuery) *storage.InsightsEventPage {
		got = q
		return &storage.InsightsEventPage{Events: []*storage.InsightsEvent{{Type: storage.InsightsEventIssueCreated}}}
	}}
	s := New(reader, WithClock(func() time.Time { return now }))

	_, err := s.IssueTimeline(context.Background(), TimelineQuery{})
	require.Error(t, err)

	page, err := s.IssueTimeline(context.Background(), TimelineQuery{IssueID: "issue-1", Limit: 5, Cursor: "c"})
	require.NoError(t, err)
	assert.Len(t, page.Events, 1)
	assert.Equal(t, "issue-1", got.IssueID)
	assert.Equal(t, now.Add(time.Minute), got.To)
	assert.Equal(t, now.Add(time.Minute).Add(-DefaultTimelineRange), got.From)
	assert.Equal(t, 5, got.Limit)
	assert.Equal(t, "c", got.Cursor)
	assert.False(t, got.Descending)

	_, err = s.Events(context.Background(), &storage.InsightsListQuery{})
	require.ErrorContains(t, err, "invalid query")
}

func TestService_ReaderErrorsPropagate(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	s := New(&fakeReader{err: boom})
	ctx := context.Background()
	f := testFilter()

	_, err := s.Summary(ctx, f)
	require.ErrorIs(t, err, boom)
	_, err = s.Series(ctx, SeriesQuery{Filter: f, Bucket: time.Hour, Metrics: []Metric{{Type: storage.InsightsEventIssueCreated}}})
	require.ErrorIs(t, err, boom)
	_, err = s.OpenIssuesSeries(ctx, f, time.Hour)
	require.ErrorIs(t, err, boom)
	_, err = s.AlertingIssuesSeries(ctx, f, time.Hour)
	require.ErrorIs(t, err, boom)
	_, err = s.Lifecycle(ctx, f)
	require.ErrorIs(t, err, boom)
	_, err = s.Flapping(ctx, f, 1, 1)
	require.ErrorIs(t, err, boom)
	_, err = s.MoveFlows(ctx, f)
	require.ErrorIs(t, err, boom)
	_, err = s.Breakdown(ctx, f, Metric{Type: storage.InsightsEventIssueCreated}, storage.InsightsDimensionHost, 1)
	require.ErrorIs(t, err, boom)
	_, err = s.IssueTimeline(ctx, TimelineQuery{IssueID: "x"})
	require.ErrorIs(t, err, boom)
	_, err = s.CurrentState(ctx, CurrentStateQuery{})
	require.ErrorIs(t, err, boom)

	// Invalid queries are rejected before reaching the reader.
	_, err = s.Summary(ctx, Filter{})
	require.ErrorContains(t, err, "invalid query")
	_, err = s.OpenIssuesSeries(ctx, Filter{}, time.Hour)
	require.ErrorContains(t, err, "invalid query")
	_, err = s.AlertingIssuesSeries(ctx, Filter{}, time.Hour)
	require.ErrorContains(t, err, "invalid query")
}

// --- current state ---

func issueJSON(t *testing.T, mutate func(i *models.Issue)) json.RawMessage {
	t.Helper()

	alert := &models.Alert{Alert: types.Alert{
		SlackChannelID:       "C1",
		CorrelationID:        "corr",
		Header:               "Header",
		Severity:             types.AlertError,
		RouteKey:             "rk",
		Timestamp:            testFrom,
		IssueFollowUpEnabled: true,
		AutoResolveSeconds:   3600,
	}, SlackChannelName: "alerts"}

	issue := models.NewIssue(alert, &types.NoopLogger{})
	issue.Created = testFrom
	issue.LastAlertReceived = testFrom
	issue.ResolveTime = testFrom.Add(100 * 24 * time.Hour)

	if mutate != nil {
		mutate(issue)
	}

	body, err := json.Marshal(issue)
	require.NoError(t, err)

	return body
}

func TestService_CurrentState(t *testing.T) {
	t.Parallel()

	now := testFrom.Add(48 * time.Hour)

	reader := &fakeReader{issues: map[string]json.RawMessage{
		"old": issueJSON(t, func(i *models.Issue) {
			i.ID = "old"
			i.Created = testFrom.Add(-time.Hour)
			i.AlertCount = 3
		}),
		"fresh": issueJSON(t, func(i *models.Issue) {
			i.ID = "fresh"
			i.LastAlert.Severity = types.AlertWarning
			i.LastAlertReceived = now.Add(-time.Minute)
			i.Created = now.Add(-time.Hour)
			i.AlertCount = 10
			i.IsEmojiMuted = true
			i.IsEmojiInvestigated = true
			i.InvestigatedByUser = "Jane"
			i.LastAlert.SlackChannelName = "alerts-renamed"
		}),
		"auto-resolved": issueJSON(t, func(i *models.Issue) {
			i.ID = "auto-resolved"
			i.ResolveTime = now.Add(-time.Hour)
			i.LastAlert.SlackChannelID = "C2"
			i.IsEscalated = true
			i.IsMoved = true
		}),
		"archived": issueJSON(t, func(i *models.Issue) {
			i.ID = "archived"
			i.Archived = true
		}),
		// Fire-and-forget issues are never counted, even though this one would top every list.
		"fire-and-forget": issueJSON(t, func(i *models.Issue) {
			i.ID = "fire-and-forget"
			i.LastAlert.IssueFollowUpEnabled = false
			i.LastAlert.SlackChannelID = "C3"
			i.Created = testFrom.Add(-48 * time.Hour)
			i.AlertCount = 100
		}),
	}}

	s := New(reader, WithClock(func() time.Time { return now }), WithCurrentStateCacheTTL(time.Minute))

	state, err := s.CurrentState(context.Background(), CurrentStateQuery{IncludeIssues: true, TopN: 1})
	require.NoError(t, err)

	assert.Equal(t, now, state.GeneratedAt)
	assert.Equal(t, 3, state.Totals.Open)
	assert.Equal(t, 2, state.Totals.Alerting)
	assert.Equal(t, 1, state.Totals.Resolved)
	assert.Equal(t, 1, state.Totals.Muted)
	assert.Equal(t, 1, state.Totals.Investigated)
	assert.Equal(t, 1, state.Totals.Escalated)
	assert.Equal(t, 1, state.Totals.Moved)
	assert.Equal(t, 1, state.Totals.Stale, "the old issue has had no alerts for 48h")
	assert.Equal(t, map[types.AlertSeverity]int{types.AlertError: 1, types.AlertWarning: 1}, state.Totals.BySeverity)

	require.Len(t, state.Channels, 2)
	assert.Equal(t, "C1", state.Channels[0].ChannelID, "channel with most alerting issues first")
	assert.Equal(t, 2, state.Channels[0].Alerting)
	assert.Contains(t, []string{"alerts", "alerts-renamed"}, state.Channels[0].ChannelName)
	assert.Equal(t, "C2", state.Channels[1].ChannelID)
	assert.Equal(t, 1, state.Channels[1].Resolved)

	require.Len(t, state.Oldest, 1)
	assert.Equal(t, "old", state.Oldest[0].ID)
	require.Len(t, state.Stale, 1)
	assert.Equal(t, "old", state.Stale[0].ID)
	require.Len(t, state.MostAlerts, 1)
	assert.Equal(t, "fresh", state.MostAlerts[0].ID)
	assert.Equal(t, "Jane", state.MostAlerts[0].InvestigatedBy)

	require.Len(t, state.Issues, 3)

	var resolved OpenIssue
	for _, i := range state.Issues {
		if i.ID == "auto-resolved" {
			resolved = i
		}
	}

	assert.True(t, resolved.Resolved)
	assert.Equal(t, storage.InsightsReasonAutoResolved, resolved.ResolvedBy)

	// Cached: the reader is not called again within the TTL.
	_, err = s.CurrentState(context.Background(), CurrentStateQuery{IncludeIssues: true, TopN: 1})
	require.NoError(t, err)
	assert.Equal(t, int32(1), reader.loads.Load())

	// A different query is not served from the cache.
	_, err = s.CurrentState(context.Background(), CurrentStateQuery{ChannelIDs: []string{"C1"}})
	require.NoError(t, err)
	assert.Equal(t, int32(2), reader.loads.Load())
}

func TestService_CurrentState_Clients(t *testing.T) {
	t.Parallel()

	now := testFrom.Add(time.Hour)

	reader := &fakeReader{issues: map[string]json.RawMessage{
		"prom": issueJSON(t, func(i *models.Issue) {
			i.ID = "prom"
			i.LastAlert.Client = "prometheus"
			i.LastAlert.Username = "Prometheus Bot"
		}),
		"grafana": issueJSON(t, func(i *models.Issue) {
			i.ID = "grafana"
			i.LastAlert.Username = "Grafana"
			i.LastAlert.SlackChannelID = "C2"
		}),
		"unknown": issueJSON(t, func(i *models.Issue) {
			i.ID = "unknown"
		}),
	}}

	s := New(reader, WithClock(func() time.Time { return now }), WithCurrentStateCacheTTL(time.Minute))

	state, err := s.CurrentState(context.Background(), CurrentStateQuery{IncludeIssues: true})
	require.NoError(t, err)

	clients := map[string]string{}
	usernames := map[string]string{}

	for _, i := range state.Issues {
		clients[i.ID] = i.Client
		usernames[i.ID] = i.Username
	}

	assert.Equal(t, map[string]string{"prom": "prometheus", "grafana": "Grafana", "unknown": types.UnknownClient}, clients)
	assert.Equal(t, map[string]string{"prom": "Prometheus Bot", "grafana": "Grafana", "unknown": ""}, usernames)

	// Clients filter: matches the effective client, and leaves out channels without matching issues.
	state, err = s.CurrentState(context.Background(), CurrentStateQuery{IncludeIssues: true, Clients: []string{"prometheus", types.UnknownClient}})
	require.NoError(t, err)
	assert.Equal(t, 2, state.Totals.Open)
	require.Len(t, state.Channels, 1)
	assert.Equal(t, "C1", state.Channels[0].ChannelID)

	ids := make([]string, 0, len(state.Issues))
	for _, i := range state.Issues {
		ids = append(ids, i.ID)
	}

	assert.ElementsMatch(t, []string{"prom", "unknown"}, ids)

	// Different client filters are cached separately.
	state, err = s.CurrentState(context.Background(), CurrentStateQuery{IncludeIssues: true, Clients: []string{"Grafana"}})
	require.NoError(t, err)
	require.Len(t, state.Issues, 1)
	assert.Equal(t, "grafana", state.Issues[0].ID)
	assert.Equal(t, int32(3), reader.loads.Load())
}

func TestService_CurrentState_DirectMessages(t *testing.T) {
	t.Parallel()

	now := testFrom.Add(time.Hour)

	dm := func(id string, mutate func(i *models.Issue)) json.RawMessage {
		return issueJSON(t, func(i *models.Issue) {
			i.ID = id
			i.CorrelationID = id
			i.LastAlert.SlackChannelID = "D1"
			i.LastAlert.SlackChannelName = ""
			i.LastAlert.RouteChannelID = "C9"
			i.LastAlert.HandoffChannelID = "C9"

			if mutate != nil {
				mutate(i)
			}
		})
	}

	reader := &fakeReader{issues: map[string]json.RawMessage{
		"dm": dm("dm", func(i *models.Issue) {
			i.LastAlert.RecipientUserID = "U1"
			i.LastAlert.RecipientName = "Ada Lovelace"
		}),
		// Stored before the recipient fields were added: still a direct message.
		"dm-legacy": dm("dm-legacy", func(i *models.Issue) {
			i.LastAlert.RouteChannelID = ""
			i.LastAlert.HandoffChannelID = ""
		}),
		"handed-off": dm("handed-off", func(i *models.Issue) {
			i.LastAlert.SlackChannelID = "C9"
			i.LastAlert.SlackChannelName = "team"
			i.LastAlert.RecipientUserID = "U2"
			i.LastAlert.RecipientName = "Grace Hopper"
			i.IsMoved = true
			i.MoveReason = models.MoveIssueReasonHandoff
		}),
		"channel": issueJSON(t, func(i *models.Issue) {
			i.ID = "channel"
			i.LastAlert.SlackChannelID = "C9"
			i.LastAlert.SlackChannelName = "team"
		}),
	}}

	s := New(reader, WithClock(func() time.Time { return now }), WithCurrentStateCacheTTL(time.Minute))

	state, err := s.CurrentState(context.Background(), CurrentStateQuery{IncludeIssues: true})
	require.NoError(t, err)

	issues := map[string]OpenIssue{}
	for _, i := range state.Issues {
		issues[i.ID] = i
	}

	assert.True(t, issues["dm"].IsDirectMessage)
	assert.False(t, issues["dm"].HandedOff)
	assert.Equal(t, "U1", issues["dm"].RecipientUserID)
	assert.Equal(t, "Ada Lovelace", issues["dm"].RecipientName)
	assert.Equal(t, "C9", issues["dm"].RouteChannelID)
	assert.Equal(t, "C9", issues["dm"].HandoffChannelID)

	assert.True(t, issues["dm-legacy"].IsDirectMessage)
	assert.Empty(t, issues["dm-legacy"].RecipientUserID)

	assert.False(t, issues["handed-off"].IsDirectMessage)
	assert.True(t, issues["handed-off"].HandedOff)
	assert.Equal(t, "U2", issues["handed-off"].RecipientUserID, "the recipient is kept after the handoff")
	assert.Equal(t, "C9", issues["handed-off"].RouteChannelID)

	assert.False(t, issues["channel"].IsDirectMessage)
	assert.Empty(t, issues["channel"].RecipientUserID)
	assert.Empty(t, issues["channel"].RouteChannelID)

	channels := map[string]ChannelState{}
	for _, ch := range state.Channels {
		channels[ch.ChannelID] = ch
	}

	require.Len(t, channels, 2)
	assert.True(t, channels["D1"].IsDirectMessage)
	assert.Equal(t, "U1", channels["D1"].RecipientUserID, "a legacy issue does not blank the recipient")
	assert.Equal(t, "Ada Lovelace", channels["D1"].RecipientName)
	assert.Equal(t, 2, channels["D1"].Open)

	assert.False(t, channels["C9"].IsDirectMessage)
	assert.Empty(t, channels["C9"].RecipientUserID, "a handed off issue does not label the channel")
	assert.Equal(t, "team", channels["C9"].ChannelName)
}

func TestIsDirectMessageChannel(t *testing.T) {
	t.Parallel()

	assert.True(t, IsDirectMessageChannel("D0123456789"))
	assert.False(t, IsDirectMessageChannel("C0123456789"))
	assert.False(t, IsDirectMessageChannel("G0123456789"))
	assert.False(t, IsDirectMessageChannel(""))
}

func TestCurrentStateCacheKey(t *testing.T) {
	t.Parallel()

	key := currentStateCacheKey

	assert.Equal(t, key(CurrentStateQuery{ChannelIDs: []string{"C1", "C2"}, Clients: []string{"a", "b"}}),
		key(CurrentStateQuery{ChannelIDs: []string{"C2", "C1"}, Clients: []string{"b", "a"}}), "order does not matter")
	assert.NotEqual(t, key(CurrentStateQuery{Clients: []string{"a,b"}}), key(CurrentStateQuery{Clients: []string{"a", "b"}}),
		"separators in client names cannot make queries collide")
	assert.NotEqual(t, key(CurrentStateQuery{ChannelIDs: []string{"a"}}), key(CurrentStateQuery{Clients: []string{"a"}}))
}

// TestService_CurrentState_DBFallbackClient verifies that the client of the last alert survives a real DB round
// trip (opaque issue JSON) and is returned by CurrentState with the WithDB fallback.
func TestService_CurrentState_DBFallbackClient(t *testing.T) {
	t.Parallel()

	db := storage.NewInMemoryDB()

	withClient := &models.Alert{Alert: types.Alert{
		SlackChannelID: "C1", CorrelationID: "corr-1", Header: "h", Severity: types.AlertError, Timestamp: testFrom,
		Client: "prometheus", Username: "Prometheus Bot", IssueFollowUpEnabled: true, AutoResolveSeconds: 3600,
	}}
	withoutClient := &models.Alert{Alert: types.Alert{
		SlackChannelID: "C1", CorrelationID: "corr-2", Header: "h", Severity: types.AlertError, Timestamp: testFrom,
		Username: "Grafana", IssueFollowUpEnabled: true, AutoResolveSeconds: 3600,
	}}

	for _, alert := range []*models.Alert{withClient, withoutClient} {
		require.NoError(t, db.SaveIssue(context.Background(), models.NewIssue(alert, &types.NoopLogger{})))
	}

	s := New(nil, WithDB(db), WithClock(func() time.Time { return testFrom.Add(time.Minute) }))

	state, err := s.CurrentState(context.Background(), CurrentStateQuery{IncludeIssues: true, Clients: []string{"prometheus", "Grafana"}})
	require.NoError(t, err)
	require.Len(t, state.Issues, 2)

	got := map[string]string{}
	for _, i := range state.Issues {
		got[i.CorrelationID] = i.Client + "/" + i.Username
	}

	assert.Equal(t, map[string]string{"corr-1": "prometheus/Prometheus Bot", "corr-2": "Grafana/Grafana"}, got)
}

func TestService_CurrentState_CacheExpiry(t *testing.T) {
	t.Parallel()

	now := testFrom
	reader := &fakeReader{issues: map[string]json.RawMessage{}}
	s := New(reader, WithClock(func() time.Time { return now }), WithCurrentStateCacheTTL(time.Second))

	_, err := s.CurrentState(context.Background(), CurrentStateQuery{})
	require.NoError(t, err)

	now = now.Add(2 * time.Second)

	state, err := s.CurrentState(context.Background(), CurrentStateQuery{})
	require.NoError(t, err)
	assert.Equal(t, int32(2), reader.loads.Load())
	assert.Empty(t, state.Channels)
	assert.NotNil(t, state.Oldest)

	// Caching disabled.
	s = New(reader, WithCurrentStateCacheTTL(0))
	_, _ = s.CurrentState(context.Background(), CurrentStateQuery{})
	_, _ = s.CurrentState(context.Background(), CurrentStateQuery{})
	assert.Equal(t, int32(4), reader.loads.Load())
}

func TestService_CurrentState_DecodeError(t *testing.T) {
	t.Parallel()

	s := New(&fakeReader{issues: map[string]json.RawMessage{"bad": json.RawMessage(`{"id":"bad"}`)}})
	_, err := s.CurrentState(context.Background(), CurrentStateQuery{})
	require.ErrorContains(t, err, "no last alert")

	s = New(&fakeReader{issues: map[string]json.RawMessage{"bad": json.RawMessage(`{`)}})
	_, err = s.CurrentState(context.Background(), CurrentStateQuery{})
	require.Error(t, err)
}

// stubDB is a IssueReader with open issues per channel, for the current state fallback.
type stubDB struct {
	storage.InMemoryDB

	channels []string
	issues   map[string]map[string]json.RawMessage
	err      error
}

func (d *stubDB) FindActiveChannels(_ context.Context) ([]string, error) {
	return d.channels, d.err
}

func (d *stubDB) LoadOpenIssuesInChannel(_ context.Context, channelID string) (map[string]json.RawMessage, error) {
	return d.issues[channelID], d.err
}

func TestService_CurrentState_DBFallback(t *testing.T) {
	t.Parallel()

	db := &stubDB{
		channels: []string{"C1", "C2"},
		issues: map[string]map[string]json.RawMessage{
			"C1": {"a": issueJSON(t, func(i *models.Issue) { i.ID = "a" })},
			"C2": {"b": issueJSON(t, func(i *models.Issue) { i.ID = "b"; i.LastAlert.SlackChannelID = "C2" })},
		},
	}

	s := NewFromDB(db, WithClock(func() time.Time { return testFrom.Add(time.Hour) }))
	assert.False(t, s.Supported(), "the stub DB has no insights reader")

	state, err := s.CurrentState(context.Background(), CurrentStateQuery{})
	require.NoError(t, err)
	assert.Equal(t, 2, state.Totals.Open)

	state, err = s.CurrentState(context.Background(), CurrentStateQuery{ChannelIDs: []string{"C2"}})
	require.NoError(t, err)
	assert.Equal(t, 1, state.Totals.Open)

	db.err = errors.New("boom")
	_, err = New(nil, WithDB(db), WithCurrentStateCacheTTL(0)).CurrentState(context.Background(), CurrentStateQuery{})
	require.ErrorIs(t, err, db.err)
	_, err = New(nil, WithDB(db), WithCurrentStateCacheTTL(0)).CurrentState(context.Background(), CurrentStateQuery{ChannelIDs: []string{"C1"}})
	require.ErrorIs(t, err, db.err)
}

// providerDB is a IssueReader that provides an insights reader.
type providerDB struct {
	storage.InMemoryDB

	reader storage.InsightsReader
}

func (d *providerDB) InsightsReader() storage.InsightsReader { //nolint:ireturn // Mandated by storage.InsightsReaderProvider
	return d.reader
}

func TestNewFromDB_UsesProvidedReader(t *testing.T) {
	t.Parallel()

	s := NewFromDB(&providerDB{reader: &fakeReader{}})
	assert.True(t, s.Supported())

	s = NewFromDB(&providerDB{})
	assert.False(t, s.Supported(), "a nil reader from the provider means not supported")
}

func TestMetric_String(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "issue.created", Metric{Type: storage.InsightsEventIssueCreated}.String())
	assert.Equal(t, "alert.ignored/not_newer", Metric{Type: storage.InsightsEventAlertIgnored, Reason: storage.InsightsReasonNotNewer}.String())
}
