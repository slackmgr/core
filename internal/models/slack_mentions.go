package models

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// Slack mentions come in two forms:
//
//   - Explicit mentions, in Slack's syntax: <@U123>, <!subteam^S123>, <!here>, <!channel>, <!group> and
//     <!everyone>, each with an optional label (<@U123|Jane Doe>).
//   - Plain handles: @jane, @here, @channel and @everyone. Slack converts them to mentions itself, since mrkdwn
//     text objects are posted with verbatim=false. Which handles Slack resolves is not known here, so every
//     handle-like word counts as a mention. Neutralizing a word that is not a handle changes nothing visible.
//
// Explicit mentions are neutralized by replacing them with bold text, and plain handles by inserting a word joiner
// (U+2060, invisible) after the @, which stops Slack from resolving the handle.

var (
	// slackMentionRegex matches explicit Slack mentions. Group 1 is the target (without the angle brackets), group 2
	// the label, which may contain spaces. Other special tokens, such as <!date^...>, do not notify anyone and are
	// not matched.
	slackMentionRegex = regexp.MustCompile(`(?i)<(@[^>|\s]+|!(?:here|channel|group|everyone)|!subteam\^[^>|\s]+)(?:\|([^>]*))?>`)

	// slackMentionEveryoneRegex matches <!everyone> and <@everyone>, with or without a label.
	slackMentionEveryoneRegex = regexp.MustCompile(`(?i)<[@!]everyone(?:\|[^>]*)?>`)

	// plainHandleRegex matches plain handles: an @ at the start of the text, or after whitespace or opening
	// punctuation, followed by a handle-like word (not ending with a period). Group 1 is the preceding character,
	// group 2 the handle. Email addresses (an @ after a letter) and explicit mentions (an @ after <) do not match,
	// and neither do neutralized handles (a word joiner after the @).
	plainHandleRegex = regexp.MustCompile(`(^|[\s(\[{,;:'"])@([A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9_-])?)`)

	// codeRegex matches code blocks (```...```) and inline code (`...`), where Slack does not resolve handles.
	codeRegex = regexp.MustCompile("(?s)```.*?```|`[^`\n]+`")
)

// plainHandleMatches returns the submatch indexes (see plainHandleRegex) of the plain handles in text, except in
// code blocks and inline code.
func plainHandleMatches(text string) [][]int {
	matches := plainHandleRegex.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return nil
	}

	code := codeRegex.FindAllStringIndex(text, -1)
	if len(code) == 0 {
		return matches
	}

	result := make([][]int, 0, len(matches))

	for _, m := range matches {
		at := m[4] - 1 // The @, just before the handle (group 2)

		inCode := slices.ContainsFunc(code, func(c []int) bool { return at >= c[0] && at < c[1] })
		if !inCode {
			result = append(result, m)
		}
	}

	return result
}

// PlainHandles returns the plain handles (without the @) in text, in order of appearance, except in code blocks
// and inline code. Handles may repeat.
func PlainHandles(text string) []string {
	matches := plainHandleMatches(text)
	handles := make([]string, 0, len(matches))

	for _, m := range matches {
		handles = append(handles, text[m[4]:m[5]])
	}

	return handles
}

// ReplacePlainHandles replaces the plain handles in text (the @ and the handle, see [PlainHandles]) with the value
// returned by repl for the handle, if it returns true.
func ReplacePlainHandles(text string, repl func(handle string) (string, bool)) string {
	matches := plainHandleMatches(text)
	if len(matches) == 0 {
		return text
	}

	var b strings.Builder

	last := 0

	for _, m := range matches {
		at := m[4] - 1

		if replacement, ok := repl(text[m[4]:m[5]]); ok {
			b.WriteString(text[last:at])
			b.WriteString(replacement)
			last = m[5]
		}
	}

	b.WriteString(text[last:])

	return b.String()
}

// wordJoiner is an invisible character, inserted after the @ of a plain handle to stop Slack from resolving it.
const wordJoiner = "\u2060"

// Mention keys of the special mentions, shared by the explicit and plain forms (<!here> and @here).
const (
	mentionKeyEveryone = "!everyone"
)

// specialHandles are the plain handles that Slack resolves to special mentions.
var specialHandles = map[string]struct{}{"here": {}, "channel": {}, "group": {}, "everyone": {}} //nolint:gochecknoglobals // Read-only lookup table

// explicitMentionKey returns the muting key of an explicit mention target (group 1 of slackMentionRegex), such as
// @u123 or !here.
func explicitMentionKey(target string) string {
	return strings.ToLower(target)
}

// plainHandleKey returns the muting key of a plain handle (group 2 of plainHandleRegex). Special handles share the
// key of the explicit mention (@here and <!here> are both !here).
func plainHandleKey(handle string) string {
	handle = strings.ToLower(handle)

	if _, ok := specialHandles[handle]; ok {
		return "!" + handle
	}

	return "@" + handle
}

// slackMentionKeys returns the distinct muting keys of the active (not neutralized) mentions in text, explicit
// and plain, in order of appearance.
func slackMentionKeys(text string) []string {
	var keys []string

	seen := make(map[string]struct{})

	add := func(key string) {
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			keys = append(keys, key)
		}
	}

	for _, sub := range slackMentionRegex.FindAllStringSubmatch(text, -1) {
		add(explicitMentionKey(sub[1]))
	}

	for _, handle := range PlainHandles(text) {
		add(plainHandleKey(handle))
	}

	return keys
}

// hasActiveSlackMentions reports whether text has any active (not neutralized) mention, explicit or plain.
func hasActiveSlackMentions(text string) bool {
	return slackMentionRegex.MatchString(text) || len(plainHandleMatches(text)) > 0
}

// neutralizeSlackMentions neutralizes all mentions in text, explicit and plain, so that it notifies no one.
func neutralizeSlackMentions(text string) string {
	return neutralizeSlackMentionsIf(text, nil)
}

// neutralizeSlackMentionsIf neutralizes the mentions in text whose muting key is accepted by mute (all mentions,
// if mute is nil):
//
//   - Explicit mentions are replaced with their label in bold (<@U123|Jane Doe> becomes *Jane Doe*), or else with
//     a muted mention marker: their target in bold, after an @ and a word joiner (<@U123> becomes *@\u2060U123*, <!here>
//     becomes *@\u2060here*). The manager replaces the markers of users and user groups with their names when posting
//     (see [ReplaceMutedMentionNames]).
//   - Plain handles get a word joiner after the @, which looks the same, but is not resolved by Slack. Handles in
//     code blocks and inline code are left as they are, since Slack does not resolve them.
func neutralizeSlackMentionsIf(text string, mute func(key string) bool) string {
	text = slackMentionRegex.ReplaceAllStringFunc(text, func(m string) string {
		sub := slackMentionRegex.FindStringSubmatch(m)

		if mute != nil && !mute(explicitMentionKey(sub[1])) {
			return m
		}

		if label := strings.TrimSpace(strings.ReplaceAll(sub[2], "*", "")); label != "" {
			return "*" + label + "*"
		}

		return "*@" + wordJoiner + sub[1][1:] + "*"
	})

	return ReplacePlainHandles(text, func(handle string) (string, bool) {
		if mute != nil && !mute(plainHandleKey(handle)) {
			return "", false
		}

		return "@" + wordJoiner + handle, true
	})
}

// mutedMentionRegex matches the muted mention markers of users (*@\u2060U123*) and user groups (*@\u2060subteam^S123*).
// Group 1 is the user ID, group 2 the user group ID.
var mutedMentionRegex = regexp.MustCompile(`\*@\x{2060}(?:([UW][A-Z0-9]+)|subteam\^([A-Z0-9]+))\*`)

// MutedMentionIDs returns the distinct user IDs and user group IDs of the muted mention markers in text.
func MutedMentionIDs(text string) ([]string, []string) {
	var users, groups []string

	for _, sub := range mutedMentionRegex.FindAllStringSubmatch(text, -1) {
		if sub[1] != "" && !slices.Contains(users, sub[1]) {
			users = append(users, sub[1])
		} else if sub[2] != "" && !slices.Contains(groups, sub[2]) {
			groups = append(groups, sub[2])
		}
	}

	return users, groups
}

// ReplaceMutedMentionNames replaces the muted mention markers in text with names, which notify no one: user names
// (by user ID) and user group handles (by group ID) become *@\u2060name*. Markers without a name are left as they are.
func ReplaceMutedMentionNames(text string, userNames, groupHandles map[string]string) string {
	return mutedMentionRegex.ReplaceAllStringFunc(text, func(m string) string {
		sub := mutedMentionRegex.FindStringSubmatch(m)

		name := userNames[sub[1]]
		if sub[2] != "" {
			name = groupHandles[sub[2]]
		}

		name = mrkdwnEscaper.Replace(strings.TrimSpace(name))
		if name == "" {
			return m
		}

		return "*@" + wordJoiner + name + "*"
	})
}

// mrkdwnEscaper escapes the control characters of Slack mrkdwn, and removes asterisks, which would end the bold text.
var mrkdwnEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "*", "") //nolint:gochecknoglobals // Read-only replacer

// NeutralizeEveryoneMentions neutralizes all @everyone mentions in text: explicit ones (<!everyone> and
// <@everyone>, with or without a label) are replaced with repl, and plain @everyone handles get a word joiner
// after the @.
func NeutralizeEveryoneMentions(text, repl string) string {
	text = slackMentionEveryoneRegex.ReplaceAllLiteralString(text, repl)

	return neutralizeSlackMentionsIf(text, func(key string) bool {
		return key == mentionKeyEveryone
	})
}

// muteSlackMentions neutralizes the mentions in the alert text that have notified within mentionMutingThreshold,
// and records the time of the others, which are allowed to notify. If skipMuting is true, all mentions are
// allowed. Each mention is muted on its own: a new mention is allowed even if others in the text are muted.
func (issue *Issue) muteSlackMentions(skipMuting bool) {
	keys := slackMentionKeys(issue.LastAlert.Text)

	issue.migrateLegacySlackMentionState()

	now := nowFunc().UTC()

	// Expired entries are equivalent to missing ones, and are removed to keep the issue small.
	for key, t := range issue.SlackMentionTimes {
		if now.Sub(t) > mentionMutingThreshold {
			delete(issue.SlackMentionTimes, key)
		}
	}

	if len(keys) == 0 {
		return
	}

	muted := make(map[string]struct{})

	for _, key := range keys {
		if _, ok := issue.SlackMentionTimes[key]; ok && !skipMuting {
			muted[key] = struct{}{}
			continue
		}

		if issue.SlackMentionTimes == nil {
			issue.SlackMentionTimes = make(map[string]time.Time)
		}

		issue.SlackMentionTimes[key] = now
	}

	if len(muted) > 0 {
		issue.LastAlert.Text = neutralizeSlackMentionsIf(issue.LastAlert.Text, func(key string) bool {
			_, ok := muted[key]
			return ok
		})
	}
}

// migrateLegacySlackMentionState converts the mention state of issues stored by older versions (the mentions
// that last notified, as one string, and their time) to SlackMentionTimes, and clears it.
func (issue *Issue) migrateLegacySlackMentionState() {
	if issue.LastSlackMention == "" {
		return
	}

	for _, sub := range slackMentionRegex.FindAllStringSubmatch(issue.LastSlackMention, -1) {
		key := explicitMentionKey(sub[1])

		if _, ok := issue.SlackMentionTimes[key]; ok {
			continue
		}

		if issue.SlackMentionTimes == nil {
			issue.SlackMentionTimes = make(map[string]time.Time)
		}

		issue.SlackMentionTimes[key] = issue.LastSlackMentionTime
	}

	issue.LastSlackMention = ""
	issue.LastSlackMentionTime = time.Time{}
}
