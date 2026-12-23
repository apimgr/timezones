package server

import (
	"net/http"
	"strings"

	"github.com/apimgr/timezones/src/common/i18n"
)

func (s *Server) openAPISpec(r *http.Request) map[string]interface{} {
	lang := requestLanguage(r)
	paths := s.routeOpenAPIPaths(r)
	return map[string]interface{}{
		"openapi": "3.1.0",
		"info": map[string]interface{}{
			"title":       configStringAt(s.config.Values, "server", "branding", "title"),
			"version":     s.version,
			"description": i18n.Translate(lang, "swagger.spec_description"),
		},
		"servers": []map[string]string{{"url": s.buildURL(r, s.apiPrefix())}},
		"paths":   paths,
		"components": map[string]interface{}{"securitySchemes": map[string]interface{}{"BearerAuth": map[string]interface{}{"type": "http", "scheme": "bearer"}}, "schemas": map[string]interface{}{
			"AutoDiscoverResponse": successSchema(map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"name":    map[string]string{"type": "string"},
					"version": map[string]string{"type": "string"},
					"api": map[string]interface{}{"type": "object", "properties": map[string]interface{}{
						"current_version": map[string]string{"type": "string"},
					}},
					"urls":  map[string]interface{}{"type": "array", "items": map[string]string{"type": "string", "format": "uri"}},
					"onion": map[string]string{"type": "string"},
					"i2p":   map[string]string{"type": "string"},
					"cli_versions": map[string]interface{}{"type": "object", "additionalProperties": map[string]interface{}{
						"type": "object", "properties": map[string]interface{}{
							"version": map[string]string{"type": "string"},
							"sha256":  map[string]string{"type": "string"},
						},
					}},
					"cli_min_version": map[string]string{"type": "string"},
				},
			}, false),
			"APIResponse":               map[string]interface{}{"type": "object", "required": []string{"ok", "data"}, "properties": map[string]interface{}{"ok": map[string]interface{}{"type": "boolean", "const": true}, "data": map[string]interface{}{"description": i18n.Translate(lang, "swagger.response_data")}}},
			"APIError":                  map[string]interface{}{"type": "object", "required": []string{"ok", "error", "message"}, "properties": map[string]interface{}{"ok": map[string]interface{}{"type": "boolean", "const": false}, "error": map[string]string{"type": "string"}, "message": map[string]string{"type": "string"}, "details": map[string]interface{}{"type": "object", "additionalProperties": true}}},
			"Pagination":                map[string]interface{}{"type": "object", "required": []string{"page", "limit", "total", "pages"}, "properties": map[string]interface{}{"page": map[string]string{"type": "integer"}, "limit": map[string]string{"type": "integer"}, "total": map[string]string{"type": "integer"}, "pages": map[string]string{"type": "integer"}}},
			"Timezone":                  map[string]interface{}{"type": "object", "required": []string{"value", "abbr", "offset", "isdst", "text", "utc"}, "properties": map[string]interface{}{"value": map[string]string{"type": "string"}, "abbr": map[string]string{"type": "string"}, "offset": map[string]string{"type": "number"}, "isdst": map[string]string{"type": "boolean"}, "text": map[string]string{"type": "string"}, "utc": map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}}}},
			"TimezoneListResponse":      successSchema(map[string]interface{}{"type": "array", "items": map[string]string{"$ref": "#/components/schemas/Timezone"}}, true),
			"TimezoneDataResponse":      successSchema(map[string]interface{}{"type": "array", "items": map[string]string{"$ref": "#/components/schemas/Timezone"}}, false),
			"TimezoneResponse":          successSchema(map[string]string{"$ref": "#/components/schemas/Timezone"}, false),
			"CurrentTimeResponse":       successSchema(map[string]interface{}{"type": "object", "properties": map[string]interface{}{"timezone": map[string]string{"type": "string"}, "current_time": map[string]string{"type": "string", "format": "date-time"}, "utc_offset": map[string]string{"type": "string"}}}, false),
			"StatsResponse":             successSchema(map[string]interface{}{"type": "object", "properties": map[string]interface{}{"total_timezones": map[string]string{"type": "integer"}, "total_utc_entries": map[string]string{"type": "integer"}, "dst_timezones": map[string]string{"type": "integer"}, "non_dst_timezones": map[string]string{"type": "integer"}, "version": map[string]string{"type": "string"}}}, false),
			"CountResponse":             successSchema(map[string]interface{}{"type": "object", "properties": map[string]interface{}{"count": map[string]string{"type": "integer"}}}, false),
			"PageResponse":              successSchema(map[string]interface{}{"type": "object", "properties": map[string]interface{}{"title": map[string]string{"type": "string"}, "description": map[string]string{"type": "string"}, "content": map[string]string{"type": "string"}, "format": map[string]interface{}{"type": "string", "enum": []string{"markdown", "html", "text"}}, "pages": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object", "required": []string{"title", "path"}, "properties": map[string]interface{}{"title": map[string]string{"type": "string"}, "path": map[string]string{"type": "string"}}}}}}, false),
			"PrivacyResponse":           successSchema(map[string]interface{}{"type": "object", "required": []string{"summary", "cookies", "data", "tracking", "retention", "third_party", "ccpa", "content"}, "properties": map[string]interface{}{"summary": map[string]interface{}{"type": "object", "additionalProperties": true}, "cookies": map[string]interface{}{"type": "object", "additionalProperties": true}, "data": map[string]interface{}{"type": "object", "additionalProperties": true}, "tracking": map[string]interface{}{"type": "object", "additionalProperties": true}, "retention": map[string]interface{}{"type": "object", "additionalProperties": true}, "third_party": map[string]interface{}{"type": "object", "additionalProperties": true}, "ccpa": map[string]interface{}{"type": "object", "additionalProperties": true}, "content": map[string]interface{}{"type": "object", "additionalProperties": true}}}, false),
			"DPOResponse":               successSchema(map[string]interface{}{"type": "object", "required": []string{"name", "email", "privacy_url"}, "properties": map[string]interface{}{"name": map[string]string{"type": "string"}, "email": map[string]string{"type": "string", "format": "email"}, "privacy_url": map[string]string{"type": "string", "format": "uri"}}}, false),
			"SecurityResponse":          successSchema(map[string]interface{}{"type": "object", "required": []string{"contacts", "policy_url", "expires", "pgp", "thanks_url"}, "properties": map[string]interface{}{"contacts": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object", "required": []string{"type", "value"}, "properties": map[string]string{"type": "string", "value": "string"}}}, "policy_url": map[string]string{"type": "string", "format": "uri"}, "expires": map[string]string{"type": "string", "format": "date-time"}, "thanks_url": map[string]string{"type": "string", "format": "uri"}, "report_url": map[string]string{"type": "string", "format": "uri"}, "pgp": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"available": map[string]string{"type": "boolean"}, "url": map[string]string{"type": "string", "format": "uri"}, "fingerprint": map[string]string{"type": "string"}, "created_at": map[string]string{"type": "string", "format": "date-time"}, "expires_at": map[string]string{"type": "string", "format": "date-time"}, "last_rotated_at": map[string]interface{}{"type": []string{"string", "null"}, "format": "date-time"}, "keyservers_published": map[string]interface{}{"type": "object", "additionalProperties": true}, "revoked": map[string]string{"type": "boolean"}}}}}, false),
			"SecurityPolicyResponse":    successSchema(map[string]interface{}{"type": "object", "required": []string{"policy"}, "properties": map[string]interface{}{"policy": map[string]string{"type": "string"}}}, false),
			"SecurityThanksResponse":    successSchema(map[string]interface{}{"type": "object", "required": []string{"entries"}, "properties": map[string]interface{}{"entries": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object", "required": []string{"credit", "date", "severity"}, "properties": map[string]interface{}{"credit": map[string]string{"type": "string"}, "date": map[string]string{"type": "string", "format": "date"}, "severity": map[string]interface{}{"type": "string", "enum": []string{"critical", "high", "medium", "low", "informational"}}}}}}}, false),
			"ContactFormResponse":       successSchema(map[string]interface{}{"type": "object", "required": []string{"fields", "types", "captcha", "form_token", "security_url", "abuse_email"}, "properties": map[string]interface{}{"fields": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object", "additionalProperties": true}}, "types": map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}}, "captcha": map[string]interface{}{"type": "object", "additionalProperties": true}, "form_token": map[string]string{"type": "string"}, "security_id": map[string]string{"type": "string"}, "security_url": map[string]string{"type": "string", "format": "uri"}, "abuse_email": map[string]string{"type": "string", "format": "email"}}}, false),
			"ContactSubmissionResponse": successSchema(map[string]interface{}{"type": "object", "additionalProperties": true}, false),
			"MCPHelpResponse":           successSchema(map[string]interface{}{"type": "object", "required": []string{"enabled", "url", "aliases", "auth", "tools", "project"}, "properties": map[string]interface{}{"enabled": map[string]string{"type": "boolean"}, "url": map[string]string{"type": "string", "format": "uri"}, "aliases": map[string]interface{}{"type": "array", "items": map[string]string{"type": "string", "format": "uri"}}, "auth": map[string]interface{}{"type": "object", "required": []string{"scheme"}, "properties": map[string]interface{}{"scheme": map[string]string{"type": "string"}}}, "tools": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object", "additionalProperties": true}}, "project": map[string]string{"type": "string"}}}, false),
			"OwnerTokenResponse":        successSchema(map[string]interface{}{"type": "object", "required": []string{"owner_token"}, "properties": map[string]interface{}{"owner_token": map[string]string{"type": "string", "format": "password"}}}, false),
			"PreferenceResponse":        successSchema(map[string]interface{}{"type": "object", "properties": map[string]interface{}{"theme": map[string]string{"type": "string"}, "lang": map[string]string{"type": "string"}, "prefs": map[string]interface{}{"type": "object", "additionalProperties": map[string]string{"type": "string"}}}}, false),
			"PreferenceSyncResponse":    successSchema(map[string]interface{}{"type": "object", "properties": map[string]interface{}{"theme": map[string]string{"type": "string"}, "lang": map[string]string{"type": "string"}, "prefs": map[string]interface{}{"type": "object", "additionalProperties": map[string]string{"type": "string"}}, "url": map[string]string{"type": "string", "format": "uri"}, "code": map[string]string{"type": "string"}}}, false),
			"PreferenceApplyResponse":   successSchema(map[string]interface{}{"type": "object", "properties": map[string]interface{}{"theme": map[string]string{"type": "string"}, "lang": map[string]string{"type": "string"}, "prefs": map[string]interface{}{"type": "object", "additionalProperties": map[string]string{"type": "string"}}, "applied": map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}}, "ignored": map[string]interface{}{"type": "array", "items": map[string]string{"type": "string"}}, "consent_required": map[string]string{"type": "boolean"}}}, false),
			"TokenResponse":             successSchema(map[string]interface{}{"type": "object", "properties": map[string]interface{}{"id": map[string]string{"type": "string"}, "status": map[string]string{"type": "string"}}}, false),
			"TokenListResponse":         successSchema(map[string]interface{}{"type": "object", "properties": map[string]interface{}{"primary": map[string]interface{}{"type": "object"}, "linked": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object"}}, "max_linked": map[string]string{"type": "integer"}}}, false),
			"TokenRevocationResponse":   successSchema(map[string]interface{}{"type": "object", "properties": map[string]interface{}{"tokens": map[string]string{"type": "integer"}, "resources": map[string]string{"type": "integer"}}}, false),
			"HealthResponse":            healthResponseSchema(),
		}},
	}
}

func healthResponseSchema() map[string]interface{} {
	stringField := map[string]string{"type": "string"}
	booleanField := map[string]string{"type": "boolean"}
	return map[string]interface{}{
		"type":     "object",
		"required": []string{"project", "status", "version", "go_version", "build", "uptime", "mode", "timestamp", "features", "checks", "stats"},
		"properties": map[string]interface{}{
			"project":          map[string]interface{}{"type": "object", "required": []string{"name", "tagline", "description"}, "properties": map[string]interface{}{"name": stringField, "tagline": stringField, "description": stringField}},
			"status":           map[string]interface{}{"type": "string", "enum": []string{"healthy", "degraded", "unhealthy", "restart_required", "maintenance", "shutting_down"}},
			"pending_restart":  booleanField,
			"restart_reason":   map[string]interface{}{"type": "array", "items": stringField},
			"degraded_reasons": map[string]interface{}{"type": "array", "items": stringField},
			"maintenance":      map[string]interface{}{"type": "object", "additionalProperties": true},
			"version":          stringField,
			"go_version":       stringField,
			"build":            map[string]interface{}{"type": "object", "required": []string{"commit", "date"}, "properties": map[string]interface{}{"commit": stringField, "date": stringField}},
			"uptime":           stringField,
			"mode":             map[string]interface{}{"type": "string", "enum": []string{"production", "development", "debug"}},
			"timestamp":        map[string]interface{}{"type": "string", "format": "date-time"},
			"features": map[string]interface{}{"type": "object", "required": []string{"geoip", "tor", "i2p"}, "properties": map[string]interface{}{
				"geoip": booleanField,
				"tor":   map[string]interface{}{"type": "object", "required": []string{"enabled", "running", "state", "status", "hostname"}, "properties": map[string]interface{}{"enabled": booleanField, "running": booleanField, "state": stringField, "status": stringField, "hostname": stringField}},
				"i2p":   map[string]interface{}{"type": "object", "required": []string{"enabled", "running", "state", "status", "hostname", "provider"}, "properties": map[string]interface{}{"enabled": booleanField, "running": booleanField, "state": stringField, "status": stringField, "hostname": stringField, "provider": stringField}},
			}},
			"checks": map[string]interface{}{"type": "object", "required": []string{"database", "cache", "disk", "scheduler"}, "additionalProperties": stringField},
			"stats":  map[string]interface{}{"type": "object", "required": []string{"requests_total", "requests_24h", "active_connections"}, "properties": map[string]interface{}{"requests_total": map[string]string{"type": "integer", "format": "int64"}, "requests_24h": map[string]string{"type": "integer", "format": "int64"}, "active_connections": map[string]string{"type": "integer", "format": "int64"}}},
		},
	}
}

func (s *Server) routeOpenAPIPaths(r *http.Request) map[string]interface{} {
	paths := make(map[string]interface{})
	for _, route := range s.routeRegistry().Listed() {
		if route.Page || !(strings.HasPrefix(route.Path, "/api/{api_version}") || route.Path == "/api/autodiscover" || strings.HasPrefix(route.Path, "/cli/")) {
			continue
		}
		path := route.Path
		versionedPrefix := "/api/{api_version}"
		if strings.HasPrefix(path, versionedPrefix) {
			path = strings.TrimPrefix(path, versionedPrefix)
			if path == "" {
				path = "/"
			}
		}
		path = strings.ReplaceAll(path, "/*", "/{iana-id}")
		path = strings.ReplaceAll(path, "{value}", "{name}")
		operation := map[string]interface{}{
			"operationId":   route.OperationID,
			"summary":       i18n.TranslateFormat(requestLanguage(r), "swagger.operation_summary", map[string]string{"operation": route.OperationID}),
			"description":   i18n.TranslateFormat(requestLanguage(r), "swagger.operation_description", map[string]string{"operation": route.OperationID}),
			"x-description": i18n.TranslateFormat(requestLanguage(r), "swagger.operation_description", map[string]string{"operation": route.OperationID}),
			"responses": map[string]interface{}{
				"200": routeOpenAPIResponse(route.Response, route.Binary, requestLanguage(r)),
				"400": apiErrorResponse(requestLanguage(r)), "401": apiErrorResponse(requestLanguage(r)), "404": apiErrorResponse(requestLanguage(r)),
			},
		}
		if route.OperationID == "issuePrimaryOwnerToken" || route.OperationID == "createLinkedOwnerToken" {
			operation["responses"].(map[string]interface{})["201"] = operation["responses"].(map[string]interface{})["200"]
			delete(operation["responses"].(map[string]interface{}), "200")
		}
		if route.Auth != "none" {
			operation["security"] = []interface{}{map[string]interface{}{"BearerAuth": []string{}}}
		}
		parameters := routePathParameters(route.Path, requestLanguage(r))
		request, _ := route.Request.(routeInput)
		for _, parameter := range request.Query {
			parameters = append(parameters, apiParameter(parameter.Name, "query", parameter.Required, parameter.Type, i18n.Translate(requestLanguage(r), "swagger.request_parameter")))
		}
		if len(parameters) > 0 {
			operation["parameters"] = parameters
		}
		if request.Body != nil {
			operation["requestBody"] = map[string]interface{}{
				"required": true,
				"content":  map[string]interface{}{"application/json": map[string]interface{}{"schema": routeModelSchema(request.Body)}},
			}
		}
		methods, _ := paths[path].(map[string]interface{})
		if methods == nil {
			methods = make(map[string]interface{})
			paths[path] = methods
		}
		methods[strings.ToLower(route.Method)] = operation
		if strings.HasPrefix(route.Path, "/api/") && !strings.HasPrefix(route.Path, versionedPrefix) {
			operation["servers"] = []map[string]string{{"url": strings.TrimRight(s.buildURL(r, ""), "/")}}
		}
	}
	return paths
}

func routeModelSchema(model any) map[string]interface{} {
	if name, ok := model.(routeModel); ok && name != "" {
		if name == "Binary" {
			return map[string]interface{}{"type": "string", "format": "binary"}
		}
		switch string(name) {
		case "GraphQLRequest":
			return map[string]interface{}{"type": "object", "required": []string{"query"}, "properties": map[string]interface{}{"query": map[string]string{"type": "string"}, "operationName": map[string]string{"type": "string"}, "variables": map[string]interface{}{"type": "object", "additionalProperties": true}}}
		case "ContactSubmissionRequest", "PreferenceRequest", "TokenRevokeRequest", "LinkedTokenRequest", "TokenUpdateRequest":
			return map[string]interface{}{"type": "object", "additionalProperties": true}
		case "GraphQLResponse", "MCPResponse", "OpenAPI":
			return map[string]interface{}{"type": "object", "additionalProperties": true}
		case "MetricsResponse":
			return map[string]interface{}{"type": "string"}
		}
		return map[string]interface{}{"$ref": "#/components/schemas/" + string(name)}
	}
	return map[string]interface{}{"type": "object", "additionalProperties": true}
}

func routeOpenAPIResponse(model any, binary, lang string) map[string]interface{} {
	contentType := "application/json"
	if binary != "" {
		contentType = binary
	} else if name, ok := model.(routeModel); ok && name == "MetricsResponse" {
		contentType = "text/plain"
	}
	return map[string]interface{}{"description": i18n.Translate(lang, "swagger.successful_response"), "content": map[string]interface{}{contentType: map[string]interface{}{"schema": routeModelSchema(model)}}}
}

func routePathParameters(path string, languages ...string) []interface{} {
	lang := "en"
	if len(languages) > 0 {
		lang = languages[0]
	}
	var parameters []interface{}
	for _, segment := range strings.Split(path, "/") {
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
			name := strings.TrimSuffix(strings.TrimPrefix(segment, "{"), "}")
			if name == "api_version" {
				continue
			}
			parameters = append(parameters, apiParameter(name, "path", true, "string", i18n.Translate(lang, "swagger.path_parameter")))
		} else if segment == "*" {
			parameters = append(parameters, apiParameter("wildcard", "path", true, "string", i18n.Translate(lang, "swagger.slash_path_parameter")))
		}
	}
	return parameters
}

func apiParameter(name, location string, required bool, typ, description string) map[string]interface{} {
	return map[string]interface{}{"name": name, "in": location, "required": required, "description": description, "schema": map[string]string{"type": typ}}
}

func successSchema(data interface{}, list bool) map[string]interface{} {
	properties := map[string]interface{}{"ok": map[string]interface{}{"type": "boolean", "const": true}, "data": data}
	required := []string{"ok", "data"}
	if list {
		properties["pagination"] = map[string]string{"$ref": "#/components/schemas/Pagination"}
		required = append(required, "pagination")
	}
	return map[string]interface{}{"type": "object", "required": required, "properties": properties}
}

func apiErrorResponse(lang string) map[string]interface{} {
	return map[string]interface{}{"description": i18n.Translate(lang, "swagger.error_response"), "content": map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]string{"$ref": "#/components/schemas/APIError"}}}}
}
