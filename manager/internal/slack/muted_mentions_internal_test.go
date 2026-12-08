package slack

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	slackapi "github.com/slack-go/slack"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// namesFakeAPI is a [slackAPI] that answers user and user group lookups. Other methods panic.
type namesFakeAPI struct {
	slackAPI

	users      map[string]*slackapi.User
	groups     map[string]string
	groupsErr  error
	userCalls  atomic.Int32
	groupCalls atomic.Int32
}

func (f *namesFakeAPI) GetUserInfo(_ context.Context, userID string) (*slackapi.User, error) {
	f.userCalls.Add(1)

	if user, ok := f.users[userID]; ok {
		return user, nil
	}

	return nil, errors.New("user_not_found")
}

func (f *namesFakeAPI) ListUserGroupHandles(_ context.Context) (map[string]string, error) {
	f.groupCalls.Add(1)
	return f.groups, f.groupsErr
}

func newNamesTestClient(t *testing.T, api *namesFakeAPI) *Client {
	t.Helper()

	c := newUpdateTestClient(t, &fakeSlackAPI{})
	c.api = api

	return c
}

// fallbackTextOf returns the fallback (notification) text set by the message options.
func fallbackTextOf(t *testing.T, options []slackapi.MsgOption) string {
	t.Helper()

	_, values, err := slackapi.UnsafeApplyMsgOptions("", updateTestChannel, "", options...)
	require.NoError(t, err)

	return values.Get("text")
}

func TestResolveMutedMentionNames(t *testing.T) {
	t.Parallel()

	const wj = "\u2060"

	api := &namesFakeAPI{
		users: map[string]*slackapi.User{
			"U1": {ID: "U1", Name: "jane", RealName: "Jane Doe", Profile: slackapi.UserProfile{DisplayName: "jane.d"}},
			"U2": {ID: "U2", Name: "john", RealName: "John Smith"},
		},
		groups: map[string]string{"S1": "oncall"},
	}
	c := newNamesTestClient(t, api)

	blocks := []slackapi.Block{
		slackapi.NewSectionBlock(newMrkdwnTextBlock("hi *@"+wj+"U1* *@"+wj+"U2* *@"+wj+"U9* *@"+wj+"subteam^S1* *@"+wj+"here*"), []*slackapi.TextBlockObject{newMrkdwnTextBlock("field *@" + wj + "U2*")}, nil),
		slackapi.NewContextBlock("", newMrkdwnTextBlock("footer *@"+wj+"U1*")),
		slackapi.NewHeaderBlock(newPlainTextTextBlock("header *@" + wj + "U1*")),
	}

	fallback := c.resolveMutedMentionNames(t.Context(), blocks, "fallback *@"+wj+"U1*")

	section, ok := blocks[0].(*slackapi.SectionBlock)
	require.True(t, ok)
	context, ok := blocks[1].(*slackapi.ContextBlock)
	require.True(t, ok)
	header, ok := blocks[2].(*slackapi.HeaderBlock)
	require.True(t, ok)
	footer, ok := context.ContextElements.Elements[0].(*slackapi.TextBlockObject)
	require.True(t, ok)

	assert.Equal(t, "hi *@"+wj+"jane.d* *@"+wj+"John Smith* *@"+wj+"U9* *@"+wj+"oncall* *@"+wj+"here*", section.Text.Text)
	assert.Equal(t, "field *@"+wj+"John Smith*", section.Fields[0].Text)
	assert.Equal(t, "footer *@"+wj+"jane.d*", footer.Text)
	assert.Equal(t, "header *@"+wj+"U1*", header.Text.Text, "the header is not changed")
	assert.Equal(t, "fallback *@"+wj+"jane.d*", fallback)
	assert.Equal(t, int32(3), api.userCalls.Load(), "each user is looked up once")
	assert.Equal(t, int32(1), api.groupCalls.Load())
}

func TestResolveMutedMentionNames_NoMarkers(t *testing.T) {
	t.Parallel()

	api := &namesFakeAPI{}
	c := newNamesTestClient(t, api)

	blocks := []slackapi.Block{slackapi.NewSectionBlock(newMrkdwnTextBlock("no muted mentions <@U1> *bold*"), nil, nil)}

	assert.Equal(t, "fallback", c.resolveMutedMentionNames(t.Context(), blocks, "fallback"))
	assert.Zero(t, api.userCalls.Load())
	assert.Zero(t, api.groupCalls.Load())
}

func TestResolveMutedMentionNames_GroupLookupFails(t *testing.T) {
	t.Parallel()

	const wj = "\u2060"

	api := &namesFakeAPI{groupsErr: errors.New("ratelimited")}
	c := newNamesTestClient(t, api)

	blocks := []slackapi.Block{slackapi.NewSectionBlock(newMrkdwnTextBlock("*@"+wj+"subteam^S1*"), nil, nil)}
	c.resolveMutedMentionNames(t.Context(), blocks, "")

	section, ok := blocks[0].(*slackapi.SectionBlock)
	require.True(t, ok)
	assert.Equal(t, "*@"+wj+"subteam^S1*", section.Text.Text, "the marker is kept")
}

func TestGetMessageOptionsBlocks_MutedMentionNames(t *testing.T) {
	t.Parallel()

	api := &namesFakeAPI{users: map[string]*slackapi.User{"U1": {ID: "U1", RealName: "Jane Doe"}}}
	c := newNamesTestClient(t, api)

	issue := newUpdateTestIssue("a", "ts-a")
	issue.LastAlert.Alert = types.Alert{
		SlackChannelID: updateTestChannel,
		Header:         "h",
		Text:           "text",
		Footer:         "by *@\u2060U1*",
		FallbackText:   "fallback *@\u2060U1*",
		Severity:       types.AlertError,
	}

	options, fingerprint := c.getMessageOptionsBlocks(t.Context(), issue, models.ActionAlert, postUpdateMethodUpdate)
	assert.Equal(t, "fallback *@\u2060Jane Doe*", fallbackTextOf(t, options))
	assert.Equal(t, int32(1), api.userCalls.Load(), "the footer and the fallback text share the lookup")

	// The fingerprint does not depend on the names: it is the same when the lookup fails.
	failing := newNamesTestClient(t, &namesFakeAPI{})
	_, failingFingerprint := failing.getMessageOptionsBlocks(t.Context(), issue, models.ActionAlert, postUpdateMethodUpdate)
	assert.Equal(t, fingerprint, failingFingerprint)
}
