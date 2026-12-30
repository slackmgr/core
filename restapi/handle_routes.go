package restapi

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/slackmgr/types"
)

// routesNotConfigured is the error of the /routes endpoints when the settings have no routes. It tells clients apart
// from servers without these endpoints.
const routesNotConfigured = "The server is not configured with routes. Use GET /mappings for the routing rules"

// routesResponse is the /routes response format.
type routesResponse struct {
	KeySeparators    []string               `json:"keySeparators"`
	StrictAlertTypes []string               `json:"strictAlertTypes"`
	Fallback         *routeFallbackResponse `json:"fallback"`
	Routes           []*routeResponse       `json:"routes"`
}

type routeFallbackResponse struct {
	Channels map[string]string `json:"channels"`
}

type routeResponse struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Owner       string            `json:"owner"`
	Domain      string            `json:"domain"`
	Keys        []string          `json:"keys"`
	Channels    map[string]string `json:"channels"`
}

// handleRoutes returns the routes, the fallback channels and the settings that affect how they match. If the settings
// have no routes, the response is 404.
func (s *Server) handleRoutes(c *gin.Context) {
	settings := s.apiSettings.Load()

	if !settings.UsesRoutes() {
		c.JSON(http.StatusNotFound, errorResponse{Error: routesNotConfigured})
		return
	}

	response := &routesResponse{
		KeySeparators:    append(make([]string, 0, len(settings.KeySeparators)), settings.KeySeparators...),
		StrictAlertTypes: append(make([]string, 0, len(settings.StrictAlertTypes)), settings.StrictAlertTypes...),
		Fallback:         &routeFallbackResponse{Channels: settings.Fallback.Channels},
		Routes:           make([]*routeResponse, 0, len(settings.Routes)),
	}

	for _, route := range settings.Routes {
		response.Routes = append(response.Routes, &routeResponse{
			Name:        route.Name,
			Description: route.Description,
			Owner:       route.Owner,
			Domain:      route.Domain,
			Keys:        route.Keys,
			Channels:    route.Channels,
		})
	}

	c.IndentedJSON(http.StatusOK, response)
}

// handleRoutesMatch returns the route and channel for the route key (and optional alert type) of the query, using the
// same matching as alert routing. If the settings have no routes, the response is 404.
func (s *Server) handleRoutesMatch(c *gin.Context) {
	settings := s.apiSettings.Load()

	if !settings.UsesRoutes() {
		c.JSON(http.StatusNotFound, errorResponse{Error: routesNotConfigured})
		return
	}

	routeKey, alertType, ok := routeQuery(c)
	if !ok {
		return
	}

	match, ok := settings.MatchRoute(routeKey, alertType, s.logger)
	if !ok {
		c.JSON(http.StatusNotFound, errorResponse{Error: routesNotConfigured})
		return
	}

	result := &types.RouteResolution{
		RouteKey:    routeKey,
		AlertType:   alertType,
		MatchType:   match.MatchType,
		Key:         match.Key,
		Fallback:    match.Fallback,
		ChannelType: match.ChannelType,
		Channel:     match.Channel,
		ChannelName: s.managedChannelName(match.Channel),
	}

	if match.Route != nil {
		result.Route = &types.RouteResolutionRoute{
			Name:        match.Route.Name,
			Description: match.Route.Description,
			Owner:       match.Route.Owner,
			Domain:      match.Route.Domain,
		}
	}

	c.IndentedJSON(http.StatusOK, result)
}
