package restapi

import (
	"context"
	"strings"
	"time"

	"github.com/slackmgr/types"
)

// groupMentionLookupsTotalMetric counts lookups of the handles in escalation mentions among the user group handles,
// by result.
const groupMentionLookupsTotalMetric = "group_mention_lookups_total"

// Results of user group handle lookups, used as label values of groupMentionLookupsTotalMetric.
const (
	groupMentionResultResolved = "resolved"
	groupMentionResultNotFound = "not_found"
	groupMentionResultError    = "error"
	groupMentionResultTimeout  = "timeout"
)

// registerGroupMentionMetrics registers the user group handle lookup metrics, initialized to zero for all results.
func (s *Server) registerGroupMentionMetrics() {
	s.metrics.RegisterCounter(groupMentionLookupsTotalMetric, "Total lookups of escalation mention handles among the user group handles, by result", "result")

	for _, result := range []string{groupMentionResultResolved, groupMentionResultNotFound, groupMentionResultError, groupMentionResultTimeout} {
		s.metrics.CounterAdd(groupMentionLookupsTotalMetric, 0, result)
	}
}

// collectEscalationHandles returns the distinct (lower case) handles in the escalation mentions of the alerts.
func collectEscalationHandles(alerts []*types.Alert) []string {
	var handles []string

	seen := make(map[string]struct{})

	for _, alert := range alerts {
		for _, e := range alert.Escalation {
			if e == nil {
				continue
			}

			for _, mention := range e.SlackMentions {
				handle, ok := escalationHandleMention(mention)
				if !ok {
					continue
				}

				if _, ok := seen[handle]; !ok {
					seen[handle] = struct{}{}
					handles = append(handles, handle)
				}
			}
		}
	}

	return handles
}

// escalationHandleMention returns the (lower case) handle of an escalation mention, if it is a handle mention.
func escalationHandleMention(mention string) (string, bool) {
	m := types.SlackHandleMentionRegex.FindStringSubmatch(mention)
	if m == nil {
		return "", false
	}

	return strings.ToLower(m[1]), true
}

// lookupGroupHandles returns the IDs of the user groups with the given handles, using the cached handles of all
// user groups (usergroups.list), until lookupCtx (a child of the request context ctx with the given timeout) is
// done. Handles without a user group are missing from the returned map. The results are counted in
// groupMentionLookupsTotalMetric, and failures are logged.
func (s *Server) lookupGroupHandles(ctx, lookupCtx context.Context, timeout time.Duration, handles []string) map[string]string {
	groups, err := s.slackClient.ListUserGroupHandlesNoWait(lookupCtx)
	if err != nil {
		result := groupMentionResultError
		if ctx.Err() == nil && lookupCtx.Err() != nil {
			result = groupMentionResultTimeout
		}

		s.metrics.CounterAdd(groupMentionLookupsTotalMetric, float64(len(handles)), result)

		// A request cancelled by the client is expected.
		if ctx.Err() == nil {
			s.logger.WithField("handles", len(handles)).WithField("timeout", timeout.String()).WithField("error", err.Error()).
				Info("Failed to look up user group handles, posting escalation handles as they are")
		}

		return nil
	}

	byHandle := make(map[string]string, len(groups))

	for id, handle := range groups {
		if handle != "" {
			byHandle[strings.ToLower(handle)] = id
		}
	}

	groupIDs := make(map[string]string, len(handles))

	for _, handle := range handles {
		if id, ok := byHandle[handle]; ok {
			groupIDs[handle] = id
			s.metrics.CounterInc(groupMentionLookupsTotalMetric, groupMentionResultResolved)
		} else {
			s.metrics.CounterInc(groupMentionLookupsTotalMetric, groupMentionResultNotFound)
		}
	}

	return groupIDs
}

// rewriteHandleMentions replaces the handles in the escalation mentions of the alert with user group mentions,
// using the resolved user group IDs (by lower case handle). Other handles are kept as they are.
func rewriteHandleMentions(alert *types.Alert, groupIDs map[string]string) {
	if len(groupIDs) == 0 {
		return
	}

	for _, e := range alert.Escalation {
		if e == nil {
			continue
		}

		for i, mention := range e.SlackMentions {
			if handle, ok := escalationHandleMention(mention); ok {
				if id, ok := groupIDs[handle]; ok {
					e.SlackMentions[i] = "<!subteam^" + id + ">"
				}
			}
		}
	}
}
