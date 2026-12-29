package storage_test

import (
	"strings"
	"testing"
	"time"

	"github.com/slackmgr/core/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validFilter() storage.InsightsFilter {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return storage.InsightsFilter{From: from, To: from.Add(24 * time.Hour)}
}

func TestInsightsFilter_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		modify  func(f *storage.InsightsFilter)
		wantErr string
	}{
		{"valid", func(_ *storage.InsightsFilter) {}, ""},
		{"missing from", func(f *storage.InsightsFilter) { f.From = time.Time{} }, "from and to are required"},
		{"missing to", func(f *storage.InsightsFilter) { f.To = time.Time{} }, "from and to are required"},
		{"to equal to from", func(f *storage.InsightsFilter) { f.To = f.From }, "to must be after from"},
		{"range too long", func(f *storage.InsightsFilter) { f.To = f.From.Add(storage.MaxInsightsQueryRange + time.Hour) }, "time range must not exceed"},
		{"too many channels", func(f *storage.InsightsFilter) { f.ChannelIDs = make([]string, storage.MaxInsightsFilterValues+1) }, "too many channel IDs"},
		{"too many clients", func(f *storage.InsightsFilter) { f.Clients = make([]string, storage.MaxInsightsFilterValues+1) }, "too many clients"},
		{"max clients", func(f *storage.InsightsFilter) { f.Clients = make([]string, storage.MaxInsightsFilterValues) }, ""},
		{"too many types", func(f *storage.InsightsFilter) {
			f.Types = make([]storage.InsightsEventType, storage.MaxInsightsFilterValues+1)
		}, "too many types"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := validFilter()
			tt.modify(&f)

			err := f.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
		})
	}
}

func TestInsightsCountQuery_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		query   storage.InsightsCountQuery
		wantErr string
	}{
		{"valid total", storage.InsightsCountQuery{}, ""},
		{"valid bucket", storage.InsightsCountQuery{InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionBucket}, Bucket: time.Hour}}, ""},
		{"valid distinct", storage.InsightsCountQuery{Distinct: storage.InsightsDimensionIssue}, ""},
		{"invalid dimension", storage.InsightsCountQuery{InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{"bogus"}}}, "invalid dimension"},
		{"duplicate dimension", storage.InsightsCountQuery{InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionType, storage.InsightsDimensionType}}}, "duplicate dimension"},
		{"bucket without size", storage.InsightsCountQuery{InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionBucket}}}, "bucket size must be at least"},
		{"minute buckets over a day", storage.InsightsCountQuery{InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionBucket}, Bucket: time.Minute, Limit: 0}}, ""},
		{"size without bucket dimension", storage.InsightsCountQuery{InsightsGrouping: storage.InsightsGrouping{Bucket: time.Hour}}, "only allowed when grouping by bucket"},
		{"negative limit", storage.InsightsCountQuery{InsightsGrouping: storage.InsightsGrouping{Limit: -1}}, "limit must be between"},
		{"limit too high", storage.InsightsCountQuery{InsightsGrouping: storage.InsightsGrouping{Limit: storage.MaxInsightsRows + 1}}, "limit must be between"},
		{"distinct bucket", storage.InsightsCountQuery{Distinct: storage.InsightsDimensionBucket}, "invalid distinct dimension"},
		{"distinct invalid", storage.InsightsCountQuery{Distinct: "bogus"}, "invalid distinct dimension"},
		{"invalid filter", storage.InsightsCountQuery{InsightsFilter: storage.InsightsFilter{}}, "from and to are required"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			q := tt.query
			if tt.name != "invalid filter" {
				q.InsightsFilter = validFilter()
			}

			err := q.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tt.wantErr)
			}
		})
	}

	t.Run("too many buckets over a long range", func(t *testing.T) {
		t.Parallel()

		q := storage.InsightsCountQuery{InsightsFilter: validFilter()}
		q.To = q.From.Add(30 * 24 * time.Hour)
		q.GroupBy = []storage.InsightsDimension{storage.InsightsDimensionBucket}
		q.Bucket = time.Minute
		require.ErrorContains(t, q.Validate(), "too many buckets")
	})
}

func TestInsightsStatsQuery_Validate(t *testing.T) {
	t.Parallel()

	valid := func() storage.InsightsStatsQuery {
		return storage.InsightsStatsQuery{
			InsightsFilter: validFilter(),
			ValueKey:       storage.InsightsValueOpenSeconds,
			Aggregates:     []storage.InsightsAggregate{storage.InsightsAggregateP50},
		}
	}

	q := valid()
	require.NoError(t, q.Validate())

	q = valid()
	q.ValueKey = "Bad-Key"
	require.ErrorContains(t, q.Validate(), "invalid value key")

	q = valid()
	q.ValueKey = strings.Repeat("a", 65)
	require.ErrorContains(t, q.Validate(), "invalid value key")

	q = valid()
	q.Aggregates = nil
	require.ErrorContains(t, q.Validate(), "at least one aggregate")

	q = valid()
	q.Aggregates = []storage.InsightsAggregate{"median"}
	require.ErrorContains(t, q.Validate(), "invalid aggregate")

	q = valid()
	q.GroupBy = []storage.InsightsDimension{"bogus"}
	require.ErrorContains(t, q.Validate(), "invalid dimension")

	q = valid()
	q.From = time.Time{}
	require.ErrorContains(t, q.Validate(), "from and to are required")
}

func TestInsightsListQuery_Validate(t *testing.T) {
	t.Parallel()

	q := storage.InsightsListQuery{InsightsFilter: validFilter()}
	require.NoError(t, q.Validate())
	assert.Equal(t, storage.DefaultInsightsPageSize, q.EffectiveLimit())

	q.Limit = 10
	assert.Equal(t, 10, q.EffectiveLimit())

	q.Limit = storage.MaxInsightsPageSize + 1
	require.ErrorContains(t, q.Validate(), "limit must be between")

	q.Limit = -1
	require.ErrorContains(t, q.Validate(), "limit must be between")

	q = storage.InsightsListQuery{}
	require.ErrorContains(t, q.Validate(), "from and to are required")
}

func TestInsightsGrouping_Helpers(t *testing.T) {
	t.Parallel()

	g := storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionChannel}}
	assert.True(t, g.HasDimension(storage.InsightsDimensionChannel))
	assert.False(t, g.HasDimension(storage.InsightsDimensionType))
	assert.Equal(t, storage.MaxInsightsRows, g.EffectiveLimit())

	g.Limit = 5
	assert.Equal(t, 5, g.EffectiveLimit())
}

func TestInsightsDimensionAndAggregate_IsValid(t *testing.T) {
	t.Parallel()

	for _, d := range []storage.InsightsDimension{
		storage.InsightsDimensionBucket, storage.InsightsDimensionChannel, storage.InsightsDimensionRelatedChannel,
		storage.InsightsDimensionType, storage.InsightsDimensionReason, storage.InsightsDimensionSeverity,
		storage.InsightsDimensionRouteKey, storage.InsightsDimensionAlertType, storage.InsightsDimensionHost,
		storage.InsightsDimensionAuthor, storage.InsightsDimensionClient, storage.InsightsDimensionActor,
		storage.InsightsDimensionCorrelationID, storage.InsightsDimensionIssue,
	} {
		assert.True(t, d.IsValid(), d)
	}

	assert.False(t, storage.InsightsDimension("bogus").IsValid())

	for _, a := range []storage.InsightsAggregate{
		storage.InsightsAggregateSum, storage.InsightsAggregateAvg, storage.InsightsAggregateMin, storage.InsightsAggregateMax,
		storage.InsightsAggregateP50, storage.InsightsAggregateP90, storage.InsightsAggregateP99,
	} {
		assert.True(t, a.IsValid(), a)
	}

	assert.False(t, storage.InsightsAggregate("median").IsValid())
}
