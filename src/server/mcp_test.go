package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type mcpTestResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   *struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	} `json:"error"`
	Result *struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
			Annotations map[string]any `json:"annotations"`
		} `json:"tools"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	} `json:"result"`
}

func newMCPTestServer(t *testing.T) *Server {
	t.Helper()
	s := newTestServer(t)
	serverValues := s.config.Values["server"].(map[string]any)
	serverValues["token"] = "mcp-test-operator-token"
	return s
}

func TestMCPToolsExcludeInternalMetrics(t *testing.T) {
	s := newMCPTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	for _, tool := range s.mcpTools(request) {
		if strings.Contains(strings.ToLower(tool.path), "metrics") || strings.Contains(strings.ToLower(tool.Name), "metrics") {
			t.Fatalf("internal metrics route was exposed as an MCP tool: %#v", tool)
		}
	}
}

func mcpRequestBody(t *testing.T, id int, method string, params any) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
		"_meta":   map[string]any{"io.modelcontextprotocol/protocolVersion": mcpProtocolVersion},
	})
	if err != nil {
		t.Fatalf("marshal MCP request: %v", err)
	}
	return body
}

func serveMCPRequest(t *testing.T, s *Server, path, method string, body []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	r.Header.Set("Mcp-Method", "tools/list")
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	return w
}

func decodeMCPTestResponse(t *testing.T, body []byte) mcpTestResponse {
	t.Helper()
	var response mcpTestResponse
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode MCP response: %v (body %q)", err, body)
	}
	return response
}

func TestMCPAliasesAreJSONAndServeToolsList(t *testing.T) {
	s := newMCPTestServer(t)
	for _, path := range []string{"/api/v1/server/mcp", "/api/mcp", "/mcp"} {
		t.Run(path, func(t *testing.T) {
			body := mcpRequestBody(t, 9, "tools/list", map[string]any{})
			w := serveMCPRequest(t, s, path, http.MethodPost, body, "mcp-test-operator-token")
			if w.Code != http.StatusOK {
				t.Fatalf("POST %s status = %d, body %s", path, w.Code, w.Body)
			}
			if got := w.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
				t.Fatalf("Content-Type = %q, want application/json", got)
			}
			response := decodeMCPTestResponse(t, w.Body.Bytes())
			if response.Error != nil || response.Result == nil || len(response.Result.Tools) == 0 {
				t.Fatalf("tools/list response is missing tools: %+v", response)
			}
			foundCount, foundTokenManagement := false, false
			for _, tool := range response.Result.Tools {
				foundCount = foundCount || tool.Name == "getTimezoneCount"
				foundTokenManagement = foundTokenManagement || strings.Contains(strings.ToLower(tool.Name), "token")
				if tool.Name == "getTimezoneCount" && tool.Annotations["readOnlyHint"] != true {
					t.Fatalf("GET tool annotations = %#v", tool.Annotations)
				}
			}
			if !foundCount || foundTokenManagement {
				t.Fatalf("tools/list omitted API read or exposed token management: count=%v token-management=%v", foundCount, foundTokenManagement)
			}
		})
	}
}

func TestMCPRootAliasBypassesContentNegotiation(t *testing.T) {
	s := newMCPTestServer(t)
	body := mcpRequestBody(t, 1, "tools/list", map[string]any{})
	r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "text/plain")
	r.Header.Set("User-Agent", "curl/8.0")
	r.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	r.Header.Set("Mcp-Method", "tools/list")
	r.Header.Set("Mcp-Session-Id", "legacy-session")
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("MCP response negotiated unexpectedly: status %d, content-type %q, body %s", w.Code, w.Header().Get("Content-Type"), w.Body)
	}
	if !json.Valid(w.Body.Bytes()) {
		t.Fatalf("MCP response is not JSON: %s", w.Body)
	}
	if got := w.Header().Get("Mcp-Session-Id"); got != "" {
		t.Fatalf("server echoed MCP session id %q", got)
	}
}

func TestMCPAuthenticationRejectsMissingAndCookieCredentials(t *testing.T) {
	s := newMCPTestServer(t)
	body := mcpRequestBody(t, 1, "tools/list", map[string]any{})
	for name, cookieOnly := range map[string]bool{"missing": false, "cookie": true} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
			r.Header.Set("Mcp-Method", "tools/list")
			if cookieOnly {
				r.AddCookie(&http.Cookie{Name: ownerTokenCookieName, Value: "own_fake-token"})
			}
			w := httptest.NewRecorder()
			s.Router().ServeHTTP(w, r)
			response := decodeMCPTestResponse(t, w.Body.Bytes())
			if w.Code != http.StatusUnauthorized || response.Error == nil || response.Result != nil {
				t.Fatalf("unauthenticated request status=%d response=%+v", w.Code, response)
			}
			if got := w.Header().Get("WWW-Authenticate"); got != "Bearer" {
				t.Fatalf("WWW-Authenticate = %q, want Bearer", got)
			}
		})
	}
}

func TestMCPValidationOrderAndHeaderErrors(t *testing.T) {
	s := newMCPTestServer(t)
	t.Run("origin before authentication", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
		r.Header.Set("Origin", "https://attacker.invalid")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		response := decodeMCPTestResponse(t, w.Body.Bytes())
		if w.Code != http.StatusForbidden || response.Error == nil || response.Error.Code != -32003 {
			t.Fatalf("origin check did not run first: status=%d response=%+v", w.Code, response)
		}
	})
	t.Run("legacy initialize version error", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"initialize"}`))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		response := decodeMCPTestResponse(t, w.Body.Bytes())
		if w.Code != http.StatusBadRequest || response.Error == nil || response.Error.Code != -32000 {
			t.Fatalf("legacy initialize status=%d response=%+v", w.Code, response)
		}
		versions, _ := response.Error.Data["supportedVersions"].([]any)
		if len(versions) != 1 || versions[0] != mcpProtocolVersion {
			t.Fatalf("supportedVersions = %#v", versions)
		}
	})
	t.Run("authentication before protocol version", func(t *testing.T) {
		body := mcpRequestBody(t, 10, "tools/list", map[string]any{})
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
		r.Header.Set("MCP-Protocol-Version", "2025-03-26")
		r.Header.Set("Mcp-Method", "mismatch")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		response := decodeMCPTestResponse(t, w.Body.Bytes())
		if w.Code != http.StatusUnauthorized || response.Error == nil || response.Error.Code != -32001 {
			t.Fatalf("authentication did not precede protocol checks: status=%d response=%+v", w.Code, response)
		}
	})
	t.Run("unsupported revision before malformed method header", func(t *testing.T) {
		body := mcpRequestBody(t, 3, "tools/list", map[string]any{})
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		r.Header.Set("MCP-Protocol-Version", "2025-03-26")
		r.Header.Set("Mcp-Method", "wrong")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		response := decodeMCPTestResponse(t, w.Body.Bytes())
		if w.Code != http.StatusBadRequest || response.Error == nil || response.Error.Code != -32000 {
			t.Fatalf("unsupported version status=%d response=%+v", w.Code, response)
		}
	})
	t.Run("missing protocol headers are HeaderMismatch", func(t *testing.T) {
		body := mcpRequestBody(t, 4, "tools/list", map[string]any{})
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		response := decodeMCPTestResponse(t, w.Body.Bytes())
		if w.Code != http.StatusBadRequest || response.Error == nil || response.Error.Code != -32020 {
			t.Fatalf("missing version header status=%d response=%+v", w.Code, response)
		}
	})
	t.Run("MCP method mismatch is HeaderMismatch", func(t *testing.T) {
		body := mcpRequestBody(t, 11, "tools/list", map[string]any{})
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		r.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
		r.Header.Set("Mcp-Method", "tools/call")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		response := decodeMCPTestResponse(t, w.Body.Bytes())
		if w.Code != http.StatusBadRequest || response.Error == nil || response.Error.Code != -32020 {
			t.Fatalf("method mismatch status=%d response=%+v", w.Code, response)
		}
	})
}

func TestMCPOriginAndMethodNameHeaders(t *testing.T) {
	s := newMCPTestServer(t)
	t.Run("explicit origin allowed", func(t *testing.T) {
		serverValues := s.config.Values["server"].(map[string]any)
		corsValues := serverValues["cors"].(map[string]any)
		corsValues["allowed_origins"] = []any{"https://client.example"}
		body := mcpRequestBody(t, 5, "tools/list", map[string]any{})
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		r.Header.Set("Origin", "https://client.example")
		r.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
		r.Header.Set("Mcp-Method", "tools/list")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("explicit CORS origin status=%d body=%s", w.Code, w.Body)
		}
	})
	t.Run("wildcard CORS does not authorize arbitrary origins", func(t *testing.T) {
		serverValues := s.config.Values["server"].(map[string]any)
		corsValues := serverValues["cors"].(map[string]any)
		corsValues["allowed_origins"] = []any{"*"}
		body := mcpRequestBody(t, 6, "tools/list", map[string]any{})
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		r.Header.Set("Origin", "https://attacker.invalid")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("wildcard origin status=%d body=%s", w.Code, w.Body)
		}
	})
	t.Run("DOMAIN origins are accepted as HTTPS origins", func(t *testing.T) {
		t.Setenv("DOMAIN", "public.example,api.example")
		serverValues := s.config.Values["server"].(map[string]any)
		corsValues := serverValues["cors"].(map[string]any)
		corsValues["allowed_origins"] = []any{"*"}
		body := mcpRequestBody(t, 15, "tools/list", map[string]any{})
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		r.Header.Set("Origin", "https://api.example")
		r.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
		r.Header.Set("Mcp-Method", "tools/list")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("configured DOMAIN origin status=%d body=%s", w.Code, w.Body)
		}
	})
	t.Run("encoded MCP name is decoded before comparison", func(t *testing.T) {
		name := "tools/call"
		encoded := "=?base64?" + "dG9vbHMvY2FsbA==" + "?="
		if got := decodeMCPName(encoded); got != name {
			t.Fatalf("decodeMCPName() = %q, want %q", got, name)
		}
	})
	t.Run("Mcp-Name mismatch is HeaderMismatch", func(t *testing.T) {
		body := mcpRequestBody(t, 12, "tools/call", map[string]any{"name": "getTimezoneCount", "arguments": map[string]any{}})
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		r.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
		r.Header.Set("Mcp-Method", "tools/call")
		r.Header.Set("Mcp-Name", "wrong-name")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		response := decodeMCPTestResponse(t, w.Body.Bytes())
		if w.Code != http.StatusBadRequest || response.Error == nil || response.Error.Code != -32020 {
			t.Fatalf("name mismatch status=%d response=%+v", w.Code, response)
		}
	})
}

func TestMCPToolCallDispatchesThroughAPIAndPreservesErrors(t *testing.T) {
	s := newMCPTestServer(t)
	t.Run("successful in-process API call", func(t *testing.T) {
		body := mcpRequestBody(t, 7, "tools/call", map[string]any{"name": "getTimezoneCount", "arguments": map[string]any{}})
		r := httptest.NewRequest(http.MethodPost, "/api/v1/server/mcp", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		r.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
		r.Header.Set("Mcp-Method", "tools/call")
		r.Header.Set("Mcp-Name", "getTimezoneCount")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		response := decodeMCPTestResponse(t, w.Body.Bytes())
		if w.Code != http.StatusOK || response.Result == nil || response.Result.IsError || len(response.Result.Content) != 1 || !strings.Contains(response.Result.Content[0].Text, `"count"`) {
			t.Fatalf("successful MCP tool call status=%d response=%+v", w.Code, response)
		}
	})
	t.Run("API error becomes an MCP tool error", func(t *testing.T) {
		body := mcpRequestBody(t, 8, "tools/call", map[string]any{"name": "getTimezoneByName", "arguments": map[string]any{"value": "not-a-timezone"}})
		r := httptest.NewRequest(http.MethodPost, "/api/v1/server/mcp", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		r.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
		r.Header.Set("Mcp-Method", "tools/call")
		r.Header.Set("Mcp-Name", "getTimezoneByName")
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		response := decodeMCPTestResponse(t, w.Body.Bytes())
		if w.Code != http.StatusOK || response.Result == nil || !response.Result.IsError || len(response.Result.Content) != 1 || !strings.Contains(response.Result.Content[0].Text, `"ok":false`) {
			t.Fatalf("failed API tool call status=%d response=%+v", w.Code, response)
		}
	})
}

func TestMCPRejectsUnsupportedMethodsAndMalformedJSON(t *testing.T) {
	s := newMCPTestServer(t)
	t.Run("GET returns JSON method error", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/mcp", nil)
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		if w.Code != http.StatusMethodNotAllowed || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("GET /mcp status=%d content-type=%q body=%s", w.Code, w.Header().Get("Content-Type"), w.Body)
		}
		var response map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response["ok"] != false {
			t.Fatalf("GET /mcp should return canonical API error body: %s", w.Body)
		}
	})
	t.Run("unknown JSON-RPC method uses method-not-found code", func(t *testing.T) {
		body := mcpRequestBody(t, 13, "unknown/method", map[string]any{})
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		r.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
		r.Header.Set("Mcp-Method", "unknown/method")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		response := decodeMCPTestResponse(t, w.Body.Bytes())
		if w.Code != http.StatusNotFound || response.Error == nil || response.Error.Code != -32601 {
			t.Fatalf("unknown method status=%d response=%+v", w.Code, response)
		}
	})
	t.Run("non-JSON request media type is rejected as JSON", func(t *testing.T) {
		body := mcpRequestBody(t, 14, "tools/list", map[string]any{})
		r := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		r.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
		r.Header.Set("Mcp-Method", "tools/list")
		r.Header.Set("Content-Type", "text/plain")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		var response map[string]any
		if w.Code != http.StatusUnsupportedMediaType || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") || json.Unmarshal(w.Body.Bytes(), &response) != nil || response["ok"] != false {
			t.Fatalf("wrong content type status=%d content-type=%q body=%s", w.Code, w.Header().Get("Content-Type"), w.Body)
		}
	})
	t.Run("malformed JSON returns canonical error body", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{"))
		r.Header.Set("Authorization", "Bearer mcp-test-operator-token")
		r.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
		r.Header.Set("Mcp-Method", "tools/list")
		w := httptest.NewRecorder()
		s.Router().ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("malformed JSON status=%d body=%s", w.Code, w.Body)
		}
	})
}
