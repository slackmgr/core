package restapi

import (
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/slackmgr/types"
)

// mappingsResponse is the /mappings response format.
type mappingsResponse struct {
	Rules            []*mappingRule `json:"rules"`
	StrictAlertTypes []string       `json:"strictAlertTypes"`
}

type mappingRule struct {
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Owner        string   `json:"owner"`
	AlertType    string   `json:"alertType"`
	Equals       []string `json:"equals"`
	HasPrefix    []string `json:"hasPrefix"`
	MatchesRegex []string `json:"matchesRegex"`
	Channel      string   `json:"channel"`
	MatchAll     bool     `json:"matchAll"`
}

// handleMappings returns the routing rules, in the order they are evaluated, and the strict alert types. If the
// settings have routes, they are translated to routing rules.
func (s *Server) handleMappings(c *gin.Context) {
	settings := s.apiSettings.Load()
	rules := settings.EffectiveRoutingRules()
	mappings := &mappingsResponse{
		Rules:            make([]*mappingRule, 0, len(rules)),
		StrictAlertTypes: append(make([]string, 0, len(settings.StrictAlertTypes)), settings.StrictAlertTypes...),
	}

	for _, rule := range rules {
		mappings.Rules = append(mappings.Rules, &mappingRule{
			Name:         rule.Name,
			Description:  rule.Description,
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
	routeKey, alertType, ok := routeQuery(c)
	if !ok {
		return
	}

	result := &types.RouteMatch{RouteKey: routeKey, AlertType: alertType}

	if match, ok := s.apiSettings.Load().MatchRule(routeKey, alertType, s.logger); ok {
		result.Matched = true
		result.MatchType = match.Type
		result.Pattern = match.Pattern
		result.Rule = &types.RouteMatchRule{
			Name:        match.Rule.Name,
			Description: match.Rule.Description,
			Owner:       match.Rule.Owner,
			AlertType:   match.Rule.AlertType,
			Channel:     match.Rule.Channel,
			ChannelName: s.managedChannelName(match.Rule.Channel),
		}
	}

	c.IndentedJSON(http.StatusOK, result)
}

// routeQuery returns the normalized routeKey and alertType query parameters. If they are invalid, it writes an error
// response and returns false.
func routeQuery(c *gin.Context) (string, string, bool) {
	routeKey := strings.ToLower(strings.TrimSpace(c.Query("routeKey")))
	alertType := strings.ToLower(strings.TrimSpace(c.Query("alertType")))

	if routeKey == "" {
		c.JSON(http.StatusBadRequest, errorResponse{Error: "The routeKey query parameter is required"})
		return "", "", false
	}

	if utf8.RuneCountInString(routeKey) > types.MaxRouteKeyLength {
		c.JSON(http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("The routeKey query parameter cannot be longer than %d characters", types.MaxRouteKeyLength)})
		return "", "", false
	}

	if utf8.RuneCountInString(alertType) > types.MaxRouteKeyLength {
		c.JSON(http.StatusBadRequest, errorResponse{Error: fmt.Sprintf("The alertType query parameter cannot be longer than %d characters", types.MaxRouteKeyLength)})
		return "", "", false
	}

	return routeKey, alertType, true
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
