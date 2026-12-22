package slack

import (
	"context"
	"slices"
	"time"

	"github.com/slack-go/slack"
	"github.com/slackmgr/core/internal/models"
)

// mutedMentionNameTimeout is the maximum time spent looking up the names of muted mentions for a post. The lookups
// are cached, so this is mostly relevant when Slack is slow or rate limiting.
const mutedMentionNameTimeout = 2 * time.Second

// resolveMutedMentionNames replaces the muted mention markers (see [models.ReplaceMutedMentionNames]) in the mrkdwn
// text of the blocks with the names of their users and user groups, and returns the fallback text with the same
// replacement. Names are looked up with the cached users.info and usergroups.list. Markers whose name cannot be
// looked up (in time) are left as they are, and show the ID. The header (plain text) is not changed.
func (c *Client) resolveMutedMentionNames(ctx context.Context, blocks []slack.Block, fallbackText string) string {
	texts := mrkdwnTexts(blocks)

	var userIDs, groupIDs []string

	collect := func(text string) {
		users, groups := models.MutedMentionIDs(text)
		userIDs = appendNew(userIDs, users...)
		groupIDs = appendNew(groupIDs, groups...)
	}

	for _, text := range texts {
		collect(text.Text)
	}

	collect(fallbackText)

	if len(userIDs) == 0 && len(groupIDs) == 0 {
		return fallbackText
	}

	ctx, cancel := context.WithTimeout(ctx, mutedMentionNameTimeout)
	defer cancel()

	userNames := make(map[string]string, len(userIDs))

	for _, userID := range userIDs {
		user, err := c.api.GetUserInfo(ctx, userID)
		if err != nil || user == nil {
			c.logger.WithField("user_id", userID).WithField("error", err).Debug("Failed to look up the name of a muted mention")
			continue
		}

		userNames[userID] = userDisplayName(user)
	}

	var groupHandles map[string]string

	if len(groupIDs) > 0 {
		handles, err := c.api.ListUserGroupHandles(ctx)
		if err != nil {
			c.logger.WithField("error", err).Debug("Failed to look up the user group handles of muted mentions")
		}

		groupHandles = handles
	}

	for _, text := range texts {
		// The names can be longer than the IDs.
		text.Text = truncateText(models.ReplaceMutedMentionNames(text.Text, userNames, groupHandles), maxTextObjectLength)
	}

	return models.ReplaceMutedMentionNames(fallbackText, userNames, groupHandles)
}

// userDisplayName returns the name that Slack shows for a user: the display name, or else the real name, or else
// the username.
func userDisplayName(user *slack.User) string {
	for _, name := range []string{user.Profile.DisplayName, user.RealName, user.Profile.RealName, user.Name} {
		if name != "" {
			return name
		}
	}

	return ""
}

// mrkdwnTexts returns the mrkdwn text objects of the blocks: section texts and fields, and context elements.
func mrkdwnTexts(blocks []slack.Block) []*slack.TextBlockObject {
	var texts []*slack.TextBlockObject

	add := func(t *slack.TextBlockObject) {
		if t != nil && t.Type == slack.MarkdownType {
			texts = append(texts, t)
		}
	}

	for _, block := range blocks {
		switch b := block.(type) {
		case *slack.SectionBlock:
			add(b.Text)

			for _, f := range b.Fields {
				add(f)
			}
		case *slack.ContextBlock:
			for _, e := range b.ContextElements.Elements {
				if t, ok := e.(*slack.TextBlockObject); ok {
					add(t)
				}
			}
		}
	}

	return texts
}

// appendNew appends the values that are not in list already.
func appendNew(list []string, values ...string) []string {
	for _, v := range values {
		if !slices.Contains(list, v) {
			list = append(list, v)
		}
	}

	return list
}
