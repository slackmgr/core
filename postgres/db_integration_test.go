//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/slackmgr/core/postgres"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSaveAlertIntegration(t *testing.T) {
	ctx := context.Background()

	alert1 := newTestAlert("C0ABABABAB", uuid.New().String())
	alert2 := newTestAlert("C0ABABABAB", uuid.New().String())

	err := client.SaveAlert(ctx, alert1)
	require.NoError(t, err, "failed to save alert1")

	err = client.SaveAlert(ctx, alert2)
	require.NoError(t, err, "failed to save alert2")

	// Saving the same alert again should not fail
	err = client.SaveAlert(ctx, alert1)
	require.NoError(t, err, "failed to save alert1 again")

	err = client.SaveAlert(ctx, nil)
	require.Error(t, err, "should fail to save nil alert")
}

func TestSaveIssueIntegration(t *testing.T) {
	ctx := context.Background()
	channel := "C0ABABABAB"
	require := require.New(t)

	err := client.SaveIssue(ctx, nil)
	require.Error(err, "should fail to save nil issue")

	corr1 := uuid.New().String()
	alert1 := newTestAlert(channel, corr1)
	issue1 := newTestIssue(alert1, uuid.New().String())

	corr2 := uuid.New().String()
	alert2 := newTestAlert(channel, corr2)
	issue2 := newTestIssue(alert2, uuid.New().String())

	err = client.SaveIssue(ctx, issue1)
	require.NoError(err)
	id, issueBody, err := client.FindOpenIssueByCorrelationID(ctx, channel, corr1)
	require.NoError(err, "failed to get issue after saving")
	assert.Equal(t, issue1.ID, id, "issue ID should match after saving")
	require.NotNil(issueBody, "issue body should not be nil after saving")
	foundIssue := testIssueFromJSON(issueBody)
	assert.Equal(t, issue1.ID, foundIssue.ID, "issue ID should match after saving")
	assert.Equal(t, issue1.SlackPostID, foundIssue.SlackPostID, "SlackPostID should match after saving")

	err = client.SaveIssue(ctx, issue2)
	require.NoError(err)
	id, issueBody, err = client.FindOpenIssueByCorrelationID(ctx, channel, corr2)
	require.NoError(err, "failed to get issue after saving")
	assert.Equal(t, issue2.ID, id, "issue ID should match after saving")
	require.NotNil(issueBody, "issue body should not be nil after saving")
	foundIssue = testIssueFromJSON(issueBody)
	assert.Equal(t, issue2.ID, foundIssue.ID, "issue ID should match after saving")
	assert.Equal(t, issue2.SlackPostID, foundIssue.SlackPostID, "SlackPostID should match after saving")

	// Saving the same issue again should update the existing issue
	issue1.SlackPostID = uuid.New().String() // Simulate a change in SlackPostID
	err = client.SaveIssue(ctx, issue1)
	require.NoError(err)
	id, issueBody, err = client.FindOpenIssueByCorrelationID(ctx, channel, corr1)
	require.NoError(err, "failed to get issue after saving")
	assert.Equal(t, issue1.ID, id, "issue ID should match after saving")
	require.NotNil(issueBody, "issue body should not be nil after saving")
	foundIssue = testIssueFromJSON(issueBody)
	assert.Equal(t, issue1.ID, foundIssue.ID, "issue ID should match after saving")
	assert.Equal(t, issue1.SlackPostID, foundIssue.SlackPostID, "SlackPostID should match after saving")
}

func TestMoveIssueIntegration(t *testing.T) {
	ctx := context.Background()
	channel1 := "C0ABABABAB"
	channel2 := "C0ABABABAC"
	assert := assert.New(t)
	require := require.New(t)

	err := client.DropAllData(ctx)
	require.NoError(err, "should not error when dropping all data before test")
	err = client.Init(ctx, true)
	require.NoError(err, "should not error when initializing client before test")

	corr1 := uuid.New().String()
	alert1 := newTestAlert(channel1, corr1)
	issue1 := newTestIssue(alert1, uuid.New().String())

	corr2 := uuid.New().String()
	alert2 := newTestAlert(channel1, corr2)
	issue2 := newTestIssue(alert2, uuid.New().String())

	err = client.SaveIssues(ctx, issue1, issue2)
	require.NoError(err)
	issuesChannel1, err := client.LoadOpenIssuesInChannel(ctx, channel1)
	require.NoError(err, "should not error when loading open issues")
	assert.Len(issuesChannel1, 2, "should have 2 issues in channel1 after saving")
	issuesChannel2, err := client.LoadOpenIssuesInChannel(ctx, channel2)
	require.NoError(err, "should not error when loading open issues in channel2")
	assert.Empty(issuesChannel2, "should have 0 issues in channel2 after saving")

	// Simulate moving the issue to channel2
	issue1.LastAlert.SlackChannelID = channel2
	err = client.MoveIssue(ctx, issue1, channel1, channel2)
	require.NoError(err)

	// Verify that the issue was moved correctly
	issuesChannel1, err = client.LoadOpenIssuesInChannel(ctx, channel1)
	require.NoError(err, "should not error when loading open issues after moving")
	assert.Len(issuesChannel1, 1, "should have 1 issue left in channel1 after moving")
	issuesChannel2, err = client.LoadOpenIssuesInChannel(ctx, channel2)
	require.NoError(err, "should not error when loading open issues in channel2 after moving")
	assert.Len(issuesChannel2, 1, "should have 1 issue in channel2 after moving")

	// Verify that the moved issue cannot be found in the old channel
	id, issueBody, err := client.FindOpenIssueByCorrelationID(ctx, channel1, corr1)
	require.NoError(err, "failed to get issue after saving with updated channel ID")
	assert.Empty(id, "should not find issue in old channel after moving")
	assert.Nil(issueBody, "should not find issue body in old channel after moving")

	// Verify that the moved issue can be found in the new channel
	id, issueBody, err = client.FindOpenIssueByCorrelationID(ctx, channel2, corr1)
	require.NoError(err, "failed to get issue after moving to new channel")
	assert.NotEmpty(id, "should find issue in new channel after moving")
	assert.NotNil(issueBody, "should find issue body in new channel after moving")
}

func TestFindOpenIssueByCorrelationIDIntegration(t *testing.T) {
	ctx := context.Background()
	channel := "C0ABABABAB"
	assert := assert.New(t)
	require := require.New(t)

	_, _, err := client.FindOpenIssueByCorrelationID(ctx, "", "foo")
	require.Error(err, "should fail to find issue with empty channel ID")

	_, _, err = client.FindOpenIssueByCorrelationID(ctx, channel, "")
	require.Error(err, "should fail to find issue with empty correlation ID")

	correlationID := uuid.New().String()
	alert := newTestAlert(channel, correlationID)
	issue := newTestIssue(alert, uuid.New().String())

	// Lookup by correlation ID before saving should return nil
	id, issueBody, err := client.FindOpenIssueByCorrelationID(ctx, channel, correlationID)
	require.NoError(err, "should not error when looking up issue by correlation ID before saving")
	assert.Empty(id, "should not have an ID before saving")
	assert.Nil(issueBody, "should not find issue by correlation ID before saving")

	// Save the issue
	err = client.SaveIssue(ctx, issue)
	require.NoError(err, "should not error when saving issue")

	// Lookup by correlation ID after saving should return the issue
	id, issueBody, err = client.FindOpenIssueByCorrelationID(ctx, channel, correlationID)
	require.NoError(err, "should not error when looking up issue by correlation ID after saving")
	assert.Equal(issue.ID, id, "should return the correct issue ID")
	require.NotNil(issueBody)
	foundIssue := testIssueFromJSON(issueBody)
	assert.Equal(issue.ID, foundIssue.ID)
	assert.Equal(issue.LastAlert.SlackChannelID, foundIssue.LastAlert.SlackChannelID)
	assert.Equal(issue.LastAlert.CorrelationID, foundIssue.LastAlert.CorrelationID)
	assert.Equal(issue.LastAlert.Header, foundIssue.LastAlert.Header)
	assert.Equal(issue.LastAlert.Text, foundIssue.LastAlert.Text)
	assert.Equal(issue.Archived, foundIssue.Archived)
	assert.Equal(issue.SlackPostID, foundIssue.SlackPostID)

	// An archived issue should not be found
	correlationIDArchived := uuid.New().String()
	alertArchived := newTestAlert(channel, correlationIDArchived)
	issueArchived := newTestIssue(alertArchived, uuid.New().String())
	issueArchived.Archived = true
	err = client.SaveIssue(ctx, issueArchived)
	require.NoError(err, "should not error when saving archived issue")
	id, issueBody, err = client.FindOpenIssueByCorrelationID(ctx, channel, correlationIDArchived)
	require.NoError(err, "should not error when looking up archived issue by correlation ID")
	assert.Empty(id, "should not return ID for archived issue")
	assert.Nil(issueBody, "should not find archived issue by correlation ID")
}

func TestFindIssueBySlackPostIDIntegration(t *testing.T) {
	ctx := context.Background()
	channel := "C0ABABABAB"
	assert := assert.New(t)
	require := require.New(t)

	_, _, err := client.FindIssueBySlackPostID(ctx, "", "foo")
	require.Error(err, "should fail to find issue with empty channel ID")

	_, _, err = client.FindIssueBySlackPostID(ctx, channel, "")
	require.Error(err, "should fail to find issue with empty SlackPostID")

	alert := newTestAlert(channel, uuid.New().String())
	postID := uuid.New().String()
	issue := newTestIssue(alert, postID)

	// Lookup by SlackPostID before saving should return nil
	id, issueBody, err := client.FindIssueBySlackPostID(ctx, channel, postID)
	require.NoError(err, "should not error when looking up issue by SlackPostID before saving")
	assert.Empty(id, "should not have an ID before saving")
	assert.Nil(issueBody)

	// Save the issue
	err = client.SaveIssue(ctx, issue)
	require.NoError(err, "should not error when saving issue")

	// Lookup by SlackPostID after saving should return the issue
	id, issueBody, err = client.FindIssueBySlackPostID(ctx, channel, postID)
	require.NoError(err, "should not error when looking up issue by SlackPostID after saving")
	assert.Equal(issue.ID, id, "should return the correct issue ID")
	require.NotNil(issueBody)
	foundIssue := testIssueFromJSON(issueBody)
	assert.Equal(issue.ID, foundIssue.ID)
	assert.Equal(issue.LastAlert.SlackChannelID, foundIssue.LastAlert.SlackChannelID)
	assert.Equal(issue.LastAlert.CorrelationID, foundIssue.LastAlert.CorrelationID)
	assert.Equal(issue.LastAlert.Header, foundIssue.LastAlert.Header)
	assert.Equal(issue.LastAlert.Text, foundIssue.LastAlert.Text)
	assert.Equal(issue.Archived, foundIssue.Archived)
	assert.Equal(issue.SlackPostID, foundIssue.SlackPostID)

	// Saving the same issue again should update the existing issue
	newPostID := uuid.New().String()
	issue.SlackPostID = newPostID // Simulate a change in SlackPostID
	err = client.SaveIssue(ctx, issue)
	require.NoError(err, "should not error when updating issue with new SlackPostID")

	// Lookup by old SlackPostID should return nil
	id, issueBody, err = client.FindIssueBySlackPostID(ctx, channel, postID)
	require.NoError(err, "should not error when looking up issue by old SlackPostID")
	assert.Empty(id, "should not return ID for old SlackPostID")
	assert.Nil(issueBody)

	// Lookup by new SlackPostID should return the updated issue
	id, issueBody, err = client.FindIssueBySlackPostID(ctx, channel, newPostID)
	require.NoError(err, "should not error when looking up issue by updated SlackPostID")
	assert.Equal(issue.ID, id, "should return the correct issue ID after update")
	assert.NotNil(issueBody)
	foundIssue = testIssueFromJSON(issueBody)
	assert.Equal(issue.ID, foundIssue.ID)
	assert.Equal(issue.SlackPostID, foundIssue.SlackPostID)
}

func TestSaveIssuesIntegration(t *testing.T) {
	ctx := context.Background()
	channel := "C0ABABABAB"
	assert := assert.New(t)
	require := require.New(t)

	// Ensure the db is empty before starting, as this test assumes a clean state
	err := client.DropAllData(ctx)
	require.NoError(err, "should not error when dropping all tables before test")

	err = client.Init(ctx, true)
	require.NoError(err, "should not error when initializing client")

	err = client.SaveIssues(ctx)
	require.NoError(err, "should not error when updating with empty issues list")

	issue1 := newTestIssue(newTestAlert(channel, uuid.New().String()), uuid.New().String())
	issue2 := newTestIssue(newTestAlert(channel, uuid.New().String()), uuid.New().String())
	issue3 := newTestIssue(newTestAlert(channel, uuid.New().String()), uuid.New().String())

	// Save the issues
	err = client.SaveIssues(ctx, issue1, issue2, issue3)
	require.NoError(err, "should not error when saving multiple issues")

	// Verify that the issues were saved correctly
	issues, err := client.LoadOpenIssuesInChannel(ctx, channel)
	require.NoError(err, "should not error when loading open issues")
	assert.Len(issues, 3, "should have 3 issues after saving")
}

func TestFindActiveChannelsIntegration(t *testing.T) {
	ctx := context.Background()
	channel1 := "C0ABABABAB"
	channel2 := "C0ABABABAC"
	channel3 := "C0ABABABAD"
	assert := assert.New(t)
	require := require.New(t)

	// Ensure the db is empty before starting, as this test assumes a clean state
	err := client.DropAllData(ctx)
	require.NoError(err, "should not error when dropping all tables before test")

	err = client.Init(ctx, true)
	require.NoError(err, "should not error when initializing client")

	issue1 := newTestIssue(newTestAlert(channel1, uuid.New().String()), uuid.New().String())
	issue2 := newTestIssue(newTestAlert(channel2, uuid.New().String()), uuid.New().String())
	issue2a := newTestIssue(newTestAlert(channel2, uuid.New().String()), uuid.New().String())
	issue3 := newTestIssue(newTestAlert(channel3, uuid.New().String()), uuid.New().String())
	issue3a := newTestIssue(newTestAlert(channel3, uuid.New().String()), uuid.New().String())
	issue3.Archived = true // Mark one issue as archived

	// Save the issues
	err = client.SaveIssues(ctx, issue1, issue2, issue2a, issue3, issue3a)
	require.NoError(err, "should not error when saving multiple issues")

	// Verify that active channels are found correctly
	issues, err := client.FindActiveChannels(ctx)
	require.NoError(err, "should not error when finding active channels")
	assert.Len(issues, 3, "should have 3 active channels after saving issues")

	issue1.Archived = true  // Mark issue1 as archived
	issue2.Archived = true  // Mark issue2 as archived
	issue2a.Archived = true // Mark issue2a as archived

	err = client.SaveIssues(ctx, issue1, issue2, issue2a)
	require.NoError(err, "should not error when updating issues to archived")

	// Verify that no open issues are loaded after archiving all
	issues, err = client.FindActiveChannels(ctx)
	require.NoError(err, "should not error when finding active channels after archiving")
	assert.Len(issues, 1, "should have 1 active channel after archiving all issues in channel1 and channel2")
}

func TestLoadOpenIssuesInChannelIntegration(t *testing.T) {
	ctx := context.Background()
	channel1 := "C0ABABABAB"
	channel2 := "C0ABABABAC"
	assert := assert.New(t)
	require := require.New(t)

	// Ensure the db is empty before starting, as this test assumes a clean state
	err := client.DropAllData(ctx)
	require.NoError(err, "should not error when dropping all tables before test")

	err = client.Init(ctx, true)
	require.NoError(err, "should not error when initializing client")

	issue1 := newTestIssue(newTestAlert(channel1, uuid.New().String()), uuid.New().String())
	issue2 := newTestIssue(newTestAlert(channel1, uuid.New().String()), uuid.New().String())
	issue3 := newTestIssue(newTestAlert(channel2, uuid.New().String()), uuid.New().String())
	issue4 := newTestIssue(newTestAlert(channel2, uuid.New().String()), uuid.New().String())
	issue4.Archived = true // Mark one issue as archived

	// Save the issues for channel1
	err = client.SaveIssues(ctx, issue1, issue2, issue3, issue4)
	require.NoError(err, "should not error when saving multiple issues")

	// Verify that only open issues are loaded for channel1
	issues, err := client.LoadOpenIssuesInChannel(ctx, channel1)
	require.NoError(err, "should not error when loading open issues")
	assert.Len(issues, 2, "should have 2 open issues after saving for channel1")
	issuesChannel1 := testIssuesFromJSON(issues)
	assert.Contains(issuesChannel1, issue1.UniqueID(), "should contain issue1 in channel1")
	assert.Contains(issuesChannel1, issue2.UniqueID(), "should contain issue2 in channel1")

	// Verify that only open issues are loaded for channel2
	issues, err = client.LoadOpenIssuesInChannel(ctx, channel2)
	require.NoError(err, "should not error when loading open issues in channel2")
	assert.Len(issues, 1, "should have 1 open issue in channel2 after saving")
	issuesChannel2 := testIssuesFromJSON(issues)
	assert.Contains(issuesChannel2, issue3.UniqueID(), "should contain issue3 in channel2")

	// Verify that no open issues are loaded for channel2 after archiving all
	issue3.Archived = true
	err = client.SaveIssues(ctx, issue3)
	require.NoError(err, "should not error when updating issue3 to archived")
	issues, err = client.LoadOpenIssuesInChannel(ctx, channel2)
	require.NoError(err, "should not error when loading open issues in channel2 after archiving")
	assert.Empty(issues, "should have 0 open issues in channel2 after archiving all")
}

func TestCreatingAndFindingMoveMappingsIntegration(t *testing.T) {
	ctx := context.Background()
	assert := assert.New(t)
	require := require.New(t)

	correlationID := uuid.New().String()
	originalChannelID := "C0ABABABAB"
	targetChannelID := "C0ABABABAC"

	moveMapping := newTestMoveMapping(correlationID, originalChannelID, targetChannelID)
	err := client.SaveMoveMapping(ctx, moveMapping)
	require.NoError(err, "should not error when creating move mapping")

	// Verify that the move mapping was saved correctly
	moveMappingBody, err := client.FindMoveMapping(ctx, originalChannelID, correlationID)
	require.NoError(err, "should not error when finding move mapping")
	assert.NotNil(moveMappingBody, "should find move mapping after saving")
	foundMoveMapping := moveMappingFromJSON(moveMappingBody)
	assert.Equal(moveMapping.ID, foundMoveMapping.ID, "move mapping ID should match")
	assert.Equal(moveMapping.OriginalChannelID, foundMoveMapping.OriginalChannelID, "original channel ID should match")
	assert.Equal(moveMapping.TargetChannelID, foundMoveMapping.TargetChannelID, "target channel ID should match")
	assert.Equal(moveMapping.CorrelationID, foundMoveMapping.CorrelationID, "correlation ID should match")
	assert.Equal(moveMapping.Timestamp.UTC().Format(time.RFC3339Nano), foundMoveMapping.Timestamp.UTC().Format(time.RFC3339Nano), "timestamp should match")

	moveMapping.TargetChannelID = "C0ABABABAD" // Simulate a change in target channel ID
	err = client.SaveMoveMapping(ctx, moveMapping)
	require.NoError(err, "should not error when updating existing move mapping")

	// Verify that the move mapping was updated correctly
	moveMappingBody, err = client.FindMoveMapping(ctx, originalChannelID, correlationID)
	require.NoError(err, "should not error when finding updated move mapping")
	assert.NotNil(moveMappingBody, "should find updated move mapping after saving")
	foundMoveMapping = moveMappingFromJSON(moveMappingBody)
	assert.Equal(moveMapping.ID, foundMoveMapping.ID, "move mapping ID should still match after update")
	assert.Equal(moveMapping.OriginalChannelID, foundMoveMapping.OriginalChannelID, "original channel ID should still match after update")
	assert.Equal(moveMapping.TargetChannelID, foundMoveMapping.TargetChannelID, "target channel ID should match after update")
	assert.Equal(moveMapping.CorrelationID, foundMoveMapping.CorrelationID, "correlation ID should still match after update")
	assert.Equal(moveMapping.Timestamp.UTC().Format(time.RFC3339Nano), foundMoveMapping.Timestamp.UTC().Format(time.RFC3339Nano), "timestamp should still match after update")

	err = client.SaveMoveMapping(ctx, nil)
	require.Error(err, "should fail to create move mapping with nil move mapping")

	_, err = client.FindMoveMapping(ctx, "", correlationID)
	require.Error(err, "should fail to find move mapping with empty original channel ID")

	_, err = client.FindMoveMapping(ctx, originalChannelID, "")
	require.Error(err, "should fail to find move mapping with empty correlation ID")

	moveMappingBody, err = client.FindMoveMapping(ctx, "foo", correlationID)
	require.NoError(err, "should not error when finding move mapping with invalid original channel ID")
	assert.Nil(moveMappingBody, "should not find move mapping with invalid original channel ID")

	moveMappingBody, err = client.FindMoveMapping(ctx, originalChannelID, "foo")
	require.NoError(err, "should not error when finding move mapping with invalid correlation ID")
	assert.Nil(moveMappingBody, "should not find move mapping with invalid correlation ID")
}

func TestDeletingMoveMappingsIntegration(t *testing.T) {
	ctx := context.Background()
	assert := assert.New(t)
	require := require.New(t)

	correlationID := uuid.New().String()
	originalChannelID := "C0ABABABAB"
	targetChannelID := "C0ABABABAC"

	moveMapping := newTestMoveMapping(correlationID, originalChannelID, targetChannelID)
	err := client.SaveMoveMapping(ctx, moveMapping)
	require.NoError(err, "should not error when creating move mapping")

	// Verify that the move mapping was saved correctly
	moveMappingBody, err := client.FindMoveMapping(ctx, originalChannelID, correlationID)
	require.NoError(err, "should not error when finding move mapping")
	assert.NotNil(moveMappingBody, "should find move mapping after saving")

	// Delete the move mapping
	err = client.DeleteMoveMapping(ctx, originalChannelID, correlationID)
	require.NoError(err, "should not error when deleting move mapping")

	// Verify that the move mapping was deleted
	moveMappingBody, err = client.FindMoveMapping(ctx, originalChannelID, correlationID)
	require.NoError(err, "should not error when finding deleted move mapping")
	assert.Nil(moveMappingBody, "should not find move mapping after deletion")

	// Attempt to delete a non-existent move mapping should not error
	err = client.DeleteMoveMapping(ctx, originalChannelID, correlationID)
	require.NoError(err, "should not error when deleting non-existent move mapping")
}

func TestCreatingAndFindingChannelProcessingStateIntegration(t *testing.T) {
	ctx := context.Background()
	assert := assert.New(t)
	require := require.New(t)
	channelID := "C0ABABABAB"
	now := time.Now().Truncate(time.Microsecond) // The precision of PostgreSQL timestamps

	// Create a new channel processing state
	state := storage.NewChannelProcessingState(channelID)
	state.Created = now.Add(-time.Hour)
	state.LastProcessed = now

	err := client.SaveChannelProcessingState(ctx, state)
	require.NoError(err, "should not error when saving channel processing state")

	// Verify that the channel processing state was saved correctly
	foundState, err := client.FindChannelProcessingState(ctx, channelID)
	require.NoError(err, "should not error when finding channel processing state")
	assert.NotNil(foundState, "should find channel processing state after saving")
	assert.Equal(state.ChannelID, foundState.ChannelID, "channel ID should match")
	assert.Equal(state.Created.UTC().Format(time.RFC3339Nano), foundState.Created.UTC().Format(time.RFC3339Nano), "created timestamp should match")
	assert.Equal(state.LastProcessed.UTC().Format(time.RFC3339Nano), foundState.LastProcessed.UTC().Format(time.RFC3339Nano), "last processed timestamp should match")

	// Update the channel processing state
	state.LastProcessed = now.Add(5 * time.Minute)

	err = client.SaveChannelProcessingState(ctx, state)
	require.NoError(err, "should not error when updating channel processing state")
	foundState, err = client.FindChannelProcessingState(ctx, channelID)
	require.NoError(err, "should not error when finding updated channel processing state")
	assert.NotNil(foundState, "should find updated channel processing state after saving")
	assert.Equal(state.ChannelID, foundState.ChannelID, "channel ID should still match after update")
	assert.Equal(state.Created.UTC().Format(time.RFC3339Nano), foundState.Created.UTC().Format(time.RFC3339Nano), "created timestamp should still match after update")
	assert.Equal(state.LastProcessed.UTC().Format(time.RFC3339Nano), foundState.LastProcessed.UTC().Format(time.RFC3339Nano), "last processed timestamp should match after update")
}

// TestInitIntegration verifies that database initialization works correctly.
// It tests basic initialization and idempotent calls.
func TestInitIntegration(t *testing.T) {
	ctx := context.Background()
	require := require.New(t)

	// First initialization should succeed
	err := client.Init(ctx, true)
	require.NoError(err, "first initialization should succeed")

	// Second initialization should be idempotent
	err = client.Init(ctx, true)
	require.NoError(err, "second initialization should be idempotent")
}

// TestInit_WithSchemaValidationIntegration verifies initialization with schema validation enabled.
func TestInit_WithSchemaValidationIntegration(t *testing.T) {
	ctx := context.Background()
	require := require.New(t)

	// Drop all data first to ensure clean state
	err := client.DropAllData(ctx)
	require.NoError(err, "should not error when dropping all data")

	// Initialize with schema validation
	err = client.Init(ctx, false)
	require.NoError(err, "initialization with schema validation should succeed")

	// Verify database is functional after initialization
	alert := newTestAlert("C0ABABABAB", uuid.New().String())
	err = client.SaveAlert(ctx, alert)
	require.NoError(err, "should be able to save alert after initialization")
}

// TestMoveIssue_EdgeCasesIntegration tests edge cases for moving issues between channels.
func TestMoveIssue_EdgeCasesIntegration(t *testing.T) {
	ctx := context.Background()
	channel1 := "C0ABABABAB"
	channel2 := "C0ABABABAC"

	t.Run("same source and target channel", func(t *testing.T) {
		require := require.New(t)

		corr := uuid.New().String()
		alert := newTestAlert(channel1, corr)
		issue := newTestIssue(alert, uuid.New().String())

		err := client.SaveIssue(ctx, issue)
		require.NoError(err)

		// Try to move to the same channel - should error
		err = client.MoveIssue(ctx, issue, channel1, channel1)
		require.Error(err, "should error when source and target channels are the same")
	})

	t.Run("issue channel is not the target channel", func(t *testing.T) {
		issue := newTestIssue(newTestAlert(channel1, uuid.New().String()), uuid.New().String())
		require.NoError(t, client.SaveIssue(ctx, issue))

		require.Error(t, client.MoveIssue(ctx, issue, channel1, channel2))
	})

	t.Run("issue that is not stored is created in the target channel", func(t *testing.T) {
		corr := uuid.New().String()
		issue := newTestIssue(newTestAlert(channel2, corr), uuid.New().String())

		require.NoError(t, client.MoveIssue(ctx, issue, channel1, channel2))

		id, _, err := client.FindOpenIssueByCorrelationID(ctx, channel2, corr)
		require.NoError(t, err)
		assert.Equal(t, issue.ID, id)
	})
}

// TestConcurrentSaveIssueIntegration tests concurrent writes to the same issue.
func TestConcurrentSaveIssueIntegration(t *testing.T) {
	ctx := context.Background()
	channel := "C0ABABABAB"
	corr := uuid.New().String()
	require := require.New(t)

	// Create initial issue
	alert := newTestAlert(channel, corr)
	issue := newTestIssue(alert, uuid.New().String())
	err := client.SaveIssue(ctx, issue)
	require.NoError(err)

	// Concurrently update the same issue
	const goroutines = 10
	var wg sync.WaitGroup
	errors := make(chan error, goroutines)

	for i := range goroutines {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			// Each goroutine updates a copy of the issue with a different post ID
			issueCopy := *issue
			issueCopy.SlackPostID = fmt.Sprintf("post-%d-%s", index, uuid.New().String())
			if err := client.SaveIssue(ctx, &issueCopy); err != nil {
				errors <- err
			}
		}(i)
	}

	wg.Wait()
	close(errors)

	// Check that no errors occurred
	for err := range errors {
		require.NoError(err, "concurrent save should not error")
	}

	// Verify issue still exists
	id, issueBody, err := client.FindOpenIssueByCorrelationID(ctx, channel, corr)
	require.NoError(err)
	require.NotEmpty(id)
	require.NotNil(issueBody)
}

// TestConcurrentMoveMappingIntegration tests concurrent move mapping operations.
func TestConcurrentMoveMappingIntegration(t *testing.T) {
	ctx := context.Background()
	require := require.New(t)
	const goroutines = 5

	var wg sync.WaitGroup
	errors := make(chan error, goroutines)

	for i := range goroutines {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			corr := uuid.New().String()
			originalChannel := fmt.Sprintf("C0ABABAB%02d", index)
			targetChannel := fmt.Sprintf("C0ABABAC%02d", index)

			moveMapping := newTestMoveMapping(corr, originalChannel, targetChannel)
			if err := client.SaveMoveMapping(ctx, moveMapping); err != nil {
				errors <- err
			}
		}(i)
	}

	wg.Wait()
	close(errors)

	for err := range errors {
		require.NoError(err, "concurrent move mapping operations should not error")
	}
}

// TestLoadOpenIssuesInChannel_LargeDatasetIntegration tests loading many issues from a channel.
func TestLoadOpenIssuesInChannel_LargeDatasetIntegration(t *testing.T) {
	ctx := context.Background()
	channel := "C0ABABABAB"
	require := require.New(t)
	assert := assert.New(t)

	// Ensure clean state
	err := client.DropAllData(ctx)
	require.NoError(err)
	err = client.Init(ctx, true)
	require.NoError(err)

	// Create 100 issues
	const issueCount = 100
	issues := make([]storage.Issue, issueCount)
	expectedIDs := make(map[string]bool)

	for i := range issueCount {
		alert := newTestAlert(channel, uuid.New().String())
		issue := newTestIssue(alert, uuid.New().String())
		issues[i] = issue
		expectedIDs[issue.UniqueID()] = true
	}

	// Save all issues
	err = client.SaveIssues(ctx, issues...)
	require.NoError(err, "should save 100 issues successfully")

	// Load all open issues
	loadedIssues, err := client.LoadOpenIssuesInChannel(ctx, channel)
	require.NoError(err)
	assert.Len(loadedIssues, issueCount, "should load all 100 issues")

	// Verify all issue IDs are present
	for id := range loadedIssues {
		assert.True(expectedIDs[id], "loaded issue ID should be in expected set")
	}
}

// TestFindActiveChannels_ManyChannelsIntegration tests finding active channels with many channels.
func TestFindActiveChannels_ManyChannelsIntegration(t *testing.T) {
	ctx := context.Background()
	require := require.New(t)
	assert := assert.New(t)

	// Ensure clean state
	err := client.DropAllData(ctx)
	require.NoError(err)
	err = client.Init(ctx, true)
	require.NoError(err)

	// Create issues in 50 different channels
	const channelCount = 50
	expectedChannels := make(map[string]bool)

	for i := range channelCount {
		channelID := fmt.Sprintf("C0ABABAB%02d", i)
		expectedChannels[channelID] = true

		alert := newTestAlert(channelID, uuid.New().String())
		issue := newTestIssue(alert, uuid.New().String())
		err = client.SaveIssue(ctx, issue)
		require.NoError(err)
	}

	// Find all active channels
	activeChannels, err := client.FindActiveChannels(ctx)
	require.NoError(err)
	assert.Len(activeChannels, channelCount, "should find all 50 channels")

	// Verify all channels are present
	for _, channelID := range activeChannels {
		assert.True(expectedChannels[channelID], "channel should be in expected set")
	}
}

// TestSpecialCharactersInCorrelationIDIntegration tests handling of special characters.
func TestSpecialCharactersInCorrelationIDIntegration(t *testing.T) {
	ctx := context.Background()
	channel := "C0ABABABAB"

	testCases := []struct {
		name          string
		correlationID string
	}{
		{"unicode emoji", "alert-🚨-critical"},
		{"spaces", "alert with spaces"},
		{"special chars", "alert!@#$%^&*()"},
		{"quotes", `alert"with'quotes`},
		{"backslashes", `alert\with\backslashes`},
		{"newlines", "alert\nwith\nnewlines"},
		{"tabs", "alert\twith\ttabs"},
		{"unicode", "alert-日本語-中文"}, //nolint:gosmopolitan // Testing unicode support
		{"sql injection attempt", "'; DROP TABLE issues; --"},
		{"long ID near max", strings.Repeat("a", 490)},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)

			alert := newTestAlert(channel, tc.correlationID)
			issue := newTestIssue(alert, uuid.New().String())

			// Save issue with special correlation ID
			err := client.SaveIssue(ctx, issue)
			require.NoError(err, "should save issue with special correlation ID")

			// Find issue by correlation ID
			id, issueBody, err := client.FindOpenIssueByCorrelationID(ctx, channel, tc.correlationID)
			require.NoError(err, "should find issue with special correlation ID")
			assert.NotEmpty(id, "should return issue ID")
			assert.NotNil(issueBody, "should return issue body")

			foundIssue := testIssueFromJSON(issueBody)
			assert.Equal(tc.correlationID, foundIssue.CorrelationID, "correlation ID should be preserved exactly")
		})
	}
}

// TestChannelProcessingState_EdgeCasesIntegration tests edge cases for channel processing state.
func TestChannelProcessingState_EdgeCasesIntegration(t *testing.T) {
	ctx := context.Background()

	t.Run("nil state", func(t *testing.T) {
		require := require.New(t)
		err := client.SaveChannelProcessingState(ctx, nil)
		require.Error(err, "should error when saving nil state")
	})

	t.Run("high open issues count", func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)

		channelID := "C" + uuid.New().String()[:10]
		state := storage.NewChannelProcessingState(channelID)
		state.OpenIssues = 10000

		err := client.SaveChannelProcessingState(ctx, state)
		require.NoError(err)

		foundState, err := client.FindChannelProcessingState(ctx, channelID)
		require.NoError(err)
		assert.Equal(10000, foundState.OpenIssues)
	})

	t.Run("timestamps have microsecond precision", func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)

		channelID := "C" + uuid.New().String()[:10]
		at := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
		state := storage.NewChannelProcessingState(channelID)
		state.LastProcessed = at

		err := client.SaveChannelProcessingState(ctx, state)
		require.NoError(err)

		foundState, err := client.FindChannelProcessingState(ctx, channelID)
		require.NoError(err)

		assert.WithinDuration(at, foundState.LastProcessed, time.Microsecond)
		assert.Zero(foundState.LastProcessed.Nanosecond() % 1000)
	})

	t.Run("created is not changed by later saves", func(t *testing.T) {
		require := require.New(t)

		channelID := "C" + uuid.New().String()[:10]
		created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		state := storage.NewChannelProcessingState(channelID)
		state.Created = created
		require.NoError(client.SaveChannelProcessingState(ctx, state))

		state.Created = created.Add(time.Hour)
		require.NoError(client.SaveChannelProcessingState(ctx, state))

		foundState, err := client.FindChannelProcessingState(ctx, channelID)
		require.NoError(err)
		require.Equal(created, foundState.Created)
	})
}

// TestSaveIssue_ComplexAlertIntegration tests saving issues with complex alert data.
func TestSaveIssue_ComplexAlertIntegration(t *testing.T) {
	ctx := context.Background()
	channel := "C0ABABABAB"
	corr := uuid.New().String()
	require := require.New(t)
	assert := assert.New(t)

	// Create alert with all fields populated
	alert := newTestAlertWithAllFields(channel, corr)
	issue := newTestIssue(alert, uuid.New().String())

	err := client.SaveIssue(ctx, issue)
	require.NoError(err, "should save issue with complex alert")

	// Retrieve and verify
	id, issueBody, err := client.FindOpenIssueByCorrelationID(ctx, channel, corr)
	require.NoError(err)
	assert.NotEmpty(id)
	require.NotNil(issueBody)

	foundIssue := testIssueFromJSON(issueBody)
	assert.Equal(alert.Header, foundIssue.LastAlert.Header)
	assert.Equal(alert.Text, foundIssue.LastAlert.Text)
	assert.Equal(alert.Severity, foundIssue.LastAlert.Severity)
	assert.Len(foundIssue.LastAlert.Fields, len(alert.Fields))
	assert.Equal("test-client", foundIssue.LastAlert.Client, "client must round-trip through the issue body")
	assert.Equal(alert.Username, foundIssue.LastAlert.Username)

	// The client must also survive loading all open issues in the channel (used by insights current state).
	bodies, err := client.LoadOpenIssuesInChannel(ctx, channel)
	require.NoError(err)
	require.Contains(bodies, issue.UniqueID())
	assert.Equal("test-client", testIssueFromJSON(bodies[issue.UniqueID()]).LastAlert.Client)
}

// TestContextCancellationIntegration verifies that operations fail when the context is canceled.
func TestContextCancellationIntegration(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _, err := client.FindOpenIssueByCorrelationID(ctx, "C0ABABABAB", "correlation-123")
	require.ErrorIs(t, err, context.Canceled)
}

// TestIssuesWithoutSlackPostIntegration verifies that a channel can have any number of issues without a Slack post, e.g.
// when the channel does not accept posts.
func TestIssuesWithoutSlackPostIntegration(t *testing.T) {
	ctx := context.Background()
	channel := uniqueChannelID()

	first := newTestIssue(newTestAlert(channel, uuid.New().String()), "")
	second := newTestIssue(newTestAlert(channel, uuid.New().String()), "")
	third := newTestIssue(newTestAlert(channel, uuid.New().String()), "")

	require.NoError(t, client.SaveIssue(ctx, first))
	require.NoError(t, client.SaveIssue(ctx, second))
	require.NoError(t, client.SaveIssues(ctx, first, second, third))

	issues, err := client.LoadOpenIssuesInChannel(ctx, channel)
	require.NoError(t, err)
	assert.Len(t, issues, 3)
}

// TestUniqueIssuesIntegration verifies that duplicate issues are rejected, and that a batch is saved completely or not
// at all.
func TestUniqueIssuesIntegration(t *testing.T) {
	ctx := context.Background()

	isUniqueViolation := func(t *testing.T, err error) {
		t.Helper()

		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr)
		assert.Equal(t, "23505", pgErr.Code)
	}

	t.Run("same Slack post ID in a channel", func(t *testing.T) {
		channel, postID := uniqueChannelID(), uuid.New().String()

		require.NoError(t, client.SaveIssue(ctx, newTestIssue(newTestAlert(channel, uuid.New().String()), postID)))
		isUniqueViolation(t, client.SaveIssue(ctx, newTestIssue(newTestAlert(channel, uuid.New().String()), postID)))
		require.NoError(t, client.SaveIssue(ctx, newTestIssue(newTestAlert(uniqueChannelID(), uuid.New().String()), postID)), "other channel")
	})

	t.Run("open issues with the same correlation ID in a channel", func(t *testing.T) {
		channel, corr := uniqueChannelID(), uuid.New().String()
		first := newTestIssue(newTestAlert(channel, corr), "")
		second := newTestIssue(newTestAlert(channel, corr), "")
		second.ID += "-2"

		require.NoError(t, client.SaveIssue(ctx, first))
		isUniqueViolation(t, client.SaveIssue(ctx, second))

		first.Archived = true
		require.NoError(t, client.SaveIssue(ctx, first))
		require.NoError(t, client.SaveIssue(ctx, second), "the first issue is archived")
	})

	t.Run("batches are atomic", func(t *testing.T) {
		channel, postID := uniqueChannelID(), uuid.New().String()

		isUniqueViolation(t, client.SaveIssues(ctx,
			newTestIssue(newTestAlert(channel, uuid.New().String()), postID),
			newTestIssue(newTestAlert(channel, uuid.New().String()), postID),
		))

		issues, err := client.LoadOpenIssuesInChannel(ctx, channel)
		require.NoError(t, err)
		assert.Empty(t, issues)
	})
}

// TestSimilarCorrelationIDsIntegration verifies that lookups match the whole correlation ID and channel ID.
func TestSimilarCorrelationIDsIntegration(t *testing.T) {
	ctx := context.Background()
	channel := uniqueChannelID()

	issue := newTestIssue(newTestAlert(channel, "service-10"), "")
	require.NoError(t, client.SaveIssue(ctx, issue))

	id, body, err := client.FindOpenIssueByCorrelationID(ctx, channel, "service-1")
	require.NoError(t, err)
	assert.Empty(t, id)
	assert.Nil(t, body)

	issues, err := client.LoadOpenIssuesInChannel(ctx, channel[:len(channel)-1])
	require.NoError(t, err)
	assert.Empty(t, issues)
}

// TestVersionIsUpdatedIntegration verifies that saving an existing row also updates its version column.
func TestVersionIsUpdatedIntegration(t *testing.T) {
	ctx := context.Background()
	admin := adminPool(t)
	channel := uniqueChannelID()

	alert := newTestAlert(channel, uuid.New().String())
	issue := newTestIssue(alert, "")
	mapping := newTestMoveMapping(uuid.New().String(), channel, "C0ABABABAC")
	state := storage.NewChannelProcessingState(channel)

	save := func() {
		require.NoError(t, client.SaveAlert(ctx, alert))
		require.NoError(t, client.SaveIssue(ctx, issue))
		require.NoError(t, client.SaveMoveMapping(ctx, mapping))
		require.NoError(t, client.SaveChannelProcessingState(ctx, state))
	}

	tables := []struct {
		name, id string
		version  int
	}{
		{"__alerts_integration_test", alert.UniqueID(), postgres.AlertModelVersion},
		{"__issues_integration_test", issue.ID, postgres.IssueModelVersion},
		{"__move_mappings_integration_test", mapping.ID, postgres.MoveMappingModelVersion},
		{"__channel_processing_state_integration_test", channel, postgres.ChannelProcessingStateModelVersion},
	}

	save()

	for _, table := range tables {
		tag, err := admin.Exec(ctx, "UPDATE "+table.name+" SET version = 1 WHERE id = $1", table.id)
		require.NoError(t, err)
		require.Equal(t, int64(1), tag.RowsAffected(), table.name)
	}

	save()

	for _, table := range tables {
		var version int
		require.NoError(t, admin.QueryRow(ctx, "SELECT version FROM "+table.name+" WHERE id = $1", table.id).Scan(&version))
		assert.Equal(t, table.version, version, table.name)
	}
}

// TestStatementTimeoutIntegration verifies that statements on the main pool are cancelled after the timeout, and that
// schema migrations are not.
func TestStatementTimeoutIntegration(t *testing.T) {
	ctx := context.Background()

	connect := func(t *testing.T, opts ...postgres.Option) *postgres.Client {
		t.Helper()

		c := postgres.New(&types.NoopLogger{}, append(integrationOptions(), opts...)...)
		require.NoError(t, c.Connect(ctx))
		t.Cleanup(func() { _ = c.Close(ctx) })

		return c
	}

	timeout := func(t *testing.T, c *postgres.Client) string {
		t.Helper()

		var value string
		require.NoError(t, c.QueryRowOnMainPool(ctx, "SHOW statement_timeout", &value))

		return value
	}

	assert.Equal(t, "30s", timeout(t, connect(t)))
	assert.Equal(t, "0", timeout(t, connect(t, postgres.WithStatementTimeout(0))))

	short := connect(t, postgres.WithStatementTimeout(100*time.Millisecond))

	var ignored string
	err := short.QueryRowOnMainPool(ctx, "SELECT pg_sleep(5)::text", &ignored)

	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "57014", pgErr.Code)

	// Migrations wait for the migration lock for longer than the statement timeout.
	tx, err := adminPool(t).Begin(ctx)
	require.NoError(t, err)

	_, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", postgres.ExportMigrationLockKey)
	require.NoError(t, err)

	released := make(chan error, 1)

	go func() {
		time.Sleep(400 * time.Millisecond)
		released <- tx.Rollback(ctx)
	}()

	require.NoError(t, short.Init(ctx, false))
	require.NoError(t, <-released)
}

// TestRedundantIndexesDroppedIntegration verifies that the indexes made redundant by the unique indexes are dropped,
// and that the unique indexes are not.
func TestRedundantIndexesDroppedIntegration(t *testing.T) {
	rows, err := adminPool(t).Query(context.Background(),
		"SELECT indexname FROM pg_indexes WHERE tablename IN ('__issues_integration_test', '__move_mappings_integration_test')")
	require.NoError(t, err)

	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)

	assert.ElementsMatch(t, []string{
		"__issues_integration_test_pkey",
		"__issues_integration_test_expires_at_idx",
		"__issues_integration_test_open_channel_correlation_uniq",
		"__issues_integration_test_channel_slack_post_uniq",
		"__move_mappings_integration_test_pkey",
		"__move_mappings_integration_test_channel_correlation_uniq",
	}, names)
}

type testIssue struct {
	ID            string       `json:"id"`
	CorrelationID string       `json:"correlationId"`
	LastAlert     *types.Alert `json:"lastAlert"`
	Archived      bool         `json:"archived"`
	SlackPostID   string       `json:"slackPostId"`
}

func newTestAlert(channelID, correlationID string) *types.Alert {
	alert := types.NewErrorAlert()
	alert.SlackChannelID = channelID
	alert.CorrelationID = correlationID
	alert.Header = "Test Alert"
	alert.Text = "This is a test alert"
	return alert
}

func newTestIssue(alert *types.Alert, slackPostID string) *testIssue {
	return &testIssue{
		ID:            alert.CorrelationID + alert.SlackChannelID + time.Now().UTC().Format(time.RFC3339Nano),
		CorrelationID: alert.CorrelationID,
		LastAlert:     alert,
		Archived:      false,
		SlackPostID:   slackPostID,
	}
}

func testIssueFromJSON(data []byte) *testIssue {
	var issue testIssue
	err := json.Unmarshal(data, &issue)
	if err != nil {
		panic(fmt.Sprintf("failed to unmarshal issue: %v", err))
	}
	return &issue
}

func testIssuesFromJSON(issueBodies map[string]json.RawMessage) map[string]*testIssue {
	issues := make(map[string]*testIssue)
	for id, body := range issueBodies {
		issue := testIssueFromJSON(body)
		if issue != nil {
			issues[id] = issue
		}
	}
	return issues
}

func (issue *testIssue) ChannelID() string {
	return issue.LastAlert.SlackChannelID
}

func (issue *testIssue) UniqueID() string {
	return issue.ID
}

func (issue *testIssue) GetCorrelationID() string {
	return issue.CorrelationID
}

func (issue *testIssue) IsOpen() bool {
	return !issue.Archived
}

func (issue *testIssue) CurrentPostID() string {
	return issue.SlackPostID
}

func (issue *testIssue) MarshalJSON() ([]byte, error) {
	type Alias testIssue

	return json.Marshal(&struct {
		*Alias
	}{
		Alias: (*Alias)(issue),
	})
}

type testMoveMapping struct {
	ID                string    `json:"id"`
	Timestamp         time.Time `json:"timestamp"`
	CorrelationID     string    `json:"correlationId"`
	OriginalChannelID string    `json:"originalChannelId"`
	TargetChannelID   string    `json:"targetChannelId"`
}

func newTestMoveMapping(correlationID, originalChannelID, targetChannelID string) *testMoveMapping {
	return &testMoveMapping{
		ID:                originalChannelID + "-" + correlationID,
		Timestamp:         time.Now(),
		CorrelationID:     correlationID,
		OriginalChannelID: originalChannelID,
		TargetChannelID:   targetChannelID,
	}
}

func (m *testMoveMapping) ChannelID() string {
	return m.OriginalChannelID
}

func (m *testMoveMapping) UniqueID() string {
	return m.ID
}

func (m *testMoveMapping) GetCorrelationID() string {
	return m.CorrelationID
}

func (m *testMoveMapping) MarshalJSON() ([]byte, error) {
	type Alias testMoveMapping

	return json.Marshal(&struct {
		*Alias
	}{
		Alias: (*Alias)(m),
	})
}

func moveMappingFromJSON(data []byte) *testMoveMapping {
	var moveMapping testMoveMapping
	err := json.Unmarshal(data, &moveMapping)
	if err != nil {
		panic(fmt.Sprintf("failed to unmarshal move mapping: %v", err))
	}
	return &moveMapping
}

// newTestAlertWithAllFields creates a test alert with all fields populated.
// This is useful for testing JSON serialization and ensuring no data is lost.
func newTestAlertWithAllFields(channelID, correlationID string) *types.Alert {
	alert := types.NewErrorAlert()
	alert.SlackChannelID = channelID
	alert.CorrelationID = correlationID
	alert.Header = "Test Alert with All Fields"
	alert.HeaderWhenResolved = "Test Alert Resolved"
	alert.Text = "This is a test alert with all fields populated for comprehensive testing"
	alert.TextWhenResolved = "Issue has been resolved successfully"
	alert.FallbackText = "Test alert notification"
	alert.Author = "test-service"
	alert.Host = "test-host-01"
	alert.Footer = "Test footer information"
	alert.Link = "https://example.com/alert/123"
	alert.IconEmoji = ":alert:"
	alert.Username = "Test Alert Bot"
	alert.Client = "test-client"
	alert.Type = "test"
	alert.IssueFollowUpEnabled = true
	alert.AutoResolveSeconds = 300
	alert.NotificationDelaySeconds = 10
	alert.ArchivingDelaySeconds = 60
	alert.Severity = types.AlertError

	// Add fields
	alert.Fields = []*types.Field{
		{Title: "Environment", Value: "production"},
		{Title: "Service", Value: "api-gateway"},
		{Title: "Region", Value: "us-east-1"},
	}

	// Add escalation
	alert.Escalation = []*types.Escalation{
		{
			Severity:      types.AlertPanic,
			DelaySeconds:  300,
			SlackMentions: []string{"<!here>"},
		},
	}

	// Add webhooks
	alert.Webhooks = []*types.Webhook{
		{
			ID:               "restart",
			URL:              "https://example.com/webhook/restart",
			ButtonText:       "Restart Service",
			ButtonStyle:      types.WebhookButtonStyleDanger,
			AccessLevel:      types.WebhookAccessLevelChannelAdmins,
			DisplayMode:      types.WebhookDisplayModeOpenIssue,
			ConfirmationText: "Are you sure?",
			Payload: map[string]any{
				"action": "restart",
				"host":   "test-host-01",
			},
		},
	}

	// Add metadata
	alert.Metadata = map[string]any{
		"trace_id":   "trace-123-456",
		"request_id": "req-789-012",
		"version":    "1.2.3",
	}

	return alert
}
