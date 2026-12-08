package restapi

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/slackmgr/core/internal"
	"github.com/slackmgr/types"
	"golang.org/x/sync/errgroup"
)

// maxEmailMentionsPerAlert is the maximum number of distinct email addresses mentioned in the text of an alert
// that are looked up. Further email mentions in the text are posted as plain text.
const maxEmailMentionsPerAlert = 10

// emailMentionLookupConcurrency is the maximum number of concurrent email mention lookups in a request. The Slack
// client limits the concurrent Slack API calls further; this limits the concurrent cache reads.
const emailMentionLookupConcurrency = 10

// emailMentionLookupsTotalMetric counts email mention lookups, by result.
const emailMentionLookupsTotalMetric = "email_mention_lookups_total"

// Results of email mention lookups, used as label values of emailMentionLookupsTotalMetric.
const (
	emailMentionResultResolved  = "resolved"
	emailMentionResultNotFound  = "not_found"
	emailMentionResultError     = "error"
	emailMentionResultTimeout   = "timeout"
	emailMentionResultOverLimit = "over_limit"
)

// textEmailMentionRegex matches email mentions in alert text, such as <@jane@example.com>, with an optional label
// (<@jane@example.com|Jane>). Group 1 is the email address, group 2 the label.
var textEmailMentionRegex = regexp.MustCompile(`<@([^@<>|\s]+@[^@<>|\s]+\.[^@<>|\s]+)(?:\|([^>]*))?>`)

// registerEmailMentionMetrics registers the email mention metrics, initialized to zero for all results.
func (s *Server) registerEmailMentionMetrics() {
	s.metrics.RegisterCounter(emailMentionLookupsTotalMetric, "Total email mention lookups, by result", "result")

	for _, result := range []string{emailMentionResultResolved, emailMentionResultNotFound, emailMentionResultError, emailMentionResultTimeout, emailMentionResultOverLimit} {
		s.metrics.CounterAdd(emailMentionLookupsTotalMetric, 0, result)
	}
}

// resolveEmailMentions translates the email mentions (<@jane@example.com>) in the text and escalation mentions of
// the alerts to Slack user mentions (<@U123>). It never fails: an email mention that cannot be resolved (no such
// user, a Slack error, a rate limit, or the time limit) is posted as plain text in the alert text (its label, or
// else the email address), and is dropped from escalation mentions.
//
// All distinct email addresses are looked up once, in parallel, within APIConfig.EmailMentionLookupTimeoutMs in
// total. Lookups never wait for Slack rate limits. At most maxEmailMentionsPerAlert distinct addresses in the text
// of each alert are looked up.
func (s *Server) resolveEmailMentions(ctx context.Context, alerts ...*types.Alert) {
	emails, overLimit := collectEmailMentions(alerts)

	if overLimit > 0 {
		s.metrics.CounterAdd(emailMentionLookupsTotalMetric, float64(overLimit), emailMentionResultOverLimit)
	}

	var userIDs map[string]string

	if len(emails) > 0 && s.slackClient != nil {
		userIDs = s.lookupEmailMentions(ctx, emails)
	}

	// Rewrite even if nothing was looked up: email mentions over the limit, or with too long addresses, are
	// still replaced with plain text.
	for _, alert := range alerts {
		rewriteEmailMentions(alert, userIDs)
	}
}

// collectEmailMentions returns the distinct (lower case) email addresses mentioned in the alerts that are to be
// looked up, and the number of distinct addresses in alert texts that are not looked up, since they are over the
// limit of their alert.
func collectEmailMentions(alerts []*types.Alert) ([]string, int) {
	seen := make(map[string]struct{})
	overLimit := 0

	var emails []string

	add := func(email string) {
		if _, ok := seen[email]; !ok {
			seen[email] = struct{}{}
			emails = append(emails, email)
		}
	}

	for _, alert := range alerts {
		lookedUp, skipped := textEmailMentions(alert.Text)
		overLimit += skipped

		for _, email := range lookedUp {
			add(email)
		}

		for _, e := range alert.Escalation {
			if e == nil {
				continue
			}

			for _, mention := range e.SlackMentions {
				if email, ok := escalationEmailMention(mention); ok {
					add(email)
				}
			}
		}
	}

	return emails, overLimit
}

// textEmailMentions returns the distinct (lower case) email addresses mentioned in text that are looked up (the
// first maxEmailMentionsPerAlert valid addresses), and the number of distinct valid addresses after those.
// Addresses longer than types.MaxMentionEmailLength are ignored.
func textEmailMentions(text string) ([]string, int) {
	var emails, skipped []string

	for _, m := range textEmailMentionRegex.FindAllStringSubmatch(text, -1) {
		email := strings.ToLower(m[1])

		if len(email) > types.MaxMentionEmailLength || slices.Contains(emails, email) || slices.Contains(skipped, email) {
			continue
		}

		if len(emails) < maxEmailMentionsPerAlert {
			emails = append(emails, email)
		} else {
			skipped = append(skipped, email)
		}
	}

	return emails, len(skipped)
}

// escalationEmailMention returns the (lower case) email address of an escalation mention, if it is an email mention.
func escalationEmailMention(mention string) (string, bool) {
	if !types.IsSlackEmailMention(mention) {
		return "", false
	}

	return strings.ToLower(types.SlackEmailMentionRegex.FindStringSubmatch(mention)[1]), true
}

// lookupEmailMentions looks up the Slack user IDs of the email addresses, in parallel, within the configured time
// limit. Addresses that are not resolved are missing from the returned map. The results are counted in
// emailMentionLookupsTotalMetric, and failures are logged (without the addresses).
func (s *Server) lookupEmailMentions(ctx context.Context, emails []string) map[string]string {
	timeout := s.cfg.EmailMentionLookupTimeout()
	lookupCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		mu       sync.Mutex
		userIDs  = make(map[string]string, len(emails))
		failures = make(map[string]int)
	)

	g := errgroup.Group{}
	g.SetLimit(emailMentionLookupConcurrency)

	for _, email := range emails {
		g.Go(func() error {
			userID, err := s.slackClient.LookupUserIDByEmailNoWait(lookupCtx, email)

			result := emailMentionResultResolved

			switch {
			case err == nil:
			case errors.Is(err, internal.ErrUserNotFound):
				result = emailMentionResultNotFound
			case ctx.Err() == nil && lookupCtx.Err() != nil:
				result = emailMentionResultTimeout
			default:
				result = emailMentionResultError
			}

			s.metrics.CounterInc(emailMentionLookupsTotalMetric, result)

			mu.Lock()
			defer mu.Unlock()

			if result == emailMentionResultResolved {
				userIDs[email] = userID
			} else if result != emailMentionResultNotFound {
				failures[result]++
			}

			return nil
		})
	}

	_ = g.Wait()

	// Not found addresses are expected (typos, people who left). A request cancelled by the client is expected too.
	if len(failures) > 0 && ctx.Err() == nil {
		s.logger.
			WithField("timeouts", failures[emailMentionResultTimeout]).
			WithField("errors", failures[emailMentionResultError]).
			WithField("timeout", timeout.String()).
			Info("Failed to look up email mentions, posting them as plain text")
	}

	return userIDs
}

// rewriteEmailMentions replaces the email mentions in the alert text and escalation mentions with user mentions,
// using the resolved user IDs. Email mentions in the text that are not resolved (or not looked up) are replaced
// with their label, or else the email address. Unresolved escalation email mentions are dropped.
func rewriteEmailMentions(alert *types.Alert, userIDs map[string]string) {
	if alert.Text != "" {
		lookedUp, _ := textEmailMentions(alert.Text)

		alert.Text = textEmailMentionRegex.ReplaceAllStringFunc(alert.Text, func(m string) string {
			sub := textEmailMentionRegex.FindStringSubmatch(m)
			email := strings.ToLower(sub[1])

			if userID, ok := userIDs[email]; ok && slices.Contains(lookedUp, email) {
				return "<@" + userID + ">"
			}

			if label := strings.TrimSpace(sub[2]); label != "" {
				return label
			}

			return sub[1]
		})
	}

	for _, e := range alert.Escalation {
		if e == nil || len(e.SlackMentions) == 0 {
			continue
		}

		mentions := make([]string, 0, len(e.SlackMentions))

		for _, mention := range e.SlackMentions {
			email, ok := escalationEmailMention(mention)
			if !ok {
				mentions = append(mentions, mention)
				continue
			}

			if userID, ok := userIDs[email]; ok {
				mentions = append(mentions, "<@"+userID+">")
			}
		}

		e.SlackMentions = mentions
	}
}
