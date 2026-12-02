package restapi

import (
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/slackmgr/types"
)

// mappingsResponse is the /mappings response format. It is kept compatible with the format of the earlier Slack
// Manager API, so that existing clients can keep fetching routing rules. The alertType and owner fields are
// additions, which such clients ignore.
type mappingsResponse struct {
	Rules []*mappingRule `json:"rules"`
}

type mappingRule struct {
	TeamName     string   `json:"teamName"`
	Description  string   `json:"description"`
	Owner        string   `json:"owner"`
	AlertType    string   `json:"alertType"`
	Equals       []string `json:"equals"`
	HasPrefix    []string `json:"hasPrefix"`
	MatchesRegex []string `json:"matchesRegex"`
	Channel      string   `json:"channel"`
	MatchAll     bool     `json:"matchAll"`
}

// handleMappings returns the routing rules.
//
// Existing clients require a non-empty description, so the rule name is used when the description is empty.
// The teamName field is the rule name (not the owner), as clients of the earlier API expect.
func (s *Server) handleMappings(c *gin.Context) {
	rules := s.apiSettings.Load().RoutingRules
	mappings := &mappingsResponse{Rules: make([]*mappingRule, 0, len(rules))}

	for _, rule := range rules {
		description := rule.Description
		if description == "" {
			description = rule.Name
		}

		mappings.Rules = append(mappings.Rules, &mappingRule{
			TeamName:     rule.Name,
			Description:  description,
			Owner:        rule.Owner,
			AlertType:    rule.AlertType,
			Equals:       rule.Equals,
			HasPrefix:    rule.HasPrefix,
			MatchesRegex: rule.MatchesRegex,
			Channel:      rule.Channel,
			MatchAll:     rule.MatchAll,
		})
	}

	c.IndentedJSON(http.StatusOK, mappings)
}

// handleMappingsMatch returns the routing rule that alerts with the route key (and optional alert type) of the
// query are routed by, using the same matching as alert routing. No match is a 200 response with matched false,
// so that clients can tell it apart from a 404 of a server without this endpoint.
func (s *Server) handleMappingsMatch(c *gin.Context) {
	routeKey := strings.ToLower(strings.TrimSpace(c.Query("routeKey")))
	alertType := strings.ToLower(strings.TrimSpace(c.Query("alertType")))

	if routeKey == "" {
		c.JSON(http.StatusBadRequest, errorResponse{Error: "The routeKey query parameter is required"})
		return
	}

	if utf8.RuneCountInString(routeKey) > types.MaxRouteKeyLength {
		c.JSON(http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("The routeKey query parameter cannot be longer than %d characters", types.MaxRouteKeyLength)})
		return
	}

	if utf8.RuneCountInString(alertType) > types.MaxRouteKeyLength {
		c.JSON(http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("The alertType query parameter cannot be longer than %d characters", types.MaxRouteKeyLength)})
		return
	}

	result := &types.RouteMatch{RouteKey: routeKey, AlertType: alertType}

	if rule, matchType, ok := s.apiSettings.Load().MatchRule(routeKey, alertType, s.logger); ok {
		result.Matched = true
		result.MatchType = matchType
		result.Rule = &types.RouteMatchRule{
			Name:        rule.Name,
			Description: rule.Description,
			Owner:       rule.Owner,
			AlertType:   rule.AlertType,
			Channel:     rule.Channel,
			ChannelName: s.managedChannelName(rule.Channel),
		}
	}

	c.IndentedJSON(http.StatusOK, result)
}

// managedChannelName returns the name of a channel that the Slack Manager is a member of, or an empty string if
// the channel is not managed. It uses the in-memory channel list only, so it never calls Slack.
func (s *Server) managedChannelName(channelID string) string {
	for _, channel := range s.channelInfoProvider.ManagedChannels() {
		if channel.ID == channelID {
			return channel.Name
		}
	}

	return ""
}
