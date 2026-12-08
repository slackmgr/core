package models

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
)

var (
	// slackMentionRegex matches Slack mentions that notify someone: users (<@U123>), user groups (<!subteam^S123>),
	// and <!here>, <!channel>, <!group> and <!everyone>. Each may have a label (<@U123|Jane Doe>), which may contain
	// spaces. Group 1 is the target (without the angle brackets), group 2 the label. Other special tokens, such as
	// <!date^...>, do not notify anyone and are not matched.
	slackMentionRegex = regexp.MustCompile(`(?i)<(@[^>|\s]+|!(?:here|channel|group|everyone)|!subteam\^[^>|\s]+)(?:\|([^>]*))?>`)

	// slackMentionEveryoneRegex matches <!everyone> and <@everyone>, with or without a label.
	slackMentionEveryoneRegex = regexp.MustCompile(`(?i)<[@!]everyone(?:\|[^>]*)?>`)

	// nowFunc returns the current time. It can be overridden in tests for deterministic behavior.
	nowFunc = time.Now //nolint:gochecknoglobals // Required for testing time-dependent code
)

const (
	// fireAndForgetArchiveDelay is the delay before archiving fire-and-forget issues (issues without follow-up).
	// This short delay helps handle alert spam situations where multiple alerts arrive in quick succession.
	fireAndForgetArchiveDelay = 30 * time.Second

	// mentionMutingThreshold is the minimum time that must pass before the same Slack mentions
	// are allowed to trigger notifications again. This prevents mention spam.
	mentionMutingThreshold = time.Hour

	// SlackPostPendingGracePeriod is how long a pending Slack post (see [Issue.SlackPostPendingSince]) is waited for,
	// before it is assumed that the post was never created. This allows for the post to become visible in the
	// channel history.
	SlackPostPendingGracePeriod = 30 * time.Second

	// SlackPostPendingMaxAge is how long a pending Slack post is kept when the channel history cannot be read.
	// After this, the post is assumed to not exist, and the issue can be posted (and archived) again.
	SlackPostPendingMaxAge = 10 * time.Minute
)

// Issue represents one or more alerts with the same correlation ID (in the same Slack channel).
// Issues are created when the first alert with a given correlation ID is received, and updated when new alerts arrive with the same correlation ID.
// Issues can be resolved, archived, and have a connected Slack post.
type Issue struct {
	ID            string    `json:"id"`
	CorrelationID string    `json:"correlationId"`
	Created       time.Time `json:"created"`

	// FirstAlert is the first alert that created this issue. This field is retained for debugging
	// purposes only and is not used in any business logic.
	FirstAlert *Alert `json:"firstAlert"`

	// LastAlert is the most recent alert for this issue. All issue state is derived from this alert.
	// This field must never be nil after issue creation or deserialization.
	LastAlert            *Alert        `json:"lastAlert"`
	AlertCount           int           `json:"alertCount"`
	LastAlertReceived    time.Time     `json:"lastAlertReceived"`
	LastSlackMention     string        `json:"lastSlackMention"`
	LastSlackMentionTime time.Time     `json:"lastSlackMentionTime"`
	AutoResolvePeriod    time.Duration `json:"autoResolvePeriod"`
	ArchiveDelay         time.Duration `json:"archiveDelay"`
	ArchiveTime          time.Time     `json:"archiveTime"`
	Archived             bool          `json:"archived"`
	ResolveTime          time.Time     `json:"resolveTime"`
	SlackPostID          string        `json:"slackPostId"`
	SlackPostCreated     time.Time     `json:"slackPostCreated"`
	SlackPostUpdated     time.Time     `json:"slackPostUpdated"`

	// SlackPostContentUpdated is the time the alert content of the post (see [SlackPostFingerprint.Content]) was last
	// changed, and SlackPostPrevContentUpdated the time of the change before it (zero if there is none). The gap between
	// the two is used to back off content updates for issues where the content changes frequently.
	SlackPostContentUpdated     time.Time `json:"slackPostContentUpdated"`
	SlackPostPrevContentUpdated time.Time `json:"slackPostPrevContentUpdated"`

	// SlackPostFingerprint identifies the content of the current Slack post, used to classify the next update
	// (see [SlackPostFingerprint]).
	SlackPostFingerprint SlackPostFingerprint `json:"slackPostFingerprint"`

	SlackPostLastAction       SlackAction `json:"slackPostLastAction"`
	SlackPostNeedsUpdate      bool        `json:"slackPostNeedsUpdate"`
	SlackPostNeedsDelete      bool        `json:"slackPostNeedsDelete"`
	SlackAlertSentAtLeastOnce bool        `json:"slackAlertSentAtLeastOnce"`
	SlackPostDelayedUntil     time.Time   `json:"slackPostDelayedUntil"`

	// SlackPostPendingSince is set when creating the Slack post failed in a way where the post may still exist,
	// e.g. after a timeout, or before the post is created (write-ahead). The post is then looked up in the channel
	// history before a new one is created. It is the latest time at which the post may have been created, which is
	// in the future for a write-ahead (see [Issue.RegisterSlackPostPendingWriteAhead]). The grace period and max age
	// are measured from it. A zero value means that no post is pending.
	SlackPostPendingSince time.Time `json:"slackPostPendingSince"`

	// The following IsEmoji* fields use "slackPostEmoji*" JSON tags for backward compatibility
	// with existing serialized data and external API consumers.
	IsEmojiTerminated       bool            `json:"slackPostEmojiTerminated"`
	IsEmojiResolved         bool            `json:"slackPostEmojiResolved"`
	IsEmojiInvestigated     bool            `json:"slackPostEmojiInvestigated"`
	IsEmojiMuted            bool            `json:"slackPostEmojiMuted"`
	IsEmojiButtonsActivated bool            `json:"slackPostEmojiButtonsActivated"`
	IsMoved                 bool            `json:"isMoved"`
	TerminatedByUser        string          `json:"terminatedByUser"`
	ResolvedByUser          string          `json:"resolvedByUser"`
	InvestigatedByUser      string          `json:"investigatedByUser"`
	InvestigatedSince       time.Time       `json:"investigatedSince"`
	MutedByUser             string          `json:"mutedByUser"`
	MutedSince              time.Time       `json:"mutedSince"`
	MoveReason              MoveIssueReason `json:"moveReason"`
	MovedByUser             string          `json:"movedByUser"`
	IsEscalated             bool            `json:"isEscalated"`

	// PendingPostClick is the post-click state of a clicked webhook button that is not yet delivered.
	// See [PostClickState].
	PendingPostClick *PostClickState `json:"pendingPostClick,omitempty"`

	// PostClick is the active or expired post-click state of a delivered webhook. See [PostClickState].
	PostClick *PostClickState `json:"postClick,omitempty"`

	// FirstInvestigatedAt is when the issue was first marked as investigated. Unlike InvestigatedSince,
	// it is never reset, so it can be used to compute the time to first investigation.
	FirstInvestigatedAt time.Time `json:"firstInvestigatedAt"`

	// ReopenCount is the number of times the issue went from resolved back to unresolved,
	// by a new alert or an unresolve request.
	ReopenCount int `json:"reopenCount"`

	// cachedJSONBody is used to store the raw JSON body of the issue, after marshalling.
	// This is used to avoid marshalling in both the database cache middleware and the database driver.
	// The middleware uses the MarshalJSONAndCache method to marshal the issue and store the raw JSON body in this field,
	// and MUST then call ResetCachedJSONBody to reset the cachedJSONBody field before returning.
	cachedJSONBody json.RawMessage `json:"-"`
}

// NewIssue creates a new Issue from an Alert.
// Returns nil if the provided alert is nil.
func NewIssue(alert *Alert, logger types.Logger) *Issue {
	if alert == nil {
		return nil
	}

	now := nowFunc().UTC()

	issue := Issue{
		ID:                   internal.Hash(alert.CorrelationID, alert.SlackChannelID, now.Format(time.RFC3339Nano)),
		CorrelationID:        alert.CorrelationID,
		AlertCount:           1,
		Created:              now,
		LastAlertReceived:    now,
		FirstAlert:           alert,
		LastAlert:            alert,
		AutoResolvePeriod:    time.Duration(alert.AutoResolveSeconds) * time.Second,
		ArchiveDelay:         time.Duration(alert.ArchivingDelaySeconds) * time.Second,
		SlackPostNeedsUpdate: true,
		Archived:             false,
	}

	// For new issues, the combination of IssueFollowUpEnabled and severity Info is not allowed. There is nothing to follow up on.
	// Rather than creating an issue that is immediately resolved, we disable follow-up for this alert and treat it as a fire-and-forget info message.
	if alert.IssueFollowUpEnabled && alert.Severity == types.AlertInfo {
		alert.IssueFollowUpEnabled = false
		alert.NotificationDelaySeconds = 0

		logger.WithFields(issue.LogFields()).Info("Disable follow-up for new issue with severity info")
	}

	if alert.IssueFollowUpEnabled {
		if alert.Severity == types.AlertResolved {
			issue.ResolveTime = now
		} else {
			issue.ResolveTime = now.Add(issue.AutoResolvePeriod)
		}

		if alert.NotificationDelaySeconds > 0 {
			delay := time.Duration(alert.NotificationDelaySeconds) * time.Second
			issue.SlackPostDelayedUntil = now.Add(delay)
		}
	}

	issue.setArchivingTime()
	issue.sanitizeSlackMentions(false)

	return &issue
}

// ChannelID returns the Slack channel ID that this issue belongs to
func (issue *Issue) ChannelID() string {
	return issue.LastAlert.SlackChannelID
}

// UniqueID returns the ID of the Issue (for database/storage purposes)
func (issue *Issue) UniqueID() string {
	return issue.ID
}

func (issue *Issue) IsOpen() bool {
	return !issue.Archived
}

func (issue *Issue) GetCorrelationID() string {
	return issue.CorrelationID
}

func (issue *Issue) CurrentPostID() string {
	return issue.SlackPostID
}

func (issue *Issue) FollowUpEnabled() bool {
	return issue.LastAlert.IssueFollowUpEnabled
}

// IsFireAndForget returns true if the issue has follow-up disabled. Such an issue is a fire-and-forget notification,
// kept only briefly to ignore repeated alerts. It is not an issue in any stats sense: it is never counted as open,
// alerting, resolved or archived, and never produces issue insights events or issue metrics.
func (issue *Issue) IsFireAndForget() bool {
	return !issue.LastAlert.IssueFollowUpEnabled
}

// AddAlert adds a new alert to an existing issue.
// Alerts that are older than the previous alert are ignored.
// Alerts with status Resolved are ignored if the issue is already resolved.
// This method is only relevant for issues that have follow-up enabled. For issues without follow-up, all new alerts are ignored.
//
// Note: This method may mutate the provided alert's Severity field when escalation is active
// and the current severity is higher than the incoming alert's severity.
//
// The SlackPostDelayedUntil is calculated from issue.Created (not current time) by design,
// ensuring the issue doesn't appear until the original delay period has elapsed,
// regardless of how many alerts are added to the issue.
func (issue *Issue) AddAlert(alert *Alert, logger types.Logger) bool {
	updated, _ := issue.AddAlertWithReason(alert, logger)
	return updated
}

// AddAlertWithReason works like [Issue.AddAlert], and additionally returns the reason the alert was ignored
// (one of the types.InsightsReason* values for ignored alerts) when it returns false.
func (issue *Issue) AddAlertWithReason(alert *Alert, logger types.Logger) (bool, string) {
	if !alert.Timestamp.After(issue.LastAlert.Timestamp) {
		return false, types.InsightsReasonNotNewer
	}

	wasResolved := issue.IsResolved()

	if wasResolved && alert.Severity == types.AlertResolved {
		return false, types.InsightsReasonAlreadyResolved
	}

	if !issue.LastAlert.IssueFollowUpEnabled {
		return false, types.InsightsReasonFollowUpDisabled
	}

	// Increase the new alert severity if the issue is escalated AND the current severity is not RESOLVED or INFO
	if issue.IsEscalated &&
		alert.Severity != types.AlertResolved &&
		alert.Severity != types.AlertInfo &&
		types.SeverityPriority(issue.LastAlert.Severity) > types.SeverityPriority(alert.Severity) {
		alert.Severity = issue.LastAlert.Severity
	}

	issue.LastAlert = alert
	issue.LastAlertReceived = nowFunc().UTC()
	issue.AlertCount++
	issue.AutoResolvePeriod = time.Duration(alert.AutoResolveSeconds) * time.Second
	issue.ArchiveDelay = time.Duration(alert.ArchivingDelaySeconds) * time.Second
	issue.IsEmojiTerminated = false
	issue.IsEmojiResolved = false
	issue.ResolvedByUser = ""
	issue.SlackPostNeedsUpdate = true
	issue.Archived = false

	if alert.Severity == types.AlertInfo || alert.Severity == types.AlertResolved {
		issue.ResolveTime = issue.LastAlertReceived
	} else {
		issue.ResolveTime = issue.LastAlertReceived.Add(issue.AutoResolvePeriod)
	}

	if alert.NotificationDelaySeconds > 0 {
		delay := time.Duration(alert.NotificationDelaySeconds) * time.Second
		issue.SlackPostDelayedUntil = issue.Created.Add(delay)
	}

	issue.setArchivingTime()
	issue.sanitizeSlackMentions(false)

	if wasResolved && !issue.IsResolved() {
		issue.ReopenCount++
	}

	logger.WithFields(issue.LogFields()).Info("Update issue")

	return true, ""
}

// GetSlackAction returns the Slack action needed for this issue
func (issue *Issue) GetSlackAction() SlackAction {
	if issue.Archived {
		return ActionNone
	}

	if issue.SlackPostDelayedUntil.After(nowFunc()) {
		return ActionNone
	}

	if issue.IsEmojiTerminated {
		return ActionNone
	}

	if !issue.LastAlert.IssueFollowUpEnabled {
		if issue.SlackPostNeedsUpdate {
			return ActionAlert
		}
		return ActionNone
	}

	if !issue.IsInfoOrResolved() && issue.SlackPostNeedsUpdate {
		return ActionAlert
	}

	if issue.IsInfoOrResolved() && issue.SlackAlertSentAtLeastOnce && (issue.SlackPostNeedsUpdate || issue.SlackPostLastAction != ActionResolve) {
		return ActionResolve
	}

	return ActionNone
}

// RegisterSlackPostCreatedOrUpdated registers that a Slack post has been created or updated for this issue,
// with the given fingerprint of the posted content.
func (issue *Issue) RegisterSlackPostCreatedOrUpdated(slackPostID string, action SlackAction, fingerprint SlackPostFingerprint) {
	now := nowFunc().UTC()

	if issue.SlackPostID != slackPostID {
		issue.SlackPostID = slackPostID
		issue.SlackPostCreated = now
		issue.SlackPostContentUpdated = now
		issue.SlackPostPrevContentUpdated = time.Time{}
	} else if fingerprint.Content != issue.SlackPostFingerprint.Content {
		issue.SlackPostPrevContentUpdated = issue.SlackPostContentUpdated
		issue.SlackPostContentUpdated = now
	}

	issue.SlackPostUpdated = now
	issue.SlackPostNeedsUpdate = false
	issue.SlackPostLastAction = action
	issue.SlackPostFingerprint = fingerprint

	if action == ActionAlert {
		issue.SlackAlertSentAtLeastOnce = true
	}
}

// RegisterSlackPostPending registers that creating the Slack post failed with an unknown outcome,
// i.e. that the post may still exist. See [Issue.SlackPostPendingSince].
func (issue *Issue) RegisterSlackPostPending() {
	issue.SlackPostPendingSince = nowFunc().UTC()
}

// RegisterSlackPostPendingWriteAhead registers the Slack post as pending before it is created (write-ahead),
// where maxPostDuration is how long creating the post can take at most. The pending time is set to when the post
// may have been created at the latest, so that the grace period does not elapse while the post is still being created.
// See [Issue.SlackPostPendingSince].
func (issue *Issue) RegisterSlackPostPendingWriteAhead(maxPostDuration time.Duration) {
	issue.SlackPostPendingSince = nowFunc().UTC().Add(maxPostDuration)
}

// ClearSlackPostPending clears the pending Slack post state, without changing anything else.
func (issue *Issue) ClearSlackPostPending() {
	issue.SlackPostPendingSince = time.Time{}
}

// HasPendingSlackPost returns true if the issue has a pending Slack post. See [Issue.SlackPostPendingSince].
func (issue *Issue) HasPendingSlackPost() bool {
	return !issue.SlackPostPendingSince.IsZero()
}

// SlackPostPendingGraceElapsedAt returns true if, at time t (e.g. when the channel history was read), more than
// [SlackPostPendingGracePeriod] had passed since [Issue.SlackPostPendingSince].
func (issue *Issue) SlackPostPendingGraceElapsedAt(t time.Time) bool {
	return issue.HasPendingSlackPost() && t.Sub(issue.SlackPostPendingSince) > SlackPostPendingGracePeriod
}

// SlackPostPendingExpired returns true if more than [SlackPostPendingMaxAge] has passed since [Issue.SlackPostPendingSince].
func (issue *Issue) SlackPostPendingExpired() bool {
	return issue.HasPendingSlackPost() && nowFunc().Sub(issue.SlackPostPendingSince) > SlackPostPendingMaxAge
}

// RegisterSlackPostAdopted registers that a pending Slack post was found in the channel, with the given message timestamp.
// The post content may be outdated, so the post is flagged for update.
func (issue *Issue) RegisterSlackPostAdopted(slackPostID string) {
	issue.SlackPostID = slackPostID
	issue.SlackPostCreated = slackTimestampToTime(slackPostID)
	issue.SlackPostUpdated = issue.SlackPostCreated
	issue.SlackPostContentUpdated = time.Time{}
	issue.SlackPostPrevContentUpdated = time.Time{}
	issue.SlackPostFingerprint = SlackPostFingerprint{}
	issue.SlackPostNeedsUpdate = true
	issue.SlackAlertSentAtLeastOnce = true
	issue.ClearSlackPostPending()
}

// slackTimestampToTime converts a Slack message timestamp (e.g. "1700000000.123456") to a time.
// The current time is returned if the timestamp cannot be parsed.
func slackTimestampToTime(ts string) time.Time {
	t, err := internal.ParseSlackTimestamp(ts)
	if err != nil {
		return nowFunc().UTC()
	}

	return t
}

// RegisterSlackPostDeleted registers that the Slack post connected to this issue has been deleted
func (issue *Issue) RegisterSlackPostDeleted() {
	issue.SlackPostNeedsUpdate = true
	issue.SlackPostNeedsDelete = false
	issue.SlackPostID = ""
	issue.SlackPostCreated = time.Time{}
	issue.SlackPostUpdated = time.Time{}
	issue.SlackPostContentUpdated = time.Time{}
	issue.SlackPostPrevContentUpdated = time.Time{}
	issue.SlackPostFingerprint = SlackPostFingerprint{}
}

// RegisterSlackPostInvalidBlocks registers that a Slack post could not be created due to invalid blocks (i.e. bad message formatting).
// It zeros out the Slack post information, but sets the SlackPostNeedsUpdate flag to false, to avoid trying again until the next alert.
func (issue *Issue) RegisterSlackPostInvalidBlocks() {
	issue.SlackPostNeedsUpdate = false
	issue.SlackPostNeedsDelete = false
	issue.SlackPostID = ""
	issue.SlackPostCreated = time.Time{}
	issue.SlackPostUpdated = time.Time{}
	issue.SlackPostContentUpdated = time.Time{}
	issue.SlackPostPrevContentUpdated = time.Time{}
	issue.SlackPostFingerprint = SlackPostFingerprint{}
}

// RegisterTerminationRequest registers that the Slack post connected to this issue has been marked for termination via Slack reaction/emoji
func (issue *Issue) RegisterTerminationRequest(user string) {
	issue.IsEmojiTerminated = true
	issue.TerminatedByUser = user

	issue.setArchivingTime()
}

func (issue *Issue) RegisterResolveRequest(user string) {
	if !issue.LastAlert.IssueFollowUpEnabled {
		return
	}

	issue.IsEmojiResolved = true
	issue.ResolvedByUser = user
	issue.ResolveTime = nowFunc().UTC()
	issue.SlackPostNeedsUpdate = true

	issue.setArchivingTime()
}

func (issue *Issue) RegisterUnresolveRequest() {
	if !issue.LastAlert.IssueFollowUpEnabled {
		return
	}

	wasResolved := issue.IsResolved()
	defer func() {
		if wasResolved && !issue.IsResolved() {
			issue.ReopenCount++
		}
	}()

	issue.IsEmojiResolved = false
	issue.ResolvedByUser = ""
	issue.ResolveTime = nowFunc().UTC().Add(issue.AutoResolvePeriod)
	issue.SlackPostNeedsUpdate = true

	issue.setArchivingTime()
}

func (issue *Issue) RegisterInvestigateRequest(user string) {
	if !issue.LastAlert.IssueFollowUpEnabled {
		return
	}

	issue.IsEmojiInvestigated = true
	issue.InvestigatedByUser = user
	issue.InvestigatedSince = nowFunc().UTC()
	issue.SlackPostNeedsUpdate = true

	if issue.FirstInvestigatedAt.IsZero() {
		issue.FirstInvestigatedAt = issue.InvestigatedSince
	}
}

func (issue *Issue) RegisterUninvestigateRequest() {
	if !issue.LastAlert.IssueFollowUpEnabled {
		return
	}

	issue.IsEmojiInvestigated = false
	issue.InvestigatedByUser = ""
	issue.InvestigatedSince = time.Time{}
	issue.SlackPostNeedsUpdate = true
}

func (issue *Issue) RegisterMuteRequest(user string) {
	if !issue.LastAlert.IssueFollowUpEnabled {
		return
	}

	issue.IsEmojiMuted = true
	issue.MutedByUser = user
	issue.MutedSince = nowFunc().UTC()
	issue.SlackPostNeedsUpdate = true
}

func (issue *Issue) RegisterUnmuteRequest() {
	if !issue.LastAlert.IssueFollowUpEnabled {
		return
	}

	issue.IsEmojiMuted = false
	issue.MutedByUser = ""
	issue.MutedSince = time.Time{}
	issue.SlackPostNeedsUpdate = true
}

func (issue *Issue) RegisterShowOptionButtonsRequest() {
	issue.IsEmojiButtonsActivated = true
	issue.SlackPostNeedsUpdate = true
}

func (issue *Issue) RegisterHideOptionButtonsRequest() {
	issue.IsEmojiButtonsActivated = false
	issue.SlackPostNeedsUpdate = true
}

func (issue *Issue) RegisterMoveRequest(reason MoveIssueReason, user, newChannelID, newChannelName string) {
	issue.LastAlert.SlackChannelID = newChannelID
	issue.LastAlert.SlackChannelName = newChannelName

	if issue.LastAlert.OriginalSlackChannelID != newChannelID {
		issue.IsMoved = true
		issue.MoveReason = reason
		issue.MovedByUser = user
	} else {
		issue.IsMoved = false
		issue.MoveReason = MoveIssueReason("")
		issue.MovedByUser = ""
	}

	issue.SlackPostNeedsUpdate = true
}

// IsReadyForArchiving returns true if the issue is ready to be archived
func (issue *Issue) IsReadyForArchiving() bool {
	// We can't archive an issue whose Slack post may exist but is not yet known, since the post would be left behind
	if issue.HasPendingSlackPost() && !issue.SlackPostPendingExpired() {
		return false
	}

	if !issue.LastAlert.IssueFollowUpEnabled {
		return nowFunc().After(issue.ArchiveTime)
	}

	// We can't archive an issue with a connected Slack post, which hasn't been resolved yet
	if !issue.IsEmojiTerminated && (issue.SlackPostID != "" && issue.SlackPostLastAction != ActionResolve) {
		return false
	}

	return nowFunc().After(issue.ArchiveTime)
}

// RegisterArchiving registers that the issue has been archived
func (issue *Issue) RegisterArchiving() {
	issue.Archived = true
}

// HasSlackPost returns true if this issue has a connected Slack post at this moment
func (issue *Issue) HasSlackPost() bool {
	return issue.SlackPostID != ""
}

// LastAlertHasActiveMentions returns true if the last alert has active Slack mentions, that are not muted
func (issue *Issue) LastAlertHasActiveMentions() bool {
	return slackMentionRegex.MatchString(issue.LastAlert.Text)
}

// IsLowerPriorityThan returns true if this issue has lower priority than the other issue
func (issue *Issue) IsLowerPriorityThan(other *Issue) bool {
	thisPriority := types.SeverityPriority(issue.LastAlert.Severity)
	otherPriority := types.SeverityPriority(other.LastAlert.Severity)

	// Muted issues are treated as resolved when it comes to sorting
	if issue.IsInfoOrResolved() || issue.IsEmojiMuted {
		thisPriority = types.SeverityPriority(types.AlertResolved)
	}

	// Muted issues are treated as resolved when it comes to sorting
	if other.IsInfoOrResolved() || other.IsEmojiMuted {
		otherPriority = types.SeverityPriority(types.AlertResolved)
	}

	// When priority is the same AND neither issue has an existing Slack post, we take the timestamp into account when sorting
	if thisPriority == otherPriority && !issue.HasSlackPost() && !other.HasSlackPost() {
		return issue.LastAlertReceived.Before(other.LastAlertReceived)
	}

	return thisPriority < otherPriority
}

func (issue *Issue) IsResolvedAsInconclusive() bool {
	if !issue.LastAlert.AutoResolveAsInconclusive {
		return false
	}

	if issue.LastAlert.Severity == types.AlertInfo || issue.LastAlert.Severity == types.AlertResolved {
		return false
	}

	if issue.IsEmojiResolved {
		return false
	}

	return true
}

func (issue *Issue) IsResolved() bool {
	return issue.IsResolvedAt(nowFunc())
}

// IsResolvedAt returns true if the issue is resolved at the given time. An issue with follow-up is resolved
// from its resolve time (inclusive), so an explicit resolve takes effect immediately.
func (issue *Issue) IsResolvedAt(t time.Time) bool {
	return issue.LastAlert.Severity == types.AlertResolved || (issue.LastAlert.IssueFollowUpEnabled && !t.Before(issue.ResolveTime))
}

func (issue *Issue) IsInfoOrResolved() bool {
	return issue.LastAlert.Severity == types.AlertInfo || issue.IsResolved()
}

func (issue *Issue) LogFields() map[string]any {
	if issue == nil {
		return nil
	}

	correlationID := issue.CorrelationID

	if len(correlationID) > 100 {
		correlationID = correlationID[0:100]
	}

	fields := map[string]any{
		"context":              "Issue processing",
		"correlation_id":       correlationID,
		"channel_id":           issue.LastAlert.SlackChannelID,
		"channel_name":         issue.LastAlert.SlackChannelName,
		"last_alert_timestamp": issue.LastAlert.Timestamp.UTC().Format(time.RFC3339),
		"last_alert_received":  issue.LastAlertReceived.UTC().Format(time.RFC3339),
		"alert_count":          issue.AlertCount,
		"resolve_time":         issue.ResolveTime.UTC().Format(time.RFC3339),
		"archive_time":         issue.ArchiveTime.UTC().Format(time.RFC3339),
		"slack_post_id":        issue.SlackPostID,
		"follow_up_enabled":    issue.LastAlert.IssueFollowUpEnabled,
	}

	return fields
}

func (issue *Issue) ApplyEscalationRules() *EscalationResult {
	result := &EscalationResult{
		Issue:     issue,
		Escalated: false,
	}

	// Issues that are info/resolved, fire-and-forget or archived should never be escalated
	if issue.IsInfoOrResolved() || issue.IsFireAndForget() || issue.Archived {
		return result
	}

	a := issue.LastAlert

	// No escalation rules -> do nothing
	if len(a.Escalation) == 0 {
		return result
	}

	var escalation *types.Escalation
	issueAge := int(nowFunc().Sub(issue.Created).Seconds())

	// The alerts API ensures that escalation rules are sorted by delay (ascending)
	// Find the last rule that has a delay smaller than the current issue age
	for _, e := range a.Escalation {
		if e.DelaySeconds <= issueAge {
			escalation = e
		}
	}

	// No active rule found at the current time -> do nothing
	if escalation == nil {
		return result
	}

	result.Escalated = true

	// Note the fact that we are escalating the issue
	newlyEscalated := !issue.IsEscalated
	issue.IsEscalated = true

	// Add mentions, if any
	if len(escalation.SlackMentions) > 0 {
		issue.LastAlert.Text = issue.LastAlert.OriginalText + "\n*Att:* " + strings.Join(escalation.SlackMentions, " ")
	}

	// Determine the current issue priority (which may be the result of a previous escalation)
	currentPriority := types.SeverityPriority(issue.LastAlert.Severity)

	// Determine the priority of the current escalation rule
	escalatedPriority := types.SeverityPriority(escalation.Severity)

	// Update the issue severity
	result.PrevSeverity = issue.LastAlert.Severity
	issue.LastAlert.Severity = escalation.Severity

	// Register the new channel to move the issue to, if applicable
	if escalation.MoveToChannel != "" && escalation.MoveToChannel != issue.ChannelID() {
		result.MoveToChannel = escalation.MoveToChannel
	}

	escalationHasIncreased := escalatedPriority > currentPriority
	result.Changed = newlyEscalated || escalationHasIncreased

	// Flag that the Slack post needs an update, if the escalation has gone up
	if escalationHasIncreased {
		issue.SlackPostNeedsUpdate = true

		// If there are mentions, we also need to flag that the Slack post must be deleted (and re-created). This is to ensure that a mention triggers a user notification.
		if len(escalation.SlackMentions) > 0 {
			issue.SlackPostNeedsDelete = true
		}
	}

	// Sanitize the Slack mentions, and skip muting if the escalation has increased
	issue.sanitizeSlackMentions(escalationHasIncreased)

	return result
}

func (issue *Issue) FindWebhook(id string) *types.Webhook {
	for _, hook := range issue.LastAlert.Webhooks {
		if hook.ID == id {
			return hook
		}
	}

	return nil
}

func (issue *Issue) MarshalJSON() ([]byte, error) {
	// If the cached JSON body is set, return it directly to avoid re-marshalling
	if issue.cachedJSONBody != nil {
		return issue.cachedJSONBody, nil
	}

	type Alias Issue

	return json.Marshal(&struct {
		*Alias
	}{
		Alias: (*Alias)(issue),
	})
}

func (issue *Issue) MarshalJSONAndCache() ([]byte, error) {
	data, err := issue.MarshalJSON()
	if err != nil {
		return nil, err
	}

	issue.cachedJSONBody = data

	return data, nil
}

func (issue *Issue) ResetCachedJSONBody() {
	issue.cachedJSONBody = nil
}

func (issue *Issue) setArchivingTime() {
	// Manually terminated issues are archived immediately
	if issue.IsEmojiTerminated {
		issue.ArchiveTime = nowFunc().UTC()
		return
	}

	// Fire-and-forget issues are archived after a small delay (to account for alert spam situations)
	if !issue.LastAlert.IssueFollowUpEnabled {
		issue.ArchiveTime = issue.LastAlertReceived.Add(fireAndForgetArchiveDelay)
		return
	}

	// Resolved issues are archived after ArchiveDelay, measured from the resolve timestamp
	if issue.IsInfoOrResolved() {
		issue.ArchiveTime = issue.ResolveTime.Add(issue.ArchiveDelay)
		return
	}

	// All other issues are archived after AutoResolvePeriod+ArchivingDelay, measured from last alert received
	issue.ArchiveTime = issue.LastAlertReceived.Add(issue.AutoResolvePeriod + issue.ArchiveDelay)
}

// neutralizeSlackMentions replaces the Slack mentions in text with bold text that notifies no one: the label of
// the mention if it has one (<@U123|Jane Doe> becomes *Jane Doe*), otherwise the target without its prefix
// (<@U123> becomes *U123*, <!here> becomes *here*).
func neutralizeSlackMentions(text string) string {
	return slackMentionRegex.ReplaceAllStringFunc(text, func(m string) string {
		sub := slackMentionRegex.FindStringSubmatch(m)

		if label := strings.TrimSpace(strings.ReplaceAll(sub[2], "*", "")); label != "" {
			return "*" + label + "*"
		}

		return "*" + sub[1][1:] + "*"
	})
}

// ReplaceEveryoneMentions replaces all <!everyone> and <@everyone> mentions in text (with or without a label)
// with repl.
func ReplaceEveryoneMentions(text, repl string) string {
	return slackMentionEveryoneRegex.ReplaceAllLiteralString(text, repl)
}

// sanitizeSlackMentions ensures that no illegal mentions are present, and that mentions are muted when required
func (issue *Issue) sanitizeSlackMentions(skipMuting bool) {
	// Mentions are only allowed in the alert text
	issue.LastAlert.Header = neutralizeSlackMentions(issue.LastAlert.Header)
	issue.LastAlert.HeaderWhenResolved = neutralizeSlackMentions(issue.LastAlert.HeaderWhenResolved)
	issue.LastAlert.Author = neutralizeSlackMentions(issue.LastAlert.Author)
	issue.LastAlert.Host = neutralizeSlackMentions(issue.LastAlert.Host)
	issue.LastAlert.Footer = neutralizeSlackMentions(issue.LastAlert.Footer)
	issue.LastAlert.FallbackText = neutralizeSlackMentions(issue.LastAlert.FallbackText)
	issue.LastAlert.TextWhenResolved = neutralizeSlackMentions(issue.LastAlert.TextWhenResolved)

	for _, f := range issue.LastAlert.Fields {
		f.Title = neutralizeSlackMentions(f.Title)
		f.Value = neutralizeSlackMentions(f.Value)
	}

	// @everyone is never allowed, even in the text field
	issue.LastAlert.Text = ReplaceEveryoneMentions(issue.LastAlert.Text, "*everyone*")

	// Find all mentions in the alert text
	mentions := slackMentionRegex.FindAllString(issue.LastAlert.Text, -1)

	if mentions == nil {
		return
	}

	// Concat the mentions to a single string (for comparison)
	mentionsString := strings.Join(mentions, ",")

	// If skipMuting is true, we keep the mentions regardless of previous mention actions
	if skipMuting {
		issue.LastSlackMentionTime = nowFunc().UTC()
		issue.LastSlackMention = mentionsString
		return
	}

	// Allow mentions if the mention string has changed OR the muting threshold has passed since the last mention
	if issue.LastSlackMention != mentionsString || nowFunc().Sub(issue.LastSlackMentionTime) > mentionMutingThreshold {
		issue.LastSlackMentionTime = nowFunc().UTC()
		issue.LastSlackMention = mentionsString
	} else {
		issue.LastAlert.Text = neutralizeSlackMentions(issue.LastAlert.Text)
	}
}
