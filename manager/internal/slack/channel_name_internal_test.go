package slack

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"testing"

	slackapi "github.com/slack-go/slack"
	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// channelInfoSlackAPI is a [slackAPI] that returns a configured channel info result.
type channelInfoSlackAPI struct {
	slackAPI // Unused methods panic

	channel *slackapi.Channel
	err     error
}

func (c *channelInfoSlackAPI) GetChannelInfo(_ context.Context, _ string) (*slackapi.Channel, error) {
	return c.channel, c.err
}

// channelNameLogger is a [types.Logger] that records the levels of logged messages, also through WithField.
type channelNameLogger struct {
	types.NoopLogger

	mu     sync.Mutex
	levels []string
}

func (l *channelNameLogger) WithField(_ string, _ any) types.Logger   { return l }
func (l *channelNameLogger) WithFields(_ map[string]any) types.Logger { return l }
func (l *channelNameLogger) Info(_ string)                            { l.record("info") }
func (l *channelNameLogger) Infof(_ string, _ ...any)                 { l.record("info") }
func (l *channelNameLogger) Error(_ string)                           { l.record("error") }
func (l *channelNameLogger) Errorf(_ string, _ ...any)                { l.record("error") }

func (l *channelNameLogger) record(level string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.levels = append(l.levels, level)
}

func TestClient_GetChannelName(t *testing.T) {
	t.Parallel()

	timeoutErr := &url.Error{Op: "Post", URL: "https://slack.com/api/conversations.info", Err: context.DeadlineExceeded}

	tests := []struct {
		name       string
		channel    string
		api        *channelInfoSlackAPI
		want       string
		wantLevels []string
	}{
		{
			name:    "found",
			channel: "C1",
			api:     &channelInfoSlackAPI{channel: &slackapi.Channel{GroupConversation: slackapi.GroupConversation{Name: "alerts"}}},
			want:    "alerts",
		},
		{name: "empty channel ID", channel: "", api: &channelInfoSlackAPI{}, want: ""},
		{name: "channel not found", channel: "C1", api: &channelInfoSlackAPI{err: errors.New(internal.SlackErrChannelNotFound)}, want: ""},
		{name: "rate limited", channel: "C1", api: &channelInfoSlackAPI{err: fmt.Errorf("%w: conversations.info", internal.ErrRateLimitBackoff)}, want: "", wantLevels: []string{"info"}},
		{name: "context deadline exceeded", channel: "C1", api: &channelInfoSlackAPI{err: timeoutErr}, want: "", wantLevels: []string{"info"}},
		{name: "other error", channel: "C1", api: &channelInfoSlackAPI{err: errors.New("invalid_auth")}, want: "", wantLevels: []string{"error"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			logger := &channelNameLogger{}
			c := &Client{api: tc.api, logger: logger}

			assert.Equal(t, tc.want, c.GetChannelName(context.Background(), tc.channel))
			assert.Equal(t, tc.wantLevels, logger.levels)
		})
	}
}

func TestClient_DirectMessageUser(t *testing.T) {
	t.Parallel()

	im := &slackapi.Channel{GroupConversation: slackapi.GroupConversation{Conversation: slackapi.Conversation{IsIM: true, User: "U1"}}}

	tests := []struct {
		name     string
		channel  string
		api      *channelInfoSlackAPI
		wantUser string
		wantErr  bool
	}{
		{name: "direct message", channel: "D1", api: &channelInfoSlackAPI{channel: im}, wantUser: "U1"},
		{name: "channel", channel: "C1", api: &channelInfoSlackAPI{channel: &slackapi.Channel{GroupConversation: slackapi.GroupConversation{Name: "alerts"}}}},
		{name: "empty channel ID", channel: "", api: &channelInfoSlackAPI{}},
		{name: "channel not found", channel: "C1", api: &channelInfoSlackAPI{err: errors.New(internal.SlackErrChannelNotFound)}},
		{name: "other error", channel: "C1", api: &channelInfoSlackAPI{err: errors.New("invalid_auth")}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := &Client{api: tc.api, logger: &types.NoopLogger{}}

			user, err := c.DirectMessageUser(context.Background(), tc.channel)
			isDM, isDMErr := c.IsDirectMessage(context.Background(), tc.channel)

			if tc.wantErr {
				require.Error(t, err)
				require.Error(t, isDMErr)
			} else {
				require.NoError(t, err)
				require.NoError(t, isDMErr)
			}

			assert.Equal(t, tc.wantUser, user)
			assert.Equal(t, tc.wantUser != "", isDM)
		})
	}
}

// recipientSlackAPI is a [slackAPI] that returns a configured channel info and user info result.
type recipientSlackAPI struct {
	channelInfoSlackAPI

	user    *slackapi.User
	userErr error
}

func (r *recipientSlackAPI) GetUserInfo(_ context.Context, _ string) (*slackapi.User, error) {
	return r.user, r.userErr
}

func TestClient_DirectMessageRecipient(t *testing.T) {
	t.Parallel()

	im := &slackapi.Channel{GroupConversation: slackapi.GroupConversation{Conversation: slackapi.Conversation{IsIM: true, User: "U1"}}}
	channel := &slackapi.Channel{GroupConversation: slackapi.GroupConversation{Name: "alerts"}}

	tests := []struct {
		name     string
		api      *recipientSlackAPI
		wantUser string
		wantName string
		wantErr  bool
	}{
		{name: "direct message", api: &recipientSlackAPI{channelInfoSlackAPI: channelInfoSlackAPI{channel: im}, user: &slackapi.User{RealName: "Ada Lovelace"}}, wantUser: "U1", wantName: "Ada Lovelace"},
		{name: "channel", api: &recipientSlackAPI{channelInfoSlackAPI: channelInfoSlackAPI{channel: channel}}},
		{name: "channel info error", api: &recipientSlackAPI{channelInfoSlackAPI: channelInfoSlackAPI{err: errors.New("invalid_auth")}}, wantErr: true},
		{name: "user info error", api: &recipientSlackAPI{channelInfoSlackAPI: channelInfoSlackAPI{channel: im}, userErr: errors.New("user_not_found")}, wantUser: "U1", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := &Client{api: tc.api, logger: &types.NoopLogger{}}

			userID, name, err := c.DirectMessageRecipient(context.Background(), "D1")

			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, tc.wantUser, userID)
			assert.Equal(t, tc.wantName, name)
		})
	}
}

func TestUserName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		user *slackapi.User
		want string
	}{
		{name: "nil", user: nil, want: ""},
		{name: "real name", user: &slackapi.User{RealName: " Ada Lovelace ", Name: "ada"}, want: "Ada Lovelace"},
		{name: "profile real name", user: &slackapi.User{Profile: slackapi.UserProfile{RealName: "Ada Lovelace", DisplayName: "Ada"}}, want: "Ada Lovelace"},
		{name: "display name", user: &slackapi.User{Profile: slackapi.UserProfile{DisplayName: "Ada"}, Name: "ada"}, want: "Ada"},
		{name: "username", user: &slackapi.User{Name: "ada"}, want: "ada"},
		{name: "no name", user: &slackapi.User{}, want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, userName(tc.user))
		})
	}
}
