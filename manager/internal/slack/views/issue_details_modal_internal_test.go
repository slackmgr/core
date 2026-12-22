package views

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/slack-go/slack"
	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	cfg := config.NewDefaultManagerConfig()
	cfg.SlackClient.AppToken = "xapp-test"
	cfg.SlackClient.BotToken = "xoxb-test"
	cfg.EncryptionKey = "abcdefghijklmnopqrstuvwxyz123456"
	if err := cfg.Validate(); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// ---- formatDuration ----

func TestFormatDuration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		d        time.Duration
		expected string
	}{
		{"72 hours → 3 days", 72 * time.Hour, "3 days"},
		{"just over 48 hours → 2 days", 49 * time.Hour, "2 days"},
		{"2 hours", 2 * time.Hour, "2 hours"},
		// 90 minutes is > 1h so it hits the "> time.Hour" branch: int(1.5) = 1 → "1 hours"
		{"90 minutes → 1 hours (not exact-hour branch)", 90 * time.Minute, "1 hours"},
		{"exactly 1 hour", time.Hour, "1 hour"},
		{"30 minutes", 30 * time.Minute, "30 minutes"},
		{"exactly 1 minute", time.Minute, "1 minute"},
		{"45 seconds", 45 * time.Second, "45 seconds"},
		{"zero → 0 seconds", 0, "0 seconds"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, formatDuration(tt.d))
		})
	}
}

// ---- formatTimestamp ----

func TestFormatTimestamp(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		offset time.Duration // relative to time.Now()
		want   string        // expected substring in the result
	}{
		{"72 hours ago → days", -72 * time.Hour, "days ago"},
		{"2 hours ago → hours", -2 * time.Hour, "hours ago"},
		{"5 minutes ago → minutes", -5 * time.Minute, "minutes ago"},
		{"30 seconds ago → seconds", -30 * time.Second, "seconds ago"},
		{"just now (0s offset)", 0, "just now"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ts := time.Now().Add(tt.offset)
			result := formatTimestamp(ts)
			assert.Contains(t, result, tt.want,
				"formatTimestamp(%v): expected %q in %q", tt.offset, tt.want, result)
		})
	}
}

func TestFormatTimestamp_FormatsInConfiguredTimezone(t *testing.T) {
	// Not parallel: verifies the global location set by TestMain (UTC).

	// A fixed time in UTC: 2024-06-15 12:00:00
	ts := time.Date(2024, 6, 15, 12, 0, 0, 0, time.UTC)

	// TestMain sets Location to UTC, so the timestamp should appear in UTC.
	result := formatTimestamp(ts)
	assert.True(t, strings.HasPrefix(result, "2024-06-15T12:00:00"),
		"UTC result should start with the UTC-formatted timestamp, got %q", result)
}

// ---- IssueDetailsAssets ----

// newMinimalIssue returns the smallest valid *models.Issue that IssueDetailsAssets
// can render without error.
func newMinimalIssue() *models.Issue {
	now := time.Now()
	return &models.Issue{
		ID:                "issue-id",
		CorrelationID:     "corr-id",
		LastAlert:         &models.Alert{Alert: types.Alert{SlackChannelID: "C123", Severity: types.AlertError}},
		Created:           now,
		LastAlertReceived: now,
		AlertCount:        1,
		ArchiveTime:       now.Add(time.Hour),
	}
}

func TestIssueDetailsAssets_NoError(t *testing.T) {
	t.Parallel()

	blocks, err := IssueDetailsAssets(newMinimalIssue())

	require.NoError(t, err)
	assert.NotEmpty(t, blocks.BlockSet)
}

func TestIssueDetailsAssets_MoveReason(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		isMoved     bool
		moveReason  models.MoveIssueReason
		movedByUser string
		wantJSON    string
	}{
		{
			name:     "not moved → dash",
			isMoved:  false,
			wantJSON: "*Reason*: `-`",
		},
		{
			name:       "escalation rule",
			isMoved:    true,
			moveReason: models.MoveIssueReasonEscalation,
			wantJSON:   "Escalation",
		},
		{
			name:        "user command includes username",
			isMoved:     true,
			moveReason:  models.MoveIssueReasonUserCommand,
			movedByUser: "alice",
			wantJSON:    "User command (alice)",
		},
		{
			name:        "handoff includes username",
			isMoved:     true,
			moveReason:  models.MoveIssueReasonHandoff,
			movedByUser: "bob",
			wantJSON:    "Handoff from direct message (bob)",
		},
		{
			name:       "unknown reason → raw value",
			isMoved:    true,
			moveReason: models.MoveIssueReason("CUSTOM"),
			wantJSON:   "CUSTOM",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			issue := newMinimalIssue()
			issue.IsMoved = tt.isMoved
			issue.MoveReason = tt.moveReason
			issue.MovedByUser = tt.movedByUser

			blocks, err := IssueDetailsAssets(issue)
			require.NoError(t, err)

			data, marshalErr := json.Marshal(blocks)
			require.NoError(t, marshalErr)
			assert.Contains(t, string(data), tt.wantJSON)
		})
	}
}

func TestIssueDetailsAssets_RouteKey(t *testing.T) {
	t.Parallel()

	t.Run("empty route key rendered as dash", func(t *testing.T) {
		t.Parallel()
		issue := newMinimalIssue()
		issue.LastAlert.RouteKey = ""

		blocks, err := IssueDetailsAssets(issue)
		require.NoError(t, err)

		data, marshalErr := json.Marshal(blocks)
		require.NoError(t, marshalErr)
		assert.Contains(t, string(data), "*Route key*: `-`")
	})

	t.Run("non-empty route key preserved", func(t *testing.T) {
		t.Parallel()
		issue := newMinimalIssue()
		issue.LastAlert.RouteKey = "team-alpha"

		blocks, err := IssueDetailsAssets(issue)
		require.NoError(t, err)

		data, marshalErr := json.Marshal(blocks)
		require.NoError(t, marshalErr)
		assert.Contains(t, string(data), "team-alpha")
	})
}

func TestIssueDetailsAssets_AutoResolve(t *testing.T) {
	t.Parallel()

	t.Run("follow-up disabled → auto resolve is false", func(t *testing.T) {
		t.Parallel()
		issue := newMinimalIssue()
		issue.LastAlert.IssueFollowUpEnabled = false

		blocks, err := IssueDetailsAssets(issue)
		require.NoError(t, err)

		data, marshalErr := json.Marshal(blocks)
		require.NoError(t, marshalErr)
		assert.Contains(t, string(data), "*Auto resolve*: `false`")
	})

	t.Run("follow-up enabled → auto resolve includes duration", func(t *testing.T) {
		t.Parallel()
		issue := newMinimalIssue()
		issue.LastAlert.IssueFollowUpEnabled = true
		issue.AutoResolvePeriod = 2 * time.Hour

		blocks, err := IssueDetailsAssets(issue)
		require.NoError(t, err)

		data, marshalErr := json.Marshal(blocks)
		require.NoError(t, marshalErr)
		assert.Contains(t, string(data), "2 hours after last alert")
	})
}

func TestIssueDetailsAssets_FreeFormValues(t *testing.T) {
	t.Parallel()

	sectionText := func(t *testing.T, issue *models.Issue, index int) string {
		t.Helper()

		blocks, err := IssueDetailsAssets(issue)
		require.NoError(t, err)

		section, ok := blocks.BlockSet[index].(*slack.SectionBlock)
		require.True(t, ok)

		return section.Text.Text
	}

	tests := map[string]string{
		`C:\path`:        `C:\path`,
		"a\nb\tc":        "a\nb\tc",
		`"quoted" it's`:  `"quoted" it's`,
		"<!channel> & b": "&lt;!channel&gt; &amp; b",
	}

	for in, want := range tests {
		issue := newMinimalIssue()
		issue.CorrelationID = in
		issue.LastAlert.RouteKey = in
		issue.IsMoved = true
		issue.MoveReason = models.MoveIssueReasonUserCommand
		issue.MovedByUser = in

		assert.Equal(t, "*Correlation ID*: `"+want+"`", sectionText(t, issue, 0))
		assert.Contains(t, sectionText(t, issue, 6), "*Route key*: `"+want+"`")
		assert.Contains(t, sectionText(t, issue, 8), "User command ("+want+")")
	}

	for _, char := range []string{"&", "<", "a", "ø"} {
		issue := newMinimalIssue()
		issue.LastAlert.RouteKey = strings.Repeat(char, 3000)

		text := sectionText(t, issue, 6)
		assert.LessOrEqual(t, utf8.RuneCountInString(text), 3000)
		assert.True(t, strings.HasSuffix(text, "...`"))
	}

	issue := newMinimalIssue()
	issue.LastAlert.RouteKey = strings.Repeat("a", maxIssueDetailsTextLength)
	assert.Contains(t, sectionText(t, issue, 6), issue.LastAlert.RouteKey+"`", "a value at the limit is not truncated")
}
