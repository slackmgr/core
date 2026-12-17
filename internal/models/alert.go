package models

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
)

// Alert represents an alert message to be sent to a Slack channel.
// It extends the types.Alert struct with additional fields needed in this package.
type Alert struct {
	types.Alert

	SlackChannelName       string `json:"slackChannelName"`
	OriginalSlackChannelID string `json:"originalSlackChannelId"`
	OriginalText           string `json:"originalText"`

	// HandoffChannelID is the channel that the issue of an alert in a direct message can be handed off to (see
	// [types.Handoff]), as set by the API. Empty if the alert has no handoff.
	HandoffChannelID string `json:"handoffChannelId,omitzero"`

	// RouteChannelID is the channel of the routing rule that the route key of an alert in a direct message matches,
	// i.e. the channel of the team that owns the alert, as set by the API. Unlike HandoffChannelID, it is set even
	// if the handoff is disabled or not allowed. It is informational only. Empty if the alert was not routed to a
	// recipient, has no route key, or matches no rule (or only a match-all rule). It is kept after a handoff.
	RouteChannelID string `json:"routeChannelId,omitzero"`

	// RecipientUserID is the Slack user ID of the recipient of an alert in a direct message, set by the manager.
	// It is kept after the issue is handed off to a channel. Empty if the alert was never in a direct message, or
	// the user could not be looked up.
	RecipientUserID string `json:"recipientUserId,omitzero"`

	// RecipientName is the real name of the recipient (see RecipientUserID), set by the manager. It is the Slack
	// display name if the user has no real name, and empty if the name could not be looked up.
	RecipientName string `json:"recipientName,omitzero"`

	ack  func()
	nack func()
}

// AlertQueueBody is the body of the messages in the alert queue, written by the API and read by the manager: the
// alert, plus the fields that only the API sets. A plain [types.Alert] is a valid body too.
type AlertQueueBody struct {
	types.Alert

	// HandoffChannelID is the channel that the issue can be handed off to (see [Alert.HandoffChannelID]).
	HandoffChannelID string `json:"handoffChannelId,omitzero"`

	// RouteChannelID is the channel of the routing rule that the alert matches (see [Alert.RouteChannelID]).
	RouteChannelID string `json:"routeChannelId,omitzero"`
}

// NewAlertFromQueueItem creates a new Alert instance from a FifoQueueItem.
// It unmarshals the JSON body of the queue item (see [AlertQueueBody]) into an Alert struct.
func NewAlertFromQueueItem(queueItem *types.FifoQueueItem) (InFlightMessage, error) {
	if len(queueItem.Body) == 0 {
		return nil, errors.New("alert body is empty")
	}

	var body AlertQueueBody

	if err := json.Unmarshal([]byte(queueItem.Body), &body); err != nil {
		return nil, fmt.Errorf("failed to unmarshal message body: %w", err)
	}

	return &Alert{
		Alert:            body.Alert,
		HandoffChannelID: body.HandoffChannelID,
		RouteChannelID:   body.RouteChannelID,
		ack:              queueItem.Ack,
		nack:             queueItem.Nack,
	}, nil
}

// Ack acknowledges the alert message, indicating successful processing.
// Any subsequent calls to Ack or Nack will have no effect.
func (a *Alert) Ack() {
	if a.ack != nil {
		a.ack()
	}

	a.ack = nil
	a.nack = nil
}

// Nack negatively acknowledges the alert message, indicating processing failure and requesting re-delivery.
// Any subsequent calls to Ack or Nack will have no effect.
func (a *Alert) Nack() {
	if a.nack != nil {
		a.nack()
	}

	a.ack = nil
	a.nack = nil
}

// SetDefaultValues sets default values for the Alert fields based on the provided ManagerSettings.
func (a *Alert) SetDefaultValues(settings *config.ManagerSettings) {
	if a == nil {
		return
	}

	a.SetDefaultCorrelationID()

	if a.Severity == "" {
		a.Severity = settings.DefaultAlertSeverity
	}

	if a.Username == "" {
		// Without this, the effective client would become the default post username (the Slack Manager bot
		// persona) once the username is defaulted, while API intake events recorded the alert as unknown.
		if a.Client == "" {
			a.Client = types.UnknownClient
		}

		a.Username = settings.DefaultPostUsername
	}

	if a.IconEmoji == "" {
		a.IconEmoji = settings.DefaultPostIconEmoji
	}

	if a.ArchivingDelaySeconds <= 0 {
		a.ArchivingDelaySeconds = settings.DefaultIssueArchivingDelaySeconds
	}

	for _, w := range a.Webhooks {
		if w.AccessLevel == "" {
			w.AccessLevel = types.WebhookAccessLevelGlobalAdmins
		}
	}
}

// SetDefaultCorrelationID sets the correlation ID to a hash of the header, author, host, text and Slack channel ID,
// if the alert has none. The API accepts alerts without a correlation ID, so this must run before any lookup by
// correlation ID. It must run while SlackChannelID is still the original channel, so that the default does not
// depend on where the issue has been moved.
func (a *Alert) SetDefaultCorrelationID() {
	if a == nil || a.CorrelationID != "" {
		return
	}

	a.CorrelationID = internal.Hash(a.Header, a.Author, a.Host, a.Text, a.SlackChannelID)
}

// ApplyLegacyFields maps deprecated legacy alert fields to their current equivalents.
// The deprecated DeletionDelaySeconds is used as the archiving delay when ArchivingDelaySeconds is not set.
// Must be called before SetDefaultValues, which sets a default archiving delay.
func (a *Alert) ApplyLegacyFields() {
	if a == nil {
		return
	}

	if a.ArchivingDelaySeconds <= 0 && a.DeletionDelaySeconds > 0 { //nolint:staticcheck // legacy compatibility
		a.ArchivingDelaySeconds = a.DeletionDelaySeconds //nolint:staticcheck // legacy compatibility
	}
}

// LogFields returns a map of key-value pairs representing the Alert's important fields for logging purposes.
func (a *Alert) LogFields() map[string]any {
	if a == nil {
		return nil
	}

	return map[string]any{
		"channel_id":     a.SlackChannelID,
		"channel_name":   a.SlackChannelName,
		"correlation_id": a.CorrelationID,
	}
}
