package models //nolint:testpackage // Internal test to access unexported fields

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewAlertFromQueueItem(t *testing.T) {
	t.Parallel()

	t.Run("returns error for empty body", func(t *testing.T) {
		t.Parallel()

		queueItem := &types.FifoQueueItem{
			Body: "",
		}

		alert, err := NewAlertFromQueueItem(queueItem)

		assert.Nil(t, alert)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "alert body is empty")
	})

	t.Run("returns error for invalid JSON", func(t *testing.T) {
		t.Parallel()

		queueItem := &types.FifoQueueItem{
			Body: "invalid json",
		}

		alert, err := NewAlertFromQueueItem(queueItem)

		assert.Nil(t, alert)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to unmarshal message body")
	})

	t.Run("reads the handoff channel of the queue body", func(t *testing.T) {
		t.Parallel()

		body := AlertQueueBody{
			Alert:            types.Alert{SlackChannelID: "D12345", RouteKey: "team-a", Handoff: &types.Handoff{ButtonText: "Escalate"}},
			HandoffChannelID: "C12345",
			RouteChannelID:   "C67890",
		}

		jsonBody, err := json.Marshal(&body)
		require.NoError(t, err)

		msg, err := NewAlertFromQueueItem(&types.FifoQueueItem{Body: string(jsonBody)})
		require.NoError(t, err)

		alert, ok := msg.(*Alert)
		require.True(t, ok)
		assert.Equal(t, "D12345", alert.SlackChannelID)
		assert.Equal(t, "C12345", alert.HandoffChannelID)
		assert.Equal(t, "C67890", alert.RouteChannelID)
		require.NotNil(t, alert.Handoff)
		assert.Equal(t, "Escalate", alert.Handoff.ButtonText)
	})

	t.Run("plain alert body has no handoff channel", func(t *testing.T) {
		t.Parallel()

		msg, err := NewAlertFromQueueItem(&types.FifoQueueItem{Body: `{"slackChannelId":"C12345"}`})
		require.NoError(t, err)

		alert, ok := msg.(*Alert)
		require.True(t, ok)
		assert.Empty(t, alert.HandoffChannelID)
		assert.Empty(t, alert.RouteChannelID)
	})

	t.Run("creates alert from valid JSON", func(t *testing.T) {
		t.Parallel()

		alertData := types.Alert{
			SlackChannelID: "C12345",
			Client:         "prometheus",
			CorrelationID:  "corr-123",
			Severity:       types.AlertError,
			Header:         "Test Alert",
			Text:           "Alert text",
			Timestamp:      time.Now().UTC(),
		}

		jsonBody, err := json.Marshal(alertData)
		require.NoError(t, err)

		ackCalled := false
		nackCalled := false

		queueItem := &types.FifoQueueItem{
			Body: string(jsonBody),
			Ack:  func() { ackCalled = true },
			Nack: func() { nackCalled = true },
		}

		result, err := NewAlertFromQueueItem(queueItem)

		require.NoError(t, err)
		require.NotNil(t, result)

		alert, ok := result.(*Alert)
		require.True(t, ok)

		assert.Equal(t, "C12345", alert.SlackChannelID)
		assert.Equal(t, "corr-123", alert.CorrelationID)
		assert.Equal(t, types.AlertError, alert.Severity)
		assert.Equal(t, "Test Alert", alert.Header)
		assert.Equal(t, "prometheus", alert.Client)

		// The client reaches the issue's last alert unchanged, also after the issue JSON round trip.
		issue := NewIssue(alert, &mockLogger{})
		body, err := json.Marshal(issue)
		require.NoError(t, err)

		var stored Issue
		require.NoError(t, json.Unmarshal(body, &stored))
		require.NotNil(t, stored.LastAlert)
		assert.Equal(t, "prometheus", stored.LastAlert.Client)

		// Verify ack function is set
		alert.Ack()
		assert.True(t, ackCalled)
		assert.False(t, nackCalled)
	})
}

func TestAlert_Ack(t *testing.T) {
	t.Parallel()

	t.Run("calls ack function when set", func(t *testing.T) {
		t.Parallel()

		ackCalled := false
		alert := &Alert{
			ack: func() { ackCalled = true },
		}

		alert.Ack()

		assert.True(t, ackCalled)
		assert.Nil(t, alert.ack)
		assert.Nil(t, alert.nack)
	})

	t.Run("clears both ack and nack", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			ack:  func() {},
			nack: func() {},
		}

		alert.Ack()

		assert.Nil(t, alert.ack)
		assert.Nil(t, alert.nack)
	})

	t.Run("does nothing when ack is nil", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{}

		// Should not panic
		alert.Ack()

		assert.Nil(t, alert.ack)
		assert.Nil(t, alert.nack)
	})

	t.Run("subsequent calls have no effect", func(t *testing.T) {
		t.Parallel()

		callCount := 0
		alert := &Alert{
			ack: func() { callCount++ },
		}

		alert.Ack()
		alert.Ack()
		alert.Ack()

		assert.Equal(t, 1, callCount)
	})
}

func TestAlert_Nack(t *testing.T) {
	t.Parallel()

	t.Run("calls nack function when set", func(t *testing.T) {
		t.Parallel()

		nackCalled := false
		alert := &Alert{
			nack: func() { nackCalled = true },
		}

		alert.Nack()

		assert.True(t, nackCalled)
		assert.Nil(t, alert.ack)
		assert.Nil(t, alert.nack)
	})

	t.Run("clears both ack and nack", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			ack:  func() {},
			nack: func() {},
		}

		alert.Nack()

		assert.Nil(t, alert.ack)
		assert.Nil(t, alert.nack)
	})

	t.Run("does nothing when nack is nil", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{}

		// Should not panic
		alert.Nack()

		assert.Nil(t, alert.ack)
		assert.Nil(t, alert.nack)
	})

	t.Run("subsequent calls have no effect", func(t *testing.T) {
		t.Parallel()

		callCount := 0
		alert := &Alert{
			nack: func() { callCount++ },
		}

		alert.Nack()
		alert.Nack()
		alert.Nack()

		assert.Equal(t, 1, callCount)
	})
}

func TestAlert_SetDefaultCorrelationID(t *testing.T) {
	t.Parallel()

	newAlert := func(correlationID, channelID string) *Alert {
		return &Alert{
			Alert: types.Alert{
				CorrelationID:  correlationID,
				SlackChannelID: channelID,
				Header:         "Test Header",
				Author:         "test-author",
				Host:           "test-host",
				Text:           "Test text",
			},
		}
	}

	t.Run("nil alert does not panic", func(t *testing.T) {
		t.Parallel()

		var alert *Alert

		alert.SetDefaultCorrelationID()
	})

	t.Run("sets hash of header, author, host, text and channel when empty", func(t *testing.T) {
		t.Parallel()

		alert := newAlert("", "C12345")

		alert.SetDefaultCorrelationID()

		assert.Equal(t, internal.Hash("Test Header", "test-author", "test-host", "Test text", "C12345"), alert.CorrelationID)
	})

	t.Run("default depends on channel", func(t *testing.T) {
		t.Parallel()

		a1 := newAlert("", "C1")
		a2 := newAlert("", "C2")

		a1.SetDefaultCorrelationID()
		a2.SetDefaultCorrelationID()

		assert.NotEqual(t, a1.CorrelationID, a2.CorrelationID)
	})

	t.Run("preserves existing correlation ID", func(t *testing.T) {
		t.Parallel()

		alert := newAlert("existing-corr-id", "C12345")

		alert.SetDefaultCorrelationID()

		assert.Equal(t, "existing-corr-id", alert.CorrelationID)
	})
}

func TestAlert_SetDefaultValues(t *testing.T) {
	t.Parallel()

	defaultSettings := &config.ManagerSettings{
		DefaultAlertSeverity:              types.AlertWarning,
		DefaultPostUsername:               "default-bot",
		DefaultPostIconEmoji:              ":robot:",
		DefaultIssueArchivingDelaySeconds: 600,
	}

	t.Run("does nothing for nil alert", func(t *testing.T) {
		t.Parallel()

		var alert *Alert

		// Should not panic
		alert.SetDefaultValues(defaultSettings)
	})

	t.Run("sets default CorrelationID when empty", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				SlackChannelID: "C12345",
				Header:         "Test Header",
				Author:         "test-author",
				Host:           "test-host",
				Text:           "Test text",
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.NotEmpty(t, alert.CorrelationID)
	})

	t.Run("preserves existing CorrelationID", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				CorrelationID: "existing-corr-id",
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, "existing-corr-id", alert.CorrelationID)
	})

	t.Run("sets default Severity when empty", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				CorrelationID: "corr-123",
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, types.AlertWarning, alert.Severity)
	})

	t.Run("preserves existing Severity", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				CorrelationID: "corr-123",
				Severity:      types.AlertPanic,
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, types.AlertPanic, alert.Severity)
	})

	t.Run("sets default Username when empty", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				CorrelationID: "corr-123",
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, "default-bot", alert.Username)
	})

	t.Run("sets unknown client before defaulting Username", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{Alert: types.Alert{CorrelationID: "corr-123"}}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, types.UnknownClient, alert.Client, "the default post username must not become the client")
		assert.Equal(t, types.UnknownClient, alert.EffectiveClient())
		assert.Equal(t, "default-bot", alert.Username)
	})

	t.Run("preserves client when defaulting Username", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{Alert: types.Alert{CorrelationID: "corr-123", Client: "prometheus"}}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, "prometheus", alert.Client)
		assert.Equal(t, "default-bot", alert.Username)
	})

	t.Run("leaves client empty when Username is set", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{Alert: types.Alert{CorrelationID: "corr-123", Username: "custom-bot"}}

		alert.SetDefaultValues(defaultSettings)

		assert.Empty(t, alert.Client, "the username is the effective client")
		assert.Equal(t, "custom-bot", alert.EffectiveClient())
	})

	t.Run("preserves existing Username", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				CorrelationID: "corr-123",
				Username:      "custom-bot",
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, "custom-bot", alert.Username)
	})

	t.Run("sets default IconEmoji when empty", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				CorrelationID: "corr-123",
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, ":robot:", alert.IconEmoji)
	})

	t.Run("preserves existing IconEmoji", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				CorrelationID: "corr-123",
				IconEmoji:     ":fire:",
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, ":fire:", alert.IconEmoji)
	})

	t.Run("sets default ArchivingDelaySeconds when zero", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				CorrelationID:         "corr-123",
				ArchivingDelaySeconds: 0,
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, 600, alert.ArchivingDelaySeconds)
	})

	t.Run("sets default ArchivingDelaySeconds when negative", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				CorrelationID:         "corr-123",
				ArchivingDelaySeconds: -100,
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, 600, alert.ArchivingDelaySeconds)
	})

	t.Run("preserves positive ArchivingDelaySeconds", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				CorrelationID:         "corr-123",
				ArchivingDelaySeconds: 1200,
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, 1200, alert.ArchivingDelaySeconds)
	})

	t.Run("sets default webhook AccessLevel when empty", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				CorrelationID: "corr-123",
				Webhooks: []*types.Webhook{
					{ID: "hook-1", AccessLevel: ""},
					{ID: "hook-2", AccessLevel: ""},
				},
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, types.WebhookAccessLevelGlobalAdmins, alert.Webhooks[0].AccessLevel)
		assert.Equal(t, types.WebhookAccessLevelGlobalAdmins, alert.Webhooks[1].AccessLevel)
	})

	t.Run("preserves existing webhook AccessLevel", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				CorrelationID: "corr-123",
				Webhooks: []*types.Webhook{
					{ID: "hook-1", AccessLevel: types.WebhookAccessLevelChannelMembers},
				},
			},
		}

		alert.SetDefaultValues(defaultSettings)

		assert.Equal(t, types.WebhookAccessLevelChannelMembers, alert.Webhooks[0].AccessLevel)
	})
}

func TestAlert_LogFields(t *testing.T) {
	t.Parallel()

	t.Run("returns nil for nil alert", func(t *testing.T) {
		t.Parallel()

		var alert *Alert

		fields := alert.LogFields()

		assert.Nil(t, fields)
	})

	t.Run("returns fields for valid alert", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{
			Alert: types.Alert{
				SlackChannelID: "C12345",
				CorrelationID:  "corr-123",
			},
			SlackChannelName: "test-channel",
		}

		fields := alert.LogFields()

		require.NotNil(t, fields)
		assert.Equal(t, "C12345", fields["channel_id"])
		assert.Equal(t, "test-channel", fields["channel_name"])
		assert.Equal(t, "corr-123", fields["correlation_id"])
	})
}

func TestAlert_ApplyLegacyFields(t *testing.T) {
	t.Parallel()

	t.Run("does nothing for nil alert", func(t *testing.T) {
		t.Parallel()

		var alert *Alert

		// Should not panic
		alert.ApplyLegacyFields()
	})

	t.Run("uses deletion delay when archiving delay is not set", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{Alert: types.Alert{DeletionDelaySeconds: 3600}} //nolint:staticcheck // legacy compatibility
		alert.ApplyLegacyFields()
		assert.Equal(t, 3600, alert.ArchivingDelaySeconds)
	})

	t.Run("keeps archiving delay when set", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{Alert: types.Alert{ArchivingDelaySeconds: 120, DeletionDelaySeconds: 3600}} //nolint:staticcheck // legacy compatibility
		alert.ApplyLegacyFields()
		assert.Equal(t, 120, alert.ArchivingDelaySeconds)
	})

	t.Run("leaves archiving delay unset when deletion delay is not set", func(t *testing.T) {
		t.Parallel()

		alert := &Alert{Alert: types.Alert{}}
		alert.ApplyLegacyFields()
		assert.Equal(t, 0, alert.ArchivingDelaySeconds)
	})
}
