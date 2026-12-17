package restapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
)

const NA = "N/A"

// alertsInput is a struct that represents the input of the alerts endpoint.
// It supports two formats (for backwards compatibility reasons):
//  1. A single alert, where all fields are at the root level
//  2. Multiple alerts, where each alert is an object in an array
type alertsInput struct {
	types.Alert

	Alerts []*types.Alert `json:"alerts"`
}

func (s *Server) handleAlerts(c *gin.Context) {
	started := time.Now()

	// ContentLength == 0 means explicitly empty body.
	// ContentLength == -1 means chunked encoding (unknown length), which is valid.
	if c.Request.ContentLength == 0 {
		err := errors.New("missing POST body")
		s.rejectAlerts(rejectReasonInvalidBody)
		s.writeErrorResponse(c, err, http.StatusBadRequest, rejectReasonInvalidBody, nil)
		return
	}

	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		err = fmt.Errorf("failed to read POST body: %w", err)
		s.rejectAlerts(rejectReasonInvalidBody)
		s.writeErrorResponse(c, err, http.StatusInternalServerError, rejectReasonInvalidBody, nil)
		return
	}

	s.debugLogRequest(c, body)

	alerts, err := parseAlertInput(body)
	if err != nil {
		err = fmt.Errorf("failed to parse POST body: %w", err)
		s.rejectAlerts(rejectReasonInvalidBody)
		s.writeErrorResponse(c, err, http.StatusBadRequest, rejectReasonInvalidBody, nil)
		return
	}

	s.processAlerts(c, alerts, started)
}

// processAlerts validates, filters, rate limits and queues the alerts of a single request.
// If any alert fails, the request fails, and all alerts not yet queued are counted as rejected.
//
// All alerts are validated, and the rate limits of all channels are checked at once, before any alert is queued.
// So a validation or rate limit failure rejects the request as a whole, and a client can retry it without
// duplicating alerts. Only a queue error can fail a request after some of its alerts have been queued.
func (s *Server) processAlerts(c *gin.Context, alerts []*types.Alert, started time.Time) {
	if len(alerts) == 0 {
		err := errors.New("request contains no alerts")
		s.rejectAlerts(rejectReasonEmptyRequest)
		s.writeErrorResponse(c, err, http.StatusBadRequest, rejectReasonEmptyRequest, nil)
		return
	}

	// done holds the alerts in the request that have been filtered or queued.
	done := make(map[*types.Alert]struct{}, len(alerts))

	// reject rejects all alerts in the request that are not done yet, and writes the error response. If the client
	// closed the connection, the alerts are rejected with the reason rejectReasonClientClosedRequest instead.
	reject := func(reason string, err error, statusCode int, alert *types.Alert) {
		if clientClosedRequest(c, err) {
			reason = rejectReasonClientClosedRequest
		}

		pending := make([]*types.Alert, 0, len(alerts)-len(done))

		for _, a := range alerts {
			if _, ok := done[a]; !ok {
				pending = append(pending, a)
			}
		}

		if len(pending) > 0 {
			s.rejectAlerts(reason, pending...)
		}

		s.writeErrorResponse(c, err, statusCode, reason, alert)
	}

	s.applyClientBinding(c, alerts)

	recipientRouted, err := s.setSlackChannelID(c.Request.Context(), c, alerts...)
	if err != nil {
		reject(rejectReasonOf(err, rejectReasonNoRoute), err, routingErrorStatus(err), nil)
		return
	}

	// Check the channels of all alerts before validating them, so that a forbidden request learns nothing more.
	if alert, err := s.authorizeAlertChannels(c, alerts, recipientRouted); err != nil {
		reject(rejectReasonOf(err, rejectReasonForbiddenChannel), err, channelAuthorizationStatus(err), alert)
		return
	}

	alertsByChannel := make(map[string][]*types.Alert)
	atLeastOneAlert := false

	for _, alert := range alerts {
		alert.Clean()

		if err := alert.Validate(); err != nil {
			err = fmt.Errorf("input validation failed: %w", err)
			reject(rejectReasonValidation, err, http.StatusBadRequest, alert)
			return
		}

		ignore, ignoreReason := ignoreAlert(alert)

		if ignore {
			s.logAlerts("Alert ignored", ignoreReason, started, alert)
			s.filterAlert(filterReasonIgnoreTerm, alert)
			done[alert] = struct{}{}
			continue
		}

		channel := alert.SlackChannelID
		atLeastOneAlert = true
		channelAlerts, ok := alertsByChannel[channel]

		if ok {
			alertsByChannel[channel] = append(channelAlerts, alert)
		} else {
			alertsByChannel[channel] = []*types.Alert{alert}
		}
	}

	if !atLeastOneAlert {
		c.Status(http.StatusNoContent)
		return
	}

	alertLimitPerChannel := s.cfg.RateLimitPerAlertChannel.AllowedBurst

	// Check that no channel exceeds the maximum number of alerts allowed per request.
	for channel, channelAlerts := range alertsByChannel {
		if len(channelAlerts) > alertLimitPerChannel {
			err := fmt.Errorf("too many alerts for channel %s: %d alerts (limit: %d)", channel, len(channelAlerts), alertLimitPerChannel)
			reject(rejectReasonTooManyInRequest, err, http.StatusBadRequest, channelAlerts[0])
			return
		}
	}

	// Look up and validate all channels, and encrypt the webhook payloads, before taking any rate limit tokens.
	counts := make(map[string]int, len(alertsByChannel))
	channelLabels := make(map[string]string, len(alertsByChannel))

	for channel, channelAlerts := range alertsByChannel {
		channelInfo, err := s.channelInfoProvider.GetChannelInfo(c.Request.Context(), channel)
		if err != nil {
			err = fmt.Errorf("failed to fetch info for channel %s: %w", channel, err)
			reject(rejectReasonChannelLookupFailed, err, http.StatusInternalServerError, channelAlerts[0])
			return
		}

		if err := s.validateChannelInfo(channel, channelInfo); err != nil {
			reject(rejectReasonOf(err, rejectReasonValidation), err, http.StatusBadRequest, channelAlerts[0])
			return
		}

		for _, alert := range channelAlerts {
			if len(alert.Webhooks) > 0 && s.cfg.EncryptionKey == "" {
				err := errors.New("alert contains webhooks, but no encryption key is configured")
				reject(rejectReasonMissingEncryptionKey, err, http.StatusBadRequest, alert)
				return
			}

			for _, w := range alert.Webhooks {
				if err := internal.EncryptWebhookPayload(w, []byte(s.cfg.EncryptionKey)); err != nil {
					err = fmt.Errorf("failed to encrypt webhook payload: %w", err)
					reject(rejectReasonEncryptionFailed, err, http.StatusInternalServerError, alert)
					return
				}
			}
		}

		counts[channel] = len(channelAlerts)
		channelLabels[channel] = channelInfo.metricsLabel(channel)
	}

	// Take the tokens of all channels at once: the request is accepted or rate limited as a whole.
	results, rlOK := s.checkRateLimit(c.Request.Context(), counts)
	limited, isLimited := mostLimitedChannel(results)

	// Nothing is recorded when the check failed open: the results hold no limiter state.
	if rlOK {
		s.recordRateLimitLevels(results, limited)
	}

	if isLimited {
		rl := results[limited]
		err := fmt.Errorf("rate limit exceeded for %d alerts in channel %s", counts[limited], limited)
		retrySecs := ceilSeconds(rl.RetryAfter)
		c.Header("Retry-After", fmt.Sprintf("%d", retrySecs))
		s.setRateLimitHeaders(c, rateLimitInfo{
			limit:     s.cfg.RateLimitPerAlertChannel.AllowedBurst,
			remaining: 0,
			resetSecs: retrySecs,
		})

		// Count each channel with too few tokens.
		for channel, res := range results {
			if res.Allowed || (res.RetryAfter <= 0 && channel != limited) {
				continue
			}

			s.metrics.CounterInc(httpAlertsRateLimitedMetric, channelLabels[channel])
		}

		reject(rejectReasonRateLimited, err, http.StatusTooManyRequests, alertsByChannel[limited][0])

		return
	}

	// Track the most constrained channel for RateLimit-* informational headers. Skipped when the check failed open.
	var tightest *rateLimitInfo

	if rlOK {
		for _, rl := range results {
			info := rateLimitInfo{
				limit:     s.cfg.RateLimitPerAlertChannel.AllowedBurst,
				remaining: rl.Remaining,
				resetSecs: ceilSeconds(rl.Reset),
			}
			if tightest == nil || info.remaining < tightest.remaining {
				tightest = &info
			}
		}
	}

	// Translate email mentions and user group handles to mentions. This never fails, and takes at most the configured time limit.
	accepted := make([]*types.Alert, 0, len(alerts))

	for _, channelAlerts := range alertsByChannel {
		accepted = append(accepted, channelAlerts...)
	}

	s.resolveMentions(c.Request.Context(), accepted...)

	for _, channelAlerts := range alertsByChannel {
		for _, alert := range channelAlerts {
			if err := s.queueAlert(c.Request.Context(), alert, recipientRouted[alert]); err != nil {
				reject(rejectReasonQueueError, err, http.StatusInternalServerError, alert)
				return
			}

			done[alert] = struct{}{}
			s.recordQueued(alert)

			s.logAlerts("Alert accepted", "", started, alert)
		}
	}

	if tightest != nil {
		s.setRateLimitHeaders(c, *tightest)
	}
	c.Status(http.StatusAccepted)
}

// processQueuedAlert processes a single alert from the raw alert input queue (rather than from an API request).
// It is similar to processAlerts, but skips for example rate limiting.
// The function returns a processingError to indicate whether the error is retryable or not.
func (s *Server) processQueuedAlert(ctx context.Context, alert *types.Alert) error {
	started := time.Now()

	// Attempt to set the Slack channel ID (if not already set).
	// Errors here are non-retryable, as they indicate invalid input, except for failed recipient lookups.
	recipientRouted, err := s.setSlackChannelID(ctx, nil, alert)
	if err != nil {
		// Recipient resolver and Slack lookup failures may be transient, and are retried.
		if routingErrorStatus(err) >= http.StatusInternalServerError {
			return newRetryableProcessingError("failed to determine Slack channel ID: %w", err)
		}

		return newNonRetryableProcessingError("failed to determine Slack channel ID: %w", err).withReason(rejectReasonOf(err, rejectReasonNoRoute))
	}

	alert.Clean()

	// Validate the alert body.
	// Any errors here are non-retryable, as they indicate invalid input.
	if err := alert.Validate(); err != nil {
		return newNonRetryableProcessingError("input validation failed: %w", err).withReason(rejectReasonValidation)
	}

	ignore, ignoreReason := ignoreAlert(alert)

	if ignore {
		s.logAlerts("Alert ignored", ignoreReason, started, alert)
		s.filterAlert(filterReasonIgnoreTerm, alert)
		return nil
	}

	// Find the channel info for the alert channel.
	// Errors here are retryable, as they may indicate transient issues when communicating with Slack.
	channelInfo, err := s.channelInfoProvider.GetChannelInfo(ctx, alert.SlackChannelID)
	if err != nil {
		return newRetryableProcessingError("failed to fetch info for channel %s: %w", alert.SlackChannelID, err)
	}

	// Check that the channel is valid for posting alerts.
	// Any errors here are non-retryable, as they indicate invalid input.
	if err := s.validateChannelInfo(alert.SlackChannelID, channelInfo); err != nil {
		return newNonRetryableProcessingError("alert channel validation failed: %w", err).withReason(rejectReasonOf(err, rejectReasonValidation))
	}

	// Encrypt any webhook payloads.
	// Errors here are non-retryable, as they indicate invalid input or invalid API configuration.
	if len(alert.Webhooks) > 0 && s.cfg.EncryptionKey == "" {
		return newNonRetryableProcessingError("alert contains webhooks, but no encryption key is configured").withReason(rejectReasonMissingEncryptionKey)
	}

	for _, w := range alert.Webhooks {
		if err := internal.EncryptWebhookPayload(w, []byte(s.cfg.EncryptionKey)); err != nil {
			return newNonRetryableProcessingError("failed to encrypt webhook payload: %w", err).withReason(rejectReasonEncryptionFailed)
		}
	}

	// Translate email mentions and user group handles to mentions. This never fails, and takes at most the configured time limit.
	s.resolveMentions(ctx, alert)

	// Queue the alert for processing.
	// Errors here are retryable, as they may indicate transient queuing issues.
	if err := s.queueAlert(ctx, alert, recipientRouted[alert]); err != nil {
		return newRetryableProcessingError("failed to queue alert: %w", err)
	}

	s.recordQueued(alert)
	s.logAlerts("Alert accepted", "", started, alert)

	return nil
}

func (s *Server) handleAlertsTest(c *gin.Context) {
	// ContentLength == 0 means explicitly empty body.
	// ContentLength == -1 means chunked encoding (unknown length), which is valid.
	if c.Request.ContentLength == 0 {
		err := errors.New("missing POST body")
		s.writeErrorResponse(c, err, http.StatusBadRequest, rejectReasonInvalidBody, nil)
		return
	}

	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		err = fmt.Errorf("failed to read POST body: %w", err)
		s.writeErrorResponse(c, err, http.StatusInternalServerError, rejectReasonInvalidBody, nil)
		return
	}

	alerts, err := parseAlertInput(body)
	if err != nil {
		err = fmt.Errorf("failed to parse POST body: %w", err)
		s.writeErrorResponse(c, err, http.StatusBadRequest, rejectReasonInvalidBody, nil)
		return
	}

	s.applyClientBinding(c, alerts)

	recipientRouted, err := s.setSlackChannelID(c.Request.Context(), c, alerts...)
	if err != nil {
		s.writeErrorResponse(c, err, routingErrorStatus(err), "", nil)
		return
	}

	if alert, err := s.authorizeAlertChannels(c, alerts, recipientRouted); err != nil {
		s.writeErrorResponse(c, err, channelAuthorizationStatus(err), "", alert)
		return
	}

	body, err = json.Marshal(alerts)
	if err != nil {
		err = fmt.Errorf("failed to marshal POST body: %w", err)
		s.writeErrorResponse(c, err, http.StatusInternalServerError, "", nil)
		return
	}

	s.logger.WithField("body", string(body)).Info("Received alert body")

	c.Status(http.StatusNoContent)
}

func (s *Server) validateChannelInfo(channel string, channelInfo *ChannelInfo) error {
	if !channelInfo.ChannelExists {
		return newAlertRejection(rejectReasonChannelNotFound, "unable to find channel %s in workspace", channel)
	}

	if channelInfo.ChannelIsArchived {
		return newAlertRejection(rejectReasonChannelArchived, "channel %s is archived", channel)
	}

	if channelInfo.ChannelIsReadOnly {
		return newAlertRejection(rejectReasonChannelReadOnly, "channel %s is read-only", channel)
	}

	if !channelInfo.ManagerIsInChannel {
		return newAlertRejection(rejectReasonNotInChannel, "the Slack Manager integration is not in channel %s", channel)
	}

	if channelInfo.UserCount > s.cfg.MaxUsersInAlertChannel {
		return newAlertRejection(rejectReasonTooManyUsers, "the number of users (%d) in channel %s exceeds the limit (%d)", channelInfo.UserCount, channel, s.cfg.MaxUsersInAlertChannel)
	}

	return nil
}

// setSlackChannelID sets the SlackChannelID field on each alert. It also maps any
// channel names in escalation MoveToChannel fields to channel IDs.
//
// The channel ID, recipient key and route key are trimmed before use. The channel ID is determined in the following
// order:
//  1. If the alert has a SlackChannelID in the body, use that.
//  2. If the URL contains a channel ID parameter, use that.
//  3. If the alert has a recipient key, and the recipient resolver resolves it to a user, use the direct message
//     with that user (see routeToRecipient).
//  4. If the alert has a non-empty route key, use the mapping rules to find the channel ID.
//  5. If the alert has neither a recipient key nor a route key, use the fallback mapping if it exists.
//
// It returns the alerts that were routed to a recipient, with their handoff and route channels (see recipientRoute). If no
// channel ID can be determined for at least one of the alerts, an error is returned (see routingErrorStatus for its
// status code).
func (s *Server) setSlackChannelID(ctx context.Context, c *gin.Context, alerts ...*types.Alert) (recipientRouting, error) {
	recipientRouted := make(recipientRouting)

	if len(alerts) == 0 {
		return recipientRouted, nil
	}

	// Load the settings once, so that all alerts in the request are routed using the same settings,
	// even if they are hot-reloaded concurrently.
	apiSettings := s.apiSettings.Load()

	channelIDFromURLParam := ""

	var principal *types.Principal

	// Try to get the channel ID from the URL (if any).
	if c != nil {
		channelIDFromURLParam = strings.TrimSpace(c.Param("slackChannelId"))
		principal = principalFromContext(c)
	}

	for i, alert := range alerts {
		alert.SlackChannelID = strings.TrimSpace(alert.SlackChannelID)
		alert.RecipientKey = strings.TrimSpace(alert.RecipientKey)
		alert.RouteKey = strings.TrimSpace(alert.RouteKey)

		s.mapEscalationChannelNames(alert)

		// If the channel ID in the body is empty, use the channel ID from the URL (which may also be empty).
		// If both are empty, the recipient key or route key will be used below.
		if alert.SlackChannelID == "" {
			alert.SlackChannelID = channelIDFromURLParam
		}

		// The channel ID may actually be a channel name. If so, attempt to map the name to a channel ID.
		if alert.SlackChannelID != "" {
			alert.SlackChannelID = s.channelInfoProvider.MapChannelNameToIDIfNeeded(alert.SlackChannelID)
		}

		// Channel ID found in the alert body or in the URL -> move on (no need to process the route key).
		if alert.SlackChannelID != "" {
			continue
		}

		routed, err := s.routeToRecipient(ctx, principal, i, alert)
		if err != nil {
			return nil, err
		}

		if routed {
			recipientRouted[alert] = s.newRecipientRoute(apiSettings, alert)
			continue
		}

		// The recipient key resolved to no one, and there is no route key to fall back to -> return an error.
		// The fallback mapping is not used: it is meant for alerts without any routing information.
		if alert.RecipientKey != "" && alert.RouteKey == "" {
			return nil, newAlertRejection(rejectReasonRecipientNotFound, "alerts[%d]: the recipient key does not match any recipient, and the alert has no route key", i)
		}

		// Find an alert mapping rule matching the route key and alert type (if any).
		// If the route key is empty, the fallback mapping will be used, if it exists.
		if channel, ok := apiSettings.Match(alert.RouteKey, alert.Type, s.logger); ok {
			alert.SlackChannelID = channel
			continue
		}

		// The route key is empty and no fallback mapping exists -> return an error.
		if alert.RouteKey == "" {
			return nil, errors.New("alert has no route key, and no fallback mapping exists")
		}

		// No mapping found for the route key and alert type -> return an error.
		return nil, fmt.Errorf("no mapping exists for route key %s and alert type %s", alert.RouteKey, alert.Type)
	}

	return recipientRouted, nil
}

// mapEscalationChannelNames maps channel names in escalation MoveToChannel fields to channel IDs.
// This must happen before alert.Clean(), which uppercases MoveToChannel.
func (s *Server) mapEscalationChannelNames(alert *types.Alert) {
	for _, e := range alert.Escalation {
		if e == nil {
			continue
		}

		e.MoveToChannel = strings.TrimSpace(e.MoveToChannel)

		if e.MoveToChannel != "" {
			e.MoveToChannel = s.channelInfoProvider.MapChannelNameToIDIfNeeded(e.MoveToChannel)
		}
	}
}

func (s *Server) logAlerts(text, reason string, started time.Time, alerts ...*types.Alert) {
	for _, alert := range alerts {
		entry := s.logger.WithField("duration", time.Since(started)).WithField("correlation_id", alert.CorrelationID).WithField("channel_id", alert.SlackChannelID).WithField("header", alert.Header).WithField("fallback_text", alert.FallbackText)
		if reason != "" {
			entry = entry.WithField("reason", reason)
		}

		entry.Info(text)
	}
}

func ignoreAlert(alert *types.Alert) (bool, string) {
	if alert == nil || len(alert.IgnoreIfTextContains) == 0 || alert.Text == "" {
		return false, ""
	}

	for _, ignore := range alert.IgnoreIfTextContains {
		ignore = strings.TrimSpace(strings.ToLower(ignore))

		if ignore == "" {
			continue
		}

		if strings.Contains(strings.ToLower(alert.Text), ignore) {
			return true, "Ignore term in text field"
		}
	}

	return false, ""
}

func parseAlertInput(body []byte) ([]*types.Alert, error) {
	var alerts []*types.Alert

	// Scenario 1: the input is an array of alerts, i.e. the root level is an array
	if strings.HasPrefix(string(body), "[") {
		if err := json.Unmarshal(body, &alerts); err != nil {
			return nil, fmt.Errorf("failed to json unmarshal input: %w", err)
		}

		return checkNoNullAlerts(alerts)
	}

	// Scenario 2: the root level is an object.
	// In this case, we may still have multiple alerts (see alertsInput struct for details)
	// Yes, this is a bit of a hack, but backwards compatibility...
	var input alertsInput

	if err := json.Unmarshal(body, &input); err != nil {
		return nil, fmt.Errorf("failed to json unmarshal input: %w", err)
	}

	// If the input contains an array of alerts, return that.
	// Any other fields on the root level are ignored (we can't have it both ways).
	if len(input.Alerts) > 0 {
		return checkNoNullAlerts(input.Alerts)
	}

	// Nothing in the alerts array -> assume the input is a single alert, with all fields at the root level.
	return []*types.Alert{&input.Alert}, nil
}

// checkNoNullAlerts returns the alerts, or an error if any of them is null.
func checkNoNullAlerts(alerts []*types.Alert) ([]*types.Alert, error) {
	for i, alert := range alerts {
		if alert == nil {
			return nil, fmt.Errorf("alerts[%d] cannot be null", i)
		}
	}

	return alerts, nil
}

// mostLimitedChannel returns the rate limited channel with the longest RetryAfter, i.e. the wait until the whole
// request can be accepted. Ties are broken by the channel ID, so that the choice does not depend on the map order.
// It returns false if the request is allowed.
func mostLimitedChannel(results map[string]RateLimitResult) (string, bool) {
	limited, found := "", false

	for channel, res := range results {
		if res.Allowed {
			continue
		}

		if !found || res.RetryAfter > results[limited].RetryAfter || (res.RetryAfter == results[limited].RetryAfter && channel < limited) {
			limited, found = channel, true
		}
	}

	return limited, found
}
