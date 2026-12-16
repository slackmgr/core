package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/slackmgr/types"
)

// commandNowFunc returns the current time. It can be overridden in tests for deterministic behavior.
var commandNowFunc = time.Now //nolint:gochecknoglobals // Required for testing time-dependent code

// CommandAction represents the type of action a user has initiated within Slack.
type CommandAction string

const (
	CommandActionTerminateIssue         = CommandAction("terminate_issue")
	CommandActionResolveIssue           = CommandAction("resolve_issue")
	CommandActionUnresolveIssue         = CommandAction("unresolve_issue")
	CommandActionInvestigateIssue       = CommandAction("investigate_issue")
	CommandActionUninvestigateIssue     = CommandAction("uninvestigate_issue")
	CommandActionMuteIssue              = CommandAction("mute_issue")
	CommandActionUnmuteIssue            = CommandAction("unmute_issue")
	CommandActionMoveIssue              = CommandAction("move_issue")
	CommandActionCreateIssue            = CommandAction("create_issue")
	CommandActionShowIssueOptionButtons = CommandAction("show_issue_option_buttons")
	CommandActionHideIssueOptionButtons = CommandAction("hide_issue_option_buttons")
	CommandActionWebhook                = CommandAction("webhook")

	// CommandActionWebhookResult is an internal command, sent by the manager itself when the result of a webhook
	// is known. It is never triggered directly by a user.
	CommandActionWebhookResult = CommandAction("webhook_result")

	// CommandActionRemoveArchivedButtons is an internal command, sent by the manager itself when an issue whose
	// Slack post shows webhook buttons is archived. It removes the buttons, which no longer work, from the post.
	// It is never triggered directly by a user.
	CommandActionRemoveArchivedButtons = CommandAction("remove_archived_buttons")
)

// MoveIssueParamHandoff is the parameter of a move issue command ([CommandActionMoveIssue]) that hands the issue off
// from its direct message to the channel of its route key (see [types.Handoff]). Its value is true. The target channel
// is taken from the issue when the command is executed, not from the command.
const MoveIssueParamHandoff = "handoff"

// Command represents a user-initiated action within Slack that the system needs to process.
type Command struct {
	Timestamp               time.Time             `json:"timestamp"`
	SlackChannelID          string                `json:"slackChannelId,omitempty"`
	SlackPostID             string                `json:"ts,omitempty"`
	Reaction                string                `json:"reaction,omitempty"`
	UserID                  string                `json:"userId,omitempty"`
	UserRealName            string                `json:"userRealName,omitempty"`
	Action                  CommandAction         `json:"action,omitempty"`
	Parameters              map[string]any        `json:"parameters,omitempty"`
	WebhookParameters       *WebhookCommandParams `json:"webhookParameters,omitempty"`
	WebhookResult           *WebhookResultParams  `json:"webhookResult,omitempty"`
	IncludeArchivedIssues   bool                  `json:"includeArchivedIssues"`
	ExecuteWhenNoIssueFound bool                  `json:"executeWhenNoIssueFound"`

	// Attempt is the attempt number of an internal command that is sent again after a retryable failure, starting at 1.
	// Zero for commands that are never retried.
	Attempt int `json:"attempt,omitempty"`

	ack  func()
	nack func()
}

// WebhookCommandParams holds parameters specific to webhook commands.
type WebhookCommandParams struct {
	WebhookID      string              `json:"webhookId"`
	PlainTextInput map[string]string   `json:"plainTextInput,omitempty"`
	CheckboxInput  map[string][]string `json:"checkboxInput,omitempty"`

	// ViewID is the ID of the Slack modal used to confirm the webhook, if any.
	// The modal is kept open after submission and updated with the webhook outcome.
	// Empty when the webhook was triggered without a confirmation dialog.
	ViewID string `json:"viewId,omitempty"`
}

// WebhookResultParams holds parameters specific to webhook result commands. See [CommandActionWebhookResult].
type WebhookResultParams struct {
	// WebhookID is the ID of the webhook that was triggered.
	WebhookID string `json:"webhookId"`

	// Status is the webhook result, i.e. [WebhookOutcomeDelivered] or [WebhookOutcomeFailed].
	Status WebhookOutcomeStatus `json:"status"`

	// Clicked is the time of the click, i.e. the timestamp of the webhook command. Together with WebhookID,
	// it identifies the click.
	Clicked time.Time `json:"clicked"`

	// Completed is the time when the result was known.
	Completed time.Time `json:"completed"`

	// AfterClick is the post-click state returned by the receiving system (see types.WebhookResult), if any.
	// It overrides the webhook's own after-click settings for this click. Only set when Status is
	// [WebhookOutcomeDelivered].
	AfterClick *types.WebhookAfterClick `json:"afterClick,omitempty"`
}

// NewCommandFromQueueItem creates a Command instance from a FIFO queue item.
// It unmarshals the JSON body of the queue item into a Command struct.
func NewCommandFromQueueItem(queueItem *types.FifoQueueItem) (InFlightMessage, error) {
	if len(queueItem.Body) == 0 {
		return nil, errors.New("command body is empty")
	}

	var cmd Command

	if err := json.Unmarshal([]byte(queueItem.Body), &cmd); err != nil {
		return nil, fmt.Errorf("failed to unmarshal message body: %w", err)
	}

	cmd.ack = queueItem.Ack
	cmd.nack = queueItem.Nack

	return &cmd, nil
}

// NewCommand creates a new Command instance with the provided parameters.
func NewCommand(slackChannelID, ts, reaction, userID, userRealName string, action CommandAction, parameters map[string]any) *Command {
	return &Command{
		Timestamp:      commandNowFunc().UTC(),
		SlackChannelID: slackChannelID,
		SlackPostID:    ts,
		Reaction:       reaction,
		UserID:         userID,
		UserRealName:   userRealName,
		Action:         action,
		Parameters:     parameters,
	}
}

// NewWebhookResultCommand creates a [CommandActionWebhookResult] command for the given webhook command, which
// reports the webhook result back to the channel manager. The user and Slack post are copied from webhookCmd.
func NewWebhookResultCommand(webhookCmd *Command, status WebhookOutcomeStatus) *Command {
	cmd := NewCommand(webhookCmd.SlackChannelID, webhookCmd.SlackPostID, "", webhookCmd.UserID, webhookCmd.UserRealName, CommandActionWebhookResult, nil)
	cmd.WebhookResult = &WebhookResultParams{
		Status:    status,
		Clicked:   webhookCmd.Timestamp,
		Completed: cmd.Timestamp,
	}

	if webhookCmd.WebhookParameters != nil {
		cmd.WebhookResult.WebhookID = webhookCmd.WebhookParameters.WebhookID
	}

	return cmd
}

// NewRemoveArchivedButtonsCommand returns a [CommandActionRemoveArchivedButtons] command for the Slack post of the
// given (archived) issue, with the given attempt number (1 for the first attempt).
func NewRemoveArchivedButtonsCommand(issue *Issue, attempt int) *Command {
	cmd := NewCommand(issue.LastAlert.SlackChannelID, issue.SlackPostID, "", "", "", CommandActionRemoveArchivedButtons, nil)
	cmd.IncludeArchivedIssues = true
	cmd.Attempt = attempt

	return cmd
}

// IsInternal returns true if the command is sent by the manager itself, rather than triggered by a user.
func (c *Command) IsInternal() bool {
	return c.Action == CommandActionWebhookResult || c.Action == CommandActionRemoveArchivedButtons
}

// Ack acknowledges the command message, indicating successful processing.
// Any subsequent calls to Ack or Nack will have no effect.
func (c *Command) Ack() {
	if c.ack != nil {
		c.ack()
	}

	c.ack = nil
	c.nack = nil
}

// Nack negatively acknowledges the command message, indicating processing failure and requesting re-delivery.
// Any subsequent calls to Ack or Nack will have no effect.
func (c *Command) Nack() {
	if c.nack != nil {
		c.nack()
	}

	c.ack = nil
	c.nack = nil
}

// DedupID generates a deduplication ID for the command based on its key attributes. The Slack post ID is included,
// since the manager may send commands for several posts at (nearly) the same time, e.g. when issues are archived.
func (c *Command) DedupID() string {
	return fmt.Sprintf("command::%s::%s::%s::%s", c.SlackChannelID, c.SlackPostID, c.Action, c.Timestamp.Format(time.RFC3339Nano))
}

// LogFields returns a map of key-value pairs representing the Command's important fields for logging purposes.
func (c *Command) LogFields() map[string]any {
	if c == nil {
		return nil
	}

	fields := map[string]any{
		"channel_id":    c.SlackChannelID,
		"slack_post_id": c.SlackPostID,
		"reaction":      c.Reaction,
		"action":        c.Action,
		"user_id":       c.UserID,
		"user_name":     c.UserRealName,
	}

	if c.Parameters != nil {
		fields["params"] = fmt.Sprintf("%v", c.Parameters)
	}

	if c.Attempt > 0 {
		fields["attempt"] = c.Attempt
	}

	if c.WebhookResult != nil {
		fields["webhook_id"] = c.WebhookResult.WebhookID
		fields["webhook_status"] = c.WebhookResult.Status
	}

	return fields
}

// ParamAsString retrieves a string parameter by key from the Command's Parameters map.
func (c *Command) ParamAsString(key string) string {
	if c.Parameters == nil {
		return ""
	}

	if val, ok := c.Parameters[key]; ok {
		if valString, ok := val.(string); ok {
			return valString
		}
	}

	return ""
}

// ParamAsBool retrieves a boolean parameter by key from the Command's Parameters map.
func (c *Command) ParamAsBool(key string) bool {
	if c.Parameters == nil {
		return false
	}

	if val, ok := c.Parameters[key]; ok {
		if valBool, ok := val.(bool); ok {
			return valBool
		}
	}

	return false
}

// ParamAsInt retrieves an integer parameter by key from the Command's Parameters map.
func (c *Command) ParamAsInt(key string) int {
	if c.Parameters == nil {
		return 0
	}

	if val, ok := c.Parameters[key]; ok {
		if valInt, ok := val.(float64); ok {
			return int(valInt)
		}
	}

	return 0
}
