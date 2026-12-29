package insights

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/slackmgr/core/storage"
	"golang.org/x/sync/errgroup"
)

const (
	// MaxChannelLabels is the maximum number of channels that [Service.ChannelLabels] looks up in one call.
	MaxChannelLabels = 1000

	// channelLabelsConcurrency is the number of concurrent channel lookups of [Service.ChannelLabels].
	channelLabelsConcurrency = 8

	// channelLabelsScan is the number of latest channel snapshots that [Service.ChannelLabels] reads per channel,
	// to find one with a label (e.g. a snapshot recorded before the name or recipient was known has none).
	channelLabelsScan = 10
)

// ChannelLabel is the latest known label of a channel, from its channel snapshots
// ([storage.InsightsEventChannelStats]). It names channels that no longer have open issues, and direct messages,
// which have no name.
type ChannelLabel struct {
	ChannelID string `json:"channelId"`

	// Name is the channel name, or for a direct message the name of the recipient. Empty if unknown.
	Name string `json:"name,omitempty"`

	// IsDirectMessage is true if the channel is a direct message between the bot and a user (see
	// [IsDirectMessageChannel]). RecipientUserID and RecipientName are then the user, if known.
	IsDirectMessage bool   `json:"isDirectMessage"`
	RecipientUserID string `json:"recipientUserId,omitempty"`
	RecipientName   string `json:"recipientName,omitempty"`

	// LastSeen is the time of the latest channel snapshot in the time range.
	LastSeen time.Time `json:"lastSeen"`
}

// ChannelLabels returns the latest known label of each channel with channel snapshots in the filter time range,
// ordered by channel ID. Channel snapshots are recorded while a channel has open issues, so this names the channels
// of past activity, including direct messages (by their recipient), which [CurrentState] only does while they have
// open issues. Snapshots recorded before v0.43.0 have no recipient.
//
// Empty ChannelIDs means all channels with snapshots in the time range. It reads the latest snapshots of each
// channel (one indexed query per channel), so callers should cache the result. It fails if more than
// [MaxChannelLabels] channels are selected. Channel snapshots have no client, so a filter with Clients is rejected.
func (s *Service) ChannelLabels(ctx context.Context, f Filter) ([]ChannelLabel, error) {
	if err := s.requireReader(); err != nil {
		return nil, err
	}

	if len(f.Clients) > 0 {
		return nil, errClientsFilterNotSupported
	}

	channelIDs, err := s.snapshotChannels(ctx, f)
	if err != nil {
		return nil, err
	}

	if len(channelIDs) > MaxChannelLabels {
		return nil, fmt.Errorf("too many channels: %d selected, at most %d are allowed", len(channelIDs), MaxChannelLabels)
	}

	var (
		mu     sync.Mutex
		labels = make([]ChannelLabel, 0, len(channelIDs))
	)

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(channelLabelsConcurrency)

	for _, channelID := range channelIDs {
		g.Go(func() error {
			label, err := s.channelLabel(gctx, f, channelID)
			if err != nil || label == nil {
				return err
			}

			mu.Lock()
			labels = append(labels, *label)
			mu.Unlock()

			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}

	sort.Slice(labels, func(i, j int) bool { return labels[i].ChannelID < labels[j].ChannelID })

	return labels, nil
}

// snapshotChannels returns the channels of the filter, or if it has none, the channels with snapshots in its time
// range.
func (s *Service) snapshotChannels(ctx context.Context, f Filter) ([]string, error) {
	if len(f.ChannelIDs) > 0 {
		seen := make(map[string]struct{}, len(f.ChannelIDs))
		channelIDs := make([]string, 0, len(f.ChannelIDs))

		for _, id := range f.ChannelIDs {
			if _, ok := seen[id]; !ok && id != "" {
				seen[id] = struct{}{}
				channelIDs = append(channelIDs, id)
			}
		}

		return channelIDs, nil
	}

	rows, err := s.count(ctx, &storage.InsightsCountQuery{
		InsightsFilter:   withTypes(f.toTypes(), storage.InsightsEventChannelStats),
		InsightsGrouping: storage.InsightsGrouping{GroupBy: []storage.InsightsDimension{storage.InsightsDimensionChannel}},
	})
	if err != nil {
		return nil, err
	}

	channelIDs := make([]string, 0, len(rows))

	for _, r := range rows {
		if r.ChannelID != "" {
			channelIDs = append(channelIDs, r.ChannelID)
		}
	}

	return channelIDs, nil
}

// channelLabel returns the label of a channel from its latest snapshots in the filter time range, or nil if it has
// none. The latest snapshot with a label wins; without one, the label of the latest snapshot is used.
func (s *Service) channelLabel(ctx context.Context, f Filter, channelID string) (*ChannelLabel, error) {
	page, err := s.Events(ctx, &storage.InsightsListQuery{
		InsightsFilter: storage.InsightsFilter{
			From:       f.From,
			To:         f.To,
			ChannelIDs: []string{channelID},
			Types:      []storage.InsightsEventType{storage.InsightsEventChannelStats},
		},
		Limit:      channelLabelsScan,
		Descending: true,
	})
	if err != nil {
		return nil, err
	}

	if page == nil || len(page.Events) == 0 {
		return nil, nil //nolint:nilnil // A channel without snapshots has no label
	}

	label := &ChannelLabel{
		ChannelID:       channelID,
		IsDirectMessage: IsDirectMessageChannel(channelID),
		LastSeen:        page.Events[0].Time,
	}

	for _, e := range page.Events {
		if e == nil {
			continue
		}

		if label.IsDirectMessage {
			if label.RecipientUserID == "" && e.ActorID != "" {
				label.RecipientUserID = e.ActorID
			}

			// The name must belong to the recipient (a direct message always has the same user).
			if e.ActorName != "" && (label.RecipientUserID == "" || e.ActorID == label.RecipientUserID) {
				label.RecipientUserID = e.ActorID
				label.RecipientName = e.ActorName
				label.Name = e.ActorName

				break
			}

			continue
		}

		// The channel ID is used as Detail when the name is unknown.
		if e.Detail != "" && e.Detail != channelID {
			label.Name = e.Detail
			break
		}
	}

	return label, nil
}
