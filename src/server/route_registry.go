package server

import (
	"fmt"
	"net/http"
	httppprof "net/http/pprof"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
)

// Route is the shared description of an HTTP endpoint and its wire behavior.
type Route struct {
	Method      string
	Path        string
	OperationID string
	Summary     string
	Auth        string
	Listed      bool
	Internal    bool
	DebugOnly   bool
	Page        bool
	Sitemap     bool
	Request     any
	Response    any
	Primary     string
	Message     string
	Binary      string
	Handler     http.HandlerFunc
}

// routeRegistry keeps endpoint metadata and the mounted handler together.
type routeRegistry struct {
	router  chi.Router
	version string
	routes  []Route
}

type routeModel string

type routeInput struct {
	Body  any
	Query []routeParameter
}

type routeParameter struct {
	Name        string
	Type        string
	Required    bool
	Description string
}

func newRouteRegistry(router chi.Router) *routeRegistry {
	return &routeRegistry{router: router}
}

func (registry *routeRegistry) Add(route Route) {
	if route.Method == "" || route.Path == "" || route.Handler == nil {
		panic("route requires method, path, and handler")
	}
	if route.Auth == "" {
		route.Auth = "none"
	}
	for _, existing := range registry.routes {
		if strings.EqualFold(existing.Method, route.Method) && existing.Path == route.Path {
			panic(fmt.Sprintf("duplicate route %s %s", route.Method, route.Path))
		}
	}
	registry.routes = append(registry.routes, route)
	version := registry.version
	if version == "" {
		version = "v1"
	}
	path := strings.ReplaceAll(route.Path, "{api_version}", version)
	registry.router.Method(route.Method, path, route.Handler)
}

func (registry *routeRegistry) Routes() []Route {
	return append([]Route(nil), registry.routes...)
}

func (registry *routeRegistry) Find(method, path string) (Route, bool) {
	for _, route := range registry.routes {
		if strings.EqualFold(route.Method, method) && registry.pathMatches(route.Path, path) {
			return route, true
		}
	}
	return Route{}, false
}

func (registry *routeRegistry) pathMatches(pattern, path string) bool {
	version := registry.version
	if version == "" {
		version = "v1"
	}
	pattern = strings.ReplaceAll(pattern, "{api_version}", version)
	patternParts := strings.Split(strings.Trim(pattern, "/"), "/")
	pathParts := strings.Split(strings.Trim(path, "/"), "/")
	for index, part := range patternParts {
		if part == "*" {
			return index < len(pathParts)
		}
		if index >= len(pathParts) {
			return false
		}
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			continue
		}
		if part != pathParts[index] {
			return false
		}
	}
	return len(patternParts) == len(pathParts)
}

func (s *Server) routeFor(method, path string) (Route, bool) {
	registry := s.routeRegistry()
	if route, ok := registry.Find(method, path); ok {
		return route, true
	}
	// Canonical API metadata also applies to the .txt view of an endpoint.
	return registry.Find(method, strings.TrimSuffix(path, ".txt"))
}

func (registry *routeRegistry) Listed() []Route {
	var routes []Route
	for _, route := range registry.routes {
		if route.Listed && !route.Internal && route.Auth != "operator" && route.Auth != "service" {
			routes = append(routes, route)
		}
	}
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Path == routes[j].Path {
			return routes[i].Method < routes[j].Method
		}
		return routes[i].Path < routes[j].Path
	})
	return routes
}

func (s *Server) routeRegistry() *routeRegistry {
	registry := newRouteRegistry(nil)
	if s == nil {
		return registry
	}
	registry.router = s.router
	if s.config != nil {
		registry.version = s.config.Server.APIVersion
	}
	registry.routes = append(registry.routes, s.routes...)
	return registry
}

func (s *Server) mountAPIRoutes(registry *routeRegistry) {
	add := func(method, path, id, summary, auth string, listed bool, request, response any, handler http.HandlerFunc) {
		var query []routeParameter
		if method == http.MethodGet {
			query = routeQueryMetadata(path)
		}
		request = routeInput{Body: request, Query: query}
		route := Route{Method: method, Path: path, OperationID: id, Summary: summary, Auth: auth, Listed: listed, Request: request, Response: response, Handler: handler}
		if auth == "service" {
			route.Internal = true
		}
		if id == "getTimezoneCount" || id == "getTimezoneCountAlias" {
			route.Primary = "count"
		}
		if id == "downloadCLIBinary" {
			route.Binary = "application/octet-stream"
		}
		if id == "checkAPIToken" || id == "mcpEndpoint" || id == "mcpRootAlias" || id == "mcpAPIAlias" || id == "discoverServer" {
			route.Internal = true
		}
		if id == "downloadCLIBinary" && configBoolAt(s.config.Values, "cli", "binary_download", "require_auth") {
			route.Auth = "token"
		}
		registry.Add(route)
	}
	const api = "/api/{api_version}"
	add("GET", api, "getAPIRoot", "Get API identity and endpoint entry points", "none", true, nil, routeModel("APIResponse"), s.handleAPIRoot)
	add("GET", api+"/homepage", "getHomepage", "Get localized homepage content", "none", true, nil, routeModel("HomepageResponse"), s.handleHomepageAPI)
	add("GET", api+"/server/auth/check", "checkAPIToken", "Check the presented API credential", "token", false, nil, routeModel("APIResponse"), s.handleAuthCheck)
	add("GET", api+"/server/about", "getAboutPage", "Get about information", "none", true, nil, routeModel("PageResponse"), s.handleAboutAPI)
	add("GET", api+"/server/help", "getHelpPage", "Get help information", "none", true, nil, routeModel("PageResponse"), s.handleHelpAPI)
	add("GET", api+"/server/help/mcp", "getMCPHelpPage", "Get Model Context Protocol connection help", "none", true, nil, routeModel("MCPHelpResponse"), s.handleMCPHelpAPI)
	add("GET", api+"/server/privacy", "getPrivacyPage", "Get privacy information", "none", true, nil, routeModel("PrivacyResponse"), s.handlePrivacyAPI)
	add("GET", api+"/server/terms", "getTermsPage", "Get terms of service", "none", true, nil, routeModel("PageResponse"), s.handleTermsAPI)
	add("GET", api+"/server/dpo", "getDPOContact", "Get data protection officer contact information", "none", true, nil, routeModel("DPOResponse"), s.handleDPOAPI)
	add("GET", api+"/server/security", "getSecurityInfo", "Get security reporting information", "none", true, nil, routeModel("SecurityResponse"), s.handleSecurityAPI)
	add("GET", api+"/server/security/policy", "getSecurityPolicy", "Get the coordinated disclosure policy", "none", true, nil, routeModel("SecurityPolicyResponse"), s.handleSecurityPolicyAPI)
	add("GET", api+"/server/security/thanks", "getSecurityThanks", "List public security acknowledgments", "none", true, nil, routeModel("SecurityThanksResponse"), s.handleSecurityThanksAPI)
	add("GET", api+"/server/contact", "getContactForm", "Get contact form field descriptors", "none", true, nil, routeModel("ContactFormResponse"), s.handleSecurityContactInfoAPI)
	add("POST", api+"/server/contact", "submitContactReport", "Submit or confirm a contact or security report", "none", true, routeModel("ContactSubmissionRequest"), routeModel("ContactSubmissionResponse"), s.handleSecurityContactAPI)
	add("GET", api+"/server/preferences", "getPreferences", "Get this browser's preferences", "none", true, nil, routeModel("PreferenceResponse"), s.handlePreferencesAPI)
	add("POST", api+"/server/preferences", "savePreferences", "Save browser preferences", "none", true, routeModel("PreferenceRequest"), routeModel("PreferenceApplyResponse"), s.handlePreferencesSaveAPI)
	add("GET", api+"/server/preferences/sync", "exportPreferences", "Export browser preferences", "none", true, nil, routeModel("PreferenceSyncResponse"), s.handlePreferencesSyncAPI)
	add("GET", api+"/server/preferences/sync/import", "importPreferences", "Import browser preferences from a shared link", "none", true, nil, routeModel("PreferenceApplyResponse"), s.handlePreferencesSyncImport)
	add("GET", api+"/server/healthz", "getHealth", "Get public service health", "none", true, nil, routeModel("HealthResponse"), s.handleHealth)
	add("GET", api+"/server/metrics", "getMetricsPrometheus", "Get Prometheus metrics", "service", false, nil, routeModel("MetricsResponse"), s.handleMetrics)
	add("GET", api+"/server/metrics/{service}", "getMetricsService", "Get a metrics service response", "service", false, nil, routeModel("MetricsResponse"), s.handleMetrics)
	add("GET", api+"/server/swagger", "getOpenAPISpec", "Get this OpenAPI document", "none", true, nil, routeModel("OpenAPI"), s.handleOpenAPI)
	add("GET", api+"/server/graphql", "executeGraphQLGet", "Execute a read-only GraphQL query", "none", true, nil, routeModel("GraphQLResponse"), s.handleGraphQL)
	add("POST", api+"/server/graphql", "executeGraphQL", "Execute a read-only GraphQL query", "none", true, routeModel("GraphQLRequest"), routeModel("GraphQLResponse"), s.handleGraphQL)
	add("GET", api+"/server/preferences/tokens", "listOwnerTokens", "List owner tokens", "owner", true, nil, routeModel("TokenListResponse"), s.listOwnerTokensAPI)
	add("POST", api+"/server/preferences/tokens/primary/reveal", "revealPrimaryOwnerToken", "Reveal the primary owner token once", "owner", true, nil, routeModel("OwnerTokenResponse"), s.revealPrimaryTokenAPI)
	add("POST", api+"/server/preferences/tokens/primary/rotate", "rotatePrimaryOwnerToken", "Rotate the primary owner token", "owner", true, nil, routeModel("OwnerTokenResponse"), s.rotatePrimaryTokenAPI)
	add("DELETE", api+"/server/preferences/tokens/primary", "revokePrimaryOwnerToken", "Revoke the primary owner and its tokens", "owner", true, routeModel("TokenRevokeRequest"), routeModel("TokenRevocationResponse"), s.revokePrimaryTokenAPI)
	add("POST", api+"/server/preferences/tokens", "createLinkedOwnerToken", "Create a linked owner token", "owner", true, routeModel("LinkedTokenRequest"), routeModel("OwnerTokenResponse"), s.createLinkedTokenAPI)
	add("POST", api+"/server/preferences/tokens/{id}/reveal", "revealLinkedOwnerToken", "Reveal a linked owner token once", "owner", true, nil, routeModel("OwnerTokenResponse"), s.revealLinkedTokenAPI)
	add("POST", api+"/server/preferences/tokens/{id}/rotate", "rotateLinkedOwnerToken", "Rotate a linked owner token", "owner", true, nil, routeModel("OwnerTokenResponse"), s.rotateLinkedTokenAPI)
	add("PATCH", api+"/server/preferences/tokens/{id}", "updateLinkedOwnerToken", "Update a linked owner token", "owner", true, routeModel("TokenUpdateRequest"), routeModel("TokenResponse"), s.updateLinkedTokenAPI)
	add("DELETE", api+"/server/preferences/tokens/{id}", "revokeLinkedOwnerToken", "Revoke a linked owner token", "owner", true, nil, routeModel("TokenResponse"), s.revokeLinkedTokenAPI)
	add("POST", api+"/server/preferences/tokens/primary", "issuePrimaryOwnerToken", "Issue a primary owner token", "owner", true, nil, routeModel("OwnerTokenResponse"), s.issuePrimaryTokenAPI)
	add("GET", api+"/timezones", "listTimezones", "List timezone records with filtering and pagination", "none", true, nil, routeModel("TimezoneListResponse"), s.handleTimezonesAll)
	add("GET", api+"/timezones.json", "getTimezoneData", "Get the embedded timezone dataset as JSON", "none", true, nil, routeModel("TimezoneDataResponse"), s.handleTimezonesJSON)
	add("GET", api+"/timezones/search", "searchTimezones", "Search timezone records", "none", true, nil, routeModel("TimezoneListResponse"), s.handleTimezonesSearch)
	add("GET", api+"/timezones/current/*", "getCurrentTime", "Get the current local time for an IANA timezone", "none", true, nil, routeModel("CurrentTimeResponse"), s.handleCurrentTimeAPI)
	add("GET", api+"/timezones/offset/{offset}", "getTimezonesByOffset", "Find timezone records by UTC offset", "none", true, nil, routeModel("TimezoneListResponse"), s.handleTimezonesByOffset)
	add("GET", api+"/timezones/abbr/{abbr}", "getTimezonesByAbbreviation", "Find timezone records by abbreviation", "none", true, nil, routeModel("TimezoneListResponse"), s.handleTimezonesByAbbr)
	add("GET", api+"/timezones/utc/*", "getTimezoneByIdentifier", "Find a timezone record by IANA identifier", "none", true, nil, routeModel("TimezoneResponse"), s.handleTimezonesByUTC)
	add("GET", api+"/timezones/value/{value}", "getTimezoneByName", "Find a timezone record by display name", "none", true, nil, routeModel("TimezoneResponse"), s.handleTimezoneByValue)
	add("GET", api+"/timezones/random", "getRandomTimezone", "Get one random timezone record", "none", true, nil, routeModel("TimezoneResponse"), s.handleTimezonesRandom)
	add("GET", api+"/stats", "getTimezoneStats", "Get timezone dataset statistics", "none", true, nil, routeModel("StatsResponse"), s.handleStats)
	add("GET", api+"/count", "getTimezoneCount", "Get the timezone record count", "none", true, nil, routeModel("CountResponse"), s.handleCount)
	add("GET", "/api/autodiscover", "discoverServer", "Discover server and CLI release information", "none", true, nil, routeModel("AutoDiscoverResponse"), s.handleAutoDiscover)
	add("GET", "/cli/binaries/{binary}", "downloadCLIBinary", "Download a verified CLI release binary", "none", true, nil, routeModel("Binary"), s.handleCLIBinaryDownload)
	add("POST", api+"/server/mcp", "mcpEndpoint", "Call the Model Context Protocol endpoint", "token", false, nil, routeModel("MCPResponse"), s.handleMCP)
	add("POST", "/mcp", "mcpRootAlias", "Call the Model Context Protocol endpoint", "token", false, nil, routeModel("MCPResponse"), s.handleMCP)
	add("POST", "/api/mcp", "mcpAPIAlias", "Call the Model Context Protocol endpoint", "token", false, nil, routeModel("MCPResponse"), s.handleMCP)
	add("GET", "/api/swagger", "getOpenAPIAlias", "Get this OpenAPI document", "none", false, nil, routeModel("OpenAPI"), s.handleOpenAPI)
	add("GET", "/api/healthz", "getHealthAlias", "Get public service health", "none", false, nil, routeModel("HealthResponse"), s.handleHealth)
	add("GET", "/api/metrics", "getUnversionedAPIMetrics", "Get Prometheus metrics from the unversioned API alias", "service", false, nil, routeModel("MetricsResponse"), s.handleMetrics)
	add("GET", "/api/metrics/{service}", "getUnversionedAPIMetricsService", "Get metrics from the unversioned API alias", "service", false, nil, routeModel("MetricsResponse"), s.handleMetrics)
	add("GET", "/api/graphql", "executeGraphQLGetAlias", "Execute a read-only GraphQL query", "none", false, nil, routeModel("GraphQLResponse"), s.handleGraphQL)
	add("POST", "/api/graphql", "executeGraphQLAlias", "Execute a read-only GraphQL query", "none", false, routeModel("GraphQLRequest"), routeModel("GraphQLResponse"), s.handleGraphQL)
	for _, path := range []string{api + "/server/mcp", "/mcp", "/api/mcp"} {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			id := strings.ToLower(method) + "MCPMethodNotAllowed"
			registry.Add(Route{Method: method, Path: path, OperationID: id + routeOperationID("", path), Summary: "Reject unsupported MCP methods", Auth: "token", Internal: true, Handler: s.handleMCP})
		}
	}
}

func routeQueryMetadata(path string) []routeParameter {
	parameters := make([]routeParameter, 0)
	if path == "/api/graphql" {
		path = "/api/{api_version}/server/graphql"
	}
	switch path {
	case "/api/{api_version}/timezones":
		parameters = append(parameters,
			routeParameter{Name: "offset", Type: "number", Description: "Filter by UTC offset in hours"},
			routeParameter{Name: "isdst", Type: "boolean", Description: "Filter by the embedded daylight-saving flag"},
			routeParameter{Name: "page", Type: "integer", Description: "One-based page number; defaults to 1"},
			routeParameter{Name: "limit", Type: "integer", Description: "Items per page; defaults to 250"})
	case "/api/{api_version}/timezones/search":
		parameters = append(parameters,
			routeParameter{Name: "q", Type: "string", Required: true, Description: "Search display name, abbreviation, label, or IANA identifier"},
			routeParameter{Name: "page", Type: "integer", Description: "One-based page number; defaults to 1"},
			routeParameter{Name: "limit", Type: "integer", Description: "Items per page; defaults to 250"})
	case "/api/{api_version}/timezones/offset/{offset}", "/api/{api_version}/timezones/abbr/{abbr}":
		parameters = append(parameters,
			routeParameter{Name: "page", Type: "integer", Description: "One-based page number; defaults to 1"},
			routeParameter{Name: "limit", Type: "integer", Description: "Items per page; defaults to 250"})
	case "/api/{api_version}/server/preferences/sync/import":
		parameters = append(parameters, routeParameter{Name: "code", Type: "string", Description: "Pasted preference code, URL, or query string"})
	case "/api/{api_version}/server/contact":
		parameters = append(parameters, routeParameter{Name: "security_id", Type: "string", Description: "Current security reporting identifier, when entering security mode"})
	case "/api/{api_version}/server/graphql":
		parameters = append(parameters,
			routeParameter{Name: "query", Type: "string", Description: "GraphQL query document"},
			routeParameter{Name: "variables", Type: "string", Description: "GraphQL variables encoded as a JSON object"},
			routeParameter{Name: "operationName", Type: "string", Description: "Name of the operation to execute"})
	}
	return parameters
}

func routeOperationID(method, path string) string {
	var builder strings.Builder
	method = strings.ToLower(method)
	if method != "" {
		builder.WriteString(method)
	}
	for _, part := range strings.FieldsFunc(strings.ReplaceAll(path, "*", "_wildcard"), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') }) {
		builder.WriteString(strings.ToUpper(part[:1]))
		builder.WriteString(part[1:])
	}
	return builder.String()
}

func (s *Server) mountDebugRoutes(registry *routeRegistry) {
	debug := func(path, summary string, handler http.HandlerFunc) {
		registry.Add(Route{Method: http.MethodGet, Path: path, OperationID: routeOperationID(http.MethodGet, path), Summary: summary, Auth: "operator", Internal: true, DebugOnly: true, Handler: s.requireOperator(handler)})
	}
	debug("/debug/vars", "Expose sanitized runtime variables", s.handleDebugVars)
	debug("/debug/pprof/", "Expose runtime profiling index", httppprof.Index)
	debug("/debug/pprof/cmdline", "Expose sanitized profiling command line", s.handleDebugCmdline)
	debug("/debug/pprof/profile", "Expose CPU profiling data", httppprof.Profile)
	debug("/debug/pprof/symbol", "Expose profiling symbols", httppprof.Symbol)
	debug("/debug/pprof/trace", "Expose execution trace", httppprof.Trace)
	for _, name := range []string{"allocs", "block", "goroutine", "heap", "mutex", "threadcreate"} {
		profileHandler := httppprof.Handler(name)
		debug("/debug/pprof/"+name, "Expose "+name+" profile", func(w http.ResponseWriter, r *http.Request) { profileHandler.ServeHTTP(w, r) })
	}
	debug("/debug/error500", "Generate a controlled server error", s.handleDebugError500)
	debug("/debug/components", "Render shared components across themes and directions", s.handleDebugComponents)
}

func (s *Server) requireOperator(next http.HandlerFunc) http.HandlerFunc {
	return s.requireOperatorToken(next).ServeHTTP
}
