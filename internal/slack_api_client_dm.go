package internal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/slack-go/slack"
)

// Slack API error codes of users.lookupByEmail and conversations.open.
const (
	// SlackErrUsersNotFound is returned by users.lookupByEmail when no user has the email address. Non-retryable.
	SlackErrUsersNotFound = "users_not_found"

	// SlackErrUserNotFound is returned by conversations.open when the user does not exist. Non-retryable.
	SlackErrUserNotFound = "user_not_found"

	// SlackErrUserDisabled is returned by conversations.open when the user is deactivated. Non-retryable.
	SlackErrUserDisabled = "user_disabled"

	// SlackErrUserNotVisible is returned by conversations.open when the bot may not see the user. Non-retryable.
	SlackErrUserNotVisible = "user_not_visible"

	// SlackErrCannotDMBot is returned by conversations.open when the user is a bot. Non-retryable.
	SlackErrCannotDMBot = "cannot_dm_bot"
)

// How long user lookups by email and opened direct messages are cached. The direct message channel of a user never
// changes, so it is cached for long. A user found by email may later be deactivated, which conversations.open
// detects, so a shorter TTL is enough.
const (
	userByEmailCacheTTL      = time.Hour
	userByEmailNotFoundTTL   = 5 * time.Minute
	directMessageCacheTTL    = 24 * time.Hour
	directMessageNotFoundTTL = 5 * time.Minute
)

// ErrUserNotFound is returned (wrapped) by [SlackAPIClient.LookupUserIDByEmail] when no active Slack user has the
// email address.
var ErrUserNotFound = errors.New("slack user not found")

// ErrDirectMessageUnavailable is returned (wrapped) by [SlackAPIClient.OpenDirectMessage] when a direct message
// cannot be opened with the user: the user does not exist, is deactivated, is not visible to the bot, or is a bot.
var ErrDirectMessageUnavailable = errors.New("direct message to slack user is unavailable")

// LookupUserIDByEmail returns the ID of the active Slack user with the given email address (users.lookupByEmail).
// Results are cached for an hour, and not found results for 5 minutes. A missing or deactivated user is returned as
// [ErrUserNotFound]. The email address is not logged, and is hashed in the cache key.
func (c *SlackAPIClient) LookupUserIDByEmail(ctx context.Context, email string) (string, error) {
	return c.lookupUserIDByEmail(ctx, email, false)
}

// LookupUserIDByEmailNoWait is like [SlackAPIClient.LookupUserIDByEmail], but never waits for Slack rate limits:
// it fails at once if users.lookupByEmail is backing off after a rate limit error, and does not retry a rate
// limited call. Use it where a missing answer is better than a slow one.
func (c *SlackAPIClient) LookupUserIDByEmailNoWait(ctx context.Context, email string) (string, error) {
	return c.lookupUserIDByEmail(ctx, email, true)
}

func (c *SlackAPIClient) lookupUserIDByEmail(ctx context.Context, email string, noWait bool) (string, error) {
	if err := c.checkConnected(); err != nil {
		return "", err
	}

	email = strings.ToLower(strings.TrimSpace(email))

	if email == "" {
		return "", errors.New("email cannot be empty")
	}

	action := "users.lookupByEmail"

	policy := lookupPolicy{
		action:      action,
		key:         "LookupUserIDByEmail:" + Hash(email),
		ttl:         userByEmailCacheTTL,
		jitter:      userByEmailCacheTTL / 5,
		notFoundTTL: userByEmailNotFoundTTL,
		maxStale:    userInfoMaxStale,
	}

	fetch := func(ctx context.Context, failFast bool) (string, bool, error) {
		f := func(ctx context.Context) (*slack.User, any, error) {
			val, err := c.api.GetUserByEmailContext(ctx, email)
			return val, nil, err
		}

		callPolicy := callPolicy{expectedErrors: []string{SlackErrUsersNotFound}, failFast: failFast || noWait}

		user, _, err := callAPIWithPolicy(ctx, c, c.logger, action, callPolicy, f)
		if err != nil {
			if slackErrorCodeOrText(err) == SlackErrUsersNotFound {
				return "", true, nil
			}

			return "", false, err
		}

		if user == nil || user.ID == "" || user.Deleted {
			return "", true, nil
		}

		return user.ID, false, nil
	}

	userID, notFound, err := cachedLookup(ctx, c, c.logger, policy, fetch)
	if err != nil {
		return "", err
	}

	if notFound || userID == "" {
		return "", ErrUserNotFound
	}

	return userID, nil
}

// OpenDirectMessage opens (or resumes) the direct message between the bot and the given user (conversations.open),
// and returns its channel ID. The channel ID never changes, so it is cached for 24 hours. A user that a direct
// message cannot be opened with is cached for 5 minutes, and returned as [ErrDirectMessageUnavailable].
func (c *SlackAPIClient) OpenDirectMessage(ctx context.Context, userID string) (string, error) {
	if err := c.checkConnected(); err != nil {
		return "", err
	}

	userID = strings.TrimSpace(userID)

	if userID == "" {
		return "", errors.New("userID cannot be empty")
	}

	action := "conversations.open"
	logger := c.logger.WithField("user_id", userID)
	unavailable := []string{SlackErrUserNotFound, SlackErrUserDisabled, SlackErrUserNotVisible, SlackErrCannotDMBot}

	policy := lookupPolicy{
		action:      action,
		key:         "OpenDirectMessage:" + userID,
		ttl:         directMessageCacheTTL,
		jitter:      directMessageCacheTTL / 5,
		notFoundTTL: directMessageNotFoundTTL,
		maxStale:    channelInfoMaxStale,
	}

	fetch := func(ctx context.Context, failFast bool) (string, bool, error) {
		f := func(ctx context.Context) (*slack.Channel, any, error) {
			channel, _, _, err := c.api.OpenConversationContext(ctx, &slack.OpenConversationParameters{Users: []string{userID}})
			return channel, nil, err
		}

		callPolicy := callPolicy{expectedErrors: unavailable, failFast: failFast}

		channel, _, err := callAPIWithPolicy(ctx, c, logger, action, callPolicy, f)
		if err != nil {
			if code := slackErrorCodeOrText(err); slices.Contains(unavailable, code) {
				logger.WithField("reason", code).Info("Cannot open direct message with Slack user")
				return "", true, nil
			}

			return "", false, err
		}

		if channel == nil || channel.ID == "" {
			return "", false, errors.New("conversations.open returned no channel")
		}

		return channel.ID, false, nil
	}

	channelID, notFound, err := cachedLookup(ctx, c, logger, policy, fetch)
	if err != nil {
		return "", err
	}

	if notFound || channelID == "" {
		return "", fmt.Errorf("user %s: %w", userID, ErrDirectMessageUnavailable)
	}

	return channelID, nil
}

// slackErrorCodeOrText returns the Slack error code of err (see [SlackErrorCode]), or the error text if err is not
// a known Slack error. Errors returned by callAPIWithPolicy for expected error codes have the code as text.
func slackErrorCodeOrText(err error) string {
	if code := SlackErrorCode(err); code != "" {
		return code
	}

	return err.Error()
}
