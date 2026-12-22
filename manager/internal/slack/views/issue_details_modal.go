package views

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/slack-go/slack"
	"github.com/slackmgr/core/config"
	"github.com/slackmgr/core/internal/models"
)

// maxIssueDetailsTextLength is the maximum length of a free-form value (after escaping) in the issue details. It leaves
// room for the other lines of the same section, within Slack's limit of 3000 characters.
const maxIssueDetailsTextLength = 2500

//go:embed issue_details_modal_assets/*
var issueDetailsAssets embed.FS

type issueDetailsArgs struct {
	CorrelationID             template.HTML
	DatabaseID                string
	SlackPostID               string
	Created                   string
	LastUpdated               string
	AlertCount                int
	Status                    string
	AutoResolve               string
	AutoResolveAsInconclusive string
	Resolved                  string
	Archived                  string
	ArchiveDelay              string
	ArchiveTime               string
	CurrentChannel            string
	OriginalChannel           string
	Escalated                 string
	IsMoved                   string
	MoveReason                template.HTML
	RouteKey                  template.HTML
}

func IssueDetailsAssets(issue *models.Issue) (slack.Blocks, error) {
	autoResolve := strconv.FormatBool(issue.FollowUpEnabled())

	if issue.FollowUpEnabled() {
		autoResolve += fmt.Sprintf(" (%s after last alert)", formatDuration(issue.AutoResolvePeriod))
	}

	resolved := "false"

	if issue.IsResolved() {
		resolved = fmt.Sprintf("true (%s)", formatTimestamp(issue.ResolveTime))
	}

	a := issueDetailsArgs{
		CorrelationID:             issueDetailsText(issue.CorrelationID),
		DatabaseID:                issue.ID,
		SlackPostID:               issue.SlackPostID,
		Created:                   formatTimestamp(issue.Created),
		LastUpdated:               formatTimestamp(issue.LastAlertReceived),
		AlertCount:                issue.AlertCount,
		Status:                    string(issue.LastAlert.Severity),
		AutoResolve:               autoResolve,
		AutoResolveAsInconclusive: strconv.FormatBool(issue.LastAlert.AutoResolveAsInconclusive),
		Resolved:                  resolved,
		Archived:                  strconv.FormatBool(issue.Archived),
		ArchiveDelay:              formatDuration(issue.ArchiveDelay),
		ArchiveTime:               issue.ArchiveTime.Format(time.RFC3339),
		CurrentChannel:            issue.LastAlert.SlackChannelID,
		OriginalChannel:           issue.LastAlert.OriginalSlackChannelID,
		Escalated:                 strconv.FormatBool(issue.IsEscalated),
		IsMoved:                   strconv.FormatBool(issue.IsMoved),
		MoveReason:                "-",
		RouteKey:                  issueDetailsText(issue.LastAlert.RouteKey),
	}

	if issue.IsMoved {
		switch issue.MoveReason {
		case models.MoveIssueReasonEscalation:
			a.MoveReason = "Escalation"
		case models.MoveIssueReasonUserCommand:
			a.MoveReason = issueDetailsText(fmt.Sprintf("User command (%s)", issue.MovedByUser))
		case models.MoveIssueReasonHandoff:
			a.MoveReason = issueDetailsText(fmt.Sprintf("Handoff from direct message (%s)", issue.MovedByUser))
		default:
			a.MoveReason = issueDetailsText(string(issue.MoveReason))
		}
	}

	if a.RouteKey == "" {
		a.RouteKey = "-"
	}

	tpl, err := renderTemplate(issueDetailsAssets, "issue_details_modal_assets/issue_details.json", a)
	if err != nil {
		return slack.Blocks{}, err
	}

	view := slack.Msg{}

	str, err := io.ReadAll(&tpl)
	if err != nil {
		return slack.Blocks{}, err
	}

	if err := json.Unmarshal(str, &view); err != nil {
		return slack.Blocks{}, err
	}

	return view.Blocks, nil
}

// issueDetailsText escapes a free-form value for the JSON template of the issue details, and truncates it to
// maxIssueDetailsTextLength. The template engine escapes for HTML only, which leaves backslashes and line breaks that
// make the JSON invalid. Only &, < and > are escaped for Slack, which does not decode other HTML entities.
func issueDetailsText(s string) template.HTML {
	const ellipsis = "..."

	var (
		b      strings.Builder
		length int
		cutAt  int // Byte length of the longest prefix that has room for the ellipsis
	)

	for _, r := range s {
		escaped := string(r)

		switch r {
		case '&':
			escaped = "&amp;"
		case '<':
			escaped = "&lt;"
		case '>':
			escaped = "&gt;"
		}

		length += utf8.RuneCountInString(escaped)

		if length > maxIssueDetailsTextLength {
			return jsonStringContent(b.String()[:cutAt] + ellipsis)
		}

		b.WriteString(escaped)

		if length <= maxIssueDetailsTextLength-len(ellipsis) {
			cutAt = b.Len()
		}
	}

	return jsonStringContent(b.String())
}

// jsonStringContent returns s encoded as a JSON string, without the surrounding quotes.
func jsonStringContent(s string) template.HTML {
	encoded, err := json.Marshal(s)
	if err != nil {
		return "" // Cannot happen for a string
	}

	return template.HTML(encoded[1 : len(encoded)-1]) // #nosec G203 -- escaped for Slack and JSON, never rendered as HTML
}

func formatTimestamp(t time.Time) string {
	s := t.In(config.Location()).Format("2006-01-02T15:04:05")

	diff := time.Since(t)

	switch {
	case diff > 48*time.Hour:
		s += fmt.Sprintf(" (%d days ago)", int(diff.Hours())/24)
	case diff > time.Hour:
		s += fmt.Sprintf(" (%d hours ago)", int(diff.Hours()))
	case diff > time.Minute:
		s += fmt.Sprintf(" (%d minutes ago)", int(diff.Minutes()))
	case diff > 5*time.Second:
		s += fmt.Sprintf(" (%d seconds ago)", int(diff.Seconds()))
	default:
		s += " (just now)"
	}

	return s
}

func formatDuration(d time.Duration) string {
	switch {
	case d > 48*time.Hour:
		return fmt.Sprintf("%d days", int(d.Hours())/24)
	case d > time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	case d == time.Hour:
		return "1 hour"
	case d > time.Minute:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	case d == time.Minute:
		return "1 minute"
	}

	return fmt.Sprintf("%d seconds", int(d.Seconds()))
}
