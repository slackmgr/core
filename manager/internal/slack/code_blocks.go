package slack

import (
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/slack-go/slack"
)

const (
	codeFence = "```"

	// maxTextBlocks is the maximum number of blocks for the alert text when code blocks are posted as rich text. It
	// leaves room for the other blocks of an issue post, within Slack's limit of 50 blocks per message.
	maxTextBlocks = 30

	// maxCodeBlockLength is the maximum number of characters in a rich text code block. Slack does not document a
	// limit. This length (the maximum length of an alert text) is verified to be accepted.
	maxCodeBlockLength = 10000
)

var (
	// codeBlockRegex matches a closed code block. Group 1 is the code.
	codeBlockRegex = regexp.MustCompile("(?s)```(.*?)```")

	// codeLinkRegex matches a mrkdwn link (group 1 is the URL, group 2 the optional label), or a plain URL (group 3).
	codeLinkRegex = regexp.MustCompile(`<((?:https?://|mailto:)[^<>|\s]+)(?:\|([^<>\n]*))?>|\b(https?://[^\s<>|"'` + "`" + `]+)`)

	// linkHostRegex matches the hosts that are linked. Others, such as ${HOST}, are most likely not real URLs.
	linkHostRegex = regexp.MustCompile(`^[A-Za-z0-9.-]+(?::[0-9]+)?$`)

	// codeMentionRegex matches what only works in mrkdwn: mentions, channel links and dates, and muted mention markers
	// (a word joiner after an @).
	codeMentionRegex = regexp.MustCompile(`(?i)<(?:@[^<>\s]|#C|!(?:here|channel|group|everyone|subteam\^|date\^))[^<>]*>|@\x{2060}`)

	// codeLanguageRegex matches a possible language tag: a single word on the line of the opening fence.
	codeLanguageRegex = regexp.MustCompile(`^([A-Za-z0-9+#-]+)[ \t]*\r?\n`)
)

// codeLanguages maps the known language tags to the language of the rich text element. Other words after the opening
// fence are kept as code, since they may be content (such as "error").
//
//nolint:gochecknoglobals // Read-only lookup table
var codeLanguages = map[string]string{
	"bash": "bash", "sh": "bash", "shell": "bash",
	"css": "css", "diff": "diff", "dockerfile": "dockerfile",
	"go": "go", "golang": "go",
	"html": "html", "java": "java",
	"javascript": "javascript", "js": "javascript",
	"json": "json", "kotlin": "kotlin", "markdown": "markdown",
	"python": "python", "py": "python",
	"ruby": "ruby", "rust": "rust", "sql": "sql",
	"typescript": "typescript", "ts": "typescript",
	"xml":  "xml",
	"yaml": "yaml", "yml": "yaml",
}

// mrkdwnUnescaper decodes the entities that Slack decodes in mrkdwn. Each entity is decoded once: &amp;lt; becomes &lt;.
var mrkdwnUnescaper = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">") //nolint:gochecknoglobals // Read-only replacer

// textPart is a part of an alert text: mrkdwn, or the content of a code block.
type textPart struct {
	text   string
	isCode bool
}

// splitCodeBlocks splits text into mrkdwn and the code blocks that can be posted as rich text. All other code blocks
// (see [canBeRichText]) and unclosed fences are left in the mrkdwn.
func splitCodeBlocks(text string) []textPart {
	var parts []textPart

	last := 0

	for _, m := range codeBlockRegex.FindAllStringSubmatchIndex(text, -1) {
		code := text[m[2]:m[3]]

		if !canBeRichText(text[last:m[0]], code) {
			continue
		}

		parts = append(parts, textPart{text: text[last:m[0]]}, textPart{text: code, isCode: true})
		last = m[1]
	}

	return append(parts, textPart{text: text[last:]})
}

// canBeRichText reports whether a code block can be posted as rich text without changing how it works. Mentions only
// work in mrkdwn, and a code block that is quoted or wrapped in formatting characters depends on the text before it.
func canBeRichText(before, code string) bool {
	if strings.TrimSpace(code) == "" || utf8.RuneCountInString(code) > maxCodeBlockLength || codeMentionRegex.MatchString(code) {
		return false
	}

	line := strings.TrimSpace(before[strings.LastIndex(before, "\n")+1:])
	if strings.HasPrefix(line, ">") || strings.HasPrefix(line, "&gt;") {
		return false
	}

	return before == "" || !strings.ContainsRune("*_~`", rune(before[len(before)-1]))
}

// newCodeBlock returns a rich text block with the content of a mrkdwn code block. Slack clients replace spaces with
// non-breaking spaces when code is copied from mrkdwn, which breaks code where indentation matters. Code in rich text
// is copied as is.
//
// Text in rich text is shown as is, so entities are decoded and links converted, to show the same as in mrkdwn.
//
// With a language, Slack shows syntax highlighting, but no strikethrough, and links as only their label. The language is
// therefore not set if the code has strikethrough or a link with a label. Plain URLs are still shown, but not clickable.
func newCodeBlock(code string, strike bool) *slack.RichTextBlock {
	language := ""

	if m := codeLanguageRegex.FindStringSubmatch(code); m != nil {
		if known, ok := codeLanguages[strings.ToLower(m[1])]; ok && strings.TrimSpace(code[len(m[0]):]) != "" {
			language = known
			code = "\n" + code[len(m[0]):]
		}
	}

	// The line breaks next to the fences are not part of the code.
	code = strings.TrimPrefix(strings.TrimPrefix(code, "\r"), "\n")
	code = strings.TrimRight(code, "\r\n")

	var style *slack.RichTextSectionTextStyle
	if strike {
		style = &slack.RichTextSectionTextStyle{Strike: true}
	}

	elements, hasLabel := codeElements(code, style)

	if strike || hasLabel {
		language = ""
	}

	return slack.NewRichTextBlock("", &slack.RichTextPreformatted{
		Type:     slack.RTEPreformatted,
		Elements: elements,
		Language: language,
	})
}

// codeElements returns the text and link elements of the code, and whether any link has a label that is not its URL.
func codeElements(code string, style *slack.RichTextSectionTextStyle) ([]slack.RichTextSectionElement, bool) {
	var elements []slack.RichTextSectionElement

	hasLabel := false
	last := 0

	addText := func(text string) {
		if text != "" {
			elements = append(elements, slack.NewRichTextSectionTextElement(mrkdwnUnescaper.Replace(text), style))
		}
	}

	for _, m := range codeLinkRegex.FindAllStringSubmatchIndex(code, -1) {
		var target, label string

		end := m[1]

		if m[6] >= 0 {
			plain := trimPlainURL(code[m[6]:m[7]])
			end = m[6] + len(plain)
			target = mrkdwnUnescaper.Replace(plain)
		} else {
			target = mrkdwnUnescaper.Replace(code[m[2]:m[3]])

			if m[4] >= 0 {
				label = mrkdwnUnescaper.Replace(code[m[4]:m[5]])
			}
		}

		if !isLinkable(target) {
			continue
		}

		if label == "" {
			label = target
		}

		hasLabel = hasLabel || label != target

		addText(code[last:m[0]])

		elements = append(elements, slack.NewRichTextSectionLinkElement(target, label, style))
		last = end
	}

	addText(code[last:])

	return elements, hasLabel
}

// trimPlainURL removes what is most likely not part of a plain URL in text: an escaped < or > and what follows it, and
// punctuation at the end.
func trimPlainURL(s string) string {
	for _, entity := range []string{"&lt;", "&gt;"} {
		s, _, _ = strings.Cut(s, entity)
	}

	return strings.TrimRight(s, ".,;:!?)]}\\")
}

// isLinkable reports whether target is a valid URL for a link element. Slack may reject the post if it is not.
func isLinkable(target string) bool {
	u, err := url.Parse(target)
	if err != nil {
		return false
	}

	return u.Scheme == "mailto" || linkHostRegex.MatchString(u.Host)
}
