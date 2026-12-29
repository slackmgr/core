package insights

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/slackmgr/core/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// snapshotReader returns fake channel snapshots, newest first per channel, and records the list queries.
func snapshotReader(snapshots map[string][]*storage.InsightsEvent) (*fakeReader, func() []*storage.InsightsListQuery) {
	var (
		mu      sync.Mutex
		queries []*storage.InsightsListQuery
	)

	reader := &fakeReader{
		countFn: func(_ *storage.InsightsCountQuery) []*storage.InsightsCountRow {
			rows := make([]*storage.InsightsCountRow, 0, len(snapshots))
			for ch := range snapshots {
				rows = append(rows, &storage.InsightsCountRow{InsightsGroupKey: storage.InsightsGroupKey{ChannelID: ch}, Count: 1})
			}

			return rows
		},
		listFn: func(q *storage.InsightsListQuery) *storage.InsightsEventPage {
			mu.Lock()
			queries = append(queries, q)
			mu.Unlock()

			events := snapshots[q.ChannelIDs[0]]
			if len(events) > q.Limit {
				events = events[:q.Limit]
			}

			return &storage.InsightsEventPage{Events: events}
		},
	}

	return reader, func() []*storage.InsightsListQuery {
		mu.Lock()
		defer mu.Unlock()

		return slices.Clone(queries)
	}
}

func TestService_ChannelLabels(t *testing.T) {
	t.Parallel()

	t1 := testFrom.Add(time.Hour)
	t0 := testFrom

	stats := func(ch string, ts time.Time, detail, actorID, actorName string) *storage.InsightsEvent {
		return &storage.InsightsEvent{Time: ts, Type: storage.InsightsEventChannelStats, ChannelID: ch, Detail: detail, ActorID: actorID, ActorName: actorName}
	}

	reader, queries := snapshotReader(map[string][]*storage.InsightsEvent{
		"C1": {stats("C1", t1, "alerts-renamed", "", ""), stats("C1", t0, "alerts", "", "")},
		// The latest snapshot has the channel ID as Detail (name unknown): an older name is used.
		"C2": {stats("C2", t1, "C2", "", ""), stats("C2", t0, "team", "", "")},
		"C3": {stats("C3", t1, "C3", "", "")},
		"D1": {stats("D1", t1, "D1", "U1", ""), stats("D1", t0, "Ada Lovelace", "U1", "Ada Lovelace")},
		// Recorded before the recipient was stored.
		"D2": {stats("D2", t1, "D2", "", "")},
	})

	s := New(reader)

	labels, err := s.ChannelLabels(context.Background(), Filter{From: testFrom, To: testTo})
	require.NoError(t, err)

	assert.Equal(t, []ChannelLabel{
		{ChannelID: "C1", Name: "alerts-renamed", LastSeen: t1},
		{ChannelID: "C2", Name: "team", LastSeen: t1},
		{ChannelID: "C3", LastSeen: t1},
		{ChannelID: "D1", Name: "Ada Lovelace", IsDirectMessage: true, RecipientUserID: "U1", RecipientName: "Ada Lovelace", LastSeen: t1},
		{ChannelID: "D2", IsDirectMessage: true, LastSeen: t1},
	}, labels)

	require.Len(t, reader.countQueries, 1)
	assert.Equal(t, []storage.InsightsEventType{storage.InsightsEventChannelStats}, reader.countQueries[0].Types)

	for _, q := range queries() {
		assert.True(t, q.Descending)
		assert.Equal(t, channelLabelsScan, q.Limit)
		assert.Equal(t, []storage.InsightsEventType{storage.InsightsEventChannelStats}, q.Types)
		assert.Equal(t, testFrom, q.From)
		assert.Equal(t, testTo, q.To)
	}
}

func TestService_ChannelLabels_SelectedChannels(t *testing.T) {
	t.Parallel()

	reader, queries := snapshotReader(map[string][]*storage.InsightsEvent{
		"C1": {{Time: testFrom, Type: storage.InsightsEventChannelStats, ChannelID: "C1", Detail: "alerts"}},
		"C2": {{Time: testFrom, Type: storage.InsightsEventChannelStats, ChannelID: "C2", Detail: "other"}},
	})

	s := New(reader)

	labels, err := s.ChannelLabels(context.Background(), Filter{From: testFrom, To: testTo, ChannelIDs: []string{"C1", "C1", "", "C9"}})
	require.NoError(t, err)

	assert.Equal(t, []ChannelLabel{{ChannelID: "C1", Name: "alerts", LastSeen: testFrom}}, labels, "channels without snapshots are left out")
	assert.Empty(t, reader.countQueries, "selected channels need no channel lookup")
	assert.Len(t, queries(), 2, "duplicate and empty channel IDs are skipped")
}

func TestService_ChannelLabels_DirectMessageRecipientMismatch(t *testing.T) {
	t.Parallel()

	reader, _ := snapshotReader(map[string][]*storage.InsightsEvent{
		"D1": {
			{Time: testFrom.Add(time.Hour), Type: storage.InsightsEventChannelStats, ChannelID: "D1", ActorID: "U1"},
			{Time: testFrom, Type: storage.InsightsEventChannelStats, ChannelID: "D1", ActorID: "U2", ActorName: "Someone Else"},
		},
	})

	labels, err := New(reader).ChannelLabels(context.Background(), Filter{From: testFrom, To: testTo})
	require.NoError(t, err)

	require.Len(t, labels, 1)
	assert.Equal(t, "U1", labels[0].RecipientUserID)
	assert.Empty(t, labels[0].RecipientName, "the name of another user is not used")
	assert.Empty(t, labels[0].Name)
}

func TestService_ChannelLabels_Errors(t *testing.T) {
	t.Parallel()

	t.Run("no reader", func(t *testing.T) {
		t.Parallel()

		_, err := New(nil).ChannelLabels(context.Background(), Filter{From: testFrom, To: testTo})
		require.ErrorIs(t, err, storage.ErrInsightsNotSupported)
	})

	t.Run("clients filter", func(t *testing.T) {
		t.Parallel()

		_, err := New(&fakeReader{}).ChannelLabels(context.Background(), Filter{From: testFrom, To: testTo, Clients: []string{"x"}})
		require.ErrorIs(t, err, errClientsFilterNotSupported)
	})

	t.Run("invalid time range", func(t *testing.T) {
		t.Parallel()

		_, err := New(&fakeReader{}).ChannelLabels(context.Background(), Filter{From: testTo, To: testFrom})
		require.ErrorContains(t, err, "invalid query")
	})

	t.Run("reader error", func(t *testing.T) {
		t.Parallel()

		_, err := New(&fakeReader{err: errors.New("db down")}).ChannelLabels(context.Background(), Filter{From: testFrom, To: testTo, ChannelIDs: []string{"C1"}})
		require.ErrorContains(t, err, "db down")
	})

	t.Run("too many channels", func(t *testing.T) {
		t.Parallel()

		channelIDs := make([]string, MaxChannelLabels+1)
		for i := range channelIDs {
			channelIDs[i] = fmt.Sprintf("C%d", i)
		}

		_, err := New(&fakeReader{}).ChannelLabels(context.Background(), Filter{From: testFrom, To: testTo, ChannelIDs: channelIDs})
		require.ErrorContains(t, err, "too many channels")
	})
}
