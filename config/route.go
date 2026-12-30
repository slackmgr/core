package config

import (
	"maps"
	"slices"
	"strings"

	"github.com/slackmgr/types"
)

// Route maps route keys to Slack channels, typically for one team. See [APISettings.Routes].
//
// # Keys
//
// Keys are case-insensitive. A key matches in one of these ways:
//
//   - "dp" matches the route key "dp", and route keys that start with "dp" followed by one of the
//     [APISettings.KeySeparators], such as "dp-foo" and "dp/foo". It does not match "dpfoo".
//   - "dp*" matches all route keys that start with "dp"
//   - "*-dp" matches all route keys that end with "-dp", and "*-dp-*" all route keys that contain "-dp-"
//
// The longest matching key of all routes decides which route is used, so the order of the routes does not matter.
// If "dp" and "dp*" both match, "dp" is used. Keys that start with a wildcard are only used when no other key
// matches, and the first one (in the order of the routes) is used.
//
// The alert type has no influence on which route is used, only on which of its channels. An alert is never sent to
// a less specific route because the most specific one has no channel for its alert type.
//
// # Example Configuration
//
//	keySeparators: ["-", "/"]
//
//	fallback:
//	  channels:
//	    default: "C3456789012"  # #alerts-general
//
//	routes:
//	  - name: "payments"
//	    owner: "team-payments"
//	    domain: "Commerce"
//	    keys: ["payments", "checkout"]
//	    channels:
//	      default: "C1234567890"   # #payments-alerts
//	      security: "C2345678901"  # #payments-security
type Route struct {
	// Name is a unique identifier for the route, used in logging, validation errors and the REST API. Required.
	Name string `json:"name" mapstructure:"name" yaml:"name"`

	// Description provides human-readable documentation for the route. Optional.
	Description string `json:"description" mapstructure:"description" yaml:"description"`

	// Owner is the owner of the route, typically a team. It is free text, and does not affect routing. Optional,
	// with no default: an empty owner means that the owner is unknown.
	Owner string `json:"owner" mapstructure:"owner" yaml:"owner"`

	// Domain is the domain of the route, typically the part of the organization that the owner belongs to. It is
	// free text, and does not affect routing. Optional, with no default.
	Domain string `json:"domain" mapstructure:"domain" yaml:"domain"`

	// Keys lists the keys that the route matches. At least one is required, and a key can only be used once
	// in all routes.
	Keys []string `json:"keys" mapstructure:"keys" yaml:"keys"`

	// Channels maps alert types (case-insensitive) to Slack channel IDs. The entry [types.DefaultChannelType]
	// ("default") is used for alert types without an entry of their own, except those in
	// [APISettings.StrictAlertTypes]. At least one entry is required, but "default" is optional: without it,
	// alerts with other types are sent to the fallback channels.
	Channels map[string]string `json:"channels" mapstructure:"channels" yaml:"channels"`
}

// RouteFallback has the channels of alerts that the [APISettings.Routes] give no channel. See
// [APISettings.Fallback].
type RouteFallback struct {
	// Channels maps alert types (case-insensitive) to Slack channel IDs, like [Route.Channels]. The entry
	// [types.DefaultChannelType] ("default") is required, and so is an entry for each of the
	// [APISettings.StrictAlertTypes].
	Channels map[string]string `json:"channels" mapstructure:"channels" yaml:"channels"`
}

// RouteResult is the result of [APISettings.MatchRoute]: the route that a route key belongs to, and the channel of
// an alert type.
type RouteResult struct {
	// Route is a copy of the route with the matching key. Nil if no route has one.
	Route *Route

	// MatchType is how the route key matched. Empty if Route is nil.
	MatchType types.RouteKeyMatchType

	// Key is the key of the route that matched. Empty if Route is nil.
	Key string

	// Fallback is true if the channel is from [APISettings.Fallback]. This can be the case also when Route is
	// set, if the route has no channel for the alert type.
	Fallback bool

	// ChannelType is the entry in the channels that was used: the alert type, or [types.DefaultChannelType].
	ChannelType string

	// Channel is the Slack channel ID.
	Channel string
}

// clone returns a copy of the route that shares no slices or maps with it.
func (r *Route) clone() *Route {
	c := *r
	c.Keys = slices.Clone(r.Keys)
	c.Channels = maps.Clone(r.Channels)

	return &c
}

// hasChannel returns true if the fallback has a channel for the normalized alert type. The channels need not be
// normalized yet.
func (f *RouteFallback) hasChannel(alertType string) bool {
	if f == nil {
		return false
	}

	for t := range f.Channels {
		if strings.ToLower(strings.TrimSpace(t)) == alertType {
			return true
		}
	}

	return false
}
