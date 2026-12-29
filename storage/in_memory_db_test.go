package storage_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/slackmgr/core/manager"
	"github.com/slackmgr/core/storage"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ manager.DB = (*storage.InMemoryDB)(nil)

type memIssue struct {
	ID       string `json:"id"`
	Channel  string `json:"channel"`
	Corr     string `json:"corr"`
	Post     string `json:"post"`
	Archived bool   `json:"archived"`
	err      error
}

func (i *memIssue) ChannelID() string        { return i.Channel }
func (i *memIssue) UniqueID() string         { return i.ID }
func (i *memIssue) GetCorrelationID() string { return i.Corr }
func (i *memIssue) IsOpen() bool             { return !i.Archived }
func (i *memIssue) CurrentPostID() string    { return i.Post }

func (i *memIssue) MarshalJSON() ([]byte, error) {
	type alias memIssue

	if i.err != nil {
		return nil, i.err
	}

	return json.Marshal((*alias)(i))
}

type memMapping struct {
	Channel string `json:"channel"`
	Corr    string `json:"corr"`
	Target  string `json:"target"`
	err     error
}

func (m *memMapping) ChannelID() string        { return m.Channel }
func (m *memMapping) UniqueID() string         { return m.Channel + "-" + m.Corr }
func (m *memMapping) GetCorrelationID() string { return m.Corr }

func (m *memMapping) MarshalJSON() ([]byte, error) {
	type alias memMapping

	if m.err != nil {
		return nil, m.err
	}

	return json.Marshal((*alias)(m))
}

func TestInMemoryDB_Alerts(t *testing.T) {
	t.Parallel()

	db := storage.NewInMemoryDB()
	require.NoError(t, db.Init(t.Context(), false))

	alert := types.NewErrorAlert()
	require.NoError(t, db.SaveAlert(t.Context(), alert))
	require.NoError(t, db.SaveAlert(t.Context(), alert), "saving again")
	require.Error(t, db.SaveAlert(t.Context(), nil))

	alert.Metadata = map[string]any{"invalid": func() {}}
	require.Error(t, db.SaveAlert(t.Context(), alert), "cannot be marshalled")
}

func TestInMemoryDB_FindIssues(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := storage.NewInMemoryDB()
	issue := &memIssue{ID: "1", Channel: "C1", Corr: "service-10", Post: "p1"}
	require.NoError(t, db.SaveIssues(ctx))
	require.NoError(t, db.SaveIssues(ctx, issue, &memIssue{ID: "2", Channel: "C1", Corr: "old", Post: "p2", Archived: true}))

	id, body, err := db.FindOpenIssueByCorrelationID(ctx, "C1", "service-10")
	require.NoError(t, err)
	assert.Equal(t, "1", id)
	assert.JSONEq(t, `{"id":"1","channel":"C1","corr":"service-10","post":"p1","archived":false}`, string(body))

	for _, key := range [][2]string{{"C1", "service-1"}, {"C2", "service-10"}, {"C1", "old"}} {
		id, body, err = db.FindOpenIssueByCorrelationID(ctx, key[0], key[1])
		require.NoError(t, err)
		assert.Empty(t, id, key)
		assert.Nil(t, body, key)
	}

	// Archived issues can be found by post ID.
	id, body, err = db.FindIssueBySlackPostID(ctx, "C1", "p2")
	require.NoError(t, err)
	assert.Equal(t, "2", id)
	assert.NotNil(t, body)

	// Saving again replaces the issue.
	issue.Post = "p3"
	require.NoError(t, db.SaveIssue(ctx, issue))

	id, body, err = db.FindIssueBySlackPostID(ctx, "C1", "p1")
	require.NoError(t, err)
	assert.Empty(t, id)
	assert.Nil(t, body)

	id, _, err = db.FindIssueBySlackPostID(ctx, "C1", "p3")
	require.NoError(t, err)
	assert.Equal(t, "1", id)

	// Two open issues with the same correlation ID make the lookup fail.
	require.NoError(t, db.SaveIssue(ctx, &memIssue{ID: "3", Channel: "C1", Corr: "service-10"}))
	_, _, err = db.FindOpenIssueByCorrelationID(ctx, "C1", "service-10")
	require.Error(t, err)
}

func TestInMemoryDB_InvalidIssueArguments(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := storage.NewInMemoryDB()
	invalid := &memIssue{ID: "1", Channel: "C2", err: assert.AnError}

	require.Error(t, db.SaveIssue(ctx, nil))
	require.ErrorIs(t, db.SaveIssue(ctx, invalid), assert.AnError)
	require.ErrorIs(t, db.SaveIssues(ctx, invalid), assert.AnError)
	require.ErrorIs(t, db.MoveIssue(ctx, invalid, "C1", "C2"), assert.AnError)

	for _, key := range [][2]string{{"", "x"}, {"C1", ""}} {
		_, _, err := db.FindOpenIssueByCorrelationID(ctx, key[0], key[1])
		require.Error(t, err)

		_, _, err = db.FindIssueBySlackPostID(ctx, key[0], key[1])
		require.Error(t, err)
	}
}

func TestInMemoryDB_OpenIssuesAndActiveChannels(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := storage.NewInMemoryDB()
	c2 := &memIssue{ID: "3", Channel: "C2", Corr: "c"}

	require.NoError(t, db.SaveIssues(ctx,
		&memIssue{ID: "1", Channel: "C1", Corr: "a"},
		&memIssue{ID: "2", Channel: "C1", Corr: "b"},
		c2,
		&memIssue{ID: "4", Channel: "C3", Corr: "d", Archived: true},
	))

	channels, err := db.FindActiveChannels(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"C1", "C2"}, channels)

	issues, err := db.LoadOpenIssuesInChannel(ctx, "C1")
	require.NoError(t, err)
	assert.Len(t, issues, 2)
	assert.Contains(t, issues, "1")
	assert.Contains(t, issues, "2")

	c2.Archived = true
	require.NoError(t, db.SaveIssue(ctx, c2))

	channels, err = db.FindActiveChannels(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"C1"}, channels)

	require.NoError(t, db.DropAllData(ctx))

	channels, err = db.FindActiveChannels(ctx)
	require.NoError(t, err)
	assert.Empty(t, channels)
}

func TestInMemoryDB_MoveIssue(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := storage.NewInMemoryDB()
	issue := &memIssue{ID: "1", Channel: "C1", Corr: "a"}
	require.NoError(t, db.SaveIssue(ctx, issue))

	require.Error(t, db.MoveIssue(ctx, nil, "C1", "C2"))
	require.Error(t, db.MoveIssue(ctx, issue, "C1", "C1"), "same channel")
	require.Error(t, db.MoveIssue(ctx, issue, "C1", "C2"), "issue channel is not the target channel")

	issue.Channel = "C2"
	require.NoError(t, db.MoveIssue(ctx, issue, "C1", "C2"))

	id, _, err := db.FindOpenIssueByCorrelationID(ctx, "C1", "a")
	require.NoError(t, err)
	assert.Empty(t, id)

	id, _, err = db.FindOpenIssueByCorrelationID(ctx, "C2", "a")
	require.NoError(t, err)
	assert.Equal(t, "1", id)

	// An issue that is not stored is created in the target channel.
	require.NoError(t, db.MoveIssue(ctx, &memIssue{ID: "2", Channel: "C2", Corr: "b"}, "C1", "C2"))

	id, _, err = db.FindOpenIssueByCorrelationID(ctx, "C2", "b")
	require.NoError(t, err)
	assert.Equal(t, "2", id)
}

func TestInMemoryDB_MoveMappings(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := storage.NewInMemoryDB()

	body, err := db.FindMoveMapping(ctx, "C1", "a")
	require.NoError(t, err)
	assert.Nil(t, body)

	for _, target := range []string{"C2", "C3"} {
		require.NoError(t, db.SaveMoveMapping(ctx, &memMapping{Channel: "C1", Corr: "a", Target: target}))

		body, err = db.FindMoveMapping(ctx, "C1", "a")
		require.NoError(t, err)
		assert.JSONEq(t, `{"channel":"C1","corr":"a","target":"`+target+`"}`, string(body))
	}

	for range 2 { // Deleting a mapping that does not exist is not an error.
		require.NoError(t, db.DeleteMoveMapping(ctx, "C1", "a"))

		body, err = db.FindMoveMapping(ctx, "C1", "a")
		require.NoError(t, err)
		assert.Nil(t, body)
	}

	require.Error(t, db.SaveMoveMapping(ctx, nil))
	require.ErrorIs(t, db.SaveMoveMapping(ctx, &memMapping{err: assert.AnError}), assert.AnError)

	_, err = db.FindMoveMapping(ctx, "", "a")
	require.Error(t, err)
	_, err = db.FindMoveMapping(ctx, "C1", "")
	require.Error(t, err)
}

func TestInMemoryDB_ChannelProcessingState(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := storage.NewInMemoryDB()

	found, err := db.FindChannelProcessingState(ctx, "C1")
	require.NoError(t, err)
	assert.Nil(t, found)
	require.Error(t, db.SaveChannelProcessingState(ctx, nil))

	state := storage.NewChannelProcessingState("C1")
	state.LastProcessed = time.Now()
	state.OpenIssues = 7
	require.NoError(t, db.SaveChannelProcessingState(ctx, state))

	found, err = db.FindChannelProcessingState(ctx, "C1")
	require.NoError(t, err)
	assert.Equal(t, state, found)

	// The stored state is a copy.
	state.OpenIssues, found.OpenIssues = 1, 2

	found, err = db.FindChannelProcessingState(ctx, "C1")
	require.NoError(t, err)
	assert.Equal(t, 7, found.OpenIssues)
}
