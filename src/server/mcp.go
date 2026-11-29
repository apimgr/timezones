package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/apimgr/timezones/src/common/i18n"
	"github.com/go-chi/chi/v5"
)

const mcpProtocolVersion = "2026-07-28"

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Meta    map[string]any  `json:"_meta"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`
	path        string
	method      string
	parameters  []mcpParameter
	bodySchema  any
}

type mcpParameter struct {
	name     string
	location string
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		respondError(w, http.StatusMethodNotAllowed, "Only POST is supported")
		return
	}
	if !s.mcpOriginAllowed(r) {
		writeMCPError(w, http.StatusForbidden, nil, -32003, "Origin is not allowed", nil)
		return
	}
	if !s.mcpAuthenticated(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeMCPError(w, http.StatusUnauthorized, nil, -32001, "A valid Bearer token is required", nil)
		return
	}
	if r.ContentLength > 1<<20 {
		respondError(w, http.StatusRequestEntityTooLarge, "Request body is too large")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		respondError(w, http.StatusBadRequest, "Unable to read JSON-RPC request")
		return
	}
	var request mcpRequest
	if err := json.Unmarshal(body, &request); err != nil {
		respondError(w, http.StatusBadRequest, "Malformed JSON-RPC request")
		return
	}
	if request.JSONRPC != "2.0" || request.Method == "" {
		writeMCPError(w, http.StatusBadRequest, request.ID, -32600, "Invalid JSON-RPC request", nil)
		return
	}
	protocolHeader := r.Header.Get("MCP-Protocol-Version")
	if request.Method == "initialize" || protocolHeader != "" && protocolHeader != mcpProtocolVersion {
		writeMCPError(w, http.StatusBadRequest, request.ID, -32000, "UnsupportedProtocolVersionError", map[string]any{"supportedVersions": []string{mcpProtocolVersion}})
		return
	}
	protocolMeta, _ := request.Meta["io.modelcontextprotocol/protocolVersion"].(string)
	if protocolHeader == "" || protocolMeta != protocolHeader {
		writeMCPError(w, http.StatusBadRequest, request.ID, -32020, "HeaderMismatch", nil)
		return
	}
	if !mcpHeaderMatches(r.Header.Get("Mcp-Method"), request.Method) {
		writeMCPError(w, http.StatusBadRequest, request.ID, -32020, "HeaderMismatch", nil)
		return
	}
	name, err := mcpRequestName(request)
	if err != nil {
		writeMCPError(w, http.StatusBadRequest, request.ID, -32020, "HeaderMismatch", nil)
		return
	}
	if name != "" && !mcpHeaderMatches(decodeMCPName(r.Header.Get("Mcp-Name")), name) {
		writeMCPError(w, http.StatusBadRequest, request.ID, -32020, "HeaderMismatch", nil)
		return
	}
	if !mcpJSONContentType(r.Header.Get("Content-Type")) {
		respondError(w, http.StatusUnsupportedMediaType, "MCP requests must use application/json")
		return
	}
	if request.Method == "tools/list" {
		writeMCPResult(w, http.StatusOK, request.ID, map[string]any{"tools": s.mcpTools(r)})
		return
	}
	if request.Method == "tools/call" {
		s.mcpToolCall(w, r, request, name)
		return
	}
	writeMCPError(w, http.StatusNotFound, request.ID, -32601, "Method not found", nil)
}

func mcpJSONContentType(value string) bool {
	mediaType, _, err := mime.ParseMediaType(value)
	return err == nil && strings.EqualFold(mediaType, "application/json")
}

func writeMCPError(w http.ResponseWriter, status int, id json.RawMessage, code int, message string, data any) {
	errorValue := map[string]any{"code": code, "message": message}
	if data != nil {
		errorValue["data"] = data
	}
	response := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage("null"), "error": errorValue}
	if len(id) > 0 {
		response["id"] = id
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(response)
}

func writeMCPResult(w http.ResponseWriter, status int, id json.RawMessage, value map[string]any) {
	response := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage("null")}
	if len(id) > 0 {
		response["id"] = id
	}
	response["result"] = value
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(response)
}

func (s *Server) mcpAuthenticated(r *http.Request) bool {
	valid, err := hasValidAPICredential(r, s)
	return err == nil && valid
}

func (s *Server) mcpOriginAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	parsed, ok := normalizeMCPOrigin(origin)
	if !ok {
		return false
	}
	requestOrigin, _ := normalizeMCPOrigin(s.buildURL(r, "/"))
	if parsed == requestOrigin {
		return true
	}
	configuredOrigin := func(candidate string) bool {
		candidate, ok := normalizeMCPOrigin(candidate)
		return ok && candidate == parsed
	}
	for _, domain := range strings.Split(os.Getenv("DOMAIN"), ",") {
		domain = strings.TrimSpace(domain)
		if domain != "" && configuredOrigin("https://"+domain) {
			return true
		}
	}
	if serverConfig, ok := s.config.Values["server"].(map[string]any); ok {
		corsConfig, _ := serverConfig["cors"].(map[string]any)
		switch values := corsConfig["allowed_origins"].(type) {
		case []string:
			for _, candidate := range values {
				if candidate != "*" && configuredOrigin(candidate) {
					return true
				}
			}
		case []any:
			for _, item := range values {
				candidate, ok := item.(string)
				if ok && candidate != "*" && configuredOrigin(candidate) {
					return true
				}
			}
		}
	}
	return false
}

func normalizeMCPOrigin(raw string) (string, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "" && parsed.Path != "/" {
		return "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return "", false
	}
	port := parsed.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host, true
}

func mcpHeaderMatches(header, expected string) bool {
	return header != "" && header == expected
}

func mcpRequestName(request mcpRequest) (string, error) {
	if request.Method != "tools/call" && request.Method != "resources/read" && request.Method != "prompts/get" {
		return "", nil
	}
	var params map[string]json.RawMessage
	if err := json.Unmarshal(request.Params, &params); err != nil {
		return "", err
	}
	field := "name"
	if request.Method == "resources/read" {
		field = "uri"
	}
	var name string
	if err := json.Unmarshal(params[field], &name); err != nil || name == "" {
		return "", fmt.Errorf("missing MCP method name")
	}
	return name, nil
}

func decodeMCPName(value string) string {
	if strings.HasPrefix(value, "=?base64?") && strings.HasSuffix(value, "?=") {
		encoded := strings.TrimSuffix(strings.TrimPrefix(value, "=?base64?"), "?=")
		if decoded, err := base64.StdEncoding.DecodeString(encoded); err == nil {
			return string(decoded)
		}
		if decoded, err := base64.RawStdEncoding.DecodeString(encoded); err == nil {
			return string(decoded)
		}
		return ""
	}
	decoded, err := new(mime.WordDecoder).DecodeHeader(value)
	if err != nil {
		return ""
	}
	return decoded
}

func (s *Server) mcpTools(r *http.Request) []mcpTool {
	identity := s.mcpCredentialKind(r)
	tools := make([]mcpTool, 0)
	for _, route := range s.routeRegistry().Routes() {
		if route.Internal || !(route.Path == "/api/{api_version}" || strings.HasPrefix(route.Path, "/api/{api_version}/")) || route.Path == "/api/{api_version}/server/mcp" || strings.HasPrefix(route.Path, "/api/{api_version}/server/preferences/tokens") || route.Auth == "service" || route.Auth == "operator" && identity != "operator" {
			continue
		}
		if route.Auth == "owner" && identity != "primary" && identity != "operator" {
			continue
		}
		path := strings.TrimPrefix(route.Path, "/api/{api_version}")
		if path == "" {
			path = "/"
		}
		path = strings.ReplaceAll(path, "/*", "/{iana-id}")
		tool := mcpTool{Name: route.OperationID, path: path, method: route.Method, Description: i18n.TranslateFormat(requestLanguage(r), "swagger.operation_summary", map[string]string{"operation": route.OperationID}), InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{}, "additionalProperties": false}}
		properties := tool.InputSchema["properties"].(map[string]any)
		for _, parameter := range routePathParameters(route.Path) {
			value, _ := parameter.(map[string]interface{})
			name, _ := value["name"].(string)
			if name == "wildcard" {
				name = "iana-id"
			}
			if name == "api_version" || name == "" {
				continue
			}
			properties[name] = map[string]any{"type": "string"}
			tool.parameters = append(tool.parameters, mcpParameter{name: name, location: "path"})
			tool.InputSchema["required"] = append(tool.InputSchema["required"].([]string), name)
		}
		request, _ := route.Request.(routeInput)
		for _, parameter := range request.Query {
			properties[parameter.Name] = map[string]any{"type": parameter.Type}
			tool.parameters = append(tool.parameters, mcpParameter{name: parameter.Name, location: "query"})
			if parameter.Required {
				tool.InputSchema["required"] = append(tool.InputSchema["required"].([]string), parameter.Name)
			}
		}
		if request.Body != nil {
			tool.bodySchema = routeModelSchema(request.Body)
			properties["body"] = tool.bodySchema
			tool.parameters = append(tool.parameters, mcpParameter{name: "body", location: "body"})
			tool.InputSchema["required"] = append(tool.InputSchema["required"].([]string), "body")
		}
		method := strings.ToLower(route.Method)
		tool.Annotations = map[string]any{"readOnlyHint": method == "get", "destructiveHint": method == "delete", "idempotentHint": method == "put" || method == "delete"}
		tools = append(tools, tool)
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools
}

func (s *Server) mcpCredentialKind(r *http.Request) string {
	const prefix = "Bearer "
	authorization := r.Header.Get("Authorization")
	if !strings.HasPrefix(authorization, prefix) {
		return ""
	}
	token := strings.TrimSpace(strings.TrimPrefix(authorization, prefix))
	if token == "" {
		return ""
	}
	operatorToken := configStringAt(s.config.Values, "server", "token")
	if operatorToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(operatorToken)) == 1 {
		return "operator"
	}
	if s.db == nil {
		return ""
	}
	hash := sha256.Sum256([]byte(token))
	identity, err := s.db.AuthenticateToken(r.Context(), hex.EncodeToString(hash[:]))
	if err != nil {
		return ""
	}
	return identity.Kind
}

func (s *Server) mcpToolCall(w http.ResponseWriter, r *http.Request, request mcpRequest, name string) {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(request.Params, &params); err != nil || params.Name == "" {
		writeMCPError(w, http.StatusBadRequest, request.ID, -32602, "Invalid tool call parameters", nil)
		return
	}
	var selected *mcpTool
	for _, tool := range s.mcpTools(r) {
		if tool.Name == params.Name {
			selected = &tool
			break
		}
	}
	if selected == nil {
		writeMCPError(w, http.StatusNotFound, request.ID, -32602, "Unknown tool", nil)
		return
	}
	if name != selected.Name {
		writeMCPError(w, http.StatusBadRequest, request.ID, -32020, "HeaderMismatch", nil)
		return
	}
	path := selected.path
	query := url.Values{}
	var body []byte
	for _, parameter := range selected.parameters {
		value, exists := params.Arguments[parameter.name]
		if !exists {
			continue
		}
		switch parameter.location {
		case "path":
			text := fmt.Sprint(value)
			path = strings.ReplaceAll(path, "{"+parameter.name+"}", url.PathEscape(text))
		case "query":
			query.Set(parameter.name, fmt.Sprint(value))
		case "body":
			var err error
			body, err = json.Marshal(value)
			if err != nil {
				writeMCPError(w, http.StatusBadRequest, request.ID, -32602, "Invalid tool call body", nil)
				return
			}
		}
	}
	if strings.Contains(path, "{") {
		writeMCPError(w, http.StatusBadRequest, request.ID, -32602, "Required path parameter is missing", nil)
		return
	}
	requestURI := s.apiPrefix() + path + "?" + query.Encode()
	if path == "/" {
		requestURI = s.apiPrefix()
	}
	if len(query) == 0 {
		requestURI = s.apiPrefix() + path
		if path == "/" {
			requestURI = s.apiPrefix()
		}
	}
	inner, err := http.NewRequestWithContext(r.Context(), selected.method, requestURI, bytes.NewReader(body))
	if err != nil {
		writeMCPError(w, http.StatusBadRequest, request.ID, -32602, "Unable to construct API request", nil)
		return
	}
	inner.Header = r.Header.Clone()
	inner.Header.Del("MCP-Protocol-Version")
	inner.Header.Del("Mcp-Method")
	inner.Header.Del("Mcp-Name")
	inner.Header.Del("Mcp-Session-Id")
	inner.Header.Set("Accept", "application/json")
	if len(body) > 0 {
		inner.Header.Set("Content-Type", "application/json")
	}
	inner.RemoteAddr = r.RemoteAddr
	inner.Host = r.Host
	inner = inner.WithContext(context.WithValue(inner.Context(), chi.RouteCtxKey, chi.NewRouteContext()))
	recorder := newMCPRecorder()
	s.router.ServeHTTP(recorder, inner)
	var result any
	if json.Unmarshal(recorder.body.Bytes(), &result) != nil {
		result = recorder.body.String()
	}
	content, _ := json.Marshal(result)
	writeMCPResult(w, http.StatusOK, request.ID, map[string]any{"content": []any{map[string]any{"type": "text", "text": string(content)}}, "isError": recorder.status >= http.StatusBadRequest})
}

type mcpResponseRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newMCPRecorder() *mcpResponseRecorder {
	return &mcpResponseRecorder{header: make(http.Header), status: http.StatusOK}
}

func (r *mcpResponseRecorder) Header() http.Header { return r.header }

func (r *mcpResponseRecorder) WriteHeader(status int) { r.status = status }

func (r *mcpResponseRecorder) Write(body []byte) (int, error) { return r.body.Write(body) }
