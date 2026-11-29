package server

import (
	"net/http"
	"sort"

	"github.com/apimgr/timezones/src/common/i18n"
)

type pageRegistration struct {
	Path        string `json:"path"`
	Title       string `json:"title"`
	Description string `json:"-"`
	Order       int    `json:"-"`
	Sitemap     bool   `json:"-"`
}

type helpPageAPI struct {
	Title string `json:"title"`
	Path  string `json:"path"`
}

type pageDefinition struct {
	Hub         string
	OperationID string
	TitleKey    string
	DescKey     string
	Order       int
	Enabled     func(*Server) bool
}

var pageDefinitions = []pageDefinition{
	{Hub: "help", OperationID: "getServerHelpMcp", TitleKey: "mcp.title", DescKey: "mcp.description", Order: 10, Enabled: func(*Server) bool { return true }},
	{Hub: "preferences", OperationID: "getServerPreferencesTokens", TitleKey: "tokens.title", DescKey: "tokens.hub_description", Order: 10, Enabled: func(*Server) bool { return true }},
	{Hub: "preferences", OperationID: "getServerPreferencesSync", TitleKey: "preferences.sync_title", DescKey: "preferences.sync_description", Order: 20, Enabled: func(*Server) bool { return true }},
}

func (s *Server) registeredPages(hub, lang string) []pageRegistration {
	pages := make([]pageRegistration, 0)
	for _, definition := range pageDefinitions {
		if definition.Hub != hub || definition.Enabled == nil || !definition.Enabled(s) {
			continue
		}
		var registered Route
		for _, route := range s.routeRegistry().Routes() {
			if route.OperationID == definition.OperationID && route.Page && route.Method == http.MethodGet {
				registered = route
				break
			}
		}
		if registered.Path == "" {
			continue
		}
		pages = append(pages, pageRegistration{
			Path:        registered.Path,
			Title:       i18n.Translate(lang, definition.TitleKey),
			Description: i18n.Translate(lang, definition.DescKey),
			Order:       definition.Order,
			Sitemap:     registered.Sitemap,
		})
	}
	sort.SliceStable(pages, func(i, j int) bool { return pages[i].Order < pages[j].Order })
	return pages
}

func registeredPageSitemapExcluded(s *Server, path string) bool {
	for _, route := range s.routeRegistry().Routes() {
		if route.Page && route.Path == path && !route.Sitemap {
			return true
		}
	}
	return false
}

func (s *Server) registeredHelpPagesAPI(lang string) []helpPageAPI {
	registered := s.registeredPages("help", lang)
	pages := make([]helpPageAPI, 0, len(registered))
	for _, page := range registered {
		pages = append(pages, helpPageAPI{Title: page.Title, Path: page.Path})
	}
	return pages
}
