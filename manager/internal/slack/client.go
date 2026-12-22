package slack

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/eko/gocache/lib/v4/store"
	slack "github.com/slack-go/slack"
	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/insights"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/core/manager/internal/slack/controllers"
	"github.com/slackmgr/core/manager/internal/slack/views"
	"github.com/slackmgr/types"
)

const (
	// PostIDInvalidChannel represents the post ID for issues with invalid channel ID
	PostIDInvalidChannel = "INVALID_CHANNEL_ID"
)

// Slack limits for message blocks. Slack rejects the whole message if one of them is exceeded.
const (
	maxHeaderTextLength = 150
	maxTextObjectLength = 3000
	maxSectionFields    = 10

	// minTokenCut is the minimum cut point when text is cut before a Slack token (see [avoidCuttingToken]).
	minTokenCut = 10
)

// slackPostsTotalMetric counts Slack post operations for issues, by result.
const slackPostsTotalMetric = "slack_posts_total"

// Result label values for slackPostsTotalMetric.
const (
	slackPostResultCreated   = "created"
	slackPostResultUpdated   = "updated"
	slackPostResultDeleted   = "deleted"
	slackPostResultThrottled = "throttled"
	slackPostResultFailed    = "failed"
)

type postUpdateMethod string

const (
	postUpdateMethodNew           = postUpdateMethod("NEW")
	postUpdateMethodUpdate        = postUpdateMethod("UPDATE")
	postUpdateMethodUpdateDeleted = postUpdateMethod("UPDATE_DELETED")
)

type IssueFinder interface {
	FindIssueBySlackPost(ctx context.Context, channelID string, slackPostID string, includeArchived bool) *models.Issue

	// HasOpenIssue reports whether the channel has an open issue with the given correlation ID.
	HasOpenIssue(ctx context.Context, channelID, correlationID string) (bool, error)
}

// errWriteAheadSave is wrapped in errors returned when saving an issue before its Slack post is created failed
// (see [Client.savePendingPost]). Such errors always abort a channel update (see [abortsChannelUpdate]).
var errWriteAheadSave = errors.New("failed to save issue before creating Slack post")

// IssueSaver saves an issue to the database. See [Client.SetIssueSaver].
type IssueSaver interface {
	SaveIssue(ctx context.Context, issue types.Issue) error
}

type FifoQueueProducer interface {
	Send(ctx context.Context, slackChannelID, dedupID, body string) error
}

// slackAPI is the subset of [internal.SlackAPIClient] used by [Client]. It allows the API to be replaced in tests.
type slackAPI interface {
	NewSocketModeClient() *internal.SocketModeClientWrapper
	ChatPostMessage(ctx context.Context, channelID string, options ...slack.MsgOption) (string, error)
	ChatUpdateMessage(ctx context.Context, channelID string, options ...slack.MsgOption) (string, error)
	ChatUpdateMessageNoWait(ctx context.Context, channelID string, options ...slack.MsgOption) (string, error)
	ChatDeleteMessage(ctx context.Context, channelID string, ts string) error
	SendResponse(ctx context.Context, channelID, responseURL, responseType, text string) error
	ListBotMessages(ctx context.Context, channelID string, oldest time.Time, eventType string) ([]slack.Message, error)
	PostEphemeral(ctx context.Context, channelID, userID string, options ...slack.MsgOption) (string, error)
	OpenModal(ctx context.Context, triggerID string, request slack.ModalViewRequest) error
	UpdateModal(ctx context.Context, viewID string, request slack.ModalViewRequest) error
	MessageHasReplies(ctx context.Context, channelID, ts string) (bool, error)
	GetChannelInfo(ctx context.Context, channelID string) (*slack.Channel, error)
	GetUserInfo(ctx context.Context, userID string) (*slack.User, error)
	ListUserGroupMembers(ctx context.Context, groupID string) (map[string]struct{}, error)
	ListUserGroupHandles(ctx context.Context) (map[string]string, error)
	BotIsInChannel(ctx context.Context, channelID string) (bool, error)
	BotUserID() string
}

type Client struct {
	api                slackAPI
	commandQueue       FifoQueueProducer
	issueFinder        IssueFinder
	issueSaver         IssueSaver
	cacheStore         store.StoreInterface
	logger             types.Logger
	metrics            types.Metrics
	cfg                *config.ManagerConfig
	managerSettings    *models.ManagerSettingsWrapper
	slackAPIClientOpts []func(*internal.SlackAPIClient)
	insights           *insights.Recorder
	historyCache       *postHistoryCache

	// socketHandler is set atomically when RunSocketMode starts.
	// Uses atomic.Pointer for safe cross-goroutine access.
	socketHandler atomic.Pointer[controllers.SocketModeHandler]
}

func New(commandHandler FifoQueueProducer, cacheStore store.StoreInterface, logger types.Logger, metrics types.Metrics, cfg *config.ManagerConfig, managerSettings *models.ManagerSettingsWrapper, slackAPIClientOpts ...func(*internal.SlackAPIClient)) *Client {
	metrics.RegisterCounter(slackPostsTotalMetric, "Total Slack post operations for issues, by result", "result")

	for _, result := range []string{slackPostResultCreated, slackPostResultUpdated, slackPostResultDeleted, slackPostResultThrottled, slackPostResultFailed} {
		metrics.CounterAdd(slackPostsTotalMetric, 0, result)
	}

	metrics.RegisterCounter(slackPendingPostsTotalMetric, "Total Slack posts with unknown outcome (pending), and how they were resolved", "result")

	for _, result := range allPendingPostResults {
		metrics.CounterAdd(slackPendingPostsTotalMetric, 0, result)
	}

	return &Client{
		commandQueue:       commandHandler,
		cacheStore:         cacheStore,
		logger:             logger,
		metrics:            metrics,
		cfg:                cfg,
		managerSettings:    managerSettings,
		slackAPIClientOpts: slackAPIClientOpts,
		historyCache:       newPostHistoryCache(),
	}
}

func (c *Client) SetIssueFinder(issueFinder IssueFinder) {
	c.issueFinder = issueFinder
}

// SetIssueSaver sets the saver used to save an issue as pending before its Slack post is created (write-ahead).
// If the process crashes after the post is created, but before the issue is saved with the post ID, the post is
// then found in the channel history and adopted, rather than posted again. It is required, and must be called before [Client.Connect].
func (c *Client) SetIssueSaver(issueSaver IssueSaver) {
	c.issueSaver = issueSaver
}

// SetInsightsRecorder sets the recorder for Slack post insights events. A nil recorder disables recording.
// It must be called before the client is used.
func (c *Client) SetInsightsRecorder(recorder *insights.Recorder) {
	c.insights = recorder
}

func (c *Client) Connect(ctx context.Context) error {
	if c.commandQueue == nil {
		return errors.New("command handler must be set before connecting")
	}

	if c.cacheStore == nil {
		return errors.New("cache store must be set before connecting")
	}

	if c.logger == nil {
		return errors.New("logger must be set before connecting")
	}

	if c.metrics == nil {
		return errors.New("metrics must be set before connecting")
	}

	if c.cfg == nil {
		return errors.New("config must be set before connecting")
	}

	if c.managerSettings == nil {
		return errors.New("channel settings must be set before connecting")
	}

	if c.issueSaver == nil {
		return errors.New("issue saver must be set before connecting")
	}

	api := internal.NewSlackAPIClient(c.cacheStore, c.cfg.CacheKeyPrefix, c.logger, c.metrics, c.cfg.SlackClient, c.slackAPIClientOpts...)
	c.api = api

	if _, err := api.Connect(ctx); err != nil {
		return err
	}

	return nil
}

func (c *Client) RunSocketMode(ctx context.Context) error {
	c.logger.Info("Slack socket mode client started")
	defer c.logger.Info("Slack socket mode client exited")

	if c.issueFinder == nil {
		return errors.New("issue finder must be set before running socket mode")
	}

	socketModeClient := c.api.NewSocketModeClient()

	handler := controllers.NewSocketModeHandler(c, socketModeClient, c.commandQueue, c.issueFinder, c.cacheStore, c.cfg, c.managerSettings, c.logger, c.metrics)

	// Store the handler reference so SocketModeQuiet() can report its state.
	c.socketHandler.Store(handler)

	return handler.RunEventLoop(ctx)
}

// SocketModeQuiet returns true when no Socket Mode event handlers are currently
// in flight. Used by the rate-limit gate's ready check.
func (c *Client) SocketModeQuiet() bool {
	if h := c.socketHandler.Load(); h != nil {
		return h.Quiet()
	}

	return true
}

func (c *Client) SendResponse(ctx context.Context, channelID, responseURL, responseType, text string) error {
	if err := c.api.SendResponse(ctx, channelID, responseURL, responseType, text); err != nil {
		return fmt.Errorf("failed to send Slack response in channel %s: %w", channelID, err)
	}

	return nil
}

func (c *Client) OpenModal(ctx context.Context, triggerID string, request slack.ModalViewRequest) error {
	if err := c.api.OpenModal(ctx, triggerID, request); err != nil {
		return fmt.Errorf("failed to open modal Slack view: %w", err)
	}

	return nil
}

// UpdateModal replaces the content of an open modal view. It fails if the user has closed the modal.
func (c *Client) UpdateModal(ctx context.Context, viewID string, request slack.ModalViewRequest) error {
	if err := c.api.UpdateModal(ctx, viewID, request); err != nil {
		return fmt.Errorf("failed to update modal Slack view %s: %w", viewID, err)
	}

	return nil
}

// NotifyWebhookOutcome informs the user who clicked a webhook button about the webhook outcome.
//
// If the webhook was confirmed in a modal (see [models.WebhookOutcome.ViewID]), the modal is updated with the outcome.
// If there is no modal, or it can't be updated (typically because the user has closed it), the outcome is reported in
// an ephemeral message if [models.WebhookOutcome.NotifyWithoutModal] is true, i.e. for failures, rejections and
// deliveries with a message from the receiving system. Plain deliveries are not reported.
//
// Errors are logged, not returned.
func (c *Client) NotifyWebhookOutcome(ctx context.Context, outcome *models.WebhookOutcome) {
	if outcome == nil {
		return
	}

	logger := c.logger.
		WithField("channel_id", outcome.ChannelID).
		WithField("user_id", outcome.UserID).
		WithField("webhook_outcome", outcome.Status)

	if outcome.ViewID != "" {
		err := c.UpdateModal(ctx, outcome.ViewID, views.WebhookStatusModal(outcome))
		if err == nil {
			return
		}

		logger.WithField("view_id", outcome.ViewID).Infof("Failed to update webhook status modal, the user may have closed it: %s", err)
	}

	if !outcome.NotifyWithoutModal() {
		return
	}

	if _, err := c.PostEphemeral(ctx, outcome.ChannelID, outcome.UserID, slack.MsgOptionText(views.WebhookStatusText(outcome), true)); err != nil {
		logger.Errorf("Failed to post webhook status message: %s", err)
	}
}

func (c *Client) PostEphemeral(ctx context.Context, channelID, userID string, options ...slack.MsgOption) (string, error) {
	ts, err := c.api.PostEphemeral(ctx, channelID, userID, options...)
	if err != nil {
		return "", fmt.Errorf("failed to post ephemeral Slack message to user %s in channel %s: %w", userID, channelID, err)
	}

	return ts, nil
}

// Update runs a channel update cycle for the non-archived issues in the channel: posts are deleted where requested
// (or for re-ordering), pending posts are looked up, and posts are created or updated where needed.
// A failed issue does not block the other issues, unless the error affects all Slack calls (see [abortsChannelUpdate]).
// All errors from the cycle are returned joined.
func (c *Client) Update(ctx context.Context, channelID string, allChannelIssues []*models.Issue) error {
	issues := []*models.Issue{}
	openIssueCount := 0

	for _, issue := range allChannelIssues {
		if issue.Archived {
			continue
		}

		issues = append(issues, issue)

		if !issue.IsInfoOrResolved() {
			openIssueCount++
		}
	}

	// Sort the issues according to priority, from lower to higher
	sort.SliceStable(issues, func(i, j int) bool {
		return issues[i].IsLowerPriorityThan(issues[j])
	})

	// Look up all pending posts in the channel with one history read, rather than one per issue
	c.prefetchPendingPosts(ctx, issues)

	// Reordering is allowed when the channel config allows it AND the number of active issues in the channel is small enough
	allowIssueReordering := c.managerSettings.GetSettings().OrderIssuesBySeverity(channelID, openIssueCount)

	// Decide which posts to delete before starting any deletes, since a delete changes the Slack post state
	// that the re-ordering check reads for the other issues.
	type pendingDelete struct {
		issue  *models.Issue
		reason string
	}

	var deletes []pendingDelete

	for _, issue := range issues {
		// Delete Slack post when requested by the issue (for whatever reason)
		if issue.SlackPostNeedsDelete {
			deletes = append(deletes, pendingDelete{issue: issue, reason: "Issue flagged with SlackPostNeedsDelete"})
			continue
		}

		// Delete Slack post when reordering is allowed AND issue follow up is enabled AND at least one Slack post exists where the connected issue has lower priority
		if allowIssueReordering && issue.FollowUpEnabled() && newerSlackPostWithLowerPriorityExists(issue, issues) {
			deletes = append(deletes, pendingDelete{issue: issue, reason: "Issue re-ordering"})
		}
	}

	// Deletes run concurrently. A failed delete does not affect the other issues, unless the error
	// affects all Slack calls (see abortsChannelUpdate), in which case the remaining deletes are cancelled.
	deleteCtx, cancelDeletes := context.WithCancel(ctx)
	defer cancelDeletes()

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)

	for _, d := range deletes {
		wg.Go(func() {
			if err := c.Delete(deleteCtx, d.issue, d.reason, true); err != nil {
				// Skip errors caused by cancelling the remaining deletes below. The error that caused it is already collected.
				if errors.Is(err, context.Canceled) && deleteCtx.Err() != nil && ctx.Err() == nil {
					return
				}

				// The issue keeps its delete flag, and is skipped by the create/update phase below (see unresolvedDeletes).
				// The delete is retried in the next cycle.
				if errors.Is(err, ErrPendingPostUnresolved) {
					c.logger.WithFields(d.issue.LogFields()).Debug("Slack post delete postponed until the pending post is resolved")
					return
				}

				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()

				if abortsChannelUpdate(ctx, err) {
					cancelDeletes()
				}
			}
		})
	}

	wg.Wait()

	// Skip the create/update phase if a delete failed with an error that affects all Slack calls.
	// Other failed deletes are retried in the next cycle. Until then, the issue keeps its Slack post ID,
	// so the create/update phase below updates the existing post rather than creating a duplicate.
	for _, err := range errs {
		if abortsChannelUpdate(ctx, err) {
			return errors.Join(errs...)
		}
	}

	// Issues whose delete was postponed or failed because their pending post is not resolved are skipped below.
	// The lookup was already made (and any error collected) by the delete, and a pending issue is not posted anyway.
	unresolvedDeletes := make(map[string]struct{})

	for _, d := range deletes {
		if d.issue.HasPendingSlackPost() {
			unresolvedDeletes[d.issue.ID] = struct{}{}
		}
	}

	// Sort the issues again IFF at least one Slack post was deleted in the previous step.
	// This is required since deleted issues are sorted based on both priority and timestamp.
	if len(deletes) > 0 {
		sort.SliceStable(issues, func(i, j int) bool {
			return issues[i].IsLowerPriorityThan(issues[j])
		})
	}

	// Go through all the issues and create/update Slack post where needed
	for _, issue := range issues {
		if _, ok := unresolvedDeletes[issue.ID]; ok {
			continue
		}

		// Look up pending posts before deciding the action, since a found post changes it
		if err := c.resolvePendingPost(ctx, issue); err != nil {
			errs = append(errs, err)

			if abortsChannelUpdate(ctx, err) {
				break
			}

			continue
		}

		action := issue.GetSlackAction()

		if action == models.ActionNone {
			continue
		}

		// Frequent updates of the same post are throttled (to reduce risk of rate limit trouble)
		if c.throttled(issue, action) {
			continue
		}

		reason := fmt.Sprintf("channel update: issue requests action '%s'", action)

		// A failed issue does not block the remaining issues, unless the error affects all Slack calls.
		if err := c.createOrUpdate(ctx, issue, reason, action); err != nil {
			errs = append(errs, err)

			if abortsChannelUpdate(ctx, err) {
				break
			}
		}
	}

	return errors.Join(errs...)
}

// abortsChannelUpdate reports whether err affects all Slack calls in a channel update, rather than a single issue:
// a cancelled context, a client that is not connected, exhausted retries for rate limits or transient errors,
// or an authentication error. The remaining issues are then skipped, since they would fail the same way,
// add to rate limit pressure, or (for transient errors) hold the channel lock for a long time while retrying.
//
// A failed save before creating a Slack post (see [errWriteAheadSave]) always aborts, since the database is then
// likely unavailable, and every remaining create would wait for the database to fail as well. It is checked before
// the Slack error classes, so that the outcome does not depend on the database implementation (e.g. an HTTP based
// database returning timeouts that would otherwise be treated as transient Slack errors).
//
// Failed pending post lookups (see [errPendingPostLookup]) only abort for errors that affect all calls regardless of
// the method. Rate limit, transient and missing scope errors are specific to the history method, and the failed lookup
// is cached (see [postHistoryCache]), so the remaining pending issues fail fast rather than retrying.
func abortsChannelUpdate(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, internal.ErrNotConnected) || errors.Is(err, errWriteAheadSave) {
		return true
	}

	isAuthError := internal.ClassifySlackError(err) == internal.SlackErrorClassAuth

	if errors.Is(err, errPendingPostLookup) {
		return isAuthError && internal.SlackErrorCode(err) != internal.SlackErrMissingScope
	}

	return isAuthError || internal.IsTransientError(err)
}

// UpdateSingleIssue creates or updates the Slack post for the issue, if the issue requires it (see
// [models.Issue.GetSlackAction]), unless the update is throttled (see [Client.throttleUpdate]). A pending post is
// looked up first (see [Client.resolvePendingPost]), and an error is returned if the lookup fails. Before a new post
// is created, the issue is saved to the database (see [Client.SetIssueSaver]).
func (c *Client) UpdateSingleIssue(ctx context.Context, issue *models.Issue, reason string) error {
	if err := c.resolvePendingPost(ctx, issue); err != nil {
		return err
	}

	action := issue.GetSlackAction()

	if action == models.ActionNone {
		return nil
	}

	// Frequent updates of the same post are throttled (to reduce risk of rate limit trouble)
	if c.throttled(issue, action) {
		return nil
	}

	return c.createOrUpdate(ctx, issue, reason, action)
}

// Delete deletes the Slack post of the issue, if any, and registers the post as deleted on the issue. If
// updateIfMessageHasReplies is true and the post has replies, the post is updated to look deleted instead.
// Errors where the channel or the message is no longer available are ignored.
//
// A pending post (see [models.Issue.SlackPostPendingSince]) is looked up first. If the lookup fails, and the pending
// post has not expired, the error is returned (wrapping [errPendingPostLookup]). If the post is not found, and the grace period has not elapsed,
// [ErrPendingPostUnresolved] is returned, and the delete must be retried later.
func (c *Client) Delete(ctx context.Context, issue *models.Issue, reason string, updateIfMessageHasReplies bool) error {
	// A pending post must be found before it can be deleted. If it is not found, it is assumed to not exist
	// once the grace period has elapsed. Until then, the delete is postponed, since the post may still appear.
	if err := c.resolvePendingPost(ctx, issue); err != nil {
		return err
	}

	if issue.HasPendingSlackPost() {
		return ErrPendingPostUnresolved
	}

	if !issue.HasSlackPost() || issue.SlackPostID == PostIDInvalidChannel {
		issue.RegisterSlackPostDeleted()
		return nil
	}

	logger := c.logger.WithFields(issue.LogFields()).WithField("post_update_reason", reason)

	hardDelete := true

	if updateIfMessageHasReplies {
		hasReplies, err := c.api.MessageHasReplies(ctx, issue.LastAlert.SlackChannelID, issue.SlackPostID)
		if err != nil {
			logger.Errorf("Failed to check if Slack message %s has replies in channel %s: %s", issue.SlackPostID, issue.LastAlert.SlackChannelID, err)
			hasReplies = false
		}

		if hasReplies {
			hardDelete = false
		}
	}

	var deleteOrUpdateErr error

	if hardDelete {
		deleteOrUpdateErr = c.api.ChatDeleteMessage(ctx, issue.LastAlert.SlackChannelID, issue.SlackPostID)
	} else {
		options, _ := c.getMessageOptionsBlocks(ctx, issue, models.ActionNone, postUpdateMethodUpdateDeleted)
		_, err := c.api.ChatUpdateMessage(ctx, issue.LastAlert.SlackChannelID, options...)
		deleteOrUpdateErr = err
	}

	if deleteOrUpdateErr != nil {
		c.recordPostFailure(issue, deleteOrUpdateErr)

		if !isIgnorableDeleteError(deleteOrUpdateErr) {
			return fmt.Errorf("failed to delete Slack post for issue %s and message %s in channel %s: %w", issue.CorrelationID, issue.SlackPostID, issue.LastAlert.SlackChannelID, deleteOrUpdateErr)
		}

		logger.WithField("error", deleteOrUpdateErr.Error()).Info("Failed to delete Slack post for issue")
	} else {
		logger.Info("Delete Slack post")
		c.recordPost(slackPostResultDeleted, types.InsightsEventSlackPostDeleted, "", issue)
	}

	// The post is gone (or soft-deleted), and must not be adopted from a cached history lookup.
	// If the error was ignored because the message can no longer be deleted or edited (e.g. cant_delete_message or
	// edit_window_closed), the post still exists with issue post metadata, and a later history lookup may find it,
	// if the issue gets a pending post within the lookup window. The post is then adopted and updated with the current
	// issue content (or deleted as a duplicate, if there is a newer post). This is accepted, since such errors are rare
	// for the bot's own messages, and an adopted post is better than an untracked one.
	c.historyCache.removeMessage(issue.LastAlert.SlackChannelID, issue.SlackPostID)

	issue.RegisterSlackPostDeleted()

	return nil
}

// RemoveArchivedButtons updates the Slack post of an archived issue, so that it no longer shows webhook buttons,
// which no longer work once the issue is archived (see [models.Issue.HasArchivedWebhookButtons]). The post is
// otherwise rendered as it was last posted.
//
// It never creates or deletes a post, and never changes the issue, so the caller must not save the issue. Issues
// that are not archived, or have no (known) Slack post, are ignored. Errors where the channel or the message is no
// longer available are ignored. Rate limits are never waited for (see [internal.SlackAPIClient.ChatUpdateMessageNoWait]).
// Other errors are returned, and the post keeps its buttons.
func (c *Client) RemoveArchivedButtons(ctx context.Context, issue *models.Issue) error {
	if !issue.Archived || !issue.HasSlackPost() || issue.HasPendingSlackPost() || issue.SlackPostID == PostIDInvalidChannel || issue.IsEmojiTerminated {
		return nil
	}

	action := issue.SlackPostLastAction
	if action == models.ActionNone {
		action = models.ActionAlert
	}

	logger := c.logger.WithFields(issue.LogFields()).WithField("post_update_reason", "issue archived: removing webhook buttons")

	options, _ := c.getMessageOptionsBlocks(ctx, issue, action, postUpdateMethodUpdate)

	// Never wait for rate limits: the update is low priority, and runs under the channel lock.
	if _, err := c.api.ChatUpdateMessageNoWait(ctx, issue.LastAlert.SlackChannelID, options...); err != nil {
		c.recordPostFailure(issue, err)

		if isIgnorableDeleteError(err) {
			logger.WithField("error", err.Error()).Info("Slack post of archived issue is no longer available, webhook buttons not removed")
			return nil
		}

		return fmt.Errorf("failed to remove webhook buttons from Slack post %s of archived issue %s in channel %s: %w", issue.SlackPostID, issue.CorrelationID, issue.LastAlert.SlackChannelID, err)
	}

	logger.Info("Update Slack post")
	c.recordPost(slackPostResultUpdated, types.InsightsEventSlackPostUpdated, string(action), issue)

	return nil
}

func (c *Client) DeletePost(ctx context.Context, channelID, ts string) error {
	if ts == PostIDInvalidChannel {
		return nil
	}

	logger := c.logger.WithField("channel_id", channelID).WithField("slack_post_id", ts)

	err := c.api.ChatDeleteMessage(ctx, channelID, ts)
	if err != nil {
		if !isIgnorableDeleteError(err) {
			return fmt.Errorf("failed to delete Slack post %s in channel %s: %w", ts, channelID, err)
		}

		logger.WithField("error", err.Error()).Info("Failed to delete Slack post")
	} else {
		logger.Info("Delete Slack post")
	}

	c.historyCache.removeMessage(channelID, ts)

	return nil
}

// PostHandoffNotice posts a short message in the direct message that the issue was handed off from (see
// [types.Handoff]), telling that the user handed it off to the channel the issue is in now. The message is a plain
// bot message without issue post metadata, so it is never mistaken for an issue post.
func (c *Client) PostHandoffNotice(ctx context.Context, issue *models.Issue, directMessageChannelID, userID string) error {
	title := handoffNoticeTitle(issue.LastAlert.Header)
	if title == "" {
		title = handoffNoticeTitle(issue.LastAlert.FallbackText)
	}

	text := fmt.Sprintf(":outbox_tray: <@%s> handed off this issue to <#%s>", userID, issue.LastAlert.SlackChannelID)

	if title != "" {
		text = fmt.Sprintf(":outbox_tray: <@%s> handed off *%s* to <#%s>", userID, escapeMrkdwn(title), issue.LastAlert.SlackChannelID)
	}

	options := []slack.MsgOption{
		slack.MsgOptionText(text, false),
		slack.MsgOptionDisableLinkUnfurl(),
		slack.MsgOptionDisableMediaUnfurl(),
	}

	if _, err := c.api.ChatPostMessage(ctx, directMessageChannelID, options...); err != nil {
		return fmt.Errorf("failed to post handoff notice in direct message %s: %w", directMessageChannelID, err)
	}

	return nil
}

// handoffNoticeTitle returns the title of a handoff notice (see [Client.PostHandoffNotice]): the alert header or
// fallback text without the :status: placeholder, with whitespace collapsed. The placeholder is removed rather than
// replaced with the status emoji, since the notice is never updated, and the emoji would go stale.
func handoffNoticeTitle(title string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(title, ":status:", "")), " ")
}

// escapeMrkdwn escapes the control characters of Slack mrkdwn (&, < and >), so that the text is shown as is, and any
// mentions or links in it notify no one.
func escapeMrkdwn(text string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)
}

// BotUserID returns the Slack user ID of the bot, as reported by auth.test.
func (c *Client) BotUserID() string {
	return c.api.BotUserID()
}

func (c *Client) IsAlertChannel(ctx context.Context, channelID string) (bool, string, error) {
	botIsInChannel, err := c.api.BotIsInChannel(ctx, channelID)
	if err != nil {
		return false, "", fmt.Errorf("failed to check if Slack App integration is in channel: %w", err)
	}

	if !botIsInChannel {
		return false, "Slack App integration is not in channel", nil
	}

	return true, "", nil
}

// DirectMessageUser returns the ID of the user that the bot has the given direct message with, or an empty string if
// the channel is not a direct message (or does not exist). Direct messages are used for alerts routed to a single
// user (see the recipient routing of the REST API). The channel info is cached by the Slack API client.
func (c *Client) DirectMessageUser(ctx context.Context, channelID string) (string, error) {
	if channelID == "" {
		return "", nil
	}

	info, err := c.api.GetChannelInfo(ctx, channelID)
	if err != nil {
		if err.Error() == internal.SlackErrChannelNotFound {
			return "", nil
		}

		return "", fmt.Errorf("failed to read Slack channel info for %s: %w", channelID, err)
	}

	if !info.IsIM {
		return "", nil
	}

	return info.User, nil
}

// IsDirectMessage reports whether the given channel is a direct message between the bot and a user. See
// [Client.DirectMessageUser].
func (c *Client) IsDirectMessage(ctx context.Context, channelID string) (bool, error) {
	user, err := c.DirectMessageUser(ctx, channelID)
	return user != "", err
}

// DirectMessageRecipient returns the ID and the name of the user that the bot has the given direct message with (see
// [Client.DirectMessageUser]). The name is the real name of the user, else the display name, else the username. The
// user ID is empty if the channel is not a direct message. If the user info lookup fails, the user ID is returned
// with an empty name and the error. User info is cached by the Slack API client.
func (c *Client) DirectMessageRecipient(ctx context.Context, channelID string) (string, string, error) {
	userID, err := c.DirectMessageUser(ctx, channelID)
	if err != nil || userID == "" {
		return "", "", err
	}

	user, err := c.GetUserInfo(ctx, userID)
	if err != nil {
		return userID, "", err
	}

	return userID, userName(user), nil
}

// userName returns the real name of a Slack user, else the display name, else the username.
func userName(user *slack.User) string {
	if user == nil {
		return ""
	}

	for _, name := range []string{user.RealName, user.Profile.RealName, user.Profile.DisplayName, user.Name} {
		if name = strings.TrimSpace(name); name != "" {
			return name
		}
	}

	return ""
}

func (c *Client) GetUserInfo(ctx context.Context, userID string) (*slack.User, error) {
	user, err := c.api.GetUserInfo(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to read Slack user info for %s: %w", userID, err)
	}

	return user, nil
}

func (c *Client) UserIsInGroup(ctx context.Context, groupID, userID string) bool {
	userIDs, err := c.api.ListUserGroupMembers(ctx, groupID)
	if err != nil {
		c.logger.Errorf("Failed to list user group members for %s: %s", groupID, err)
		return false
	}

	if userIDs == nil {
		return false
	}

	if _, ok := userIDs[userID]; ok {
		return true
	}

	return false
}

func (c *Client) GetChannelName(ctx context.Context, channelID string) string {
	if channelID == "" {
		return ""
	}

	info, err := c.api.GetChannelInfo(ctx, channelID)
	if err != nil {
		// We log the error unless it's a channel not found error, which is expected in some cases.
		// Rate limit errors are expected during a backoff, and timeouts when Slack is slow (callers bound the lookup
		// with a short deadline). In both cases callers keep the last known name and retry later.
		switch {
		case err.Error() == internal.SlackErrChannelNotFound:
		case internal.IsRateLimitError(err):
			c.logger.WithField("channel_id", channelID).WithField("error", err).Info("Slack channel name lookup is rate limited")
		case errors.Is(err, context.DeadlineExceeded):
			c.logger.WithField("channel_id", channelID).WithField("error", err).Info("Slack channel name lookup timed out")
		default:
			c.logger.Errorf("Failed to find Slack channel info for %s: %s", channelID, err)
		}
		return ""
	}

	return info.Name
}

func (c *Client) createOrUpdate(ctx context.Context, issue *models.Issue, reason string, action models.SlackAction) error {
	if issue.SlackPostID == PostIDInvalidChannel {
		issue.RegisterSlackPostCreatedOrUpdated(PostIDInvalidChannel, action, models.SlackPostFingerprint{})
		return nil
	}

	// A pending post that was not found yet (see resolvePendingPost) must not be created again until the grace period has elapsed.
	if issue.HasPendingSlackPost() {
		return nil
	}

	if !issue.HasSlackPost() {
		reason += ": issue has no Slack post"
		return c.create(ctx, issue, reason, action)
	}

	reason += ": issue has existing Slack post"

	return c.update(ctx, issue, reason, action)
}

func (c *Client) create(ctx context.Context, issue *models.Issue, reason string, action models.SlackAction) error {
	options, fingerprint := c.getMessageOptionsBlocks(ctx, issue, action, postUpdateMethodNew)

	logger := c.logger.WithFields(issue.LogFields()).WithField("post_update_reason", reason)

	if err := c.savePendingPost(ctx, issue); err != nil {
		return err
	}

	postID, err := c.api.ChatPostMessage(ctx, issue.LastAlert.SlackChannelID, options...)
	if err != nil {
		c.recordPostFailure(issue, err)

		// The post may still have been created, e.g. after a timeout. Register it as pending, so that it is
		// looked up in the channel history before a new post is created (see resolvePendingPost).
		// The pending time is reset to now (after the call), so that the grace period starts when the post may
		// have been created at the latest. The lookup window covers the full call duration before it.
		if errors.Is(err, internal.ErrPostOutcomeUnknown) {
			logger.Infof("Outcome of Slack post is unknown, the post will be looked up before creating a new one: %s", err)
			issue.RegisterSlackPostPending()
			c.metrics.CounterInc(slackPendingPostsTotalMetric, pendingPostResultPending)
			return nil
		}

		// The post was not created
		issue.ClearSlackPostPending()

		if handlePermanentPostError(logger.WithField("reason", err.Error()), issue, action, err, "create") {
			return nil
		}

		return fmt.Errorf("failed to create Slack post for issue %s in channel %s: %w", issue.CorrelationID, issue.LastAlert.SlackChannelID, err)
	}

	issue.ClearSlackPostPending()

	if postID == "" {
		return fmt.Errorf("failed to create Slack post for issue %s in channel %s: Slack returned empty timestamp", issue.CorrelationID, issue.LastAlert.SlackChannelID)
	}

	issue.RegisterSlackPostCreatedOrUpdated(postID, action, fingerprint)

	logger.Info("Create Slack post")
	c.recordPost(slackPostResultCreated, types.InsightsEventSlackPostCreated, string(action), issue)

	return nil
}

// savePendingPost registers the issue post as pending, and saves the issue, before the post is created (see [Client.SetIssueSaver]).
// The pending time is set to when the post may have been created at the latest (see [models.Issue.RegisterSlackPostPendingWriteAhead]),
// so that another reader of the saved issue (e.g. a target channel manager whose lock expired during a move) does not
// assume that the post was never created while the post call (including retries) is still running.
// The pending state is cleared again if the save fails, and the returned error wraps [errWriteAheadSave].
func (c *Client) savePendingPost(ctx context.Context, issue *models.Issue) error {
	issue.RegisterSlackPostPendingWriteAhead(internal.MaxCallDuration(c.cfg.SlackClient))

	if err := c.issueSaver.SaveIssue(ctx, issue); err != nil {
		issue.ClearSlackPostPending()
		return fmt.Errorf("%w %s in channel %s: %w", errWriteAheadSave, issue.CorrelationID, issue.LastAlert.SlackChannelID, err)
	}

	return nil
}

func (c *Client) update(ctx context.Context, issue *models.Issue, reason string, action models.SlackAction) error {
	options, fingerprint := c.getMessageOptionsBlocks(ctx, issue, action, postUpdateMethodUpdate)

	logger := c.logger.WithFields(issue.LogFields()).WithField("post_update_reason", reason)

	postID, err := c.api.ChatUpdateMessage(ctx, issue.LastAlert.SlackChannelID, options...)
	if err != nil {
		c.recordPostFailure(issue, err)

		if handlePermanentPostError(logger.WithField("reason", err.Error()), issue, action, err, "update") {
			return nil
		}

		return fmt.Errorf("failed to update Slack post for issue %s and message %s in channel %s: %w", issue.CorrelationID, issue.SlackPostID, issue.LastAlert.SlackChannelID, err)
	}

	if postID == "" {
		return fmt.Errorf("failed to update Slack post for issue %s: Slack returned empty timestamp", issue.CorrelationID)
	}

	issue.RegisterSlackPostCreatedOrUpdated(postID, action, fingerprint)

	logger.Info("Update Slack post")
	c.recordPost(slackPostResultUpdated, types.InsightsEventSlackPostUpdated, string(action), issue)

	return nil
}

// handlePermanentPostError handles a failed post create or update, where the error is permanent for the issue
// (rather than for the Slack API as a whole), by updating the issue state so that the call is not repeated as is.
// It returns false if the error is not permanent for the issue, and must be returned to the caller.
// The op is the failed operation ("create" or "update"), used in log messages.
func handlePermanentPostError(logger types.Logger, issue *models.Issue, action models.SlackAction, err error, op string) bool {
	switch internal.ClassifySlackError(err) { //nolint:exhaustive // Remaining classes are returned as errors
	case internal.SlackErrorClassChannelUnavailable:
		// Channel not found, archived, inactive or otherwise not accepting posts.
		// Log error and use dummy post ID to avoid further updates on this issue.
		logger.Errorf("Failed to %s Slack post (channel unavailable): %s", op, err)
		issue.RegisterSlackPostCreatedOrUpdated(PostIDInvalidChannel, action, models.SlackPostFingerprint{})
	case internal.SlackErrorClassMessageUnavailable:
		// Message not found or can no longer be edited (update only).
		// Log info and reset post ID, so that a new post is created.
		logger.Infof("Failed to %s Slack post (message unavailable): %s", op, err)
		issue.RegisterSlackPostDeleted()
	case internal.SlackErrorClassInvalidContent:
		// Invalid content means something is wrong with the message formatting. It may be a bug in this application,
		// or some unexpected data from the alert API. Log error and register the issue as invalid.
		logger.Errorf("Failed to %s Slack post (invalid content): %s", op, err)
		issue.RegisterSlackPostInvalidBlocks()
	case internal.SlackErrorClassNotInChannel:
		// Slack App is not added as integration in channel. Should only happen in race conditions, since the alert API checks this.
		// Log error and reset post ID.
		logger.Errorf("Failed to %s Slack post (not in channel): %s", op, err)
		issue.RegisterSlackPostDeleted()
	default:
		return false
	}

	return true
}

// getMessageOptionsBlocks returns the message options for the issue post, and the fingerprint of the post content
// (see [models.SlackPostFingerprint]).
//
// Muted mentions are shown with the names of their users and user groups (see [Client.resolveMutedMentionNames]).
// The fingerprint is computed before, so that a name lookup that fails or changes does not count as a content change.
func (c *Client) getMessageOptionsBlocks(ctx context.Context, issue *models.Issue, action models.SlackAction, method postUpdateMethod) ([]slack.MsgOption, models.SlackPostFingerprint) {
	blocks := c.getPostBlocks(issue, action, method)
	fingerprint := postFingerprint(issue, action, blocks)
	fallbackText := c.resolveMutedMentionNames(ctx, blocks.blocks(), issue.LastAlert.FallbackText)

	options := []slack.MsgOption{slack.MsgOptionBlocks(blocks.blocks()...), slack.MsgOptionUsername(issue.LastAlert.Username), slack.MsgOptionAsUser(false)}

	params := slack.NewPostMessageParameters()

	if strings.HasPrefix(issue.LastAlert.IconEmoji, "http") {
		params.IconURL = issue.LastAlert.IconEmoji
	} else if issue.LastAlert.IconEmoji != "" {
		params.IconEmoji = issue.LastAlert.IconEmoji
	}

	options = append(options, slack.MsgOptionPostMessageParameters(params), slack.MsgOptionMetadata(postMetadata(issue, method)))

	// Link and media previews (unfurls) are always disabled for issue posts. They clutter the channel, and the Slack API
	// default would otherwise unfurl links in the post (such as the alert link). Set after the post message parameters,
	// so that they are never overridden.
	options = append(options, slack.MsgOptionDisableLinkUnfurl(), slack.MsgOptionDisableMediaUnfurl())

	if method == postUpdateMethodUpdate || method == postUpdateMethodUpdateDeleted {
		options = append(options, slack.MsgOptionUpdate(issue.SlackPostID))
	} else {
		options = append(options, slack.MsgOptionPost())
	}

	if fallbackText != "" {
		options = append(options, slack.MsgOptionText(fallbackText, false))
	}

	return options, fingerprint
}

// getMessageBlocks returns the Slack blocks for the issue post.
func (c *Client) getMessageBlocks(issue *models.Issue, action models.SlackAction, method postUpdateMethod) []slack.Block {
	return c.getPostBlocks(issue, action, method).blocks()
}

// getPostBlocks returns the Slack blocks for the issue post, classified by kind (see [postBlocks]).
func (c *Client) getPostBlocks(issue *models.Issue, action models.SlackAction, method postUpdateMethod) *postBlocks {
	blocks := &postBlocks{}
	statusEmoji := c.getStatusEmoji(issue, action, method)

	if issue.IsInfoOrResolved() && issue.LastAlert.HeaderWhenResolved != "" {
		text := newPlainTextTextBlock(setStatusEmoji(issue.LastAlert.HeaderWhenResolved, statusEmoji))
		blocks.add(postBlockSignificant, slack.NewHeaderBlock(text))
	} else if issue.LastAlert.Header != "" {
		text := newPlainTextTextBlock(setStatusEmoji(issue.LastAlert.Header, statusEmoji))
		blocks.add(postBlockSignificant, slack.NewHeaderBlock(text))
	}

	if issue.IsInfoOrResolved() && issue.LastAlert.TextWhenResolved != "" {
		blocks.add(postBlockContent, getTextBlocks(issue.LastAlert.TextWhenResolved, statusEmoji, method)...)
	} else if issue.LastAlert.Text != "" {
		blocks.add(postBlockContent, getTextBlocks(issue.LastAlert.Text, statusEmoji, method)...)
	}

	if len(issue.LastAlert.Fields) > 0 {
		fields := make([]*slack.TextBlockObject, 0, len(issue.LastAlert.Fields))
		for _, f := range issue.LastAlert.Fields {
			fields = append(fields, newMrkdwnTextBlock(fmt.Sprintf("*%s:*\n%s", f.Title, f.Value)))
		}

		for part := range slices.Chunk(fields, maxSectionFields) {
			blocks.add(postBlockContent, slack.NewSectionBlock(nil, part, nil))
		}
	}

	if issue.LastAlert.Author != "" {
		text := newMrkdwnTextBlock(fmt.Sprintf("*%s*", issue.LastAlert.Author))
		blocks.add(postBlockContent, slack.NewContextBlock("", text))
	}

	if issue.LastAlert.Host != "" {
		text := newMrkdwnTextBlock(fmt.Sprintf("*%s*", issue.LastAlert.Host))
		blocks.add(postBlockContent, slack.NewContextBlock("", text))
	}

	if issue.LastAlert.Link != "" {
		text := newMrkdwnTextBlock(issue.LastAlert.Link)
		blocks.add(postBlockContent, slack.NewContextBlock("", text))
	}

	if method != postUpdateMethodUpdateDeleted {
		webhookButtons := getWebhookButtons(issue)

		if button := c.getHandoffButton(issue); button != nil {
			webhookButtons = append(webhookButtons, button)
		}

		if len(webhookButtons) > 0 {
			blocks.add(postBlockSignificant, slack.NewActionBlock("issue_actions", webhookButtons...))
		}

		if text := c.postClickStatusText(issue); text != "" {
			blocks.add(postBlockSignificant, slack.NewContextBlock("", newMrkdwnTextBlock(text)))
		}

		if c.managerSettings.GetSettings().ShowOptionButtons(issue.ChannelID()) || issue.IsEmojiButtonsActivated {
			optionButtons := getIssueOptionButtons(issue)

			if len(optionButtons) > 0 {
				blocks.add(postBlockSignificant, slack.NewActionBlock("issue_options", optionButtons...))
			}
		}
	}

	if issue.LastAlert.Footer != "" {
		text := newMrkdwnTextBlock(issue.LastAlert.Footer)
		blocks.add(postBlockContent, slack.NewContextBlock("", text))
	}

	if c.managerSettings.GetSettings().ShowIssueCorrelationIDInSlackPost {
		text := "Correlation ID: " + issue.CorrelationID
		fields := []slack.MixedElement{
			slack.NewTextBlockObject("plain_text", text, false, false),
		}
		blocks.add(postBlockSignificant, slack.NewContextBlock("", fields...))
	}

	if issue.FollowUpEnabled() {
		first := "First: " + issue.Created.In(c.cfg.GetLocation()).Format("01-02 15:04:05")
		last := "Last: " + issue.LastAlertReceived.In(c.cfg.GetLocation()).Format("01-02 15:04:05")
		alertCount := "#" + formatAlertCount(issue.AlertCount)

		fields := make([]slack.MixedElement, 0, 3)
		fields = append(fields, slack.NewTextBlockObject("plain_text", first, false, false))
		fields = append(fields, slack.NewTextBlockObject("plain_text", last, false, false))
		fields = append(fields, slack.NewTextBlockObject("plain_text", alertCount, false, false))
		blocks.add(postBlockStats, slack.NewContextBlock("", fields...))
	}

	// Issue is manually resolved by user
	if method != postUpdateMethodUpdateDeleted && issue.IsInfoOrResolved() && issue.IsEmojiResolved {
		text := newMrkdwnTextBlock(fmt.Sprintf(":raising_hand: The issue was resolved by *%s* at %s", issue.ResolvedByUser, issue.ResolveTime.In(c.cfg.GetLocation()).Format("2006-01-02 15:04:05")))
		blocks.add(postBlockSignificant, slack.NewContextBlock("", text))
	}

	// Issue is not resolved AND being investigated by user
	if method != postUpdateMethodUpdateDeleted && !issue.IsInfoOrResolved() && issue.IsEmojiInvestigated {
		text := newMrkdwnTextBlock(fmt.Sprintf(":cop: The issue is investigated by *%s* since %s", issue.InvestigatedByUser, issue.InvestigatedSince.In(c.cfg.GetLocation()).Format("2006-01-02 15:04:05")))
		blocks.add(postBlockSignificant, slack.NewContextBlock("", text))
	}

	// Issue is not resolved AND muted by user
	if method != postUpdateMethodUpdateDeleted && !issue.IsInfoOrResolved() && issue.IsEmojiMuted {
		text := newMrkdwnTextBlock(fmt.Sprintf(":mask: The issue was muted by *%s* at %s", issue.MutedByUser, issue.MutedSince.In(c.cfg.GetLocation()).Format("2006-01-02 15:04:05")))
		blocks.add(postBlockSignificant, slack.NewContextBlock("", text))
	}

	return blocks
}

// newMrkdwnTextBlock returns a mrkdwn text object, truncated to Slack's limit.
func newMrkdwnTextBlock(text string) *slack.TextBlockObject {
	text = models.NeutralizeEveryoneMentions(text, "*@\u2060everyone*")
	return slack.NewTextBlockObject("mrkdwn", truncateText(text, maxTextObjectLength), false, false)
}

// newPlainTextTextBlock returns a plain text object for a header block, truncated to Slack's limit for headers. The
// alert header is already limited, but can grow when status emojis are inserted and mentions are neutralized.
func newPlainTextTextBlock(text string) *slack.TextBlockObject {
	text = models.NeutralizeEveryoneMentions(text, "@\u2060everyone")
	return slack.NewTextBlockObject("plain_text", truncateText(text, maxHeaderTextLength), true, false)
}

// truncateText truncates text to maxLength characters, ending with "..." if it was too long.
func truncateText(text string, maxLength int) string {
	if utf8.RuneCountInString(text) <= maxLength {
		return text
	}

	return strings.TrimSpace(string([]rune(text)[:maxLength-3])) + "..."
}

// formatAlertCount renders an issue's alert count for the Slack footer with
// thousands separators (e.g. 100000 -> "100,000"). The separators also prevent
// Slack from interpreting six-figure counts (e.g. "#100000") as a hex color
// code, which would otherwise render as a small color swatch.
func formatAlertCount(count int) string {
	s := strconv.Itoa(count)

	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}

	n := len(s)
	if n <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}

	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}

	first := n % 3
	if first == 0 {
		first = 3
	}

	b.WriteString(s[:first])
	for i := first; i < n; i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}

	return b.String()
}

func getWebhookButtons(issue *models.Issue) []slack.BlockElement {
	buttons := []slack.BlockElement{}

	for index, hook := range issue.LastAlert.Webhooks {
		if !issue.IsWebhookVisible(hook) {
			continue
		}

		actionID := fmt.Sprintf("%s_%d", controllers.WebhookActionIDPrefix, index)
		button := slack.NewButtonBlockElement(actionID, hook.ID, slack.NewTextBlockObject("plain_text", hook.ButtonText, false, false))

		buttonStyle := string(hook.ButtonStyle)

		// The Slack API expects an empty string for the default button style.
		if hook.ButtonStyle == types.WebhookButtonStyleDefault || !types.WebhookButtonStyleIsValid(hook.ButtonStyle) {
			buttonStyle = ""
		}

		button = button.WithStyle(slack.Style(buttonStyle))

		buttons = append(buttons, button)
	}

	return buttons
}

// getHandoffButton returns the handoff button of an issue in a direct message (see [types.Handoff]), with a
// confirmation dialog, or nil if the issue cannot be handed off. The label is the button text of the alert, or else
// of the manager settings.
func (c *Client) getHandoffButton(issue *models.Issue) *slack.ButtonBlockElement {
	if !issue.CanBeHandedOff() {
		return nil
	}

	text := c.managerSettings.GetSettings().HandoffButtonText

	if issue.LastAlert.Handoff != nil && issue.LastAlert.Handoff.ButtonText != "" {
		text = issue.LastAlert.Handoff.ButtonText
	}

	confirm := slack.NewConfirmationBlockObject(
		slack.NewTextBlockObject("plain_text", "Hand off issue?", false, false),
		newMrkdwnTextBlock(fmt.Sprintf("The issue will be moved to <#%s>. It cannot be moved back to this conversation, or on to another channel.", issue.LastAlert.HandoffChannelID)),
		slack.NewTextBlockObject("plain_text", "Move", false, false),
		slack.NewTextBlockObject("plain_text", "Cancel", false, false),
	)

	return slack.NewButtonBlockElement(controllers.HandoffAction, controllers.HandoffAction, slack.NewTextBlockObject("plain_text", text, false, false)).WithConfirm(confirm)
}

func getIssueOptionButtons(issue *models.Issue) []slack.BlockElement {
	buttons := []slack.BlockElement{}

	// Handed off issues cannot be moved again.
	if !issue.IsResolved() && !issue.IsHandedOff() {
		actionID := fmt.Sprintf("%s_%s", controllers.OptionButtonActionIDPrefix, controllers.MoveIssueAction)
		button := slack.NewButtonBlockElement(actionID, controllers.MoveIssueAction, slack.NewTextBlockObject("plain_text", "Move issue...", false, false))
		buttons = append(buttons, button)
	}

	actionID := fmt.Sprintf("%s_%s", controllers.OptionButtonActionIDPrefix, controllers.ViewIssueAction)
	button := slack.NewButtonBlockElement(actionID, controllers.ViewIssueAction, slack.NewTextBlockObject("plain_text", "Details...", false, false))
	buttons = append(buttons, button)

	return buttons
}

func (c *Client) getStatusEmoji(issue *models.Issue, action models.SlackAction, method postUpdateMethod) string {
	if action == models.ActionResolve {
		if issue.IsResolvedAsInconclusive() {
			return c.managerSettings.GetSettings().IssueStatus.InconclusiveEmoji
		}
		return c.managerSettings.GetSettings().IssueStatus.ResolvedEmoji
	}

	switch issue.LastAlert.Severity {
	case types.AlertPanic:
		if issue.IsEmojiMuted || method == postUpdateMethodUpdateDeleted {
			return c.managerSettings.GetSettings().IssueStatus.MutePanicEmoji
		}
		return c.managerSettings.GetSettings().IssueStatus.PanicEmoji
	case types.AlertError:
		if issue.IsEmojiMuted || method == postUpdateMethodUpdateDeleted {
			return c.managerSettings.GetSettings().IssueStatus.MuteErrorEmoji
		}
		return c.managerSettings.GetSettings().IssueStatus.ErrorEmoji
	case types.AlertWarning:
		if issue.IsEmojiMuted || method == postUpdateMethodUpdateDeleted {
			return c.managerSettings.GetSettings().IssueStatus.MuteWarningEmoji
		}
		return c.managerSettings.GetSettings().IssueStatus.WarningEmoji
	case types.AlertResolved:
		return c.managerSettings.GetSettings().IssueStatus.ResolvedEmoji
	case types.AlertInfo:
		return c.managerSettings.GetSettings().IssueStatus.InfoEmoji
	default:
		c.logger.WithFields(issue.LogFields()).Errorf("Unknown alert severity %s", issue.LastAlert.Severity)
		return ""
	}
}

func setStatusEmoji(text string, status string) string {
	return strings.ReplaceAll(text, ":status:", status)
}

func newerSlackPostWithLowerPriorityExists(currentIssue *models.Issue, allIssues []*models.Issue) bool {
	if !currentIssue.HasSlackPost() {
		return false
	}

	for _, otherIssue := range allIssues {
		if currentIssue.CorrelationID == otherIssue.CorrelationID || !otherIssue.HasSlackPost() {
			continue
		}

		if otherIssue.SlackPostID > currentIssue.SlackPostID && otherIssue.IsLowerPriorityThan(currentIssue) {
			return true
		}
	}

	return false
}

// getTextBlocks returns the blocks of the alert text. Code blocks are posted as rich text (see [newCodeBlock]), and
// the rest as mrkdwn sections. If that gives too many blocks, all of the text is posted as mrkdwn. In a deleted post,
// the text is shown with strikethrough.
func getTextBlocks(alertText, statusEmoji string, method postUpdateMethod) []slack.Block {
	deleted := method == postUpdateMethodUpdateDeleted
	blocks := []slack.Block{}

	for _, part := range splitCodeBlocks(alertText) {
		if part.isCode {
			blocks = append(blocks, newCodeBlock(setStatusEmoji(part.text, statusEmoji), deleted))
		} else {
			blocks = append(blocks, getMrkdwnBlocks(part.text, statusEmoji, deleted)...)
		}
	}

	if len(blocks) > maxTextBlocks {
		return getMrkdwnBlocks(alertText, statusEmoji, deleted)
	}

	return blocks
}

// getMrkdwnBlocks returns the section blocks of a mrkdwn text, split into parts within Slack's limit for text objects.
// The status emoji is inserted before the split, since it may be longer than the placeholder. A code block that is
// split is closed, and opened again in the next part.
func getMrkdwnBlocks(text, statusEmoji string, deleted bool) []slack.Block {
	if deleted {
		// Formatting characters interfere with the strikethrough. Removed before the status emoji is inserted,
		// since emoji names can contain underscores.
		text = strings.NewReplacer("_", "", "*", "", "~", "").Replace(text)
	}

	text = strings.TrimSpace(setStatusEmoji(text, statusEmoji))

	blocks := []slack.Block{}

	add := func(part string) {
		if deleted {
			part = strikethrough(part)
		}

		if part != "" {
			blocks = append(blocks, slack.NewSectionBlock(newMrkdwnTextBlock(part), nil, nil))
		}
	}

	for len(text) > 2800 {
		cutAt := findCutPoint(text)
		part, rest := text[:cutAt], text[cutAt:]

		if strings.Count(part, codeFence)%2 == 1 && strings.Contains(rest, codeFence) {
			// Only line breaks are trimmed, to keep the indentation of the code.
			part = strings.TrimSpace(part) + codeFence
			rest = codeFence + strings.TrimLeft(rest, "\r\n")
		}

		add(strings.TrimSpace(part))
		text = strings.TrimSpace(rest)
	}

	add(text)

	return blocks
}

// strikethrough returns text with strikethrough on each non-blank line, since Slack does not format across lines.
func strikethrough(text string) string {
	lines := strings.Split(text, "\n")

	for i, line := range lines {
		if strings.TrimSpace(line) != "" {
			lines[i] = "~" + line + "~"
		}
	}

	return strings.Join(lines, "\n")
}

// findCutPoint returns the byte index at which to split s (assumed len(s) > 2700).
// It searches s[2500:2700] for a natural break in priority order:
// double newline → single newline → space.
// If none found, falls back to 2700, adjusted to a valid UTF-8 rune boundary.
// The cut is moved back to the start of a Slack token (a mention or link) that it would split.
func findCutPoint(s string) int {
	return avoidCuttingToken(s, naturalCutPoint(s))
}

// naturalCutPoint returns the cut point of findCutPoint, without regard to Slack tokens.
func naturalCutPoint(s string) int {
	const (
		searchStart = 2500
		cutTarget   = 2700
	)
	sub := s[searchStart:cutTarget]

	if idx := strings.LastIndex(sub, "\n\n"); idx >= 0 {
		return searchStart + idx + 2
	}
	if idx := strings.LastIndex(sub, "\n"); idx >= 0 {
		return searchStart + idx + 1
	}
	if idx := strings.LastIndex(sub, " "); idx >= 0 {
		return searchStart + idx + 1
	}

	// No natural break found — fall back to cutTarget, walking back to a valid UTF-8 boundary.
	cut := cutTarget
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return cut
}

// avoidCuttingToken moves the cut point back to the start of a Slack token (a mention or link, such as
// <@U123|Jane Doe> or <https://example.com|link text>) if the cut is inside one, so that the token is kept whole.
// A < counts as the start of a token if a > follows after the cut, with no <, > or newline in between.
//
// A token at the very start is cut, since it is too long to be kept whole. The part before it could otherwise be only
// the code fence that is added again to the next part, and the split would never end.
func avoidCuttingToken(s string, cut int) int {
	start := strings.LastIndexAny(s[:cut], "<>\n")
	if start < minTokenCut || s[start] != '<' {
		return cut
	}

	end := strings.IndexAny(s[cut:], "<>\n")
	if end < 0 || s[cut+end] != '>' {
		return cut
	}

	return start
}

// recordPost counts a Slack post operation, and records an insights event for it if insights are enabled.
func (c *Client) recordPost(result string, eventType types.InsightsEventType, reason string, issue *models.Issue) {
	c.metrics.CounterInc(slackPostsTotalMetric, result)

	if !c.insights.Enabled() || issue == nil || issue.LastAlert == nil {
		return
	}

	c.insights.Record(issue.InsightsEvent(eventType, reason))
}

// recordPostFailure records a failed Slack post operation, classifying the Slack error.
func (c *Client) recordPostFailure(issue *models.Issue, err error) {
	c.recordPost(slackPostResultFailed, types.InsightsEventSlackPostFailed, postFailureReason(err), issue)
}

// postFailureReason classifies a Slack API error as one of the types.InsightsReason* values for failed posts.
func postFailureReason(err error) string {
	switch internal.ClassifySlackError(err) { //nolint:exhaustive // Remaining classes map to the default reason
	case internal.SlackErrorClassChannelUnavailable:
		return types.InsightsReasonChannelUnavailable
	case internal.SlackErrorClassInvalidContent:
		return types.InsightsReasonInvalidBlocks
	case internal.SlackErrorClassNotInChannel:
		return types.InsightsReasonNotInChannel
	case internal.SlackErrorClassMessageUnavailable:
		return types.InsightsReasonMessageNotFound
	default:
		return types.InsightsReasonAPIError
	}
}

// isIgnorableDeleteError reports whether a failed post deletion can be ignored, because the
// channel or the message is no longer available.
func isIgnorableDeleteError(err error) bool {
	class := internal.ClassifySlackError(err)
	return class == internal.SlackErrorClassChannelUnavailable || class == internal.SlackErrorClassMessageUnavailable
}

// postClickStatusText returns the status text shown on the Slack post for the issue's post-click state, or an empty
// string if there is none.
func (c *Client) postClickStatusText(issue *models.Issue) string {
	state := issue.PostClick
	if state == nil {
		return ""
	}

	user := state.UserRealName
	if user == "" {
		user = state.UserID
	}

	clicked := fmt.Sprintf("*%s* was clicked by *%s* at %s", state.ButtonText, user, state.Clicked.In(c.cfg.GetLocation()).Format("2006-01-02 15:04:05"))

	if state.Expired {
		return fmt.Sprintf(":warning: %s, but no update was received. Retry if needed.", clicked)
	}

	if state.AfterClick.StatusText != "" {
		return fmt.Sprintf(":hourglass_flowing_sand: %s (%s)", state.AfterClick.StatusText, clicked)
	}

	return fmt.Sprintf(":hourglass_flowing_sand: %s, waiting for an update.", clicked)
}
