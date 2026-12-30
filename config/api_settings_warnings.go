package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/slackmgr/types"
)

// maxTypoDistance is the number of changed characters for which an alert type is assumed to be a misspelling.
const maxTypoDistance = 2

// Warnings returns descriptions of settings that are valid, but probably not what was intended. It is meant for
// checking a settings file before it is used (see the check-routing command). The settings must be initialized with
// [APISettings.InitAndValidate]. The routing rules format has fewer checks than the routes format.
func (s *APISettings) Warnings() []string {
	if !s.UsesRoutes() {
		return s.routingRuleWarnings()
	}

	var warnings []string

	if len(s.Routes) == 0 {
		warnings = append(warnings, "there are no routes: all alerts are sent to the fallback channels")
	}

	if len(s.KeySeparators) == 0 && len(s.routeTable.keys) > 0 {
		warnings = append(warnings, "there are no keySeparators: keys without a wildcard only match the identical route key")
	}

	for _, route := range s.Routes {
		warnings = append(warnings, s.routeWarnings(route)...)
	}

	warnings = append(warnings, s.channelTypeWarnings("fallback", s.Fallback.Channels)...)
	warnings = append(warnings, s.unusedStrictTypeWarnings()...)
	warnings = append(warnings, s.sharedChannelWarnings()...)
	warnings = append(warnings, s.spellingWarnings()...)

	return append(warnings, s.routeTable.unreachableKeyWarnings()...)
}

func (s *APISettings) routingRuleWarnings() []string {
	if len(s.RoutingRules) == 0 {
		return []string{"there are no routes or routing rules: alerts with a route key are rejected"}
	}

	if !slices.ContainsFunc(s.RoutingRules, func(r *RoutingRule) bool { return r.MatchAll && r.AlertType == "" }) {
		return []string{"there is no match-all rule without an alert type: alerts that no rule matches are rejected"}
	}

	return nil
}

func (s *APISettings) routeWarnings(route *Route) []string {
	var warnings []string

	name := fmt.Sprintf("route %q", route.Name)

	if route.Owner == "" {
		warnings = append(warnings, name+" has no owner")
	}

	if _, ok := route.Channels[types.DefaultChannelType]; !ok {
		warnings = append(warnings, name+" has no default channel: alert types without a channel are sent to the fallback channels")
	}

	for _, key := range route.Keys {
		if strings.ContainsFunc(key, isUnexpectedInKey) {
			warnings = append(warnings, fmt.Sprintf("%s has the key %q with whitespace, invisible or regular expression characters, which are matched literally", name, key))
		}
	}

	return append(warnings, s.channelTypeWarnings(name, route.Channels)...)
}

func isUnexpectedInKey(r rune) bool {
	return unicode.IsSpace(r) || !unicode.IsPrint(r) || strings.ContainsRune(`\^$|?+()[]{}`, r)
}

// channelTypeWarnings checks the alert types in the channels of a route or the fallback.
func (s *APISettings) channelTypeWarnings(name string, channels map[string]string) []string {
	var warnings []string

	for _, alertType := range slices.Sorted(maps.Keys(channels)) {
		if s.isStrictAlertType(alertType) {
			if channels[alertType] == channels[types.DefaultChannelType] {
				warnings = append(warnings, fmt.Sprintf("%s uses its default channel for the strict alert type %q", name, alertType))
			}

			continue
		}

		for _, known := range slices.Concat([]string{types.DefaultChannelType}, s.StrictAlertTypes) {
			// Short alert types are similar by coincidence.
			if alertType != known && len(known) > 2*maxTypoDistance && editDistance(alertType, known) <= maxTypoDistance {
				warnings = append(warnings, fmt.Sprintf("%s has a channel for the alert type %q: is it a misspelling of %q?", name, alertType, known))
			}
		}
	}

	return warnings
}

func (s *APISettings) unusedStrictTypeWarnings() []string {
	var warnings []string

	for _, alertType := range s.StrictAlertTypes {
		used := slices.ContainsFunc(s.Routes, func(r *Route) bool {
			_, ok := r.Channels[alertType]
			return ok
		})

		if !used && len(s.Routes) > 0 {
			warnings = append(warnings, fmt.Sprintf("no route has a channel for the strict alert type %q: all its alerts are sent to the fallback channel", alertType))
		}
	}

	return warnings
}

// sharedChannelWarnings finds channels used by routes with different owners, typically a copied route where the
// channel was not changed. The fallback channels can be shared with a route.
func (s *APISettings) sharedChannelWarnings() []string {
	var warnings []string

	users := make(map[string]*Route)

	for _, route := range s.Routes {
		if route.Owner == "" {
			continue
		}

		for _, channel := range slices.Compact(slices.Sorted(maps.Values(route.Channels))) {
			other, ok := users[channel]
			if !ok {
				users[channel] = route
				continue
			}

			if !strings.EqualFold(other.Owner, route.Owner) {
				warnings = append(warnings, fmt.Sprintf("the routes %q and %q have different owners, but both use the channel %s", other.Name, route.Name, channel))
			}
		}
	}

	return warnings
}

// spellingWarnings finds route names, owners and domains that are only different in case.
func (s *APISettings) spellingWarnings() []string {
	var warnings []string

	names := make(map[string]string)
	owners := make(map[string]string)
	domains := make(map[string]string)

	check := func(field, value string, seen map[string]string) {
		key := strings.ToLower(value)

		if other, ok := seen[key]; ok && other != value {
			warnings = append(warnings, fmt.Sprintf("the %s %q and %q are only different in case", field, other, value))
		}

		seen[key] = value
	}

	for _, route := range s.Routes {
		check("route names", route.Name, names)
		check("owners", route.Owner, owners)
		check("domains", route.Domain, domains)
	}

	return warnings
}

// unreachableKeyWarnings finds keys with a leading wildcard that never match, because an earlier one matches all the
// same route keys. Other keys always match at least the identical route key.
func (t *routeTable) unreachableKeyWarnings() []string {
	var warnings []string

	for i, entry := range t.wildcardKeys {
		for _, earlier := range t.wildcardKeys[:i] {
			covered := strings.Contains(entry.text, earlier.text)
			if earlier.suffix {
				covered = entry.suffix && strings.HasSuffix(entry.text, earlier.text)
			}

			if covered {
				warnings = append(warnings, fmt.Sprintf("the key %q of route %q never matches: %q of route %q is before it, and matches the same route keys",
					entry.key, entry.route.Name, earlier.key, earlier.route.Name))

				break
			}
		}
	}

	return warnings
}

// editDistance returns the Levenshtein distance between a and b: the number of characters to add, remove or replace.
func editDistance(a, b string) int {
	source, target := []rune(a), []rune(b)

	row := make([]int, len(target)+1)
	for j := range row {
		row[j] = j
	}

	for i := range source {
		diagonal := row[0]
		row[0] = i + 1

		for j := range target {
			cost := 1
			if source[i] == target[j] {
				cost = 0
			}

			diagonal, row[j+1] = row[j+1], min(row[j+1]+1, row[j]+1, diagonal+cost)
		}
	}

	return row[len(target)]
}
