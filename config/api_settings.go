package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/slackmgr/types"
)

const (
	// MaxRouteMatchCacheSize is the maximum number of route key and alert type combinations whose match result
	// is cached by [APISettings.Match] and [APISettings.MatchRule]. When the cache is full, the oldest entry is
	// evicted (FIFO). The cache is reset when new settings are applied.
	MaxRouteMatchCacheSize = 10000
)

// slackChannelIDRegex matches Slack channel IDs: C (public), G (private) or D (direct message), followed by uppercase
// letters and digits. It rejects channel names, which are always lowercase.
var slackChannelIDRegex = regexp.MustCompile(`^[CGD][A-Z0-9]{8,14}$`)

// APISettings contains runtime configuration for the REST API server.
//
// These settings control how incoming alerts are routed to Slack channels when alerts
// specify a route key rather than a direct channel ID. Unlike APIConfig (which requires
// a restart to change), APISettings can be updated at runtime via the Server's update method.
//
// # Alert Routing
//
// Alerts can specify their destination in two ways:
//  1. Direct channel ID: The alert's slackChannelID field contains a channel ID (e.g., "C1234567890")
//  2. Route key: The alert's routeKey field contains a logical identifier that is matched
//     against Routes or RoutingRules to determine the target channel
//
// There are two formats for the routing configuration, and only one of them can be used at a time:
//   - Routes, KeySeparators and Fallback: the most specific key wins, and each route has a channel for
//     each alert type. See the [Route] documentation for details.
//   - RoutingRules: evaluated in precedence order (exact match > prefix match > regex match > match-all).
//     See the [RoutingRule] documentation for details.
//
// StrictAlertTypes applies to both formats.
//
// # Immutability
//
// Settings passed to the API Server are cloned internally to prevent external modifications
// from affecting the running system. Once settings are passed to the Server, any subsequent
// changes to the original struct will have no effect. To update settings, create a new
// APISettings instance and pass it to the Server's update method.
type APISettings struct {
	// RoutingRules defines how alerts with route keys are mapped to Slack channels.
	// Rules are evaluated in precedence order: exact match, prefix match, regex match,
	// then match-all. Within each precedence level, rules with a matching AlertType
	// take priority over rules with no AlertType specified.
	//
	// If no rules match an alert's route key, the API returns an error. Consider adding
	// a catch-all rule (MatchAll: true) as the last rule to handle unmatched alerts.
	//
	// RoutingRules cannot be combined with Routes, KeySeparators or Fallback.
	RoutingRules []*RoutingRule `json:"routingRules" mapstructure:"routingRules" yaml:"routingRules"`

	// Routes defines which Slack channels alerts with route keys are sent to. The order does not matter: the
	// longest matching key decides which route is used. See [Route]. Requires a Fallback, and cannot be combined
	// with RoutingRules.
	Routes []*Route `json:"routes" mapstructure:"routes" yaml:"routes"`

	// KeySeparators lists the characters that separate a key of a route from the rest of a route key. With
	// "-" and "/", the key "dp" also matches "dp-foo" and "dp/foo". Without separators (the default), a key
	// without wildcard only matches the identical route key. Each separator is a single character, and not a
	// letter, digit, whitespace or "*". Only used with Routes.
	KeySeparators []string `json:"keySeparators" mapstructure:"keySeparators" yaml:"keySeparators"`

	// Fallback has the channels of alerts with a route key that no route matches, or with an alert type that the
	// matching route has no channel for. Required with Routes, and only used with them.
	Fallback *RouteFallback `json:"fallback" mapstructure:"fallback" yaml:"fallback"`

	// StrictAlertTypes lists alert types that are only routed by rules with that exact AlertType.
	//
	// By default, an alert whose type has no matching rule at a precedence level falls back to a rule with no
	// AlertType at that level, and finally to a match-all rule with no AlertType. For a strict alert type, rules
	// with no AlertType are skipped at every level, so an alert of that type that no typed rule matches is routed
	// by the match-all rule with that type. This keeps a separate line of alerts (with its own channels) from
	// leaking into the channels of the regular rules.
	//
	// With Routes, the "default" channels of the routes and the fallback are not used for strict alert types.
	//
	// Every strict alert type must have a match-all rule with that AlertType (or with Routes, a fallback channel
	// for the alert type); InitAndValidate rejects the settings otherwise. Values are case-insensitive, and must be non-empty and unique.
	StrictAlertTypes []string `json:"strictAlertTypes" mapstructure:"strictAlertTypes" yaml:"strictAlertTypes"`

	// APIKeys are the API keys accepted by the built-in API key authentication. They are only used when the
	// server has API key authentication enabled (Server.WithAPIKeyAuth); otherwise they are ignored.
	//
	// Keys can be added, rotated and revoked at runtime by updating the settings. Removing all keys does not
	// disable authentication: requests are then rejected (or let through anonymously in permissive mode).
	APIKeys []*APIKey `json:"apiKeys" mapstructure:"apiKeys" yaml:"apiKeys"`

	// DefaultChannelAccess decides whether authenticated principals that no access rule applies to may send
	// alerts to all channels ([ChannelAccessAllow], the default) or to none ([ChannelAccessDeny]). It is only
	// used when authentication is enabled. Unauthenticated requests (authentication disabled, or anonymous in
	// permissive mode) are never restricted.
	DefaultChannelAccess string `json:"defaultChannelAccess" mapstructure:"defaultChannelAccess" yaml:"defaultChannelAccess"`

	// AccessRules restrict the Slack channels that authenticated principals may send alerts to. See
	// [AccessRule] and [APISettings.ChannelAccessAllowed]. They are only used when authentication is enabled,
	// and are replaced by a custom types.ChannelAuthorizer if the server has one.
	AccessRules []*AccessRule `json:"accessRules" mapstructure:"accessRules" yaml:"accessRules"`

	ruleMatchCache   *routeMatchCache
	routeTable       *routeTable // nil unless the settings have routes
	strictAlertTypes map[string]struct{}
	initialized      bool
}

// RoutingRule defines a single rule for mapping alert route keys to Slack channels.
//
// # Matching Behavior
//
// A rule matches an alert's route key using one of these mechanisms (in precedence order):
//
//  1. Exact match (Equals): The route key exactly matches one of the Equals values
//  2. Prefix match (HasPrefix): The route key starts with one of the HasPrefix values
//  3. Regex match (MatchesRegex): The route key matches one of the regular expressions
//  4. Match-all (MatchAll): The rule matches any route key (used for catch-all rules)
//
// All matching is case-insensitive. A rule must have at least one matching mechanism
// configured (Equals, HasPrefix, MatchesRegex, or MatchAll).
//
// # AlertType Filtering
//
// If AlertType is set, the rule only matches alerts with that specific type. Rules
// with a matching AlertType take precedence over rules with no AlertType at the same
// precedence level. This allows routing different alert types to different channels
// even when they share the same route key.
//
// Rules with no AlertType match alerts of any type, unless the type is listed in
// APISettings.StrictAlertTypes.
//
// # Example Configuration
//
//	routingRules:
//	  - name: "security-alerts"
//	    owner: "team-security"
//	    alertType: "security"
//	    hasPrefix: ["prod-", "staging-"]
//	    channel: "C1234567890"  # #security-alerts
//
//	  - name: "prod-metrics"
//	    equals: ["prod-metrics", "production"]
//	    channel: "C2345678901"  # #prod-monitoring
//
//	  - name: "catch-all"
//	    matchAll: true
//	    channel: "C3456789012"  # #alerts-general
type RoutingRule struct {
	// Name is a unique identifier for the rule, used in logging and debugging.
	// Does not affect routing behavior. Required and must be unique across all rules.
	Name string `json:"name" mapstructure:"name" yaml:"name"`

	// Description provides human-readable documentation for the rule.
	// Does not affect routing behavior. Optional.
	Description string `json:"description" mapstructure:"description" yaml:"description"`

	// Owner is the owner of the rule, typically a team. It is free text, used by other
	// applications to determine who owns a route key (see GET /mappings/match in the REST API).
	// Does not affect routing behavior. Optional, with no default: an empty owner means that
	// the owner is unknown. Surrounding whitespace is trimmed; the case is kept.
	Owner string `json:"owner" mapstructure:"owner" yaml:"owner"`

	// AlertType restricts this rule to alerts of a specific type. The value is
	// case-insensitive and matched against the alert's type field. Common values
	// include "security", "compliance", "metrics", "infrastructure".
	//
	// When multiple rules match a route key, rules with a matching AlertType take
	// precedence over rules with no AlertType. Leave empty to match all alert types
	// except those in APISettings.StrictAlertTypes.
	AlertType string `json:"alertType" mapstructure:"alertType" yaml:"alertType"`

	// Equals lists exact route key values that this rule matches. Matching is
	// case-insensitive. The rule matches if the alert's route key equals any value
	// in this list. Exact matches have the highest precedence.
	Equals []string `json:"equals" mapstructure:"equals" yaml:"equals"`

	// HasPrefix lists route key prefixes that this rule matches. Matching is
	// case-insensitive. The rule matches if the alert's route key starts with any
	// value in this list. Prefix matches have second-highest precedence.
	HasPrefix []string `json:"hasPrefix" mapstructure:"hasPrefix" yaml:"hasPrefix"`

	// MatchesRegex lists regular expressions that this rule matches against route keys.
	// Patterns are automatically made case-insensitive ((?i) is prepended if not present).
	// The rule matches if the alert's route key matches any pattern. Regex matches
	// have third-highest precedence.
	MatchesRegex []string `json:"matchesRegex" mapstructure:"matchesRegex" yaml:"matchesRegex"`

	// MatchAll makes this rule match any route key, regardless of value. Used to
	// create catch-all rules that handle alerts not matched by more specific rules.
	// Match-all rules have the lowest precedence - they only match when no other
	// rule matches. Only one catch-all rule per AlertType is typically needed.
	MatchAll bool `json:"matchAll" mapstructure:"matchAll" yaml:"matchAll"`

	// Channel is the Slack channel ID where matching alerts are sent. Must be a valid
	// channel ID (e.g., "C1234567890"), not a channel name. Required.
	Channel string `json:"channel" mapstructure:"channel" yaml:"channel"`

	regex []*regexp.Regexp
}

// Clone creates a deep copy of the APISettings by marshaling to JSON and back.
// The returned clone is NOT initialized - InitAndValidate() must be called before use.
//
// This method is used internally by the API Server to ensure that external modifications
// to the original settings struct do not affect the running system.
//
// Only exported fields are copied. Unexported fields (compiled regexes, cache, mutex,
// initialized flag) are intentionally excluded since InitAndValidate() rebuilds them.
func (s *APISettings) Clone() (*APISettings, error) {
	data, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal settings: %w", err)
	}

	clone := &APISettings{}
	if err := json.Unmarshal(data, clone); err != nil {
		return nil, fmt.Errorf("failed to unmarshal settings: %w", err)
	}

	return clone, nil
}

// InitAndValidate initializes internal data structures and validates all routing rules (or routes) and API keys.
//
// This method performs the following operations:
//  1. Normalizes all string values (trims whitespace, converts to lowercase for matching)
//  2. Validates that each rule has a unique, non-empty name
//  3. Compiles regular expressions for MatchesRegex patterns
//  4. Validates that each rule has at least one matching mechanism configured
//  5. Validates that all channel IDs are valid Slack channel ID format
//  6. Validates the strict alert types (see [APISettings.StrictAlertTypes])
//  7. Validates the routes, key separators and fallback (see [Route]), which cannot be combined with routing rules
//  8. Validates the API keys (see [APIKey]), the default channel access and the access rules (see [AccessRule])
//  9. Initializes the route match cache for performance (see [MaxRouteMatchCacheSize])
//
// This method is idempotent - calling it multiple times on an already-initialized
// APISettings has no effect. The API Server calls this internally when settings
// are updated, so external callers typically don't need to call it directly.
//
// Returns an error describing the first validation failure encountered, or nil if valid.
func (s *APISettings) InitAndValidate(logger types.Logger) error {
	if s.initialized {
		return nil
	}

	if s.usesRoutes() && len(s.RoutingRules) > 0 {
		return errors.New("routingRules cannot be combined with routes, keySeparators or fallback")
	}

	ruleNames := make(map[string]struct{})

	for i, r := range s.RoutingRules {
		if r == nil {
			return fmt.Errorf("rule[%d] cannot be null", i)
		}

		r.Name = strings.TrimSpace(r.Name)

		if r.Name == "" {
			return fmt.Errorf("rule[%d].name cannot be empty", i)
		}

		if _, ok := ruleNames[r.Name]; ok {
			return fmt.Errorf("rule[%d].name is not unique", i)
		}

		ruleNames[r.Name] = struct{}{}

		r.Description = strings.TrimSpace(r.Description)
		r.Owner = strings.TrimSpace(r.Owner)

		r.AlertType = strings.ToLower(strings.TrimSpace(r.AlertType))

		for j, s := range r.Equals {
			s = strings.ToLower(strings.TrimSpace(s))

			if s == "" {
				return fmt.Errorf("rule[%d].equals[%d] cannot be empty", i, j)
			}

			r.Equals[j] = s
		}

		for j, s := range r.HasPrefix {
			s = strings.ToLower(strings.TrimSpace(s))

			if s == "" {
				return fmt.Errorf("rule[%d].hasPrefix[%d] cannot be empty", i, j)
			}

			r.HasPrefix[j] = s
		}

		r.regex = make([]*regexp.Regexp, 0, len(r.MatchesRegex))

		for j, s := range r.MatchesRegex {
			s = strings.TrimSpace(s)

			if s == "" {
				return fmt.Errorf("rule[%d].matchesRegex[%d] cannot be empty", i, j)
			}

			// Ensure that the regex is case insensitive
			if !strings.HasPrefix(s, "(?i)") {
				s = "(?i)" + s
			}

			regex, err := regexp.Compile(s)
			if err != nil {
				return fmt.Errorf("failed to compile regex for rule[%d]: %w", i, err)
			}

			r.MatchesRegex[j] = s
			r.regex = append(r.regex, regex)
		}

		if !r.MatchAll && allItemsAreEmpty(r.Equals) && allItemsAreEmpty(r.HasPrefix) && allItemsAreEmpty(r.MatchesRegex) {
			return fmt.Errorf("rule[%d] does not match anything", i)
		}

		r.Channel = strings.TrimSpace(r.Channel)

		if r.Channel == "" {
			return fmt.Errorf("rule[%d].channel cannot be empty", i)
		}

		if !slackChannelIDRegex.MatchString(r.Channel) {
			return fmt.Errorf("rule[%d].channel is not a valid Slack channel ID", i)
		}
	}

	if err := s.initStrictAlertTypes(); err != nil {
		return err
	}

	if s.usesRoutes() {
		if err := s.initRoutes(); err != nil {
			return err
		}
	}

	if err := s.initAPIKeys(); err != nil {
		return err
	}

	if err := s.initAccessRules(); err != nil {
		return err
	}

	s.ruleMatchCache = newRouteMatchCache(MaxRouteMatchCacheSize)
	s.initialized = true

	logger.Infof("API settings initialized with %d routing rules, %d routes, %d strict alert types, %d API keys and %d access rules (default channel access: %s)", len(s.RoutingRules), len(s.Routes), len(s.StrictAlertTypes), len(s.APIKeys), len(s.AccessRules), s.DefaultChannelAccess)

	for i, rule := range s.RoutingRules {
		logger.Debugf("Routing rule #%d name:%s channel:%s equals:%v hasPrefix:%v regex:%v matchAll:%v", i, rule.Name, rule.Channel, rule.Equals, rule.HasPrefix, rule.MatchesRegex, rule.MatchAll)
	}

	for i, route := range s.Routes {
		logger.Debugf("Route #%d name:%s keys:%v channels:%v", i, route.Name, route.Keys, route.Channels)
	}

	return nil
}

// Match finds the target Slack channel for an alert based on its route key and alert type.
//
// The method evaluates routing rules in precedence order to find the best match:
//
//  1. Exact match (Equals) - highest precedence
//  2. Prefix match (HasPrefix)
//  3. Regex match (MatchesRegex)
//  4. Match-all rule (MatchAll) - lowest precedence, used as catch-all
//
// Within each precedence level, rules with a matching AlertType take priority over rules
// with no AlertType configured. This allows different alert types to be routed to different
// channels even when they share the same route key. Rules with no AlertType are skipped for
// alert types in [APISettings.StrictAlertTypes].
//
// If the settings have routes, the channel is found as described for [Route] instead.
//
// Results are cached for performance, as route matching occurs frequently during alert
// processing. The cache holds at most [MaxRouteMatchCacheSize] entries; when it is full, the
// oldest entry is evicted (FIFO). Both the route key and alert type are trimmed and normalized
// to lowercase before matching.
//
// Returns the target channel ID and true if a match is found, or ("", false) if no
// routing rule matches the given route key and alert type.
func (s *APISettings) Match(routeKey, alertType string, logger types.Logger) (string, bool) {
	result := s.match(routeKey, alertType, logger)
	if result.rule == nil {
		return "", false
	}

	return result.rule.Channel, true
}

// RuleMatch is the result of [APISettings.MatchRule]: the routing rule that a route key matches, and how.
type RuleMatch struct {
	// Rule is a copy of the matching routing rule.
	Rule *RoutingRule

	// Type is the kind of match that selected the rule.
	Type types.RouteMatchType

	// Pattern is the value of the rule that matched the route key: the exact value (Equals), the prefix
	// (HasPrefix) or the regular expression (MatchesRegex), as normalized by [APISettings.InitAndValidate].
	// When several values of the rule match, it is the first one in the rule's list. Empty for a match-all rule.
	Pattern string
}

// MatchRule finds the routing rule for a route key and alert type, using the same rules and
// precedence as [APISettings.Match]. It returns the matching rule (a copy), the kind of match
// that selected it and the value of the rule that matched, and true; or (nil, false) if no
// rule matches.
//
// If the settings have routes, the rule is one of [APISettings.EffectiveRoutingRules], and it is a match-all rule if
// the channel is a fallback channel. Use [APISettings.MatchRoute] to get the route.
func (s *APISettings) MatchRule(routeKey, alertType string, logger types.Logger) (*RuleMatch, bool) {
	result := s.match(routeKey, alertType, logger)
	if result.rule == nil {
		return nil, false
	}

	return &RuleMatch{Rule: result.rule.clone(), Type: result.matchType, Pattern: result.pattern}, true
}

// MatchRoute finds the route and channel for a route key and alert type, as used by [APISettings.Match]. The
// result is a copy. It returns (nil, false) if the settings have no routes (see [APISettings.UsesRoutes]). Otherwise
// there is always a result, since unmatched alerts have a fallback channel.
func (s *APISettings) MatchRoute(routeKey, alertType string, logger types.Logger) (*RouteResult, bool) {
	if s.routeTable == nil {
		return nil, false
	}

	result := *s.match(routeKey, alertType, logger).route
	if result.Route != nil {
		result.Route = result.Route.clone()
	}

	return &result, true
}

// UsesRoutes returns true if the (initialized) settings have the routes format, and false if they have routing rules
// or no routing configuration at all.
func (s *APISettings) UsesRoutes() bool {
	return s.routeTable != nil
}

// EffectiveRoutingRules returns a copy of the routing rules. If the settings have routes, they are translated to
// routing rules: one for each channel of each route, named after the route (with the alert type added, as in
// "name:type", unless it is the default channel), and match-all rules named FALLBACK for the fallback channels.
//
// The translated rules describe the routes, but should not be used for matching, since routing rules cannot express
// that the longest key is used. Use [APISettings.MatchRule] or [APISettings.MatchRoute] instead.
func (s *APISettings) EffectiveRoutingRules() []*RoutingRule {
	rules := s.RoutingRules
	if s.routeTable != nil {
		rules = s.routeTable.rules
	}

	clones := make([]*RoutingRule, 0, len(rules))
	for _, rule := range rules {
		clones = append(clones, rule.clone())
	}

	return clones
}

// match normalizes the route key and alert type, and returns the (cached) matching rule. The returned rule is
// shared and must not be modified.
func (s *APISettings) match(routeKey, alertType string, logger types.Logger) routeMatchResult {
	routeKey = strings.ToLower(strings.TrimSpace(routeKey))
	alertType = strings.ToLower(strings.TrimSpace(alertType))
	key := routeMatchCacheKey{routeKey: routeKey, alertType: alertType}

	if result, ok := s.ruleMatchCache.get(key); ok {
		return result
	}

	result, reason := s.matchRoutingRule(routeKey, alertType)

	// Concurrent misses for the same key may both evaluate the rules. The result is the same, and add ignores
	// keys that are already cached.
	s.ruleMatchCache.add(key, result)

	if result.rule != nil {
		logger.Debugf("Matched route key '%s' and alert type '%s' to rule %s (channel %s): %s", routeKey, alertType, result.rule.Name, result.rule.Channel, reason)
	} else {
		logger.Debugf("No matching route found for key '%s' and alert type '%s'", routeKey, alertType)
	}

	return result
}

// matchRoutingRule evaluates the rules in precedence order, and returns the match (with a nil rule if none
// matches) and the reason, for logging.
func (s *APISettings) matchRoutingRule(key, alertType string) (routeMatchResult, string) {
	if s.routeTable != nil {
		return s.routeTable.match(key, alertType)
	}

	if len(s.RoutingRules) == 0 {
		return routeMatchResult{}, "no rules defined"
	}

	if key != "" {
		levels := []struct {
			matchType types.RouteMatchType
			match     func(*RoutingRule, string) (string, bool)
		}{
			{types.RouteMatchEquals, (*RoutingRule).matchEquals},
			{types.RouteMatchPrefix, (*RoutingRule).matchPrefix},
			{types.RouteMatchRegex, (*RoutingRule).matchRegex},
		}

		for _, level := range levels {
			if result, reason := s.findRule(key, alertType, level.matchType, level.match); result.rule != nil {
				return result, reason
			}
		}
	}

	// Finally, try to find a match-all rule
	return s.findRuleWithMatchAll(alertType)
}

// findRule returns the first rule that matches the key with match and has the alert type, or else the first
// rule that matches the key and has no alert type (unless the alert type is strict).
func (s *APISettings) findRule(key, alertType string, matchType types.RouteMatchType, match func(*RoutingRule, string) (string, bool)) (routeMatchResult, string) {
	var emptyAlertTypeMatch routeMatchResult

	strict := s.isStrictAlertType(alertType)

	for _, rule := range s.RoutingRules {
		pattern, ok := match(rule, key)
		if !ok {
			continue
		}

		if alertType == rule.AlertType {
			return routeMatchResult{rule: rule, matchType: matchType, pattern: pattern}, fmt.Sprintf("%s match for key, exact match for alert type", matchType)
		} else if rule.AlertType == "" && !strict && emptyAlertTypeMatch.rule == nil {
			emptyAlertTypeMatch = routeMatchResult{rule: rule, matchType: matchType, pattern: pattern}
		}
	}

	if emptyAlertTypeMatch.rule != nil {
		return emptyAlertTypeMatch, fmt.Sprintf("%s match for key, no match for alert type", matchType)
	}

	return routeMatchResult{}, fmt.Sprintf("no %s match found", matchType)
}

func (s *APISettings) findRuleWithMatchAll(alertType string) (routeMatchResult, string) {
	// First try to find a match-all rule with the correct alert type
	for _, rule := range s.RoutingRules {
		if rule.MatchAll && alertType == rule.AlertType {
			return routeMatchResult{rule: rule, matchType: types.RouteMatchAll}, "match-all rule with exact alert type"
		}
	}

	if s.isStrictAlertType(alertType) {
		return routeMatchResult{}, "no match-all rule with exact alert type for strict alert type"
	}

	// Then try to find a match-all rule with an empty alert type
	for _, rule := range s.RoutingRules {
		if rule.MatchAll && rule.AlertType == "" {
			return routeMatchResult{rule: rule, matchType: types.RouteMatchAll}, "match-all rule with no alert type"
		}
	}

	return routeMatchResult{}, "no matching rule found"
}

// initStrictAlertTypes normalizes and validates the strict alert types: they must be non-empty, unique, and have a
// match-all rule with the same alert type, or with routes, a fallback channel for the alert type.
func (s *APISettings) initStrictAlertTypes() error {
	s.strictAlertTypes = make(map[string]struct{}, len(s.StrictAlertTypes))

	for i, t := range s.StrictAlertTypes {
		t = strings.ToLower(strings.TrimSpace(t))

		if t == "" {
			return fmt.Errorf("strictAlertTypes[%d] cannot be empty", i)
		}

		if _, ok := s.strictAlertTypes[t]; ok {
			return fmt.Errorf("strictAlertTypes[%d] is not unique", i)
		}

		if s.usesRoutes() {
			if t == types.DefaultChannelType {
				return fmt.Errorf("strictAlertTypes[%d] cannot be %q", i, t)
			}

			if !s.Fallback.hasChannel(t) {
				return fmt.Errorf("strictAlertTypes[%d] (%s) has no channel in fallback.channels", i, t)
			}

			s.StrictAlertTypes[i] = t
			s.strictAlertTypes[t] = struct{}{}

			continue
		}

		hasMatchAll := slices.ContainsFunc(s.RoutingRules, func(r *RoutingRule) bool {
			return r.MatchAll && r.AlertType == t
		})

		if !hasMatchAll {
			return fmt.Errorf("strictAlertTypes[%d] (%s) has no match-all rule with that alert type", i, t)
		}

		s.StrictAlertTypes[i] = t
		s.strictAlertTypes[t] = struct{}{}
	}

	return nil
}

// isStrictAlertType returns true if the (normalized) alert type is in [APISettings.StrictAlertTypes].
// The empty alert type is never strict.
func (s *APISettings) isStrictAlertType(alertType string) bool {
	_, ok := s.strictAlertTypes[alertType]
	return ok
}

// clone returns a copy of the rule that shares no slices with it.
func (r *RoutingRule) clone() *RoutingRule {
	c := *r
	c.Equals = slices.Clone(r.Equals)
	c.HasPrefix = slices.Clone(r.HasPrefix)
	c.MatchesRegex = slices.Clone(r.MatchesRegex)
	c.regex = slices.Clone(r.regex)

	return &c
}

// matchEquals returns the exact value of the rule that equals key, if any.
func (r *RoutingRule) matchEquals(key string) (string, bool) {
	if slices.Contains(r.Equals, key) {
		return key, true
	}

	return "", false
}

// matchPrefix returns the first prefix of the rule that key starts with, if any.
func (r *RoutingRule) matchPrefix(key string) (string, bool) {
	for _, s := range r.HasPrefix {
		if strings.HasPrefix(key, s) {
			return s, true
		}
	}

	return "", false
}

// matchRegex returns the first regular expression of the rule that key matches, if any.
func (r *RoutingRule) matchRegex(key string) (string, bool) {
	for i, regex := range r.regex {
		if regex.MatchString(key) {
			return r.MatchesRegex[i], true
		}
	}

	return "", false
}

func allItemsAreEmpty(items []string) bool {
	for _, s := range items {
		if s != "" {
			return false
		}
	}
	return true
}
