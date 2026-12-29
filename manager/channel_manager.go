package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/insights"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/core/internal/models"
	slack "github.com/slackmgr/core/manager/internal/slack"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
)

const (
	alertsTotal = "alerts_processed_total"

	// Queue processing metrics
	queueMessagesProcessedTotalMetric = "queue_messages_processed_total"
	queueMessageProcessingDuration    = "queue_message_processing_duration_seconds"

	// processActiveIssues metrics
	processActiveIssuesDurationMetric = "process_active_issues_duration_seconds"
	processActiveIssuesSkippedMetric  = "process_active_issues_skipped_total"
	channelOpenIssuesMetric           = "channel_open_issues"
	issuesArchivedTotalMetric         = "issues_archived_total"
	issuesEscalatedTotalMetric        = "issues_escalated_total"

	// Issue lifecycle metrics
	issuesCreatedTotalMetric = "issues_created_total"
	issueEventsTotalMetric   = "issue_events_total"

	// Lock metrics
	channelLockAcquireFailuresTotalMetric = "channel_lock_acquire_failures_total"
	channelLockAcquireDurationMetric      = "channel_lock_acquire_duration_seconds"

	// Rate limit gate blocked duration (observed in waitForGate)
	rateLimitGateBlockedDurationMetric = "rate_limit_gate_blocked_duration_seconds"

	// Alert grouping metrics
	alertsGroupedTotalMetric = "alerts_grouped_total"
	alertsIgnoredTotalMetric = "alerts_ignored_total"

	// commandsProcessedTotalMetric counts commands processed, labelled by action type.
	commandsProcessedTotalMetric = "commands_processed_total"

	// alertsResolvedWithoutIssueTotalMetric counts resolved alerts that were ignored because no open issue existed.
	alertsResolvedWithoutIssueTotalMetric = "alerts_resolved_without_issue_total"

	// fireAndForgetAlertsTotalMetric counts fire-and-forget notifications (alerts without follow-up that created a
	// Slack post). These are not issues, and are excluded from all issue metrics.
	fireAndForgetAlertsTotalMetric = "fire_and_forget_alerts_total"

	// Queue types and results used as label values for queueMessagesProcessedTotalMetric.
	queueTypeAlert        = "alert"
	queueTypeCommand      = "command"
	queueResultUnreadable = "unreadable"
)

// registerQueueMetrics registers the queue processing metrics and pre-warms all label combinations.
// It is safe to call multiple times.
func registerQueueMetrics(metrics types.Metrics) {
	metrics.RegisterCounter(queueMessagesProcessedTotalMetric, "Total number of queue messages processed, labelled by result (acked or nack reason)", "queue_type", "result")

	for _, qType := range []string{queueTypeAlert, queueTypeCommand} {
		for _, result := range []string{"success", "discarded", queueResultUnreadable, "gate_timeout", "lock_timeout", "slack_error", "db_error", "move_race"} {
			metrics.CounterAdd(queueMessagesProcessedTotalMetric, 0, qType, result)
		}
	}
}

type cmdFunc func(ctx context.Context, issue *models.Issue, cmd *models.Command, logger types.Logger) (bool, error)

// channelNameLookupTimeout bounds a Slack channel name lookup, so that a slow Slack API or a rate limit backoff
// on conversations.info never stalls channel processing for long. The last known name is used if a lookup fails.
const channelNameLookupTimeout = 5 * time.Second

// channelNameRetryInterval is the minimum time between channel name lookups after a failed lookup.
const channelNameRetryInterval = time.Minute

type channelManager struct {
	channelID string

	// channelName is the metrics label of the channel (the "channel" label of all per-channel metrics), see
	// labelState. It is not changed when the channel is renamed later, to keep metric series stable.
	// Must only be accessed from the channel manager goroutine, like all metrics label state below.
	channelName string

	// labelState is the state of the metrics label.
	labelState channelLabelState

	// labelDeadline is when the channel ID becomes the metrics label, if the name is still unknown.
	labelDeadline time.Time

	// pendingCounters and pendingObservations hold per-channel metric values while labelState is
	// channelLabelPending. They are emitted when the label is known.
	pendingCounters     map[string]float64
	pendingObservations []pendingObservation

	// openIssues is the last value of the open issues gauge.
	openIssues float64

	// slackChannelName is the last known Slack channel name, or empty if it was never resolved. It is refreshed
	// at most once per channel info cache TTL by currentSlackChannelName, and kept when a refresh fails.
	slackChannelName string

	// channelNameNextRefresh is when slackChannelName should be looked up again.
	channelNameNextRefresh time.Time

	// isDirectMessage is true if the channel is a direct message between the bot and a user (alerts routed to a
	// single user). It is valid when directMessageKnown is true. See directMessage.
	isDirectMessage    bool
	directMessageKnown bool

	// recipientUserID and recipientName are the last known recipient of a direct message channel (see
	// currentRecipient), and recipientNextRefresh is when they should be looked up again.
	recipientUserID      string
	recipientName        string
	recipientNextRefresh time.Time

	slackClient     SlackClient
	db              DB
	webhookHandlers []WebhookHandler
	locker          ChannelLocker
	logger          types.Logger
	metrics         types.Metrics
	cfg             *config.ManagerConfig
	managerSettings *models.ManagerSettingsWrapper
	gate            RateLimitGate
	alertCh         chan *models.Alert
	commandCh       chan *models.Command
	keepAliveCh     chan struct{}
	cmdFuncs        map[models.CommandAction]cmdFunc

	// insights records insights events. A nil recorder is valid and records nothing.
	insights *insights.Recorder

	// commandQueue is used to send internal commands, such as webhook results, back to the channel manager.
	// They are processed under the channel lock, like user commands. A nil queue disables internal commands.
	commandQueue commandSender

	// channelStatsInterval is the interval between channel stats events.
	channelStatsInterval time.Duration
}

// alertOutcome is the insights classification of a successfully processed alert.
type alertOutcome struct {
	eventType storage.InsightsEventType
	reason    string
}

// newChannelManager creates a channel manager. The Slack channel name is looked up when the channel manager starts
// running, see initChannelName.
func newChannelManager(channelID string, slackClient SlackClient, db DB, locker ChannelLocker, logger types.Logger, metrics types.Metrics, webhookHandlers []WebhookHandler, cfg *config.ManagerConfig,
	managerSettings *models.ManagerSettingsWrapper, gate RateLimitGate,
) *channelManager {
	logger = logger.WithField("channel_id", channelID)

	// The name is unknown until initChannelName (or the first use) looks it up. Until then, metrics are held.
	c := &channelManager{
		channelID:       channelID,
		channelName:     channelID,
		labelState:      channelLabelPending,
		labelDeadline:   time.Now().Add(channelLabelMaxWait),
		pendingCounters: make(map[string]float64),
		slackClient:     slackClient,
		db:              db,
		locker:          locker,
		logger:          logger,
		metrics:         metrics,
		webhookHandlers: webhookHandlers,
		cfg:             cfg,
		managerSettings: managerSettings,
		gate:            gate,
		alertCh:         make(chan *models.Alert, 10),
		commandCh:       make(chan *models.Command, 10),
		keepAliveCh:     make(chan struct{}, 10),
	}

	c.cmdFuncs = map[models.CommandAction]cmdFunc{
		models.CommandActionTerminateIssue:         c.terminateIssue,
		models.CommandActionResolveIssue:           c.resolveIssue,
		models.CommandActionUnresolveIssue:         c.unresolveIssue,
		models.CommandActionInvestigateIssue:       c.investigateIssue,
		models.CommandActionUninvestigateIssue:     c.uninvestigateIssue,
		models.CommandActionMuteIssue:              c.muteIssue,
		models.CommandActionUnmuteIssue:            c.unmuteIssue,
		models.CommandActionMoveIssue:              c.handleMoveIssueCmd,
		models.CommandActionShowIssueOptionButtons: c.showIssueOptionButtons,
		models.CommandActionHideIssueOptionButtons: c.hideIssueOptionButtons,
		models.CommandActionWebhook:                c.handleWebhook,
		models.CommandActionWebhookResult:          c.handleWebhookResult,
		models.CommandActionRemoveArchivedButtons:  c.removeArchivedButtons,
	}

	durationBuckets := []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30}

	metrics.RegisterCounter(alertsTotal, "Total number of handled alerts", "channel")

	// Queue processing
	registerQueueMetrics(metrics)
	metrics.RegisterHistogram(queueMessageProcessingDuration, "Time from message received to ack or nack in seconds", durationBuckets, "queue_type")

	// processActiveIssues
	metrics.RegisterHistogram(processActiveIssuesDurationMetric, "Time spent in processActiveIssues per cycle in seconds", durationBuckets, "channel")
	metrics.RegisterCounter(processActiveIssuesSkippedMetric, "Number of processActiveIssues cycles skipped due to recent processing by another instance", "channel")
	metrics.RegisterGauge(channelOpenIssuesMetric, "Current number of open issues per channel", "channel")
	metrics.RegisterCounter(issuesArchivedTotalMetric, "Total number of issues archived", "channel")
	metrics.RegisterCounter(issuesEscalatedTotalMetric, "Total number of issues escalated and moved to another channel", "channel")

	// Issue lifecycle
	metrics.RegisterCounter(issuesCreatedTotalMetric, "Total number of new issues created", "channel")
	metrics.RegisterCounter(issueEventsTotalMetric, "Total number of issue state-transition events", "event")

	// Lock acquisition
	metrics.RegisterCounter(channelLockAcquireFailuresTotalMetric, "Total number of channel lock acquisition failures", "channel")
	metrics.RegisterHistogram(channelLockAcquireDurationMetric, "Time to acquire a channel lock in seconds", durationBuckets)

	// Rate limit gate
	metrics.RegisterHistogram(rateLimitGateBlockedDurationMetric, "Time spent blocked waiting for the rate limit gate in seconds", []float64{0.1, 0.5, 1, 5, 10, 30, 60, 120})

	// Alert grouping
	metrics.RegisterCounter(alertsGroupedTotalMetric, "Total alerts added to an existing open issue", "channel")
	metrics.RegisterCounter(alertsIgnoredTotalMetric, "Total alerts that matched an existing issue but caused no change", "channel")
	metrics.RegisterCounter(alertsResolvedWithoutIssueTotalMetric, "Total resolved alerts ignored because no open issue existed for the correlation ID", "channel")
	metrics.RegisterCounter(fireAndForgetAlertsTotalMetric, "Total fire-and-forget notifications (alerts without follow-up, not counted as issues)", "channel")

	// Command processing by type
	metrics.RegisterCounter(commandsProcessedTotalMetric, "Total commands processed by action type", "action")

	// Per-channel label combinations are pre-warmed once the label is known, see useLabel.

	// Pre-warm fixed-enum label combinations.
	for _, event := range []string{"terminated", "resolved", "unresolved", "investigated", "uninvestigated", "muted", "unmuted"} {
		metrics.CounterAdd(issueEventsTotalMetric, 0, event)
	}

	for _, action := range []models.CommandAction{
		models.CommandActionTerminateIssue,
		models.CommandActionResolveIssue,
		models.CommandActionUnresolveIssue,
		models.CommandActionInvestigateIssue,
		models.CommandActionUninvestigateIssue,
		models.CommandActionMuteIssue,
		models.CommandActionUnmuteIssue,
		models.CommandActionMoveIssue,
		models.CommandActionCreateIssue,
		models.CommandActionShowIssueOptionButtons,
		models.CommandActionHideIssueOptionButtons,
		models.CommandActionWebhook,
	} {
		metrics.CounterAdd(commandsProcessedTotalMetric, 0, string(action))
	}

	return c
}

// run waits for and handles incoming alerts, commands and issues.
// It processes existing issues at given intervals, e.g. for archiving and escalation.
// This method blocks until the context is cancelled.
// All errors are logged and not returned.
func (c *channelManager) run(ctx context.Context) {
	c.initChannelName(ctx)

	c.logger.WithField("channel_name", c.slackChannelName).Info("Channel manager started")
	defer c.logger.Info("Channel manager exited")

	processorTimeout := time.After(time.Second)
	processorIsRunning := true

	for {
		interval := c.managerSettings.GetSettings().IssueProcessingInterval(c.channelID)

		select {
		case <-ctx.Done():
			// Drain internal alert and command channels before exiting.
			c.drainChannels()
			return
		case alert, ok := <-c.alertCh:
			if !ok {
				return
			}

			msgStart := time.Now()

			// Wait for the rate limit gate before processing the alert. If the context is cancelled while waiting, nack the alert and exit.
			if err := c.waitForGate(ctx); err != nil {
				alert.Nack()
				c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "gate_timeout")
				c.recordAlert(alert, storage.InsightsEventAlertRetried, storage.InsightsReasonGateTimeout)
				c.metrics.Observe(queueMessageProcessingDuration, time.Since(msgStart).Seconds(), "alert")
				return
			}

			// Process the alert. Ack or nack happens inside processAlert, depending on success or type of failure.
			if err := c.processAlert(ctx, alert); err != nil {
				c.logger.WithFields(alert.LogFields()).Errorf("Failed to process alert: %s", err)
			}

			c.metrics.Observe(queueMessageProcessingDuration, time.Since(msgStart).Seconds(), "alert")

			// Make sure the issue processor is running after an alert is received.
			if !processorIsRunning {
				processorTimeout = time.After(interval)
				processorIsRunning = true
			}
		case cmd, ok := <-c.commandCh:
			if !ok {
				return
			}

			msgStart := time.Now()

			// Wait for the rate limit gate before processing the command. If the context is cancelled while waiting, nack the command and exit.
			if err := c.waitForGate(ctx); err != nil {
				cmd.Nack()
				c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "command", "gate_timeout")
				c.metrics.Observe(queueMessageProcessingDuration, time.Since(msgStart).Seconds(), "command")
				return
			}

			// Process the command. Ack or nack happens inside processCmd, depending on success or type of failure.
			// Commands are typically acked regardless of errors, except for lock acquisition failures.
			if err := c.processCmd(ctx, cmd); err != nil {
				c.logger.WithFields(cmd.LogFields()).Errorf("Failed to process command: %s", err)
			}

			c.metrics.Observe(queueMessageProcessingDuration, time.Since(msgStart).Seconds(), "command")

			// Make sure the issue processor is running after a command is received.
			if !processorIsRunning {
				processorTimeout = time.After(interval)
				processorIsRunning = true
			}
		case <-processorTimeout:
			// Wait for the rate limit gate before processing issues. If the context is cancelled while waiting, exit.
			if err := c.waitForGate(ctx); err != nil {
				return
			}

			// Process active issues in the channel. This includes handling escalations, archiving and Slack updates (where needed).
			openIssues, err := c.processActiveIssues(ctx, interval)
			if err != nil {
				c.logger.Errorf("Failed to process active issues: %s", err)
			}

			// If no error occurred AND no open issues exists, stop the processing loop (i.e. don't create a new timeout).
			// It will be started again when a new alert or command is received, or when a keep-alive signal is received from the coordinator.
			if err == nil && openIssues == 0 {
				processorIsRunning = false
				c.logger.Info("Issue processing stopped - no activity in channel")
				continue
			}

			// If we reach this point, it means that either an error occurred or there are still open issues in the channel.
			// Either way, we need to continue processing open issues.
			processorTimeout = time.After(interval)
			processorIsRunning = true
		case <-c.keepAliveCh:
			// The coordinator has sent a keep-alive signal, indicating that there are active issues in the channel.
			// Restart the processing loop if it was stopped.
			if !processorIsRunning {
				processorTimeout = time.After(interval)
				processorIsRunning = true
				c.logger.Info("Issue processing restarted - received keep-alive signal")
			}
		}
	}
}

// queueAlert adds an alert to the alert queue channel.
func (c *channelManager) queueAlert(ctx context.Context, alert *models.Alert) error {
	if err := internal.TrySend(ctx, alert, c.alertCh); err != nil {
		return fmt.Errorf("failed to queue alert: %w", err)
	}
	return nil
}

// queueCommand adds a command to the command queue channel.
func (c *channelManager) queueCommand(ctx context.Context, cmd *models.Command) error {
	if err := internal.TrySend(ctx, cmd, c.commandCh); err != nil {
		return fmt.Errorf("failed to queue command: %w", err)
	}
	return nil
}

// keepAlive sends a keep-alive signal to the channel manager, indicating that open issues exist.
// This is used by the coordinator to ensure processing of active issues in the channel, even if no new alerts or commands are received.
func (c *channelManager) keepAlive(ctx context.Context) error {
	if err := internal.TrySend(ctx, struct{}{}, c.keepAliveCh); err != nil {
		return fmt.Errorf("failed to queue keep-alive signal: %w", err)
	}
	return nil
}

// drainChannels nacks all remaining messages in the channel manager's internal buffers.
// This ensures messages are returned to the queue for reprocessing by another instance.
func (c *channelManager) drainChannels() {
	drainCtx, cancel := context.WithTimeout(context.Background(), time.Duration(c.cfg.ChannelManagerDrainTimeoutMs)*time.Millisecond)
	defer cancel()

	drained := 0

	for {
		select {
		case alert := <-c.alertCh:
			alert.Nack()
			drained++
		case cmd := <-c.commandCh:
			cmd.Nack()
			drained++
		case <-drainCtx.Done():
			c.logger.Errorf("Channel manager drain timeout reached after draining %d messages", drained)
			return
		default:
			// No more messages available
			if drained > 0 {
				c.logger.WithField("count", drained).Info("Drained messages from channel manager buffers")
			}
			return
		}
	}
}

// findIssueBySlackPost attempts to find an existing issue by the specified Slack post ID.
// If no issue is found, nil is returned.
func (c *channelManager) findIssueBySlackPost(ctx context.Context, slackPostID string, includeArchived bool) (*models.Issue, error) {
	_, issueBody, err := c.db.FindIssueBySlackPostID(ctx, c.channelID, slackPostID)
	if err != nil {
		return nil, fmt.Errorf("failed to search for issue in database: %w", err)
	}

	if issueBody == nil {
		return nil, nil
	}

	issue := &models.Issue{}

	if err := json.Unmarshal(issueBody, issue); err != nil {
		return nil, fmt.Errorf("failed to unmarshal issue body: %w", err)
	}

	if issue.LastAlert == nil {
		return nil, errors.New("issue has nil LastAlert after unmarshal")
	}

	// Sanity check
	if issue.LastAlert.SlackChannelID != c.channelID {
		return nil, errors.New("issue found in database is not associated with the current channel")
	}

	// Sanity check
	if issue.SlackPostID != slackPostID {
		return nil, errors.New("issue found in database does not match the specified Slack post ID")
	}

	if !includeArchived && issue.Archived {
		return nil, nil
	}

	return issue, nil
}

// processAlert handles an incoming alert, by adding it to an existing issue or creating a new issue.
// The alert may be ignored in certain situations.
//
// This method must obtain a lock for the channel before processing the alert.
func (c *channelManager) processAlert(ctx context.Context, alert *models.Alert) error {
	lock, err := c.obtainLock(ctx, c.channelID, 5*time.Minute, 30*time.Second)
	if err != nil {
		alert.Nack()
		c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "lock_timeout")
		c.recordAlert(alert, storage.InsightsEventAlertRetried, storage.InsightsReasonLockTimeout)
		return fmt.Errorf("failed to obtain lock for channel %s after 30 seconds: %w", c.channelID, err)
	}

	defer c.releaseLock(lock)

	// Resolved before any metric is recorded, so that a first successful lookup sets the label first.
	slackChannelName := c.currentSlackChannelName(ctx)

	c.counterAdd(alertsTotal, 1)

	if c.cfg.EnableLegacyFeatures {
		alert.ApplyLegacyFields()
	}

	alert.SetDefaultValues(c.managerSettings.GetSettings())
	alert.SlackChannelName = slackChannelName
	c.setRecipient(ctx, alert)

	if err := alert.Validate(); err != nil {
		// Non-retryable: the alert data is malformed and will never become valid.
		// This really should not happen, since the API is expected to reject such alerts before queuing them.
		// Ack the alert to remove it from the queue, and log the error for debugging.
		alert.Ack()
		c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "discarded")
		c.recordAlert(alert, storage.InsightsEventAlertDropped, storage.InsightsReasonInvalid)
		return fmt.Errorf("alert is invalid: %w", err)
	}

	// Guard: alerts with webhooks require an encryption key to decrypt payloads.
	// This should not normally happen - the API is expected to reject such alerts before queuing them.
	// If this alert was injected directly into the queue (bypassing the API), we log and discard it.
	if len(alert.Webhooks) > 0 && c.cfg.EncryptionKey == "" {
		c.logger.WithFields(alert.LogFields()).Error("Ignoring alert with webhook payloads: no encryption key is configured")
		alert.Ack()
		c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "discarded")
		c.recordAlert(alert, storage.InsightsEventAlertDropped, storage.InsightsReasonMissingEncryptionKey)
		return nil
	}

	logger := c.logger.WithFields(alert.LogFields())

	if err := c.cleanAlertEscalations(ctx, alert, logger); err != nil {
		// Transient: Slack API call failed; nack so the alert is retried.
		alert.Nack()
		c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "slack_error")
		c.recordAlert(alert, storage.InsightsEventAlertRetried, storage.InsightsReasonSlackError)
		return fmt.Errorf("failed to clean alert escalations: %w", err)
	}

	// Re-check move mapping inside the lock — guards against the race where the coordinator
	// routed this alert before a concurrent escalation saved the move mapping.
	moveMappingBody, err := c.db.FindMoveMapping(ctx, alert.OriginalSlackChannelID, alert.CorrelationID)
	if err != nil {
		alert.Nack()
		c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "db_error")
		c.recordAlert(alert, storage.InsightsEventAlertRetried, storage.InsightsReasonDBError)
		return fmt.Errorf("failed to re-verify move mapping: %w", err)
	}

	if moveMappingBody != nil {
		moveMapping := &models.MoveMapping{}

		if err := json.Unmarshal(moveMappingBody, moveMapping); err != nil {
			// Non-retryable: the move mapping in the DB is corrupt; retrying hits the same data.
			alert.Ack()
			c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "discarded")
			c.recordAlert(alert, storage.InsightsEventAlertDropped, storage.InsightsReasonCorruptMoveMapping)
			return fmt.Errorf("failed to unmarshal move mapping during re-check: %w", err)
		}

		if moveMapping.TargetChannelID != c.channelID {
			alert.Nack()
			c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "move_race")
			c.recordAlert(alert, storage.InsightsEventAlertRetried, storage.InsightsReasonMoveRace)
			c.logger.WithFields(alert.LogFields()).
				WithField("correct_channel_id", moveMapping.TargetChannelID).
				Info("Alert was misrouted due to concurrent escalation; re-queuing for correct channel")
			return nil
		}
	}

	_, issueBody, err := c.db.FindOpenIssueByCorrelationID(ctx, c.channelID, alert.CorrelationID)
	if err != nil {
		// Transient: database call failed; nack so the alert is retried.
		alert.Nack()
		c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "db_error")
		c.recordAlert(alert, storage.InsightsEventAlertRetried, storage.InsightsReasonDBError)
		return fmt.Errorf("failed to find open issue by correlation ID: %w", err)
	}

	var outcome alertOutcome

	if issueBody != nil {
		issue := &models.Issue{}

		if err := json.Unmarshal(issueBody, issue); err != nil {
			// Non-retryable: the issue record in the DB is corrupt; retrying hits the same data.
			alert.Ack()
			c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "discarded")
			c.recordAlert(alert, storage.InsightsEventAlertDropped, storage.InsightsReasonCorruptIssue)
			return fmt.Errorf("failed to unmarshal issue body: %w", err)
		}

		if issue.LastAlert == nil {
			// Non-retryable: corrupt DB state that retrying cannot repair.
			alert.Ack()
			c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "discarded")
			c.recordAlert(alert, storage.InsightsEventAlertDropped, storage.InsightsReasonCorruptIssue)
			return errors.New("issue has nil LastAlert after unmarshal")
		}

		if outcome, err = c.addAlertToExistingIssue(ctx, issue, alert); err != nil {
			// Transient: database or Slack API call failed; nack so the alert is retried.
			alert.Nack()
			c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "db_error")
			c.recordAlert(alert, storage.InsightsEventAlertRetried, storage.InsightsReasonDBError)
			return fmt.Errorf("failed to add alert to existing issue: %w", err)
		}
	} else {
		if outcome, err = c.createNewIssue(ctx, alert, logger); err != nil {
			// Transient: database or Slack API call failed; nack so the alert is retried.
			alert.Nack()
			c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "db_error")
			c.recordAlert(alert, storage.InsightsEventAlertRetried, storage.InsightsReasonDBError)
			return fmt.Errorf("failed to create new issue: %w", err)
		}
	}

	// The issue has already been saved, so the alert is processed even if saving the alert record fails.
	// Retrying would re-apply the alert to the updated issue, where it is ignored as not newer.
	if err := c.db.SaveAlert(ctx, &alert.Alert); err != nil {
		logger.Errorf("Failed to save alert to database: %s", err)
	}

	// Ack the alert to remove it from the queue, since it has been successfully processed.
	alert.Ack()
	c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "alert", "success")

	// The outcome is recorded after the ack, so that retried attempts are not counted as processed.
	c.recordAlert(alert, outcome.eventType, outcome.reason)

	return nil
}

// cleanAlertEscalations ensures that escalations that will move the issue to another channel, actually point to valid alert channels.
// If not, the move directive is removed.
// Errors returned from this method indicate a Slack API error, typically of a transient nature.
//
// Issues in direct messages cannot be moved, and issues cannot be moved to direct messages: such move directives
// are removed too.
func (c *channelManager) cleanAlertEscalations(ctx context.Context, alert *models.Alert, logger types.Logger) error {
	if !slices.ContainsFunc(alert.Escalation, func(e *types.Escalation) bool { return e.MoveToChannel != "" }) {
		return nil
	}

	isDM, err := c.directMessage(ctx)
	if err != nil {
		return err
	}

	for _, escalation := range alert.Escalation {
		if escalation.MoveToChannel == "" {
			continue
		}

		if isDM {
			logger.WithField("target_slack_channel_id", escalation.MoveToChannel).Info("Ignoring alert escalation move of issue in direct message")
			escalation.MoveToChannel = ""

			continue
		}

		validChannel, reason, err := c.moveTargetIsValid(ctx, escalation.MoveToChannel)
		if err != nil {
			return err
		}

		if !validChannel {
			logger.WithField("target_slack_channel_id", escalation.MoveToChannel).WithField("reason", reason).Info("Ignoring alert escalation move to invalid channel")
			escalation.MoveToChannel = ""
		}
	}

	return nil
}

// processCmd handles an incoming command.
//
// This method must obtain a lock for the channel before processing the command.
func (c *channelManager) processCmd(ctx context.Context, cmd *models.Command) error {
	lock, err := c.obtainLock(ctx, c.channelID, 5*time.Minute, 30*time.Second)
	if err != nil {
		cmd.Nack() // Nack the command if we fail to obtain the lock. This is the only case where we nack a command.
		c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "command", "lock_timeout")
		return fmt.Errorf("failed to obtain lock for channel %s after 30 seconds: %w", c.channelID, err)
	}

	// The lock is released after the command is fully processed.
	defer c.releaseLock(lock)

	// Commands are attempted exactly once. Increment metric and ack after processing regardless of outcome.
	issue, skipped, cmdErr := c.execCmd(ctx, cmd)

	// Internal commands are not user actions, so they are not recorded as insights command events.
	if !cmd.IsInternal() {
		c.recordCommand(cmd, issue, skipped, cmdErr)
	}

	c.metrics.CounterInc(commandsProcessedTotalMetric, string(cmd.Action))

	cmd.Ack()

	if cmdErr != nil {
		c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "command", "discarded")
	} else {
		c.metrics.CounterInc(queueMessagesProcessedTotalMetric, "command", "success")
	}

	return cmdErr
}

// execCmd executes a command. It returns the issue the command applied to (nil if none), and whether the
// command was skipped because no issue was found.
func (c *channelManager) execCmd(ctx context.Context, cmd *models.Command) (*models.Issue, bool, error) {
	logger := c.logger.WithFields(cmd.LogFields())

	issue, err := c.findIssueBySlackPost(ctx, cmd.SlackPostID, cmd.IncludeArchivedIssues)
	if err != nil {
		return nil, false, fmt.Errorf("failed to find issue by Slack post ID: %w", err)
	}

	if issue == nil && !cmd.ExecuteWhenNoIssueFound {
		logger.Info("No issue found for Slack message command")

		if cmd.Action == models.CommandActionWebhook {
			outcome := models.NewWebhookOutcome(cmd, "", models.WebhookOutcomeFailed).Failed(models.WebhookReasonIssueNotActive, false)
			go notifyWebhookOutcome(ctx, c.slackClient, outcome)
		}

		return nil, true, nil
	}

	if issue != nil {
		logger = logger.WithFields(issue.LogFields())
	}

	cmdFunc, ok := c.cmdFuncs[cmd.Action]
	if !ok {
		return issue, false, fmt.Errorf("missing handler func for cmd %v", cmd.Action)
	}

	wasResolved := issue != nil && issue.IsResolved()

	dbUpdateNeeded, err := cmdFunc(ctx, issue, cmd, logger)
	if err != nil {
		return issue, false, fmt.Errorf("failed to execute command: %w", err)
	}

	if issue != nil && dbUpdateNeeded {
		if err := c.db.SaveIssue(ctx, issue); err != nil {
			return issue, false, fmt.Errorf("failed to save issue to database: %w", err)
		}

		c.recordResolveTransition(issue, wasResolved, storage.InsightsReasonUser, cmd)
	}

	return issue, false, nil
}

// processActiveIssues processes all active issues. It handles escalations, archiving and Slack updates (where needed).
// It skips processing if the last processing time is within the specified interval. This may happen if there are
// multiple managers running in parallel, e.g. in a Kubernetes cluster.
//
// It returns the number of issues left to process (including fire-and-forget issues), or, if skipped, the number of
// open issues (excluding fire-and-forget issues) found by the other instance. Zero stops the processing loop.
//
// This method must obtain a lock for the channel before processing the issues.
func (c *channelManager) processActiveIssues(ctx context.Context, minInterval time.Duration) (int, error) {
	lock, err := c.obtainLock(ctx, c.channelID, 5*time.Minute, 2*minInterval)
	if err != nil {
		return 0, fmt.Errorf("failed to obtain lock for channel %s after 2 minutes: %w", c.channelID, err)
	}

	defer c.releaseLock(lock)
	processingState, err := c.db.FindChannelProcessingState(ctx, c.channelID)
	if err != nil {
		return 0, fmt.Errorf("failed to find channel processing state: %w", err)
	}

	// No processing state found means this is the first time we are processing this channel.
	// Create a new processing state and proceed.
	if processingState == nil {
		processingState = storage.NewChannelProcessingState(c.channelID)
		c.logger.Debug("No channel processing state found in database, creating a new one")
	}

	timeSinceLastProcessed := time.Since(processingState.LastProcessed)

	// If the processing state indicates that the channel was processed recently, skip processing.
	// This can happen if there are multiple managers running in parallel, e.g. in a Kubernetes cluster.
	if timeSinceLastProcessed < minInterval {
		c.logger.WithField("last_processed", timeSinceLastProcessed).WithField("min_interval", minInterval).Debug("Skipping issue processing due to recent processing by other manager")
		c.counterAdd(processActiveIssuesSkippedMetric, 1)

		// Take over the open issue count from the other instance's run, so that this instance's gauge is not stuck
		// at its own last value (the dashboard takes the max over instances). The persisted count is taken before
		// archiving, so issues archived by that run are still counted until the next run.
		// A channel with only fire-and-forget issues returns zero here, which is fine: the other instance keeps
		// processing the channel until they are archived.
		c.setOpenIssues(float64(processingState.OpenIssues))

		return processingState.OpenIssues, nil
	}

	c.logger.WithField("last_processed", timeSinceLastProcessed).WithField("min_interval", minInterval).Debug("Processing issues in channel")

	issueBodies, err := c.db.LoadOpenIssuesInChannel(ctx, c.channelID)
	if err != nil {
		return 0, fmt.Errorf("failed to load open issues from database: %w", err)
	}

	issues := make(map[string]*models.Issue, len(issueBodies))
	followUpIssues := 0

	for _, body := range issueBodies {
		issue := &models.Issue{}

		if err := json.Unmarshal(body, issue); err != nil {
			return 0, fmt.Errorf("failed to unmarshal issue body: %w", err)
		}

		if issue.LastAlert == nil {
			return 0, errors.New("issue has nil LastAlert after unmarshal")
		}

		issues[issue.ID] = issue

		if !issue.IsFireAndForget() {
			followUpIssues++
		}
	}

	now := time.Now().UTC()

	// The previous run (by any manager instance) decides whether a channel stats snapshot is due.
	prevRun := channelStatsPrevRun{processed: processingState.LastProcessed, openIssues: processingState.OpenIssues}

	// Update the processing state with the current time. This is used to ensure that the processing is not repeated too often (by multiple managers).
	processingState.LastProcessed = now

	// Update the processing state with the number of open issues in the channel. Fire-and-forget issues are not
	// counted, since they are not issues in the stats sense (see models.Issue.IsFireAndForget).
	processingState.OpenIssues = followUpIssues

	// We update the LastChannelActivity only if there are issues to process (including fire-and-forget issues).
	if len(issues) > 0 {
		processingState.LastChannelActivity = now
	}

	// Save the updated processing state to the database.
	if err := c.db.SaveChannelProcessingState(ctx, processingState); err != nil {
		return 0, fmt.Errorf("failed to save channel processing state: %w", err)
	}

	// Stop here if there are no issues in the channel.
	if len(issues) == 0 {
		// The last issues may have been archived by another instance, so the gauge is not necessarily zero yet.
		c.setOpenIssues(0)
		c.recordChannelStats(now, prevRun, nil)
		return 0, nil
	}

	started := time.Now()

	c.logger.WithField("count", len(issues)).Debug("Issue processing started")

	escalationResults := []*models.EscalationResult{}
	openIssues := 0
	archivedCount := 0

	// Insights events for archived and escalated issues are recorded after the issues are saved.
	var pendingEvents []storage.InsightsEvent

	// Archived issues whose Slack posts still show webhook buttons. The buttons are removed asynchronously, after the
	// issues are saved (see sendRemoveArchivedButtonsCommands).
	var archivedWithButtons []*models.Issue

	currentChannelName := c.currentSlackChannelName(ctx)
	recipientUserID, recipientName := c.currentRecipient(ctx)

	for _, issue := range issues {
		if issue.IsReadyForArchiving() {
			err := c.registerIssueAsArchived(ctx, issue)

			// The issue is archived (and saved as such below) even if registerIssueAsArchived failed.
			if issue.HasArchivedWebhookButtons() && issue.SlackPostID != models.PostIDInvalidChannel {
				archivedWithButtons = append(archivedWithButtons, issue)
			}

			if err != nil {
				c.logger.WithFields(issue.LogFields()).Errorf("Failed to archive issue: %s", err)
			} else if !issue.IsFireAndForget() {
				// Fire-and-forget issues are not counted as archived, and have no archived insights event.
				archivedCount++

				if c.insights.Enabled() {
					pendingEvents = append(pendingEvents, issue.ArchivedInsightsEvent(now))
				}
			}
			continue
		}

		if !issue.IsFireAndForget() {
			openIssues++
		}

		// Expire the post-click state if no alert was received in time. The issue is saved and updated in Slack below.
		issue.ExpirePostClickState(now)

		// The channel name may have changed since the issue was created. Update it if needed.
		// An unknown name never blanks a known one.
		if currentChannelName != "" {
			issue.LastAlert.SlackChannelName = currentChannelName
		}

		// Issues created before the recipient was stored get it here, and a changed name is updated.
		applyRecipient(issue.LastAlert, recipientUserID, recipientName)

		result := issue.ApplyEscalationRules()
		escalationResults = append(escalationResults, result)

		if result.Changed && c.insights.Enabled() {
			e := issue.InsightsEvent(storage.InsightsEventIssueEscalated, "")
			e.PrevSeverity = result.PrevSeverity
			pendingEvents = append(pendingEvents, e)
		}
	}

	if archivedCount > 0 {
		c.counterAdd(issuesArchivedTotalMetric, float64(archivedCount))
	}

	movedIssues := make(map[string]struct{})

	for _, result := range escalationResults {
		if !result.Escalated || result.MoveToChannel == "" {
			continue
		}

		if err := c.moveEscalatedIssue(ctx, result); err != nil {
			// The escalation is evaluated again in the next cycle, so the move is retried then
			if errors.Is(err, slack.ErrPendingPostUnresolved) {
				c.logger.WithFields(result.Issue.LogFields()).Debug("Escalation move postponed until the pending Slack post is resolved")
				continue
			}

			// Evaluated again every cycle, so logged at debug level. The issue stays (and is updated) in this channel.
			if errors.Is(err, errMoveTargetHasOpenIssue) {
				c.logger.WithFields(result.Issue.LogFields()).WithField("reason", err.Error()).Debug("Escalation move refused")
				continue
			}

			c.logger.WithFields(result.Issue.LogFields()).Errorf("Failed to move issue on escalation: %s", err)
			continue
		}

		c.counterAdd(issuesEscalatedTotalMetric, 1)
		movedIssues[result.Issue.ID] = struct{}{}
		openIssues--
	}

	issuesToUpdate := []*models.Issue{}

	// If the issue was moved, we do not update it in Slack or the database. The move process has already taken care of that.
	for _, issue := range issues {
		if _, ok := movedIssues[issue.ID]; ok {
			c.logger.WithFields(issue.LogFields()).Debug("Issue was moved, skipping update in Slack and database")
			continue
		}

		issuesToUpdate = append(issuesToUpdate, issue)
	}

	// Update the issues in Slack.
	// Errors from the Slack client are logged, but not returned.
	if err := c.slackClient.Update(ctx, c.channelID, issuesToUpdate); err != nil {
		c.logger.Errorf("Failed to update issues in Slack: %s", err)
	}

	// Saved the issues to the database. This includes archived issues, which are marked as such in the database.
	if err := c.saveIssuesToDB(ctx, issuesToUpdate); err != nil {
		return 0, fmt.Errorf("failed to save issues to database: %w", err)
	}

	for _, e := range pendingEvents {
		c.insights.Record(e)
	}

	// Only after the archived state is saved, so that the commands find the issues as archived.
	c.sendRemoveArchivedButtonsCommands(ctx, archivedWithButtons)

	c.recordChannelStats(now, prevRun, issuesToUpdate)

	elapsed := time.Since(started)
	c.logger.WithField("count", len(issuesToUpdate)).WithField("moved_count", len(movedIssues)).WithField("elapsed", elapsed).Debug("Issue processing completed")

	c.observe(processActiveIssuesDurationMetric, elapsed.Seconds())
	c.setOpenIssues(float64(openIssues))

	// Fire-and-forget issues keep the processing loop running until they are archived.
	return len(issues), nil
}

// registerIssueAsArchived marks the issue as archived (but does not update it in the database).
// It also deletes any escalation or handoff move mappings related to the issue, if applicable.
func (c *channelManager) registerIssueAsArchived(ctx context.Context, issue *models.Issue) error {
	issue.RegisterArchiving()

	c.logger.WithField("correlation_id", issue.CorrelationID).Info("Issue archived")

	moveMappingBody, err := c.db.FindMoveMapping(ctx, issue.LastAlert.OriginalSlackChannelID, issue.CorrelationID)
	if err != nil {
		return fmt.Errorf("failed to find move mapping for issue %s in channel %s: %w", issue.CorrelationID, issue.LastAlert.OriginalSlackChannelID, err)
	}

	if moveMappingBody != nil {
		var moveMapping *models.MoveMapping

		if err := json.Unmarshal(moveMappingBody, &moveMapping); err != nil {
			return fmt.Errorf("failed to unmarshal move mapping body: %w", err)
		}

		// Escalation and handoff moves apply to a single issue: a new issue with the same correlation ID starts over
		// in the original channel (for a handoff, the direct message, so that the recipient decides again).
		if moveMapping.Reason == models.MoveIssueReasonEscalation || moveMapping.Reason == models.MoveIssueReasonHandoff {
			if err := c.db.DeleteMoveMapping(ctx, moveMapping.OriginalChannelID, moveMapping.CorrelationID); err != nil {
				return fmt.Errorf("failed to delete %s move mapping for issue %s in channel %s: %w", moveMapping.Reason, moveMapping.CorrelationID, moveMapping.OriginalChannelID, err)
			}

			c.logger.WithField("correlation_id", moveMapping.CorrelationID).WithField("move_reason", moveMapping.Reason).Info("Move mapping deleted for archived issue")
		}
	}

	return nil
}

// moveEscalatedIssue moves the specified issue to the channel indicated by the escalation result.
func (c *channelManager) moveEscalatedIssue(ctx context.Context, escalationResult *models.EscalationResult) error {
	validChannel, reason, err := c.moveTargetIsValid(ctx, escalationResult.MoveToChannel)
	if err != nil {
		return err
	}

	logger := c.logger.WithFields(escalationResult.Issue.LogFields())

	if !validChannel {
		return fmt.Errorf("failed to move issue to channel %s: %s", escalationResult.MoveToChannel, reason)
	}

	return c.moveIssue(ctx, escalationResult.Issue, escalationResult.MoveToChannel, models.MoveIssueReasonEscalation, "N/A", logger)
}

// moveTargetIsValid reports whether issues can be moved to the given channel: an alert channel that is not a direct
// message. If not, the reason is returned.
func (c *channelManager) moveTargetIsValid(ctx context.Context, channelID string) (bool, string, error) {
	validChannel, reason, err := c.slackClient.IsAlertChannel(ctx, channelID)
	if err != nil {
		return false, "", fmt.Errorf("failed to check if channel %s is a valid alert channel: %w", channelID, err)
	}

	if !validChannel {
		return false, reason, nil
	}

	isDM, err := c.slackClient.IsDirectMessage(ctx, channelID)
	if err != nil {
		return false, "", fmt.Errorf("failed to check if channel %s is a direct message: %w", channelID, err)
	}

	if isDM {
		return false, "issues cannot be moved to direct messages", nil
	}

	return true, "", nil
}

// addAlertToExistingIssue adds a new alert to an existing issue, updates the corresponding Slack post, and finally updates the issue in the database.
func (c *channelManager) addAlertToExistingIssue(ctx context.Context, issue *models.Issue, alert *models.Alert) (alertOutcome, error) {
	prevSeverity := issue.LastAlert.Severity
	wasResolved := issue.IsResolved()

	// Any alert for the issue clears the post-click state, even if the alert is ignored below.
	postClickCleared, postClickWasVisible := issue.ClearPostClickState()

	updated, ignoreReason := issue.AddAlertWithReason(alert, c.logger)

	if !updated {
		c.counterAdd(alertsIgnoredTotalMetric, 1)

		// The issue is otherwise unchanged, so only the post-click state needs to be saved and removed from Slack.
		if postClickCleared {
			if err := c.saveClearedPostClickState(ctx, issue, postClickWasVisible); err != nil {
				return alertOutcome{}, err
			}
		}

		return alertOutcome{eventType: storage.InsightsEventAlertIgnored, reason: ignoreReason}, nil
	}

	// Update the issue in Slack. Frequent updates are throttled, unless the update has a significant change. An alert
	// that clears a post-click state (typically the receiving system's response to a button click) changes the
	// buttons, so the user who clicked gets immediate feedback.
	// Errors from the Slack client are logged, but not returned.
	if err := c.slackClient.UpdateSingleIssue(ctx, issue, "alert added to existing issue"); err != nil {
		c.logger.Errorf("Failed to update issue in Slack: %s", err)
	}

	if err := c.db.SaveIssue(ctx, issue); err != nil {
		return alertOutcome{}, fmt.Errorf("failed to save issue to database: %w", err)
	}

	c.counterAdd(alertsGroupedTotalMetric, 1)

	if c.insights.Enabled() {
		e := issue.InsightsEvent(storage.InsightsEventIssueUpdated, "")
		e.PrevSeverity = prevSeverity
		c.insights.Record(e)
		c.recordResolveTransition(issue, wasResolved, storage.InsightsReasonAlert, nil)
	}

	return alertOutcome{eventType: storage.InsightsEventAlertGrouped}, nil
}

// saveClearedPostClickState updates the Slack post (if the post-click state was visible) and saves the issue,
// after the post-click state was cleared by an ignored alert.
func (c *channelManager) saveClearedPostClickState(ctx context.Context, issue *models.Issue, wasVisible bool) error {
	if wasVisible {
		// Errors from the Slack client are logged, but not returned.
		if err := c.slackClient.UpdateSingleIssue(ctx, issue, "webhook post-click state cleared"); err != nil {
			c.logger.Errorf("Failed to update issue in Slack: %s", err)
		}
	}

	if err := c.db.SaveIssue(ctx, issue); err != nil {
		return fmt.Errorf("failed to save issue to database: %w", err)
	}

	return nil
}

// createNewIssue creates a new issue with the specified alert, creates a new Slack post, and finally stores the issue in the database.
// Some alerts may be ignored, for various reasons.
func (c *channelManager) createNewIssue(ctx context.Context, alert *models.Alert, logger types.Logger) (alertOutcome, error) {
	// Do not create a new issue for an alert that is already resolved
	if alert.IssueFollowUpEnabled && alert.Severity == types.AlertResolved {
		logger.Info("Resolved alert ignored for new issue")
		c.counterAdd(alertsResolvedWithoutIssueTotalMetric, 1)
		return alertOutcome{eventType: storage.InsightsEventAlertIgnored, reason: storage.InsightsReasonResolvedWithoutIssue}, nil
	}

	issue := models.NewIssue(alert, c.logger)
	logger = logger.WithFields(issue.LogFields())

	// Create the issue post in Slack.
	// Errors from the Slack client are logged, but not returned.
	if err := c.slackClient.UpdateSingleIssue(ctx, issue, "new issue created"); err != nil {
		c.logger.Errorf("Failed to update new issue in Slack: %s", err)
	}

	// Save the issue to the database, regardless of any Slack errors.
	// This ensures that the issue is available in the database, even if the Slack update fails.
	if err := c.db.SaveIssue(ctx, issue); err != nil {
		return alertOutcome{}, fmt.Errorf("failed to save issue to database: %w", err)
	}

	// Fire-and-forget notifications are not issues, and are counted separately from issue metrics and events.
	if issue.IsFireAndForget() {
		logger.Info("Fire-and-forget notification created")
		c.counterAdd(fireAndForgetAlertsTotalMetric, 1)

		return alertOutcome{eventType: storage.InsightsEventAlertFireAndForget}, nil
	}

	logger.Info("Issue created")
	c.counterAdd(issuesCreatedTotalMetric, 1)

	if c.insights.Enabled() {
		e := issue.InsightsEvent(storage.InsightsEventIssueCreated, "")
		e.Time = issue.Created

		if alert.NotificationDelaySeconds > 0 {
			e.Values = map[string]float64{storage.InsightsValueNotificationDelaySeconds: float64(alert.NotificationDelaySeconds)}
		}

		c.insights.Record(e)
	}

	return alertOutcome{eventType: storage.InsightsEventAlertNewIssue}, nil
}

func (c *channelManager) saveIssuesToDB(ctx context.Context, issues []*models.Issue) error {
	if len(issues) == 0 {
		return nil
	}

	// Convert issues to storage.Issue slice for db.SaveIssues
	issuesToUpdate := make([]storage.Issue, len(issues))

	for i, issue := range issues {
		issuesToUpdate[i] = issue
	}

	if err := c.db.SaveIssues(ctx, issuesToUpdate...); err != nil {
		return fmt.Errorf("failed to update issues in database: %w", err)
	}

	c.logger.WithField("count", len(issues)).Debug("Issues saved to database")

	return nil
}

func (c *channelManager) terminateIssue(ctx context.Context, issue *models.Issue, cmd *models.Command, logger types.Logger) (bool, error) {
	logger.Info("Cmd: terminate issue")
	c.metrics.CounterInc(issueEventsTotalMetric, "terminated")

	if issue != nil {
		issue.RegisterTerminationRequest(cmd.UserRealName)
		return true, c.slackClient.Delete(ctx, issue, "terminate issue request", false)
	}

	return false, c.slackClient.DeletePost(ctx, cmd.SlackChannelID, cmd.SlackPostID)
}

func (c *channelManager) resolveIssue(ctx context.Context, issue *models.Issue, cmd *models.Command, logger types.Logger) (bool, error) {
	logger.Info("Cmd: resolve issue")
	c.metrics.CounterInc(issueEventsTotalMetric, "resolved")

	issue.RegisterResolveRequest(cmd.UserRealName)

	return true, c.slackClient.UpdateSingleIssue(ctx, issue, "resolve issue request")
}

func (c *channelManager) unresolveIssue(ctx context.Context, issue *models.Issue, _ *models.Command, logger types.Logger) (bool, error) {
	logger.Info("Cmd: unresolve issue")
	c.metrics.CounterInc(issueEventsTotalMetric, "unresolved")

	issue.RegisterUnresolveRequest()

	return true, c.slackClient.UpdateSingleIssue(ctx, issue, "unresolve issue request")
}

func (c *channelManager) investigateIssue(ctx context.Context, issue *models.Issue, cmd *models.Command, logger types.Logger) (bool, error) {
	logger.Info("Cmd: investigate issue")
	c.metrics.CounterInc(issueEventsTotalMetric, "investigated")

	issue.RegisterInvestigateRequest(cmd.UserRealName)

	return true, c.slackClient.UpdateSingleIssue(ctx, issue, "investigate issue request")
}

func (c *channelManager) uninvestigateIssue(ctx context.Context, issue *models.Issue, _ *models.Command, logger types.Logger) (bool, error) {
	logger.Info("Cmd: uninvestigate issue")
	c.metrics.CounterInc(issueEventsTotalMetric, "uninvestigated")

	issue.RegisterUninvestigateRequest()

	return true, c.slackClient.UpdateSingleIssue(ctx, issue, "uninvestigate issue request")
}

func (c *channelManager) muteIssue(ctx context.Context, issue *models.Issue, cmd *models.Command, logger types.Logger) (bool, error) {
	logger.Info("Cmd: mute issue")
	c.metrics.CounterInc(issueEventsTotalMetric, "muted")

	issue.RegisterMuteRequest(cmd.UserRealName)

	return true, c.slackClient.UpdateSingleIssue(ctx, issue, "mute issue request")
}

func (c *channelManager) unmuteIssue(ctx context.Context, issue *models.Issue, _ *models.Command, logger types.Logger) (bool, error) {
	logger.Info("Cmd: unmute issue")
	c.metrics.CounterInc(issueEventsTotalMetric, "unmuted")

	issue.RegisterUnmuteRequest()

	return true, c.slackClient.UpdateSingleIssue(ctx, issue, "unmute issue request")
}

func (c *channelManager) handleMoveIssueCmd(ctx context.Context, issue *models.Issue, cmd *models.Command, logger types.Logger) (bool, error) {
	logger.Info("Cmd: move issue")

	if cmd.Parameters == nil {
		return false, errors.New("missing command parameters in move issue command")
	}

	if handoff, _ := cmd.Parameters[models.MoveIssueParamHandoff].(bool); handoff {
		return false, c.handoffIssue(ctx, issue, cmd, logger)
	}

	targetChannel, ok := cmd.Parameters["targetChannelId"]
	if !ok {
		return false, errors.New("missing key 'targetChannelId' in move issue command parameters")
	}

	targetChannelStr, ok := targetChannel.(string)
	if !ok {
		return false, errors.New("target channel ID is not a string")
	}

	// We return false, indicating that the issue does not need to be saved to the database.
	// The moveIssue method will handle saving the issue to the database.
	return false, ignoreRefusedMove(c.moveIssue(ctx, issue, targetChannelStr, models.MoveIssueReasonUserCommand, cmd.UserRealName, logger), logger)
}

// ignoreRefusedMove returns nil, and logs the refusal, if err is errMoveTargetHasOpenIssue: the move was refused, and
// nothing was changed. The user was told when the move was requested (the controllers check the same), so this only
// happens if the issue in the target channel was created in the meantime. Other errors are returned as they are.
func ignoreRefusedMove(err error, logger types.Logger) error {
	if errors.Is(err, errMoveTargetHasOpenIssue) {
		logger.WithField("reason", err.Error()).Info("Move refused")
		return nil
	}

	return err
}

func (c *channelManager) showIssueOptionButtons(ctx context.Context, issue *models.Issue, _ *models.Command, logger types.Logger) (bool, error) {
	logger.Info("Cmd: show issue option buttons")

	issue.RegisterShowOptionButtonsRequest()

	return true, c.slackClient.UpdateSingleIssue(ctx, issue, "show issue option buttons request")
}

func (c *channelManager) hideIssueOptionButtons(ctx context.Context, issue *models.Issue, _ *models.Command, logger types.Logger) (bool, error) {
	logger.Info("Cmd: hide issue option buttons")

	issue.RegisterHideOptionButtonsRequest()

	return true, c.slackClient.UpdateSingleIssue(ctx, issue, "hide issue option buttons request")
}

// handoffIssue hands the issue off from its direct message to the channel of its route key (see [types.Handoff]), as
// requested by the recipient with the handoff button. The target channel is taken from the issue. Issues that can no
// longer be handed off (e.g. resolved, or already handed off by an earlier click) are skipped. After the move, a
// notice is posted in the direct message.
func (c *channelManager) handoffIssue(ctx context.Context, issue *models.Issue, cmd *models.Command, logger types.Logger) error {
	if !issue.CanBeHandedOff() {
		logger.Info("Issue can no longer be handed off, handoff skipped")
		return nil
	}

	isDM, err := c.directMessage(ctx)
	if err != nil {
		return err
	}

	if !isDM {
		return fmt.Errorf("cannot hand off issue %s: channel %s is not a direct message", issue.CorrelationID, c.channelID)
	}

	targetChannel := issue.LastAlert.HandoffChannelID
	logger = logger.WithField("target_slack_channel_id", targetChannel)

	validChannel, reason, err := c.moveTargetIsValid(ctx, targetChannel)
	if err != nil {
		return err
	}

	if !validChannel {
		return fmt.Errorf("cannot hand off issue %s to channel %s: %s", issue.CorrelationID, targetChannel, reason)
	}

	if err := ignoreRefusedMove(c.moveIssue(ctx, issue, targetChannel, models.MoveIssueReasonHandoff, cmd.UserRealName, logger), logger); err != nil {
		return err
	}

	if !issue.IsHandedOff() {
		return nil
	}

	if err := c.slackClient.PostHandoffNotice(ctx, issue, c.channelID, cmd.UserID); err != nil {
		logger.Errorf("Failed to post handoff notice in direct message: %s", err)
	}

	return nil
}

// errMoveTargetHasOpenIssue is returned by moveIssue when the target channel already has an open issue with the same
// correlation ID. The issue is not moved: two open issues with the same correlation ID in a channel would split its
// alerts between them (or, with some databases, fail every lookup of the correlation ID).
var errMoveTargetHasOpenIssue = errors.New("target channel already has an open issue with the same correlation ID")

func (c *channelManager) moveIssue(ctx context.Context, issue *models.Issue, targetChannel string, reason models.MoveIssueReason, username string, logger types.Logger) error {
	if issue.LastAlert.SlackChannelID == targetChannel {
		logger.Errorf("Cannot move issue %s to the same channel", issue.CorrelationID)
		return nil
	}

	// Handed off issues stay in the channel they were handed off to.
	if issue.IsHandedOff() {
		logger.WithField("target_slack_channel_id", targetChannel).Info("Ignoring move of handed off issue")
		return nil
	}

	// Obtain a lock for the *target channel*
	targetChannelLock, err := c.obtainLock(ctx, targetChannel, 30*time.Second, time.Minute)
	if err != nil {
		return fmt.Errorf("failed to obtain lock for target channel %s after 1 minute: %w", targetChannel, err)
	}

	defer c.releaseLock(targetChannelLock)

	// Issues in the target channel are created and moved under its lock, so the check holds until the move is done.
	targetIssueID, _, err := c.db.FindOpenIssueByCorrelationID(ctx, targetChannel, issue.CorrelationID)
	if err != nil {
		return fmt.Errorf("failed to check for open issues with correlation ID %s in target channel %s: %w", issue.CorrelationID, targetChannel, err)
	}

	if targetIssueID != "" && targetIssueID != issue.UniqueID() {
		return fmt.Errorf("cannot move issue %s to channel %s: %w", issue.CorrelationID, targetChannel, errMoveTargetHasOpenIssue)
	}

	// Remove the current Slack post (if any), before anything else is changed. If the issue has a pending post that
	// is not resolved yet (slack.ErrPendingPostUnresolved), the move is postponed, and nothing has changed yet.
	if err := c.slackClient.Delete(ctx, issue, "Issue moved between channels", false); err != nil {
		return err
	}

	// The original channel is the channel where the issue was created. If this is the same as the target channel, we need to delete the move mapping.
	originalChannel := issue.LastAlert.OriginalSlackChannelID

	// The source channel is the channel where the issue is currently located (i.e. the channel managed by this channel manager).
	// It may or may not be the same as the original channel, depending on how many times the issue has been moved.
	sourceChannel := c.channelID

	if originalChannel != targetChannel {
		// Create a new move mapping to track the move of the issue. The mapping must be created for the original channel,
		// not the current source channel, since the issue may have been moved multiple times.
		moveMapping := models.NewMoveMapping(issue.CorrelationID, originalChannel, targetChannel, reason)

		// Save information about the move, so that future alerts are routed correctly.
		// If a previous move mappings exists for the current combination of channel and correlation ID, it will be overwritten.
		if err := c.db.SaveMoveMapping(ctx, moveMapping); err != nil {
			return err
		}

		logger.WithField("target_slack_channel_id", targetChannel).WithField("correlation_id", issue.CorrelationID).Info("Move mapping saved")
	} else {
		// If the original and target channels are the same, we remove any existing move mapping for the issue.
		if err := c.db.DeleteMoveMapping(ctx, originalChannel, issue.CorrelationID); err != nil {
			return fmt.Errorf("failed to delete move mapping for issue %s in channel %s: %w", issue.CorrelationID, originalChannel, err)
		}

		logger.WithField("correlation_id", issue.CorrelationID).Info("Move mapping deleted")
	}

	// Find the Slack channel name for the new channel.
	channelName := c.slackClient.GetChannelName(ctx, targetChannel)

	// Keep the issue state from before the move request, so that it can be restored if the database move fails.
	// The last alert is copied separately, since the move request changes it through the pointer.
	issueBeforeMove, alertBeforeMove := *issue, *issue.LastAlert

	// Register the move request on the issue. This will override the Slack channel ID on the last alert.
	issue.RegisterMoveRequest(reason, username, targetChannel, channelName)

	// Move the issue in the database before creating the new Slack post, since the Slack client saves the issue
	// before posting (write-ahead), and the issue must then already be stored in the target channel.
	//
	// The issue is moved with a write-ahead pending Slack post. The target channel lock is held during the move, but it
	// may expire if the Slack calls are slow (e.g. rate limit waits). The target channel manager may then process the issue
	// before the post below is created (the move mapping is already saved), and must wait for the post (and adopt it),
	// rather than create a post of its own. The pending time covers the max Slack call duration, so that the target
	// channel manager keeps waiting while the post is created. The Slack client registers a new write-ahead pending
	// post when it creates the post, so the pending state is cleared again here.
	issue.RegisterSlackPostPendingWriteAhead(internal.MaxCallDuration(c.cfg.SlackClient))

	if err := c.db.MoveIssue(ctx, issue, sourceChannel, targetChannel); err != nil {
		// Restore the issue, so that it stays in (and is posted to) the source channel. The deleted Slack post is kept
		// as deleted, since the issue state was copied after the delete.
		*issue, *issue.LastAlert = issueBeforeMove, alertBeforeMove
		return fmt.Errorf("failed to move issue in the database: %w", err)
	}

	issue.ClearSlackPostPending()

	// The issue is now stored in the target channel, so the move has succeeded, and no errors are returned from here on.
	// The caller must not process the issue in the source channel anymore.

	// Create a new Slack post for the issue in the target channel.
	// Errors from the Slack client are logged, but not returned.
	// If the Slack post is not created from some reason, it will be created on the next issue processing cycle.
	if err := c.slackClient.UpdateSingleIssue(ctx, issue, "incoming moved issue"); err != nil {
		logger.Errorf("Failed to update moved issue in Slack: %s", err)
	}

	// Save the Slack post state to the database, regardless of any Slack errors above. If the save fails, the stored
	// issue keeps its pending Slack post (the write-ahead above, or the one saved by the Slack client before posting),
	// so the target channel manager finds and adopts the post rather than creating a new one.
	if err := c.db.SaveIssue(ctx, issue); err != nil {
		logger.Errorf("Failed to save moved issue to database, the Slack post will be adopted by the target channel: %s", err)
	}

	logger.Info("Issue moved to target channel")

	if c.insights.Enabled() {
		e := issue.InsightsEvent(storage.InsightsEventIssueMoved, storage.InsightsReasonUser)
		e.ChannelID = sourceChannel
		e.RelatedChannelID = targetChannel

		switch reason {
		case models.MoveIssueReasonEscalation:
			e.Reason = storage.InsightsReasonEscalation
		case models.MoveIssueReasonHandoff:
			e.Reason = storage.InsightsReasonHandoff
			e.ActorName = username
		case models.MoveIssueReasonUserCommand:
			e.ActorName = username
		default:
			e.ActorName = username
		}

		c.insights.Record(e)
	}

	return nil
}

func (c *channelManager) handleWebhook(ctx context.Context, issue *models.Issue, cmd *models.Command, logger types.Logger) (bool, error) {
	logger.Info("Handle issue webhook")

	if cmd.WebhookParameters == nil {
		return false, errors.New("missing command webhook parameters in post webhook command")
	}

	webhook := issue.FindWebhook(cmd.WebhookParameters.WebhookID)

	if webhook == nil {
		// Typically because the alert was updated (without the webhook) after the button was clicked.
		outcome := models.NewWebhookOutcome(cmd, "", models.WebhookOutcomeFailed).Failed(models.WebhookReasonWebhookUnavailable, false)
		go notifyWebhookOutcome(ctx, c.slackClient, outcome)

		return false, fmt.Errorf("no webhook found with ID %s", cmd.WebhookParameters.WebhookID)
	}

	outcome := models.NewWebhookOutcome(cmd, webhook.ButtonText, models.WebhookOutcomeSending)

	logger = logger.WithField("webhook_target", webhook.URL)

	payload, err := internal.DecryptWebhookPayload(webhook, []byte(c.cfg.EncryptionKey))
	if err != nil {
		go notifyWebhookOutcome(ctx, c.slackClient, outcome.Failed(models.WebhookReasonConfigError, false))
		return false, fmt.Errorf("failed to decrypt webhook payload: %w", err)
	}

	var handler WebhookHandler

	for _, h := range c.webhookHandlers {
		if h.ShouldHandleWebhook(ctx, webhook.URL) {
			handler = h
			break
		}
	}

	if handler == nil {
		go notifyWebhookOutcome(ctx, c.slackClient, outcome.Failed(models.WebhookReasonConfigError, false))
		return false, fmt.Errorf("no webhook handler found for target %s", webhook.URL)
	}

	data := &types.WebhookCallback{
		ID:             cmd.WebhookParameters.WebhookID,
		Timestamp:      time.Now(),
		UserID:         cmd.UserID,
		UserRealName:   cmd.UserRealName,
		ChannelID:      cmd.SlackChannelID,
		MessageID:      cmd.SlackPostID,
		PlainTextInput: cmd.WebhookParameters.PlainTextInput,
		CheckboxInput:  cmd.WebhookParameters.CheckboxInput,
		Payload:        payload,
	}

	if c.cfg.EnableLegacyFeatures {
		data.Input = data.PlainTextInput //nolint:staticcheck // legacy compatibility
	}

	// We do this in a separate goroutine to avoid blocking the command processing.
	// The webhook may fail, in which case we log the error, inform the user and continue.
	var event *storage.InsightsEvent

	if c.insights.Enabled() {
		e := issue.InsightsEvent(storage.InsightsEventWebhookSucceeded, "")
		e.Detail = webhook.ID
		e.ActorID = cmd.UserID
		e.ActorName = cmd.UserRealName
		event = &e
	}

	// Webhooks with after-click settings register a pending post-click state, which is activated when the result
	// command is processed. The receiving system may also return after-click settings, which are applied the same way.
	// Otherwise the result isn't needed, so no result command is sent.
	issueChanged := issue.RegisterWebhookClick(webhook, cmd)

	sendResult := func(ctx context.Context, status models.WebhookOutcomeStatus, afterClick *types.WebhookAfterClick) {
		if !issueChanged && afterClick == nil {
			return
		}

		c.sendWebhookResult(ctx, cmd, status, afterClick, logger)
	}

	go postWebhook(ctx, handler, webhook.URL, data, logger, c.insights, event, c.slackClient, outcome, sendResult)

	// The issue must be saved if a pending post-click state was registered. The Slack post is not changed until delivery.
	return issueChanged, nil
}

func (c *channelManager) obtainLock(ctx context.Context, channelID string, ttl, maxWait time.Duration) (ChannelLock, error) {
	start := time.Now()
	lock, err := c.locker.Obtain(ctx, channelID, ttl, maxWait)
	if err != nil {
		c.counterAdd(channelLockAcquireFailuresTotalMetric, 1)
		return nil, fmt.Errorf("failed to obtain lock for channel %s after %d seconds: %w", c.channelID, int(maxWait.Seconds()), err)
	}

	c.metrics.Observe(channelLockAcquireDurationMetric, time.Since(start).Seconds())
	c.logger.WithField("lock_key", lock.Key()).Debug("Channel lock obtained")

	return lock, nil
}

// currentSlackChannelName returns the Slack channel name, or empty if it was never resolved. The name is looked up
// at most once per channel info cache TTL (and once per [channelNameRetryInterval] after a failed lookup), since
// a lookup per alert or per issue processing cycle causes too many conversations.info calls. The last known name
// is kept when a lookup fails, e.g. because of a Slack rate limit.
// Must only be called from the channel manager goroutine.
func (c *channelManager) currentSlackChannelName(ctx context.Context) string {
	now := time.Now()

	if c.isDirectMessage || now.Before(c.channelNameNextRefresh) {
		return c.slackChannelName
	}

	lookupCtx, cancel := context.WithTimeout(ctx, channelNameLookupTimeout)
	defer cancel()

	// Direct messages have no name (see directMessage).
	if isDM, err := c.directMessage(lookupCtx); err == nil && isDM {
		return ""
	}

	interval := channelNameRefreshInterval(c.cfg)

	if name := c.slackClient.GetChannelName(lookupCtx, c.channelID); name != "" {
		c.slackChannelName = name
		c.channelNameNextRefresh = now.Add(interval)

		c.nameResolved(name)
	} else {
		c.channelNameNextRefresh = now.Add(min(channelNameRetryInterval, interval))
	}

	return c.slackChannelName
}

// channelNameRefreshInterval returns how often a channel manager refreshes the Slack channel name: the channel info
// cache TTL, since a more frequent refresh would mostly be served from the cache anyway.
func channelNameRefreshInterval(cfg *config.ManagerConfig) time.Duration {
	if cfg == nil || cfg.SlackClient == nil {
		return config.DefaultChannelInfoCacheTTLSeconds * time.Second
	}

	return cfg.SlackClient.ChannelInfoCacheTTL()
}

// waitForGate blocks until the rate limit gate allows processing to resume.
// Returns a non-nil error only when the context is cancelled.
func (c *channelManager) waitForGate(ctx context.Context) error {
	if c.gate == nil {
		return nil
	}

	blocked, _ := c.gate.IsBlocked(ctx)
	if !blocked {
		return c.gate.Wait(ctx)
	}

	start := time.Now()
	err := c.gate.Wait(ctx)
	c.metrics.Observe(rateLimitGateBlockedDurationMetric, time.Since(start).Seconds())

	return err
}

// releaseLock releases the lock for the specified channel.
func (c *channelManager) releaseLock(lock ChannelLock) {
	key := lock.Key()

	if err := lock.Release(); err != nil {
		c.logger.WithField("lock_key", key).Errorf("Failed to release lock: %s", err)
	} else {
		c.logger.WithField("lock_key", key).Debug("Channel lock released")
	}
}

// postWebhook calls the webhook handler. If event is non-nil, it is recorded as a webhook succeeded or failed event.
// The user who clicked the webhook button is informed about the outcome, and the result (with the after-click settings
// from the receiving system, if any) is passed to sendResult (if non-nil), to report it back to the channel manager.
//
// Handlers implementing [WebhookResultHandler] may return a result message (shown to the user on delivery) or a
// [WebhookRejectedError] (shown to the user as a rejection). Rejections are reported as failed webhooks.
func postWebhook(ctx context.Context, handler WebhookHandler, target string, data *types.WebhookCallback, logger types.Logger,
	recorder *insights.Recorder, event *storage.InsightsEvent, slackClient SlackClient, outcome *models.WebhookOutcome,
	sendResult func(context.Context, models.WebhookOutcomeStatus, *types.WebhookAfterClick),
) {
	result, err := callWebhookHandler(ctx, handler, target, data, logger)

	if err != nil {
		// Problems on the receiving side are not manager errors, and the user is informed in Slack.
		if isWebhookTargetError(err) {
			logger.Infof("Failed to handle webhook: %s", err)
		} else {
			logger.Errorf("Failed to handle webhook: %s", err)
		}

		if rejected, ok := errors.AsType[*WebhookRejectedError](err); ok {
			notifyWebhookOutcome(ctx, slackClient, outcome.Rejected(webhookRejectedMessage(rejected, logger)))
		} else {
			reason, retryable := webhookFailureReason(err)
			notifyWebhookOutcome(ctx, slackClient, outcome.Failed(reason, retryable))
		}
	} else {
		message := ""
		if result != nil {
			message = result.Message
		}

		notifyWebhookOutcome(ctx, slackClient, outcome.Delivered(message))
	}

	if sendResult != nil {
		status := models.WebhookOutcomeDelivered
		if err != nil {
			status = models.WebhookOutcomeFailed
		}

		var afterClick *types.WebhookAfterClick
		if result != nil {
			afterClick = result.AfterClick
		}

		sendResult(ctx, status, afterClick)
	}

	if event != nil {
		e := *event
		if err != nil {
			e.Type = storage.InsightsEventWebhookFailed
		}

		recorder.Record(e)
	}
}

// sendWebhookResult sends a [models.CommandActionWebhookResult] command for the given webhook command to the command
// queue, so that the result is processed under the channel lock. It is not cancelled with ctx, so that the result is
// sent also during shutdown, but it is bounded by [webhookResultSendTimeout]. Errors are logged, not returned.
func (c *channelManager) sendWebhookResult(ctx context.Context, webhookCmd *models.Command, status models.WebhookOutcomeStatus, afterClick *types.WebhookAfterClick, logger types.Logger) {
	if c.commandQueue == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), webhookResultSendTimeout)
	defer cancel()

	cmd := models.NewWebhookResultCommand(webhookCmd, status)
	cmd.WebhookResult.AfterClick = afterClick

	body, err := json.Marshal(cmd)
	if err != nil {
		logger.Errorf("Failed to marshal webhook result command: %s", err)
		return
	}

	if err := c.commandQueue.Send(ctx, cmd.SlackChannelID, cmd.DedupID(), string(body)); err != nil {
		logger.Errorf("Failed to queue webhook result command: %s", err)
	}
}

// handleWebhookResult handles a [models.CommandActionWebhookResult] command, i.e. the result of a webhook that was
// triggered earlier. It runs under the channel lock. Commands for issues that no longer exist (e.g. archived or moved)
// are skipped before this function is called.
func (c *channelManager) handleWebhookResult(ctx context.Context, issue *models.Issue, cmd *models.Command, logger types.Logger) (bool, error) {
	if cmd.WebhookResult == nil {
		return false, errors.New("missing webhook result parameters in webhook result command")
	}

	changed, slackUpdateNeeded := issue.ApplyWebhookResult(cmd)

	if !changed {
		// Typically because an alert was received, or the button was clicked again, before the result arrived.
		logger.Debug("Ignoring webhook result without matching pending post-click state")
		return false, nil
	}

	if slackUpdateNeeded {
		logger.Info("Webhook delivered, applying post-click state")

		// Errors from the Slack client are logged, but not returned.
		if err := c.slackClient.UpdateSingleIssue(ctx, issue, "webhook post-click state"); err != nil {
			logger.Errorf("Failed to update issue in Slack: %s", err)
		}
	}

	return true, nil
}
