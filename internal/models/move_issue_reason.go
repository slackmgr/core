package models

// MoveIssueReason represents the reason for moving an issue between Slack channels.
type MoveIssueReason string

const (
	// MoveIssueReasonEscalation indicates the issue was moved due to escalation rules.
	MoveIssueReasonEscalation = MoveIssueReason("ESCALATION")

	// MoveIssueReasonUserCommand indicates the issue was moved manually by a Slack user.
	MoveIssueReasonUserCommand = MoveIssueReason("USER_COMMAND")

	// MoveIssueReasonHandoff indicates the issue was handed off from a direct message to the channel of its route
	// key, by the recipient (see [types.Handoff]). Handed off issues cannot be moved again.
	MoveIssueReasonHandoff = MoveIssueReason("HANDOFF")
)
