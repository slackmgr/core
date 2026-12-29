package manager

import (
	"time"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/core/storage"
)

// recordAlert records an alert outcome event, if insights are enabled.
func (c *channelManager) recordAlert(alert *models.Alert, eventType storage.InsightsEventType, reason string) {
	if !c.insights.Enabled() || eventType == "" {
		return
	}

	c.insights.Record(alert.InsightsEvent(eventType, reason, c.channelID))
}

// recordCommand records the outcome of a command, if insights are enabled.
func (c *channelManager) recordCommand(cmd *models.Command, issue *models.Issue, skipped bool, cmdErr error) {
	if !c.insights.Enabled() {
		return
	}

	eventType := storage.InsightsEventCommandExecuted

	switch {
	case cmdErr != nil:
		eventType = storage.InsightsEventCommandFailed
	case skipped:
		eventType = storage.InsightsEventCommandSkipped
	}

	var e storage.InsightsEvent

	if issue != nil && issue.LastAlert != nil {
		e = issue.InsightsEvent(eventType, string(cmd.Action))
		e.ChannelID = c.channelID
	} else {
		e = storage.InsightsEvent{Type: eventType, Reason: string(cmd.Action), ChannelID: c.channelID}
	}

	e.ActorID = cmd.UserID
	e.ActorName = cmd.UserRealName

	c.insights.Record(e)
}

// recordResolveTransition records an issue resolved or reopened event if the resolved state of the issue changed.
// The actor is taken from cmd, if non-nil.
func (c *channelManager) recordResolveTransition(issue *models.Issue, wasResolved bool, reason string, cmd *models.Command) {
	if !c.insights.Enabled() {
		return
	}

	isResolved := issue.IsResolved()
	if isResolved == wasResolved {
		return
	}

	eventType := storage.InsightsEventIssueResolved
	if !isResolved {
		eventType = storage.InsightsEventIssueReopened
	}

	e := issue.InsightsEvent(eventType, reason)

	if cmd != nil {
		e.ActorID = cmd.UserID
		e.ActorName = cmd.UserRealName
	}

	c.insights.Record(e)
}

// channelStatsPrevRun is the persisted channel processing state of the previous processing run.
type channelStatsPrevRun struct {
	processed  time.Time
	openIssues int
}

// recordChannelStats records a channel stats snapshot of the given open issues, if insights are enabled and
// this is the first processing run in the current stats interval window (windows are aligned to the interval).
// Archived and fire-and-forget issues are ignored. A snapshot with zero open issues is recorded on the first run that finds the
// channel empty, so that time series drop to zero.
//
// The decision is based on the persisted state of the previous run, not on in-memory state, because processing
// runs of a channel alternate between manager instances. Each snapshot is therefore recorded once, by whichever
// instance runs first in the window.
//
// The event carries the last known Slack channel name (refreshed by processActiveIssues), or the channel ID if the
// name was never resolved. For a direct message, which has no name, it carries the last known recipient (see
// currentRecipient) as actor, and the recipient name instead of the channel name. No lookup is done here, since
// emit sites must not do I/O.
func (c *channelManager) recordChannelStats(now time.Time, prev channelStatsPrevRun, issues []*models.Issue) {
	if !c.insights.Enabled() {
		return
	}

	// followUp counts the issues with follow-up, including those archived by this run. Fire-and-forget issues are
	// not issues in the stats sense, and are ignored entirely.
	var followUp, open, alerting, resolved, muted, investigated, escalated int

	for _, issue := range issues {
		if issue.IsFireAndForget() {
			continue
		}

		followUp++

		if issue.Archived {
			continue
		}

		open++

		if !issue.IsInfoOrResolved() {
			alerting++
		}

		if issue.IsResolved() {
			resolved++
		}

		if issue.IsEmojiMuted {
			muted++
		}

		if issue.IsEmojiInvestigated {
			investigated++
		}

		if issue.IsEscalated {
			escalated++
		}
	}

	interval := c.channelStatsInterval
	if interval <= 0 {
		interval = time.Duration(config.DefaultInsightsChannelStatsIntervalSeconds) * time.Second
	}

	// Issues archived by this run leave open at zero, but the next run (which finds the channel empty) records
	// the zero snapshot, so it is recorded exactly once.
	becameEmpty := followUp == 0 && prev.openIssues > 0
	newWindow := prev.processed.IsZero() || !now.Truncate(interval).Equal(prev.processed.Truncate(interval))

	if !becameEmpty && (open == 0 || !newWindow) {
		return
	}

	e := storage.InsightsEvent{
		Time:      now,
		Type:      storage.InsightsEventChannelStats,
		ChannelID: c.channelID,
		Count:     open,
		Detail:    c.slackChannelName,
		Values: map[string]float64{
			storage.InsightsValueOpen:         float64(open),
			storage.InsightsValueAlerting:     float64(alerting),
			storage.InsightsValueResolved:     float64(resolved),
			storage.InsightsValueMuted:        float64(muted),
			storage.InsightsValueInvestigated: float64(investigated),
			storage.InsightsValueEscalated:    float64(escalated),
		},
	}

	if c.directMessageKnown && c.isDirectMessage {
		e.ActorID = c.recipientUserID
		e.ActorName = c.recipientName
		e.Detail = c.recipientName
	}

	if e.Detail == "" {
		e.Detail = c.channelID
	}

	c.insights.Record(e)
}
