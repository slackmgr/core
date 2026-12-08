package models //nolint:testpackage // Internal test to access unexported fields

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const wj = "\u2060"

func TestSlackMentionKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		want []string
	}{
		{"none", "no mentions here", nil},
		{"explicit", "<@U1> <!here> <!subteam^S1|@team>", []string{"@u1", "!here", "!subteam^s1"}},
		{"plain handle", "@jane please look", []string{"@jane"}},
		{"plain handle after punctuation", "(@jane), [@john]; x:@bob", []string{"@jane", "@john", "@bob"}},
		{"trailing period is not part of the handle", "ask @jane.doe.", []string{"@jane.doe"}},
		{"plain special handles share the explicit key", "<!here> @here @Channel", []string{"!here", "!channel"}},
		{"case-insensitive and deduplicated", "@Jane @jane <@U1> <@u1>", []string{"@u1", "@jane"}},
		{"email address is not a handle", "mail jane@example.com", nil},
		{"handle inside a link is not a handle", "<https://example.com/@jane|profile>", nil},
		{"handle in inline code is not a handle", "run `@jane`", nil},
		{"neutralized handle is not a handle", "@" + wj + "jane", nil},
		{"lone @ is not a handle", "a @ b", nil},
		{"handle in a code block is not a handle", "see:\n```\n@Override\nvoid x()\n```\n@jane", []string{"@jane"}},
		{"handle inside inline code is not a handle", "run `npm i @types/node` now, @jane", []string{"@jane"}},
		{"unclosed code block does not hide handles", "```\n@jane", []string{"@jane"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, slackMentionKeys(tt.text))
		})
	}
}

func TestNeutralizeSlackMentions_PlainHandles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{"@jane", "@" + wj + "jane"},
		{"hi @jane, @here and <@U1>", "hi @" + wj + "jane, @" + wj + "here and *@\u2060U1*"},
		{"(@jane)", "(@" + wj + "jane)"},
		{"ask @jane.doe.", "ask @" + wj + "jane.doe."},
		{"mail jane@example.com", "mail jane@example.com"},
		{"@" + wj + "jane", "@" + wj + "jane"},
	}

	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, neutralizeSlackMentions(tt.in))
		})
	}
}

func TestReplacePlainHandles(t *testing.T) {
	t.Parallel()

	text := "@jane and (@oncall), `@code`, mail jane@example.com, @jane"

	assert.Equal(t, []string{"jane", "oncall", "jane"}, PlainHandles(text))

	got := ReplacePlainHandles(text, func(handle string) (string, bool) {
		if handle == "oncall" {
			return "<!subteam^S1>", true
		}

		return "", false
	})
	assert.Equal(t, "@jane and (<!subteam^S1>), `@code`, mail jane@example.com, @jane", got)

	assert.Equal(t, "no handles", ReplacePlainHandles("no handles", func(string) (string, bool) { return "x", true }))
}

func TestNeutralizeSlackMentions_Code(t *testing.T) {
	t.Parallel()

	in := "```\n@Override\n```\n`@x` @jane"
	assert.Equal(t, "```\n@Override\n```\n`@x` @"+wj+"jane", neutralizeSlackMentions(in))
}

func newMentionTestIssue(text string) *Issue {
	return &Issue{LastAlert: &Alert{Alert: types.Alert{Text: text}}}
}

func TestSlackMentionHandling_PlainHandles(t *testing.T) {
	t.Parallel()

	t.Run("plain handles are neutralized in other fields", func(t *testing.T) {
		t.Parallel()

		issue := &Issue{LastAlert: &Alert{Alert: types.Alert{
			Footer: "by @jane",
			Author: "@john",
			Host:   "@here",
			Fields: []*types.Field{{Title: "@jane", Value: "ping @channel"}},
			Text:   "@jane",
		}}}
		issue.sanitizeSlackMentions(false)

		assert.Equal(t, "by @"+wj+"jane", issue.LastAlert.Footer)
		assert.Equal(t, "@"+wj+"john", issue.LastAlert.Author)
		assert.Equal(t, "@"+wj+"here", issue.LastAlert.Host)
		assert.Equal(t, "@"+wj+"jane", issue.LastAlert.Fields[0].Title)
		assert.Equal(t, "ping @"+wj+"channel", issue.LastAlert.Fields[0].Value)
		assert.Equal(t, "@jane", issue.LastAlert.Text)
	})

	t.Run("plain everyone is never allowed in the text", func(t *testing.T) {
		t.Parallel()

		issue := newMentionTestIssue("hi @everyone and @here")
		issue.sanitizeSlackMentions(false)

		assert.Equal(t, "hi @"+wj+"everyone and @here", issue.LastAlert.Text)
		assert.NotContains(t, issue.SlackMentionTimes, mentionKeyEveryone)
	})

	t.Run("plain handles are muted", func(t *testing.T) {
		t.Parallel()

		issue := newMentionTestIssue("@jane @here look")
		issue.sanitizeSlackMentions(false)
		assert.Equal(t, "@jane @here look", issue.LastAlert.Text)
		assert.True(t, issue.LastAlertHasActiveMentions())

		issue.LastAlert.Text = "@jane @here look"
		issue.sanitizeSlackMentions(false)
		assert.Equal(t, "@"+wj+"jane @"+wj+"here look", issue.LastAlert.Text)
		assert.False(t, issue.LastAlertHasActiveMentions())
	})

	t.Run("plain and explicit forms of a special mention are muted together", func(t *testing.T) {
		t.Parallel()

		issue := newMentionTestIssue("<!here>")
		issue.sanitizeSlackMentions(false)

		issue.LastAlert.Text = "@here"
		issue.sanitizeSlackMentions(false)
		assert.Equal(t, "@"+wj+"here", issue.LastAlert.Text)
	})
}

func TestSlackMentionHandling_PerMentionMuting(t *testing.T) {
	t.Parallel()

	t.Run("escalation mentions do not reset the muting of body mentions", func(t *testing.T) {
		t.Parallel()

		// The body mentions <@A>. An escalation appends <@B>, and later alerts reset the text to the body.
		issue := newMentionTestIssue("body <@A>")
		issue.sanitizeSlackMentions(false)
		assert.Equal(t, "body <@A>", issue.LastAlert.Text)

		issue.LastAlert.Text = "body <@A>\n*Att:* <@B>"
		issue.sanitizeSlackMentions(false)
		assert.Equal(t, "body *@\u2060A*\n*Att:* <@B>", issue.LastAlert.Text, "only the new escalation mention notifies")

		issue.LastAlert.Text = "body <@A>"
		issue.sanitizeSlackMentions(false)
		assert.Equal(t, "body *@\u2060A*", issue.LastAlert.Text)

		issue.LastAlert.Text = "body <@A>\n*Att:* <@B>"
		issue.sanitizeSlackMentions(false)
		assert.Equal(t, "body *@\u2060A*\n*Att:* *@\u2060B*", issue.LastAlert.Text)
	})

	t.Run("mentions notify again after the muting threshold", func(t *testing.T) {
		t.Parallel()

		issue := newMentionTestIssue("<@A> <@B>")
		issue.SlackMentionTimes = map[string]time.Time{
			"@a": time.Now().Add(-mentionMutingThreshold - time.Minute),
			"@b": time.Now(),
		}
		issue.sanitizeSlackMentions(false)

		assert.Equal(t, "<@A> *@\u2060B*", issue.LastAlert.Text)
		assert.WithinDuration(t, time.Now(), issue.SlackMentionTimes["@a"], time.Minute)
	})

	t.Run("expired entries are removed", func(t *testing.T) {
		t.Parallel()

		issue := newMentionTestIssue("no mentions")
		issue.SlackMentionTimes = map[string]time.Time{
			"@old":   time.Now().Add(-mentionMutingThreshold - time.Minute),
			"@fresh": time.Now(),
		}
		issue.sanitizeSlackMentions(false)

		assert.Equal(t, []string{"@fresh"}, mapKeys(issue.SlackMentionTimes))
	})

	t.Run("skipMuting allows all mentions", func(t *testing.T) {
		t.Parallel()

		issue := newMentionTestIssue("<@A> @jane")
		issue.sanitizeSlackMentions(false)

		issue.LastAlert.Text = "<@A> @jane"
		issue.sanitizeSlackMentions(true)
		assert.Equal(t, "<@A> @jane", issue.LastAlert.Text)
	})
}

func TestSlackMentionHandling_LegacyState(t *testing.T) {
	t.Parallel()

	t.Run("recent legacy state mutes its mentions", func(t *testing.T) {
		t.Parallel()

		issue := newMentionTestIssue("<!here> <@bar> <@new>")
		issue.LastSlackMention = "<!here>,<@bar>"
		issue.LastSlackMentionTime = time.Now()
		issue.sanitizeSlackMentions(false)

		assert.Equal(t, "*@\u2060here* *@\u2060bar* <@new>", issue.LastAlert.Text)
		assert.Empty(t, issue.LastSlackMention)
		assert.True(t, issue.LastSlackMentionTime.IsZero())
		assert.ElementsMatch(t, []string{"!here", "@bar", "@new"}, mapKeys(issue.SlackMentionTimes))
	})

	t.Run("expired legacy state does not mute", func(t *testing.T) {
		t.Parallel()

		issue := newMentionTestIssue("<!here>")
		issue.LastSlackMention = "<!here>"
		issue.LastSlackMentionTime = time.Now().Add(-2 * mentionMutingThreshold)
		issue.sanitizeSlackMentions(false)

		assert.Equal(t, "<!here>", issue.LastAlert.Text)
		assert.Empty(t, issue.LastSlackMention)
	})

	t.Run("legacy JSON is read", func(t *testing.T) {
		t.Parallel()

		var issue Issue
		require.NoError(t, json.Unmarshal([]byte(`{"lastSlackMention":"<!here>","lastSlackMentionTime":"2026-01-02T03:04:05Z"}`), &issue))
		assert.Equal(t, "<!here>", issue.LastSlackMention)
		assert.Equal(t, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), issue.LastSlackMentionTime)
	})

	t.Run("migrated state is not written as legacy JSON", func(t *testing.T) {
		t.Parallel()

		issue := newMentionTestIssue("<!here>")
		issue.sanitizeSlackMentions(false)

		data, err := json.Marshal(issue)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "lastSlackMention")
		assert.Contains(t, string(data), `"slackMentionTimes":{"!here":`)
	})
}

func mapKeys(m map[string]time.Time) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}

	return keys
}

func TestMutedMentionIDs(t *testing.T) {
	t.Parallel()

	text := neutralizeSlackMentions("<@U1> <@U2> <@U1> <!subteam^S1> <!here> <@U3|Label> @jane <!subteam^S1|@team>")

	users, groups := MutedMentionIDs(text)
	assert.Equal(t, []string{"U1", "U2"}, users)
	assert.Equal(t, []string{"S1"}, groups)

	users, groups = MutedMentionIDs("no markers *U1* @" + wj + "U1")
	assert.Empty(t, users)
	assert.Empty(t, groups)
}

func TestReplaceMutedMentionNames(t *testing.T) {
	t.Parallel()

	text := neutralizeSlackMentions("ping <@U1>, <@U2>, <@U3> and <!subteam^S1> <!subteam^S2> <!here>")
	userNames := map[string]string{"U1": "Jane Doe", "U2": "A <b> & *c*", "U3": " "}
	groupHandles := map[string]string{"S1": "oncall"}

	got := ReplaceMutedMentionNames(text, userNames, groupHandles)

	assert.Equal(t, "ping *@"+wj+"Jane Doe*, *@"+wj+"A &lt;b&gt; &amp; c*, *@"+wj+"U3* and *@"+wj+"oncall* *@"+wj+"subteam^S2* *@"+wj+"here*", got)
	assert.Empty(t, slackMentionKeys(got), "names do not notify")
}
