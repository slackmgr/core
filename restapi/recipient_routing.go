package restapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
)

// Rejection reasons of recipient routing (see alertsRejectedTotalMetric).
const (
	rejectReasonRecipientNotFound       = "recipient_not_found"
	rejectReasonRecipientUnavailable    = "recipient_unavailable"
	rejectReasonRecipientResolverFailed = "recipient_resolver_failed"
	rejectReasonForbiddenRecipient      = "forbidden_recipient"
)

// Recipient resolver metrics.
const (
	recipientResolutionsTotalMetric   = "recipient_resolutions_total"
	recipientResolutionDurationMetric = "recipient_resolution_duration_seconds"
)

// Results of recipient resolver calls, used as label values of recipientResolutionsTotalMetric.
const (
	recipientResultFound     = "found"
	recipientResultNotFound  = "not_found"
	recipientResultForbidden = "forbidden"
	recipientResultError     = "error"
	recipientResultTimeout   = "timeout"
)

// recipientRoute holds the channels of an alert routed to a recipient, sent with the alert in the alert queue (see
// [models.AlertQueueBody]).
type recipientRoute struct {
	// handoffChannelID is the channel that the issue can be handed off to (see handoffChannel). Empty if none.
	handoffChannelID string

	// routeChannelID is the channel of the routing rule that the alert matches (see routeChannel). Empty if none.
	routeChannelID string
}

// recipientRouting holds the alerts of a request that were routed to a recipient, with their channels.
type recipientRouting map[*types.Alert]recipientRoute

// newRecipientRoute returns the channels of an alert routed to a recipient.
func (s *Server) newRecipientRoute(apiSettings *config.APISettings, alert *types.Alert) recipientRoute {
	return recipientRoute{
		handoffChannelID: s.handoffChannel(apiSettings, alert),
		routeChannelID:   s.routeChannel(apiSettings, alert),
	}
}

// WithRecipientResolver enables routing of alerts to single Slack users, as direct messages. The resolver is
// called for each alert with a recipientKey and no slackChannelId, and decides which user the key means, and
// whether the caller may send to that user. See [types.RecipientResolver] for the contract, and
// APIConfig.RecipientResolverTimeoutMs for the timeout of each call.
//
// If not called, recipient keys are treated as resolving to no one: the alert is routed by its route key, if set,
// and rejected otherwise. Passing nil is a no-op.
func (s *Server) WithRecipientResolver(resolver types.RecipientResolver) *Server {
	if resolver == nil {
		return s
	}

	s.recipientResolver = resolver

	return s
}

// registerRecipientMetrics registers the recipient resolver metrics, initialized to zero for all results, if a
// recipient resolver is set.
func (s *Server) registerRecipientMetrics() {
	if s.recipientResolver == nil {
		return
	}

	s.metrics.RegisterCounter(recipientResolutionsTotalMetric, "Total recipient resolver calls, by result", "result")
	s.metrics.RegisterHistogram(recipientResolutionDurationMetric, "Duration of recipient resolver calls in seconds",
		[]float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10})

	for _, result := range []string{recipientResultFound, recipientResultNotFound, recipientResultForbidden, recipientResultError, recipientResultTimeout} {
		s.metrics.CounterAdd(recipientResolutionsTotalMetric, 0, result)
	}
}

// routeToRecipient routes the alert to the direct message of the Slack user that its recipient key resolves to,
// by setting its SlackChannelID. It returns false (and no error) if the alert has no recipient key, no recipient
// resolver is set, or the key resolves to no one: the alert is then routed by its route key.
//
// The returned error is an *alertRejectionError. Its status code is given by routingErrorStatus.
func (s *Server) routeToRecipient(ctx context.Context, principal *types.Principal, index int, alert *types.Alert) (bool, error) {
	if alert.RecipientKey == "" || s.recipientResolver == nil {
		return false, nil
	}

	// Validate the length before calling the resolver (the alert is validated as a whole after routing).
	if err := alert.ValidateRecipientKey(); err != nil {
		return false, newAlertRejection(rejectReasonValidation, "input validation failed: alerts[%d]: %w", index, err)
	}

	recipient, err := s.resolveRecipient(ctx, principal, alert)
	if err != nil {
		return false, err
	}

	if recipient == nil {
		return false, nil
	}

	for _, e := range alert.Escalation {
		if e != nil && e.MoveToChannel != "" {
			return false, newAlertRejection(rejectReasonValidation, "input validation failed: alerts[%d] is routed to a direct message, and issues in direct messages cannot be moved (escalation moveToChannel)", index)
		}
	}

	userID := strings.TrimSpace(recipient.UserID)

	if userID == "" {
		userID, err = s.slackClient.LookupUserIDByEmail(ctx, recipient.Email)
		if err != nil {
			if errors.Is(err, internal.ErrUserNotFound) {
				return false, newAlertRejection(rejectReasonRecipientNotFound, "alerts[%d]: no active Slack user has the recipient email address", index)
			}

			return false, &alertRejectionError{reason: rejectReasonChannelLookupFailed, err: fmt.Errorf("failed to look up the recipient in Slack: %w", err)}
		}
	}

	channelID, err := s.slackClient.OpenDirectMessage(ctx, userID)
	if err != nil {
		if errors.Is(err, internal.ErrDirectMessageUnavailable) {
			return false, newAlertRejection(rejectReasonRecipientUnavailable, "alerts[%d]: a direct message cannot be opened with the recipient", index)
		}

		return false, &alertRejectionError{reason: rejectReasonChannelLookupFailed, err: fmt.Errorf("failed to open a direct message with the recipient in Slack: %w", err)}
	}

	s.logger.WithField("recipient_user_id", userID).WithField("channel_id", channelID).Debug("Alert routed to recipient")

	alert.SlackChannelID = channelID

	return true, nil
}

// handoffChannel returns the channel that the issue of an alert routed to a recipient can be handed off to (see
// [types.Handoff]): the route channel of the alert (see routeChannel). It returns an empty string if the handoff is
// disabled, or the alert has no route channel.
func (s *Server) handoffChannel(apiSettings *config.APISettings, alert *types.Alert) string {
	if alert.Handoff.IsDisabled() {
		return ""
	}

	return s.routeChannel(apiSettings, alert)
}

// routeChannel returns the channel of the routing rule that the route key and alert type of an alert routed to a
// recipient match, as if the alert had no recipient key, i.e. the channel of the team that owns the alert. Match-all
// rules are skipped, since they are catch-alls rather than the channel of a team. It returns an empty string if the
// alert has no route key, or no rule matches.
func (s *Server) routeChannel(apiSettings *config.APISettings, alert *types.Alert) string {
	if alert.RouteKey == "" {
		return ""
	}

	match, ok := apiSettings.MatchRule(alert.RouteKey, alert.Type, s.logger)
	if !ok || match.Type == types.RouteMatchAll {
		return ""
	}

	return match.Rule.Channel
}

// dropHandoffChannel logs that the handoff channel of an alert was dropped, since the principal may not send alerts
// to it (or the authorizer failed). The alert itself is accepted.
func (s *Server) dropHandoffChannel(c *gin.Context, principal *types.Principal, channelID string, err error) {
	logger := s.logger.WithField("principal", principal.ID).WithField("handoff_channel_id", channelID)

	if errors.Is(err, types.ErrForbidden) {
		logger.Debug("Handoff channel dropped: the principal may not send alerts to it")
		return
	}

	// The request fails later anyway, and is logged as a client closed request.
	if clientClosedRequest(c, err) {
		logger.Debug("Handoff channel dropped: the client closed the request")
		return
	}

	logger.WithField("error", err.Error()).Info("Handoff channel dropped: channel authorization failed")
}

// resolveRecipient calls the recipient resolver with the configured timeout, and records the result metrics. It
// returns nil (and no error) if the key resolves to no one, and an *alertRejectionError if the resolver failed, or
// the principal may not send to the recipient.
func (s *Server) resolveRecipient(ctx context.Context, principal *types.Principal, alert *types.Alert) (*types.Recipient, error) {
	timeout := s.cfg.RecipientResolverTimeout()
	resolveCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	started := time.Now()
	recipient, err := s.recipientResolver.ResolveRecipient(resolveCtx, alert, principal)
	s.metrics.Observe(recipientResolutionDurationMetric, time.Since(started).Seconds())

	switch {
	case err == nil && recipient == nil:
		s.metrics.CounterInc(recipientResolutionsTotalMetric, recipientResultNotFound)
		return nil, nil
	case err == nil:
		if err := recipient.Validate(); err != nil {
			s.metrics.CounterInc(recipientResolutionsTotalMetric, recipientResultError)
			return nil, &alertRejectionError{reason: rejectReasonRecipientResolverFailed, err: fmt.Errorf("recipient resolver returned an invalid recipient: %w", err)}
		}

		s.metrics.CounterInc(recipientResolutionsTotalMetric, recipientResultFound)

		return recipient, nil
	case errors.Is(err, types.ErrForbidden):
		s.metrics.CounterInc(recipientResolutionsTotalMetric, recipientResultForbidden)
		return nil, newAlertRejection(rejectReasonForbiddenRecipient, "not allowed to send alerts to the recipient")
	case ctx.Err() != nil:
		// The request itself was cancelled or timed out (e.g. the client disconnected): not a resolver failure.
		s.metrics.CounterInc(recipientResolutionsTotalMetric, recipientResultError)
		return nil, &alertRejectionError{reason: rejectReasonRecipientResolverFailed, err: fmt.Errorf("recipient resolver call cancelled: %w", ctx.Err())}
	case errors.Is(err, context.DeadlineExceeded) || resolveCtx.Err() != nil:
		s.metrics.CounterInc(recipientResolutionsTotalMetric, recipientResultTimeout)
		return nil, &alertRejectionError{reason: rejectReasonRecipientResolverFailed, err: fmt.Errorf("recipient resolver timed out after %s", timeout)}
	default:
		s.metrics.CounterInc(recipientResolutionsTotalMetric, recipientResultError)
		return nil, &alertRejectionError{reason: rejectReasonRecipientResolverFailed, err: fmt.Errorf("recipient resolver failed: %w", err)}
	}
}

// routingErrorStatus returns the HTTP status code of an error returned by setSlackChannelID.
func routingErrorStatus(err error) int {
	switch rejectReasonOf(err, rejectReasonNoRoute) {
	case rejectReasonForbiddenRecipient:
		return http.StatusForbidden
	case rejectReasonRecipientResolverFailed, rejectReasonChannelLookupFailed:
		return http.StatusInternalServerError
	default:
		return http.StatusBadRequest
	}
}
