package slack

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	slackapi "github.com/slack-go/slack"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertWithinSlackLimits asserts that the blocks are within the limits documented by Slack.
func assertWithinSlackLimits(t *testing.T, blocks []slackapi.Block) {
	t.Helper()

	assertText := func(text string, maxLength int) {
		assert.NotEmpty(t, strings.TrimSpace(text))
		assert.LessOrEqual(t, utf8.RuneCountInString(text), maxLength)
	}

	assert.LessOrEqual(t, len(blocks), 50)

	for _, block := range blocks {
		switch b := block.(type) {
		case *slackapi.HeaderBlock:
			assertText(b.Text.Text, 150)
		case *slackapi.SectionBlock:
			if b.Text != nil {
				assertText(b.Text.Text, 3000)
			}

			assert.LessOrEqual(t, len(b.Fields), 10)

			for _, f := range b.Fields {
				assertText(f.Text, 2000)
			}
		case *slackapi.ContextBlock:
			for _, e := range b.ContextElements.Elements {
				if text, ok := e.(*slackapi.TextBlockObject); ok {
					assertText(text.Text, 3000)
				}
			}
		}
	}
}

// TestClient_GetMessageBlocks_SlackLimits checks that alerts accepted by the alert validation are always rendered
// within the limits of Slack, which otherwise rejects the whole post.
func TestClient_GetMessageBlocks_SlackLimits(t *testing.T) {
	t.Parallel()

	c := newUpdateTestClient(t, &fakeSlackAPI{})

	fields := make([]*types.Field, types.MaxFieldCount)
	for i := range fields {
		fields[i] = &types.Field{Title: strings.Repeat("ø", 100), Value: strings.Repeat("@a ", 100)}
	}

	tests := map[string]types.Alert{
		"max fields":                   {Header: "a", Fields: fields},
		"max link":                     {Header: "a", Link: "https://example.com/" + strings.Repeat("a", types.MaxLinkLength-20)},
		"status placeholders in title": {Header: strings.Repeat(":status:", 16)},
		"mentions in title":            {Header: strings.Repeat("@a ", 43)},
		"status placeholders in text":  {Text: strings.Repeat(":status:", 1250)},
		"everyone in text":             {Text: strings.Repeat("@everyone ", 1000)},
		"text without breaks":          {Text: strings.Repeat("a", types.MaxTextLength)},
		"multi-byte text":              {Text: strings.Repeat("😀", types.MaxTextLength)},
		"many lines":                   {Text: strings.Repeat("a\n", 5000)},
		"code block":                   {Text: "```" + strings.Repeat("a b\n", 2400) + "```"},
		"many code blocks":             {Text: strings.Repeat("a ```b``` ", 1000), Fields: fields},
		"30 text blocks":               {Text: strings.Repeat("a ```b``` ", 15), Fields: fields},
		"only formatting characters":   {Text: "***"},
		"max footer, author and host":  {Header: "a", Footer: strings.Repeat("@a ", 300), Author: strings.Repeat("@a ", 100), Host: strings.Repeat("@a ", 100)},
	}

	for name, alert := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for _, severity := range []types.AlertSeverity{types.AlertError, types.AlertInfo} {
				a := alert
				a.Fields = nil

				for _, f := range alert.Fields {
					field := *f
					a.Fields = append(a.Fields, &field)
				}

				a.Severity = severity
				a.SlackChannelID = "C123"
				a.HeaderWhenResolved = a.Header
				a.TextWhenResolved = a.Text
				a.Clean()
				require.NoError(t, a.Validate())

				issue := models.NewIssue(&models.Alert{Alert: a}, &types.NoopLogger{})

				for _, method := range []postUpdateMethod{postUpdateMethodNew, postUpdateMethodUpdateDeleted} {
					assertWithinSlackLimits(t, c.getMessageBlocks(issue, models.ActionAlert, method))
				}
			}
		})
	}
}

func TestClient_GetMessageBlocks_SplitsFields(t *testing.T) {
	t.Parallel()

	c := newUpdateTestClient(t, &fakeSlackAPI{})
	issue := newUpdateTestIssue("a", "ts-a")

	for range 11 {
		issue.LastAlert.Fields = append(issue.LastAlert.Fields, &types.Field{Title: "t", Value: "v"})
	}

	var counts []int

	for _, block := range c.getMessageBlocks(issue, models.ActionAlert, postUpdateMethodNew) {
		if section, ok := block.(*slackapi.SectionBlock); ok && len(section.Fields) > 0 {
			counts = append(counts, len(section.Fields))
		}
	}

	assert.Equal(t, []int{10, 1}, counts)
}

func TestGetTextBlocks(t *testing.T) {
	t.Parallel()

	texts := func(blocks []slackapi.Block) []string {
		result := make([]string, 0, len(blocks))

		for _, block := range blocks {
			section, ok := block.(*slackapi.SectionBlock)
			require.True(t, ok)

			result = append(result, section.Text.Text)
		}

		return result
	}

	t.Run("deleted text has strikethrough, and keeps underscores in the status emoji", func(t *testing.T) {
		t.Parallel()

		blocks := getTextBlocks(":status: *foo* _bar_\n\nbaz", ":no_bell:", postUpdateMethodUpdateDeleted)
		assert.Equal(t, []string{"~:no_bell: foo bar~\n\n~baz~"}, texts(blocks))
	})

	t.Run("long deleted text is split, with strikethrough on each part", func(t *testing.T) {
		t.Parallel()

		parts := texts(getTextBlocks(strings.Repeat("word ", 1000), ":x:", postUpdateMethodUpdateDeleted))
		require.Len(t, parts, 2)

		for _, part := range parts {
			assert.True(t, strings.HasPrefix(part, "~word") && strings.HasSuffix(part, "word~"), part)
		}

		assert.Equal(t, 1000, strings.Count(strings.Join(parts, ""), "word"), "no text is lost")
	})

	t.Run("status emojis are inserted before the split, so no text is lost", func(t *testing.T) {
		t.Parallel()

		parts := texts(getTextBlocks(strings.Repeat(":status: ", 300), ":information_source:", postUpdateMethodNew))
		assert.Greater(t, len(parts), 1)
		assert.Equal(t, 300, strings.Count(strings.Join(parts, " "), ":information_source:"))
	})
}

func TestTruncateText(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "øøøøø", truncateText("øøøøø", 5))
	assert.Equal(t, "øø...", truncateText("øøøøøø", 5))
	assert.Equal(t, "a...", truncateText("a     b", 5))
}

func TestClient_ResolveMutedMentionNames_TruncatesText(t *testing.T) {
	t.Parallel()

	api := &namesFakeAPI{users: map[string]*slackapi.User{"U1": {RealName: strings.Repeat("a", 80)}}}
	c := newNamesTestClient(t, api)
	text := newMrkdwnTextBlock(strings.Repeat("*@\u2060U1* ", 300))

	c.resolveMutedMentionNames(context.Background(), []slackapi.Block{slackapi.NewSectionBlock(text, nil, nil)}, "")

	assert.Equal(t, 3000, utf8.RuneCountInString(text.Text))
}
