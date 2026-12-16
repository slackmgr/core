package restapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
)

const True = "true"

func (s *Server) handlePrometheusWebhook(c *gin.Context) {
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

	var webhook PrometheusWebhook

	if err := json.Unmarshal(body, &webhook); err != nil {
		err = fmt.Errorf("failed to decode POST body: %w", err)
		s.rejectAlerts(rejectReasonInvalidBody)
		s.writeErrorResponse(c, err, http.StatusBadRequest, rejectReasonInvalidBody, nil)
		return
	}

	if len(webhook.Alerts) == 0 {
		err = errors.New("prometheus alert list is empty")
		s.rejectAlerts(rejectReasonEmptyRequest)
		s.writeErrorResponse(c, err, http.StatusBadRequest, rejectReasonEmptyRequest, nil)
		return
	}

	alerts := s.mapPrometheusAlert(&webhook)

	s.processAlerts(c, alerts, started)
}

func (s *Server) mapPrometheusAlert(webhook *PrometheusWebhook) []*types.Alert {
	alerts := make([]*types.Alert, 0, len(webhook.Alerts))

	for _, promAlert := range webhook.Alerts {
		// Ensure that all annotation and label keys exist in lower-case versions
		createLowerCaseKeys(promAlert.Annotations)
		createLowerCaseKeys(promAlert.Labels)

		// Map from lower-case keys only, to ensure maximum compatibility
		// Annotation keys take precedence over label keys
		correlationID := find(promAlert.Annotations, promAlert.Labels, "correlationid", "correlation_id")
		alertType := find(promAlert.Annotations, promAlert.Labels, "alerttype", "alert_type", "type")
		header := valueOrDefault(find(promAlert.Annotations, promAlert.Labels, "header", "title", "summary"), "Prometheus alert")
		text := find(promAlert.Annotations, promAlert.Labels, "text", "description", "body")
		fallbackText := find(promAlert.Annotations, promAlert.Labels, "fallbacktext")
		author := find(promAlert.Annotations, promAlert.Labels, "author")
		host := find(promAlert.Annotations, promAlert.Labels, "host")
		footer := find(promAlert.Annotations, promAlert.Labels, "footer")
		link := find(promAlert.Annotations, promAlert.Labels, "link")
		autoResolve := find(promAlert.Annotations, promAlert.Labels, "autoresolveseconds")
		autoResolveAsInconclusive := valueOrDefault(strings.ToLower(find(promAlert.Annotations, promAlert.Labels, "autoresolveasinconclusive")), "true")
		severityString := strings.ToLower(find(promAlert.Annotations, promAlert.Labels, "severity", "level"))
		channel := find(promAlert.Annotations, promAlert.Labels, "slackchannelid", "channel", "slackchannel", "channelid", "slack_channel_id", "slack_channel", "channel_id")
		routeKey := find(promAlert.Annotations, promAlert.Labels, "routekey", "route", "route_key")
		recipientKey := find(promAlert.Annotations, promAlert.Labels, "recipientkey", "recipient_key")
		issueFollowUpEnabled := valueOrDefault(strings.ToLower(find(promAlert.Annotations, promAlert.Labels, "issuefollowupenabled")), "true")
		username := find(promAlert.Annotations, promAlert.Labels, "username")
		client := find(promAlert.Annotations, promAlert.Labels, "slackmgrclient", "slackmgr_client")
		icon := find(promAlert.Annotations, promAlert.Labels, "iconemoji", "icon")
		notificationDelay := find(promAlert.Annotations, promAlert.Labels, "notificationdelayseconds")
		archivingDelay := find(promAlert.Annotations, promAlert.Labels, "archivingdelayseconds", "deletiondelayseconds")
		ignoreIfTextContains := find(promAlert.Annotations, promAlert.Labels, "ignoreiftextcontains")

		// No specific fallback text found, use the header.
		if fallbackText == "" {
			fallbackText = header
		}

		// If no severity is specified, default to 'error'.
		// Replace 'critical' with 'error'.
		if severityString == "critical" || severityString == "" {
			severityString = "error"
		}

		severity := types.AlertSeverity(severityString)

		// If the severity is invalid, log it and use the default value 'error'.
		if !types.SeverityIsValid(severity) {
			s.logger.WithField("severity", severity).Info("Invalid severity in Prometheus alert, using default value 'error'")
			severity = types.AlertError
		}

		// If the alert is resolved, set the severity to 'resolved'.
		if promAlert.Status == "resolved" {
			severity = types.AlertResolved
		}

		// Override missing or invalid auto resolve period with default value of 1 hour
		autoResolveSeconds, err := strconv.Atoi(autoResolve)
		if err != nil || autoResolveSeconds < 30 {
			autoResolveSeconds = 3600 // 1 hour
		}

		// Override missing or invalid notification delay period with default value of 0 seconds
		notificationDelaySeconds, err := strconv.Atoi(notificationDelay)
		if err != nil || notificationDelaySeconds < 0 || notificationDelaySeconds > autoResolveSeconds {
			notificationDelaySeconds = 0
		}

		// Override missing or invalid archiving delay period with default value of 6 hours
		archivingDelaySeconds, err := strconv.Atoi(archivingDelay)
		if err != nil || archivingDelaySeconds < 0 {
			archivingDelaySeconds = 6 * 3600
		}

		// If no :status: placeholder is found in the header or text, prepend it to the header
		if !strings.Contains(header, ":status:") && !strings.Contains(text, ":status:") {
			header = ":status: " + header
		}

		// If no correlation ID is specified, generate one based on a specific set of labels
		if correlationID == "" {
			correlationID = correlationIDFromLabels(promAlert.Labels)
		}

		// If no correlation ID is specified AND no labels were found to generate a correlation ID, generate one based on the group key and the alert start time
		if correlationID == "" {
			correlationID = fmt.Sprintf("%s-%s", internal.Hash(webhook.GroupKey), promAlert.StartsAt.Format(time.RFC3339Nano))
		}

		// Add some metadata to the alert, for debug purposes only
		metadata := map[string]any{
			"status":      promAlert.Status,
			"labels":      promAlert.Labels,
			"annotations": promAlert.Annotations,
			"startsAt":    promAlert.StartsAt,
			"endsAt":      promAlert.EndsAt,
			"groupKey":    webhook.GroupKey,
		}

		a := types.Alert{
			Timestamp:                 time.Now().UTC(),
			CorrelationID:             correlationID,
			Type:                      alertType,
			Header:                    header,
			Text:                      text,
			FallbackText:              fallbackText,
			Host:                      host,
			Author:                    author,
			Footer:                    footer,
			Link:                      link,
			IssueFollowUpEnabled:      issueFollowUpEnabled == True,
			AutoResolveSeconds:        autoResolveSeconds,
			AutoResolveAsInconclusive: autoResolveAsInconclusive == True,
			SlackChannelID:            channel,
			RouteKey:                  routeKey,
			RecipientKey:              recipientKey,
			Severity:                  severity,
			Username:                  username,
			Client:                    client,
			IconEmoji:                 icon,
			NotificationDelaySeconds:  notificationDelaySeconds,
			ArchivingDelaySeconds:     archivingDelaySeconds,
			Metadata:                  metadata,
		}

		if ignoreIfTextContains != "" {
			a.IgnoreIfTextContains = []string{ignoreIfTextContains}
		}

		alerts = append(alerts, &a)
	}

	return alerts
}

func correlationIDFromLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}

	values := []string{}

	namespace, ok := labels["namespace"]
	if ok {
		values = append(values, "namespace::"+namespace)
	}

	if v, ok := labels["alertname"]; ok {
		values = append(values, "alertname::"+v)
	}

	if v, ok := labels["job"]; ok {
		values = append(values, "job::"+v)
	}

	if v, ok := labels["service"]; ok {
		values = append(values, "service::"+v)
	}

	if v, ok := labels["destination_service_name"]; ok {
		values = append(values, "destination_service_name::"+v)
	}

	if namespace == "monitoring" {
		if v, ok := labels["instance"]; ok {
			values = append(values, "instance::"+v)
		}
	}

	if len(values) == 0 {
		return ""
	}

	return internal.Hash(values...)
}

func find(map1, map2 map[string]string, keys ...string) string {
	for _, key := range keys {
		if map1 != nil {
			if val, ok := map1[key]; ok {
				return strings.TrimSpace(val)
			}
		}

		if map2 != nil {
			if val, ok := map2[key]; ok {
				return strings.TrimSpace(val)
			}
		}
	}

	return ""
}

func valueOrDefault(value, defaultValue string) string {
	if value != "" {
		return value
	}
	return defaultValue
}

func createLowerCaseKeys(m map[string]string) {
	if m == nil {
		return
	}

	for key, value := range m {
		lowerKey := strings.ToLower(key)

		if lowerKey != key {
			m[lowerKey] = value
		}
	}
}
