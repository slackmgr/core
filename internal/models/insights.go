package models

import (
	"time"

	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
)

// InsightsEvent returns an insights event of the given type and reason, describing this alert as processed
// in channelID. RelatedChannelID is set to the original channel if the alert was redirected by a move mapping.
func (a *Alert) InsightsEvent(eventType storage.InsightsEventType, reason, channelID string) storage.InsightsEvent {
	e := storage.InsightsEvent{
		Type:          eventType,
		Reason:        reason,
		ChannelID:     channelID,
		CorrelationID: a.CorrelationID,
		Severity:      a.Severity,
		RouteKey:      a.RouteKey,
		AlertType:     a.Type,
		Host:          a.Host,
		Author:        a.Author,
		Client:        a.EffectiveClient(),
	}

	if a.OriginalSlackChannelID != "" && a.OriginalSlackChannelID != channelID {
		e.RelatedChannelID = a.OriginalSlackChannelID
	}

	return e
}

// InsightsEvent returns an insights event of the given type and reason, describing this issue in its current channel.
// Count is set to the issue alert count, and Client to the effective client of the last alert.
func (issue *Issue) InsightsEvent(eventType storage.InsightsEventType, reason string) storage.InsightsEvent {
	return storage.InsightsEvent{
		Type:          eventType,
		Reason:        reason,
		ChannelID:     issue.LastAlert.SlackChannelID,
		IssueID:       issue.ID,
		CorrelationID: issue.CorrelationID,
		Severity:      issue.LastAlert.Severity,
		RouteKey:      issue.LastAlert.RouteKey,
		AlertType:     issue.LastAlert.Type,
		Host:          issue.LastAlert.Host,
		Author:        issue.LastAlert.Author,
		Client:        issue.LastAlert.EffectiveClient(),
		Count:         issue.AlertCount,
	}
}

// Resolution returns how the issue ended (or would end, if archived now), as one of the storage.InsightsReason*
// values used by [storage.InsightsEventIssueArchived]. It is only meaningful for issues with follow-up, since
// fire-and-forget issues ([Issue.IsFireAndForget]) are never archived with an insights event.
func (issue *Issue) Resolution() string {
	switch {
	case issue.IsEmojiTerminated:
		return storage.InsightsReasonTerminated
	case issue.IsEmojiResolved:
		return storage.InsightsReasonUserResolved
	case issue.LastAlert.Severity == types.AlertResolved || issue.LastAlert.Severity == types.AlertInfo:
		return storage.InsightsReasonAlertResolved
	case issue.IsResolvedAsInconclusive():
		return storage.InsightsReasonAutoResolvedInconclusive
	default:
		return storage.InsightsReasonAutoResolved
	}
}

// ArchivedInsightsEvent returns the [storage.InsightsEventIssueArchived] event for this issue, archived at the given time.
// The event reason is the [Issue.Resolution], and the values hold lifecycle durations and counts.
func (issue *Issue) ArchivedInsightsEvent(archivedAt time.Time) storage.InsightsEvent {
	e := issue.InsightsEvent(storage.InsightsEventIssueArchived, issue.Resolution())
	e.Time = archivedAt

	notified := 0.0
	if issue.SlackAlertSentAtLeastOnce {
		notified = 1
	}

	e.Values = map[string]float64{
		storage.InsightsValueOpenSeconds: nonNegativeSeconds(archivedAt.Sub(issue.Created)),
		storage.InsightsValueAlertCount:  float64(issue.AlertCount),
		storage.InsightsValueReopenCount: float64(issue.ReopenCount),
		storage.InsightsValueNotified:    notified,
	}

	// Time to resolve is only meaningful for issues with follow-up that were resolved (not terminated).
	if issue.LastAlert.IssueFollowUpEnabled && !issue.IsEmojiTerminated && !issue.ResolveTime.IsZero() && !issue.ResolveTime.After(archivedAt) {
		e.Values[storage.InsightsValueTimeToResolveSeconds] = nonNegativeSeconds(issue.ResolveTime.Sub(issue.Created))
	}

	if !issue.FirstInvestigatedAt.IsZero() {
		e.Values[storage.InsightsValueTimeToFirstInvestigationSeconds] = nonNegativeSeconds(issue.FirstInvestigatedAt.Sub(issue.Created))
	}

	return e
}

func nonNegativeSeconds(d time.Duration) float64 {
	return max(d.Seconds(), 0)
}
