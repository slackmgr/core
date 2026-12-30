package config

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/slackmgr/types"
)

const (
	routeKeyWildcard = "*"

	// fallbackRuleName is the name of the match-all rules that [APISettings.Fallback] is translated to.
	fallbackRuleName = "FALLBACK"
)

// routeTable matches route keys with the routes of the settings. It is immutable, and safe for concurrent use.
type routeTable struct {
	separators []string
	strict     map[string]struct{}
	fallback   map[string]string

	// keys and prefixKeys are the keys without wildcard ("dp") and with a trailing wildcard only ("dp*", stored
	// without the wildcard).
	keys       map[string]*routeEntry
	prefixKeys map[string]*routeEntry

	// wildcardKeys are the keys with a leading wildcard, in the order of the routes.
	wildcardKeys []*routeEntry

	// rules are the routes and the fallback translated to routing rules (see newRouteRules), and rulesByName the
	// same rules by name.
	rules       []*RoutingRule
	rulesByName map[string]*RoutingRule
}

// routeEntry is a key of a route.
type routeEntry struct {
	route *Route
	key   string

	// text is the key without wildcards.
	text string

	// suffix is true for keys with only a leading wildcard, which match the end of the route key.
	suffix bool
}

// usesRoutes returns true if any of the settings of the routes format are set.
func (s *APISettings) usesRoutes() bool {
	return len(s.Routes) > 0 || len(s.KeySeparators) > 0 || (s.Fallback != nil && len(s.Fallback.Channels) > 0)
}

// initRoutes normalizes and validates the routes, key separators and fallback, and creates the route table. It
// requires that the strict alert types are initialized.
func (s *APISettings) initRoutes() error {
	if err := s.initKeySeparators(); err != nil {
		return err
	}

	if s.Fallback == nil {
		return errors.New("fallback.channels.default is required")
	}

	channels, err := normalizeRouteChannels(s.Fallback.Channels)
	if err != nil {
		return fmt.Errorf("fallback.%w", err)
	}

	if _, ok := channels[types.DefaultChannelType]; !ok {
		return errors.New("fallback.channels.default is required")
	}

	s.Fallback.Channels = channels

	table := &routeTable{
		separators: s.KeySeparators,
		strict:     s.strictAlertTypes,
		fallback:   channels,
		keys:       make(map[string]*routeEntry),
		prefixKeys: make(map[string]*routeEntry),
	}

	names := make(map[string]struct{}, len(s.Routes))
	keyOwners := make(map[string]string)

	for i, r := range s.Routes {
		if r == nil {
			return fmt.Errorf("routes[%d] cannot be null", i)
		}

		if err := r.init(); err != nil {
			return fmt.Errorf("routes[%d].%w", i, err)
		}

		if _, ok := names[r.Name]; ok {
			return fmt.Errorf("routes[%d].name %q is not unique", i, r.Name)
		}

		names[r.Name] = struct{}{}

		for j, key := range r.Keys {
			if other, ok := keyOwners[key]; ok {
				return fmt.Errorf("routes[%d].keys[%d] %q is already used by route %q", i, j, key, other)
			}

			keyOwners[key] = r.Name

			if err := table.addKey(r, key); err != nil {
				return fmt.Errorf("routes[%d].keys[%d] %q %w", i, j, key, err)
			}
		}
	}

	if err := table.initRules(s.Routes); err != nil {
		return err
	}

	s.routeTable = table

	return nil
}

func (s *APISettings) initKeySeparators() error {
	seen := make(map[string]struct{}, len(s.KeySeparators))

	for i, sep := range s.KeySeparators {
		r, size := utf8.DecodeRuneInString(sep)

		if size == 0 || size != len(sep) || r == utf8.RuneError || sep == routeKeyWildcard ||
			unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) {
			return fmt.Errorf("keySeparators[%d] %q must be a single character, and not a letter, digit, whitespace or '*'", i, sep)
		}

		if _, ok := seen[sep]; ok {
			return fmt.Errorf("keySeparators[%d] %q is not unique", i, sep)
		}

		seen[sep] = struct{}{}
	}

	return nil
}

// init normalizes and validates the route. Errors start with the name of the field.
func (r *Route) init() error {
	r.Name = strings.TrimSpace(r.Name)
	r.Description = strings.TrimSpace(r.Description)
	r.Owner = strings.TrimSpace(r.Owner)
	r.Domain = strings.TrimSpace(r.Domain)

	if r.Name == "" {
		return errors.New("name cannot be empty")
	}

	if len(r.Keys) == 0 {
		return errors.New("keys cannot be empty")
	}

	for i, key := range r.Keys {
		r.Keys[i] = strings.ToLower(strings.TrimSpace(key))
	}

	channels, err := normalizeRouteChannels(r.Channels)
	if err != nil {
		return err
	}

	r.Channels = channels

	return nil
}

// normalizeRouteChannels returns a copy of the channels with normalized alert types and channel IDs. Errors start
// with "channels".
func normalizeRouteChannels(channels map[string]string) (map[string]string, error) {
	if len(channels) == 0 {
		return nil, errors.New("channels cannot be empty")
	}

	normalized := make(map[string]string, len(channels))

	// Sorted, so that the same error is returned every time.
	for _, name := range slices.Sorted(maps.Keys(channels)) {
		alertType := strings.ToLower(strings.TrimSpace(name))
		channel := strings.TrimSpace(channels[name])

		if alertType == "" {
			return nil, errors.New("channels cannot have an empty alert type")
		}

		if _, ok := normalized[alertType]; ok {
			return nil, fmt.Errorf("channels has more than one entry for %q", alertType)
		}

		if !slackChannelIDRegex.MatchString(channel) {
			return nil, fmt.Errorf("channels.%s is not a valid Slack channel ID", alertType)
		}

		normalized[alertType] = channel
	}

	return normalized, nil
}

// addKey validates a normalized key and adds it to the table. Errors are meant to follow the key.
func (t *routeTable) addKey(route *Route, key string) error {
	text, leading := strings.CutPrefix(key, routeKeyWildcard)
	text, trailing := strings.CutSuffix(text, routeKeyWildcard)

	switch {
	case key == "":
		return errors.New("cannot be empty")
	case text == "":
		return errors.New("matches everything: use the fallback instead")
	case strings.Contains(text, routeKeyWildcard):
		return errors.New("can only have '*' at the start and end")
	}

	entry := &routeEntry{route: route, key: key, text: text, suffix: leading && !trailing}

	switch {
	case leading:
		t.wildcardKeys = append(t.wildcardKeys, entry)
	case trailing:
		t.prefixKeys[text] = entry
	default:
		if sep := t.separatorSuffix(text); sep != "" {
			return fmt.Errorf("cannot end with the key separator %q: remove it, or add '*' to match the prefix", sep)
		}

		t.keys[text] = entry
	}

	return nil
}

// separatorSuffix returns the separator that s ends with, if any.
func (t *routeTable) separatorSuffix(s string) string {
	for _, sep := range t.separators {
		if strings.HasSuffix(s, sep) {
			return sep
		}
	}

	return ""
}

// separatorPrefix returns the separator that s starts with, if any.
func (t *routeTable) separatorPrefix(s string) string {
	for _, sep := range t.separators {
		if strings.HasPrefix(s, sep) {
			return sep
		}
	}

	return ""
}

// findKey returns the key that a normalized route key matches, and how, or nil if there is none. The separator is
// the one that follows the key in the route key, for prefix matches.
func (t *routeTable) findKey(routeKey string) (*routeEntry, types.RouteKeyMatchType, string) {
	// Try the longest possible key first, so the first match is the most specific one.
	for n := len(routeKey); n > 0; n-- {
		text, rest := routeKey[:n], routeKey[n:]

		if entry, ok := t.keys[text]; ok {
			if rest == "" {
				return entry, types.RouteKeyMatchExact, ""
			}

			if sep := t.separatorPrefix(rest); sep != "" {
				return entry, types.RouteKeyMatchPrefix, sep
			}
		}

		if entry, ok := t.prefixKeys[text]; ok {
			return entry, types.RouteKeyMatchWildcard, ""
		}
	}

	for _, entry := range t.wildcardKeys {
		if (entry.suffix && strings.HasSuffix(routeKey, entry.text)) || (!entry.suffix && strings.Contains(routeKey, entry.text)) {
			return entry, types.RouteKeyMatchWildcard, ""
		}
	}

	return nil, "", ""
}

// findChannel returns the entry in channels for the alert type (its key and channel): its own, or else the default
// one, unless the alert type is strict. It returns false if there is none.
func (t *routeTable) findChannel(channels map[string]string, alertType string) (string, string, bool) {
	if channel, ok := channels[alertType]; ok {
		return alertType, channel, true
	}

	if _, strict := t.strict[alertType]; strict {
		return "", "", false
	}

	channel, ok := channels[types.DefaultChannelType]

	return types.DefaultChannelType, channel, ok
}

// match returns the route and channel of a normalized route key and alert type, both as such and translated to a
// routing rule, and the reason, for logging. There is always a match, since the fallback has a default channel, and
// a channel for every strict alert type.
func (t *routeTable) match(routeKey, alertType string) (routeMatchResult, string) {
	entry, matchType, separator := t.findKey(routeKey)
	result := &RouteResult{}

	if entry != nil {
		result.Route = entry.route
		result.MatchType = matchType
		result.Key = entry.key

		if channelType, channel, ok := t.findChannel(entry.route.Channels, alertType); ok {
			result.ChannelType = channelType
			result.Channel = channel

			ruleMatchType, pattern := entry.rulePattern(matchType, separator)

			return routeMatchResult{
				rule:      t.rulesByName[routeRuleName(entry.route.Name, channelType)],
				matchType: ruleMatchType,
				pattern:   pattern,
				route:     result,
			}, fmt.Sprintf("%s match for key %s of route %s", matchType, entry.key, entry.route.Name)
		}
	}

	result.Fallback = true
	result.ChannelType, result.Channel, _ = t.findChannel(t.fallback, alertType)

	reason := "fallback, no route has a matching key"
	if entry != nil {
		reason = fmt.Sprintf("fallback, route %s has no channel for the alert type", entry.route.Name)
	}

	return routeMatchResult{
		rule:      t.rulesByName[routeRuleName(fallbackRuleName, result.ChannelType)],
		matchType: types.RouteMatchAll,
		route:     result,
	}, reason
}

// rulePattern returns the match type and pattern of a match in the translated routing rule of the entry's route (see
// addRulePatterns).
func (e *routeEntry) rulePattern(matchType types.RouteKeyMatchType, separator string) (types.RouteMatchType, string) {
	switch {
	case matchType == types.RouteKeyMatchExact:
		return types.RouteMatchEquals, e.text
	case matchType == types.RouteKeyMatchPrefix:
		return types.RouteMatchPrefix, e.text + separator
	case strings.HasPrefix(e.key, routeKeyWildcard):
		return types.RouteMatchRegex, e.regex()
	default:
		return types.RouteMatchPrefix, e.text
	}
}

// regex returns the regular expression for a key with a leading wildcard.
func (e *routeEntry) regex() string {
	regex := "(?i)" + regexp.QuoteMeta(e.text)
	if e.suffix {
		regex += "$"
	}

	return regex
}

// routeRuleName returns the name of the translated routing rule for a channel of a route (or the fallback).
func routeRuleName(name, channelType string) string {
	if channelType == types.DefaultChannelType {
		return name
	}

	return name + ":" + channelType
}

// initRules translates the routes and the fallback to routing rules, for users of the routing rules format: one
// rule for each channel, with the match-all rules of the fallback last. The rules are only descriptive. Matching
// them in order can give other results than the routes, since routing rules cannot express that the longest key is
// used, or that the alert type has no influence on the route.
func (t *routeTable) initRules(routes []*Route) error {
	t.rulesByName = make(map[string]*RoutingRule)

	for i, route := range routes {
		template := RoutingRule{Description: route.Description, Owner: route.Owner}
		t.addRulePatterns(&template, route)

		if err := t.addRules(route.Name, route.Channels, template); err != nil {
			return fmt.Errorf("routes[%d].name %q %w", i, route.Name, err)
		}
	}

	if err := t.addRules(fallbackRuleName, t.fallback, RoutingRule{MatchAll: true}); err != nil {
		return fmt.Errorf("fallback %w", err)
	}

	return nil
}

// addRulePatterns sets the patterns of the rule to those of the keys of the route.
func (t *routeTable) addRulePatterns(rule *RoutingRule, route *Route) {
	for _, key := range route.Keys {
		if text, ok := strings.CutSuffix(key, routeKeyWildcard); ok && !strings.HasPrefix(key, routeKeyWildcard) {
			rule.HasPrefix = append(rule.HasPrefix, text)
			continue
		}

		if entry, ok := t.keys[key]; ok {
			rule.Equals = append(rule.Equals, entry.text)

			for _, sep := range t.separators {
				rule.HasPrefix = append(rule.HasPrefix, entry.text+sep)
			}
		}
	}

	for _, entry := range t.wildcardKeys {
		if entry.route == route {
			rule.MatchesRegex = append(rule.MatchesRegex, entry.regex())
		}
	}
}

// addRules adds a copy of the template for each of the channels: the default one first, then sorted by alert type.
func (t *routeTable) addRules(name string, channels map[string]string, template RoutingRule) error {
	channelTypes := slices.SortedFunc(maps.Keys(channels), func(a, b string) int {
		return strings.Compare(routeRuleName("", a), routeRuleName("", b))
	})

	for _, channelType := range channelTypes {
		rule := template.clone()
		rule.Name = routeRuleName(name, channelType)
		rule.Channel = channels[channelType]

		if channelType != types.DefaultChannelType {
			rule.AlertType = channelType
		}

		if _, ok := t.rulesByName[rule.Name]; ok {
			return fmt.Errorf("clashes with another name: the routing rule name %q in GET /mappings must be unique", rule.Name)
		}

		t.rules = append(t.rules, rule)
		t.rulesByName[rule.Name] = rule
	}

	return nil
}
