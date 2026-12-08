package restapi

import (
	"context"
	"sync"

	"github.com/slackmgr/types"
)

// resolveMentions translates the mentions in the alerts that Slack cannot resolve itself, before the alerts are
// queued:
//
//   - Email mentions (<@jane@example.com>) in the text and escalation mentions become user mentions (<@U123>).
//     Email mentions that are not resolved are posted as plain text in the text (their label, or else the email
//     address), and dropped from escalation mentions. At most maxEmailMentionsPerAlert distinct addresses in the text of each
//     alert are looked up.
//   - Plain handles in the text and handles in escalation mentions (@oncall) become user group mentions
//     (<!subteam^S123>) when a user group has the handle. Other handles are kept, and Slack resolves the handles
//     of users.
//
// It never fails. All lookups run in parallel, within APIConfig.MentionLookupTimeoutMs in total, and never wait
// for Slack rate limits.
func (s *Server) resolveMentions(ctx context.Context, alerts ...*types.Alert) {
	emails, overLimit := collectEmailMentions(alerts)
	handles := collectHandles(alerts)

	if overLimit > 0 {
		s.metrics.CounterAdd(emailMentionLookupsTotalMetric, float64(overLimit), emailMentionResultOverLimit)
	}

	var userIDs, groupIDs map[string]string

	if s.slackClient != nil && (len(emails) > 0 || len(handles) > 0) {
		timeout := s.cfg.MentionLookupTimeout()
		lookupCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		var wg sync.WaitGroup

		if len(emails) > 0 {
			wg.Go(func() { userIDs = s.lookupEmailMentions(ctx, lookupCtx, timeout, emails) })
		}

		if len(handles) > 0 {
			wg.Go(func() { groupIDs = s.lookupGroupHandles(ctx, lookupCtx, timeout, handles) })
		}

		wg.Wait()
	}

	// Rewrite even if nothing was looked up: email mentions over the limit, or with too long addresses, are still
	// replaced with plain text.
	for _, alert := range alerts {
		rewriteEmailMentions(alert, userIDs)
		rewriteHandleMentions(alert, groupIDs)
	}
}
