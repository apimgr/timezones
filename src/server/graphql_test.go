package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/timezones/src/common/i18n"
)

func TestGraphQLResolverErrorsUseRequestLanguage(t *testing.T) {
	server := newTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql?lang=es", strings.NewReader(`{"query":"{ currentTime(identifier: \"Invalid/Timezone\") { timezone } }"}`))
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	serveTestRequest(server, response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("GraphQL request status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "Identificador IANA de zona horaria desconocido") {
		t.Fatalf("GraphQL error was not translated to the request language: %s", response.Body.String())
	}
}

func TestGraphQLParserAndValidationErrorsAreLocalizedAndGeneric(t *testing.T) {
	server := newTestServer(t)
	for _, locale := range i18n.Languages() {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql?lang="+locale.Code, strings.NewReader(`{"query":"{ notARealField }"}`))
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		serveTestRequest(server, response, request)
		want := i18n.Translate(locale.Code, "errors.api_bad_request")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), want) {
			t.Errorf("GraphQL validation error locale %s = %d %s; want localized generic %q", locale.Code, response.Code, response.Body.String(), want)
		}
		if strings.Contains(response.Body.String(), "Cannot query field") || strings.Contains(response.Body.String(), "Unknown field") {
			t.Errorf("GraphQL library message leaked in locale %s: %s", locale.Code, response.Body.String())
		}
	}
}
