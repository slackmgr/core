package internal

import (
	"testing"

	"github.com/slack-go/slack"
	"github.com/stretchr/testify/assert"
)

func TestLoggableResponse(t *testing.T) {
	t.Parallel()

	user := &slack.User{ID: "U1", Name: "jane", Profile: slack.UserProfile{Email: "jane@example.com", Phone: "123"}}
	channel := &slack.Channel{GroupConversation: slack.GroupConversation{Name: "alerts"}}

	tests := []struct {
		name   string
		action string
		value  any
		want   any
	}{
		{"user from users.lookupByEmail is reduced to its ID", "users.lookupByEmail", user, map[string]string{"id": "U1"}},
		{"user from users.info is reduced to its ID", "users.info", user, map[string]string{"id": "U1"}},
		{"nil user", "users.info", (*slack.User)(nil), nil},
		{"other values of personal data actions are dropped", "users.info", "something", nil},
		{"other actions are logged as they are", "conversations.info", channel, channel},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, loggableResponse(tt.action, tt.value))
		})
	}
}
