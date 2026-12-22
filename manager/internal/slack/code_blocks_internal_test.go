package slack

import (
	"encoding/json"
	"strings"
	"testing"

	slackapi "github.com/slack-go/slack"
	"github.com/slackmgr/core/internal/models"
	"github.com/slackmgr/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// describeBlocks returns the text blocks in a short form: the text of sections, and code blocks as code(language):text,
// with links as [url|label].
func describeBlocks(t *testing.T, blocks []slackapi.Block) []string {
	t.Helper()

	result := make([]string, 0, len(blocks))

	for _, block := range blocks {
		switch b := block.(type) {
		case *slackapi.SectionBlock:
			result = append(result, b.Text.Text)
		case *slackapi.RichTextBlock:
			require.Len(t, b.Elements, 1)

			pre, ok := b.Elements[0].(*slackapi.RichTextPreformatted)
			require.True(t, ok)

			var s strings.Builder

			s.WriteString("code(" + pre.Language + "):")

			for _, e := range pre.Elements {
				switch e := e.(type) {
				case *slackapi.RichTextSectionTextElement:
					s.WriteString(e.Text)
				case *slackapi.RichTextSectionLinkElement:
					s.WriteString("[" + e.URL + "|" + e.Text + "]")
				default:
					require.Fail(t, "unexpected element")
				}
			}

			result = append(result, s.String())
		default:
			require.Fail(t, "unexpected block")
		}
	}

	return result
}

func TestGetTextBlocks_CodeBlocks(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		text string
		want []string
	}{
		"no code":                      {"*a*\n\n  b `c` &lt;", []string{"*a*\n\n  b `c` &lt;"}},
		"only code":                    {"```\na:\n  - b\n```", []string{"code():a:\n  - b"}},
		"indented first line":          {"```\n    a\n  b```", []string{"code():    a\n  b"}},
		"code on the fence line":       {"```a b```", []string{"code():a b"}},
		"code at the start":            {"```a```\nb", []string{"code():a", "b"}},
		"code at the end":              {"a:\n```\nb\n```\n", []string{"a:", "code():b"}},
		"several code blocks":          {"a ```b``` c\n```d```\n```e``` f", []string{"a", "code():b", "c", "code():d", "code():e", "f"}},
		"Windows line breaks":          {"```yaml\r\na:\r\n  b\r\n```", []string{"code(yaml):a:\r\n  b"}},
		"blank lines in code":          {"```\n\na\n\nb\n```", []string{"code():\na\n\nb"}},
		"unclosed fence":               {"a\n```\nb", []string{"a\n```\nb"}},
		"unclosed fence after code":    {"```a```\nb\n```\nc", []string{"code():a", "b\n```\nc"}},
		"empty code block":             {"a ``` ``` b", []string{"a ``` ``` b"}},
		"language":                     {"```yaml\na: 1\n```", []string{"code(yaml):a: 1"}},
		"language alias":               {"```YML\n  a: 1\n```", []string{"code(yaml):  a: 1"}},
		"unknown language is code":     {"```error\na\n```", []string{"code():error\na"}},
		"only a language is code":      {"```yaml\n```", []string{"code():yaml"}},
		"language on the same line":    {"```go build```", []string{"code():go build"}},
		"entities are decoded once":    {"```&lt;a&gt; &amp;amp; &amp;lt; &quot;```", []string{"code():<a> &amp; &lt; &quot;"}},
		"raw characters are kept":      {"```a < b && c > d <tag> *x* _y_```", []string{"code():a < b && c > d <tag> *x* _y_"}},
		"links":                        {"```see <https://a.no?b=1&amp;c=2|x &amp; y>, <https://b.no>```", []string{"code():see [https://a.no?b=1&c=2|x & y], [https://b.no|https://b.no]"}},
		"plain URLs":                   {"```a: \"https://a.no/?b=1&amp;c=2\", (http://b.no:80/x).```", []string{"code():a: \"[https://a.no/?b=1&c=2|https://a.no/?b=1&c=2]\", ([http://b.no:80/x|http://b.no:80/x])."}},
		"plain URL in escaped tag":     {"```&lt;https://a.no&gt; b```", []string{"code():<[https://a.no|https://a.no]> b"}},
		"invalid URLs are text":        {"```https://${HOST}/a https://a.no/%zz <https://$b|c>```", []string{"code():https://${HOST}/a https://a.no/%zz <https://$b|c>"}},
		"plain URL keeps language":     {"```yaml\na: https://a.no\n```", []string{"code(yaml):a: [https://a.no|https://a.no]"}},
		"labelled link, no language":   {"```yaml\na: <https://a.no|b>\n```", []string{"code():a: [https://a.no|b]"}},
		"mail link":                    {"```<mailto:a@b.no|a>```", []string{"code():[mailto:a@b.no|a]"}},
		"status emoji":                 {":status: ```:status:```", []string{":x:", "code()::x:"}},
		"user mention stays mrkdwn":    {"a ```<@U123>``` b ```c```", []string{"a ```<@U123>``` b", "code():c"}},
		"special mention stays mrkdwn": {"```<!here>```", []string{"```<!here>```"}},
		"muted mention stays mrkdwn":   {"```*@\u2060U123*```", []string{"```*@\u2060U123*```"}},
		"HTML comment is code":         {"```<!-- a -->```", []string{"code():<!-- a -->"}},
		"quoted code stays mrkdwn":     {"a\n> ```b```", []string{"a\n> ```b```"}},
		"escaped quote stays mrkdwn":   {"&gt;```b```", []string{"&gt;```b```"}},
		"formatted code stays mrkdwn":  {"*```b```*", []string{"*```b```*"}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, describeBlocks(t, getTextBlocks(tt.text, ":x:", postUpdateMethodNew)))
		})
	}
}

func TestGetTextBlocks_LongCodeBlocks(t *testing.T) {
	t.Parallel()

	line := "  key: value\n"
	code := strings.Repeat(line, 700)

	t.Run("a long code block is not split", func(t *testing.T) {
		t.Parallel()

		got := describeBlocks(t, getTextBlocks("a\n```\n"+code+"```\nb", ":x:", postUpdateMethodNew))
		assert.Equal(t, []string{"a", "code():" + strings.TrimSuffix(code, "\n"), "b"}, got)
	})

	t.Run("long text before a code block gets no fences", func(t *testing.T) {
		t.Parallel()

		got := describeBlocks(t, getTextBlocks(strings.Repeat("word ", 1000)+"```a```", ":x:", postUpdateMethodNew))
		require.Len(t, got, 3)
		assert.NotContains(t, got[0]+got[1], codeFence)
		assert.Equal(t, "code():a", got[2])
	})

	t.Run("a long code block in mrkdwn is closed and opened again, and keeps its indentation", func(t *testing.T) {
		t.Parallel()

		got := describeBlocks(t, getTextBlocks("a\n```\n<@U123>\n"+code+"```\nb", ":x:", postUpdateMethodNew))
		require.Greater(t, len(got), 2)

		for i, part := range got {
			assert.Equal(t, 2, strings.Count(part, codeFence))

			if i > 0 {
				assert.True(t, strings.HasPrefix(part, codeFence+"  key"), part[:20])
			}
		}

		assert.Equal(t, 700, strings.Count(strings.Join(got, "\n"), "  key: value"))
	})

	t.Run("too many code blocks are posted as mrkdwn", func(t *testing.T) {
		t.Parallel()

		got := describeBlocks(t, getTextBlocks(strings.Repeat("a ```b``` ", 900), ":x:", postUpdateMethodNew))
		assert.LessOrEqual(t, len(got), maxTextBlocks)
		assert.Equal(t, 900, strings.Count(strings.Join(got, " "), "b"))
		assert.NotContains(t, strings.Join(got, " "), "code()")
	})

	t.Run("a long token at the start of a code block in mrkdwn does not loop forever", func(t *testing.T) {
		t.Parallel()

		got := describeBlocks(t, getTextBlocks("```<"+strings.Repeat("a", 6000)+">``` ```<@U1>```", ":x:", postUpdateMethodNew))
		assert.NotEmpty(t, got)

		blocks := getMrkdwnBlocks("```<"+strings.Repeat("a", 6000)+">```", ":x:", false)
		assert.Len(t, blocks, 3)
	})
}

func TestGetTextBlocks_DeletedCodeBlock(t *testing.T) {
	t.Parallel()

	blocks := getTextBlocks("*a*\n```yaml\nb_c: *d <https://a.no|e>\n```", ":x:", postUpdateMethodUpdateDeleted)
	assert.Equal(t, []string{"~a~", "code():b_c: *d [https://a.no|e]"}, describeBlocks(t, blocks))

	body, err := json.Marshal(blocks[1])
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"rich_text","elements":[{"type":"rich_text_preformatted","border":0,"elements":[
		{"type":"text","text":"b_c: *d ","style":{"strike":true}},
		{"type":"link","url":"https://a.no","text":"e","style":{"strike":true}}]}]}`, string(body))
}

func TestClient_GetMessageBlocks_CodeBlockInResolvedText(t *testing.T) {
	t.Parallel()

	c := newUpdateTestClient(t, &fakeSlackAPI{})
	alert := types.Alert{Severity: types.AlertInfo, SlackChannelID: "C123", Text: "```a```", TextWhenResolved: "```b```"}
	issue := models.NewIssue(&models.Alert{Alert: alert}, &types.NoopLogger{})

	for _, method := range []postUpdateMethod{postUpdateMethodNew, postUpdateMethodUpdate} {
		blocks := c.getMessageBlocks(issue, models.ActionAlert, method)
		require.NotEmpty(t, blocks)
		assert.Equal(t, []string{"code():b"}, describeBlocks(t, blocks[:1]))
	}
}
