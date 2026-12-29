package manager

import (
	"context"
	"encoding/json"

	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
)

// DB is the database used by the [Manager]. The implementation for production use is
// [github.com/slackmgr/core/postgres.Client], and [storage.InMemoryDB] is for tests and local development.
//
// The host application must connect to and initialize the database (e.g. create the tables) before the manager runs.
//
// A database can optionally record and query insights, see [storage.InsightsSinkProvider] and
// [storage.InsightsReaderProvider].
//
// The Slack Manager reads issues, updates them and saves them again, so implementations must meet these requirements:
//   - Reads are strongly consistent: a write is visible to all reads that start after it returned.
//   - A channel cannot silently have more than one open issue with the same correlation ID, or more than one issue
//     with the same Slack post ID. Either saving the duplicate fails (preferred), or finding it does. Any number of
//     issues can have an empty Slack post ID.
type DB interface {
	// SaveAlert saves an alert to the database (for auditing purposes).
	// The same alert may be saved multiple times, in case of errors and retries.
	//
	// A database implementation can choose to skip saving the alerts, since they are never read by the manager.
	SaveAlert(ctx context.Context, alert *types.Alert) error

	// SaveIssue creates or updates a single issue in the database.
	SaveIssue(ctx context.Context, issue storage.Issue) error

	// SaveIssues creates or updates multiple issues in the database.
	//
	// The database implementation should save either all of the issues or none of them. The caller must assume that
	// some of them may have been saved if an error is returned, and save them all again.
	SaveIssues(ctx context.Context, issues ...storage.Issue) error

	// MoveIssue moves an issue from one channel to another.
	// The channel ID in the issue must match the targetChannelID.
	// The sourceChannelID is the channel where the issue is currently stored.
	//
	// If the issue does not exist in the source channel, it must be created in the target channel, so that it is not lost.
	MoveIssue(ctx context.Context, issue storage.Issue, sourceChannelID, targetChannelID string) error

	// FindOpenIssueByCorrelationID finds a single open issue in the database, based on the provided channel ID and correlation ID.
	//
	// The database implementation should return an error if the query matches multiple issues, and [nil, nil] if no issue is found.
	FindOpenIssueByCorrelationID(ctx context.Context, channelID, correlationID string) (string, json.RawMessage, error)

	// FindIssueBySlackPostID finds a single issue in the database, based on the provided channel ID and Slack post ID.
	//
	// The database implementation should return an error if the query matches multiple issues, and [nil, nil] if no issue is found.
	FindIssueBySlackPostID(ctx context.Context, channelID, postID string) (string, json.RawMessage, error)

	// FindActiveChannels returns a list of all active channels in the database.
	// An active channel is one that has at least one open issue.
	// The returned list may be empty if no active channels are found.
	FindActiveChannels(ctx context.Context) ([]string, error)

	// LoadOpenIssuesInChannel loads all open (non-archived) issues from the database, for the specified channel ID.
	// The returned list may be empty if no open issues are found in the channel.
	LoadOpenIssuesInChannel(ctx context.Context, channelID string) (map[string]json.RawMessage, error)

	// SaveMoveMapping creates or updates a single move mapping in the database.
	SaveMoveMapping(ctx context.Context, moveMapping storage.MoveMapping) error

	// FindMoveMapping finds a single move mapping in the database, for the specified channel ID and correlation ID.
	//
	// The database implementation should return an error if the query matches multiple mappings, and [nil, nil] if no mapping is found.
	FindMoveMapping(ctx context.Context, channelID, correlationID string) (json.RawMessage, error)

	// DeleteMoveMapping deletes a single move mapping from the database, for the specified channel ID and correlation ID.
	DeleteMoveMapping(ctx context.Context, channelID, correlationID string) error

	// SaveChannelProcessingState creates or updates a single channel processing state in the database.
	SaveChannelProcessingState(ctx context.Context, state *storage.ChannelProcessingState) error

	// FindChannelProcessingState finds a single channel processing state in the database, for the specified channel ID.
	//
	// The database implementation should return an error if the query matches multiple states, and [nil, nil] if no state is found.
	FindChannelProcessingState(ctx context.Context, channelID string) (*storage.ChannelProcessingState, error)
}
