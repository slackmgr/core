package main

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/slackmgr/core/config"
	"github.com/slackmgr/types"
)

const (
	// otherType is an alert type that no settings file has, i.e. any type without special routing.
	otherType = "other-alert-type"

	// filler is the variable part of generated route keys. It should not be in any pattern.
	filler = "zzz"
)

// compareSettings prints the route keys that the settings route differently. It tests variants of every pattern in
// both settings, and the extra route keys, with every alert type in the settings.
func compareSettings(oldSettings, newSettings *config.APISettings, extraKeys []string, maxKeys int, w io.Writer) {
	keys, skipped := routeKeys(oldSettings, newSettings)
	for _, pattern := range skipped {
		fmt.Fprintf(w, "Cannot make route keys for the regular expression %s: use -keys to compare it\n", pattern)
	}

	keys = append(keys, extraKeys...)
	slices.Sort(keys)
	keys = slices.Compact(keys)

	alertTypes := alertTypes(oldSettings, newSettings)
	differences := compare(oldSettings, newSettings, keys, alertTypes)

	write(w, differences, maxKeys)
	fmt.Fprintf(w, "%d routing differences (compared %d route keys, each with %d alert types)\n", len(differences), len(keys), len(alertTypes))

	if len(skipped) > 0 {
		fmt.Fprintf(w, "INCOMPLETE: %d regular expressions could not be made into route keys, so differences may be missing\n", len(skipped))
	}
}

// readKeys returns the normalized route keys in a file with one per line, or none if path is empty.
func readKeys(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}

	file, err := os.Open(path) // #nosec G304 G703 -- the user of the command chooses the file
	if err != nil {
		return nil, fmt.Errorf("reading route keys: %w", err)
	}
	defer file.Close()

	var keys []string

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		if key := strings.ToLower(strings.TrimSpace(scanner.Text())); key != "" {
			keys = append(keys, key)
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading route keys: %w", err)
	}

	return keys, nil
}

// routeKeys returns route keys that match, or almost match, the patterns in the settings, and the regular
// expressions it could not make route keys for.
func routeKeys(settings ...*config.APISettings) ([]string, []string) {
	keys := map[string]struct{}{"": {}, filler: {}}
	texts := map[string]struct{}{}
	infixes := map[string]struct{}{}
	separators := []string{"-", "/", "_"}

	var skipped []string

	for _, s := range settings {
		separators = append(separators, s.KeySeparators...)

		// With routes, these are the keys translated to patterns.
		for _, rule := range s.EffectiveRoutingRules() {
			for _, text := range slices.Concat(rule.Equals, rule.HasPrefix) {
				texts[text] = struct{}{}
			}

			for _, regex := range rule.MatchesRegex {
				text, ok := regexText(regex)
				if !ok {
					skipped = append(skipped, strings.TrimPrefix(regex, "(?i)"))
					continue
				}

				infixes[text] = struct{}{}
			}
		}
	}

	for text := range texts {
		keys[text] = struct{}{}
		keys[text+filler] = struct{}{}

		if slices.ContainsFunc(separators, func(separator string) bool { return strings.HasSuffix(text, separator) }) {
			continue
		}

		for _, separator := range separators {
			keys[text+separator+filler] = struct{}{}
		}
	}

	for infix := range infixes {
		keys[infix] = struct{}{}

		// Route keys that match both the infix and another pattern, or only the infix. The infix is tested both at
		// the end and in the middle, since a wildcard can apply to only one of them.
		for _, prefix := range slices.Concat([]string{filler}, slices.Collect(maps.Keys(texts)), slices.Collect(maps.Keys(infixes))) {
			for _, key := range []string{prefix + infix, prefix + filler + infix} {
				keys[key] = struct{}{}
				keys[key+filler] = struct{}{}
			}
		}

		keys[infix+filler] = struct{}{}
	}

	slices.Sort(skipped)

	return slices.Collect(maps.Keys(keys)), slices.Compact(skipped)
}

// regexText returns the text that a regular expression matches, if it is plain text with optional anchors.
func regexText(regex string) (string, bool) {
	text := strings.TrimPrefix(regex, "(?i)")
	text = strings.TrimSuffix(strings.TrimPrefix(text, "^"), "$")
	unquoted := strings.ReplaceAll(text, `\`, "")

	return strings.ToLower(unquoted), regexp.QuoteMeta(unquoted) == text
}

// alertTypes returns no alert type, an alert type without special routing, and all alert types in the settings.
func alertTypes(settings ...*config.APISettings) []string {
	found := []string{"", otherType}

	for _, s := range settings {
		found = append(found, s.StrictAlertTypes...)

		for _, rule := range s.EffectiveRoutingRules() {
			found = append(found, rule.AlertType)
		}
	}

	slices.Sort(found)

	return slices.Compact(found)
}

// target is where the alerts of a route key and alert type go.
type target struct {
	name, owner, channel string
}

func (t target) String() string {
	if t.channel == "" {
		return "no match"
	}

	owner := t.owner
	if owner == "" {
		owner = "none"
	}

	return fmt.Sprintf("%s (owner %s) %s", t.name, owner, t.channel)
}

func find(settings *config.APISettings, key, alertType string) target {
	match, ok := settings.MatchRule(key, alertType, &types.NoopLogger{})
	if !ok {
		return target{}
	}

	return target{name: match.Rule.Name, owner: match.Rule.Owner, channel: match.Rule.Channel}
}

// difference is a group of route keys that the settings route differently in the same way.
type difference struct {
	changed    string
	alertTypes string // comma separated
	before     target
	after      target
	keys       []string
}

// change identifies a [difference].
type change struct {
	changed, alertTypes string
	before, after       target
}

// compare returns the route keys with another channel or owner in the new settings. Alert types and route keys with
// the same difference are grouped.
func compare(oldSettings, newSettings *config.APISettings, keys, alertTypes []string) []*difference {
	groups := map[change]*difference{}

	for _, key := range keys {
		typesByMove := map[[2]target][]string{}

		for _, alertType := range alertTypes {
			before, after := find(oldSettings, key, alertType), find(newSettings, key, alertType)

			if before.channel == after.channel && before.owner == after.owner {
				continue
			}

			if alertType == "" {
				alertType = "none"
			}

			move := [2]target{before, after}
			typesByMove[move] = append(typesByMove[move], alertType)
		}

		for move, names := range typesByMove {
			c := change{changed: "owner", alertTypes: strings.Join(names, ","), before: move[0], after: move[1]}
			if c.before.channel != c.after.channel {
				c.changed = "channel"
			}

			if groups[c] == nil {
				groups[c] = &difference{changed: c.changed, alertTypes: c.alertTypes, before: c.before, after: c.after}
			}

			groups[c].keys = append(groups[c].keys, key)
		}
	}

	// Channel differences first, since they are the ones that move alerts.
	return slices.SortedFunc(maps.Values(groups), func(a, b *difference) int {
		return cmp.Or(
			strings.Compare(a.changed, b.changed),
			strings.Compare(a.after.name, b.after.name),
			strings.Compare(a.before.name, b.before.name),
			strings.Compare(a.alertTypes, b.alertTypes),
		)
	})
}

// write prints the differences, with at most maxKeys route keys each (0 is no limit).
func write(w io.Writer, differences []*difference, maxKeys int) {
	for _, d := range differences {
		fmt.Fprintf(w, "%s: %s -> %s\n", d.changed, d.before, d.after)
		fmt.Fprintf(w, "  alert types: %s\n", d.alertTypes)

		shown := d.keys
		if maxKeys > 0 && len(shown) > maxKeys {
			shown = shown[:maxKeys]
		}

		quoted := make([]string, 0, len(shown))
		for _, key := range shown {
			quoted = append(quoted, strconv.Quote(key))
		}

		more := ""
		if n := len(d.keys) - len(shown); n > 0 {
			more = fmt.Sprintf(" and %d more", n)
		}

		fmt.Fprintf(w, "  route keys:  %s%s\n\n", strings.Join(quoted, " "), more)
	}
}
