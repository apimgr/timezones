//go:build e2e

package e2e

import (
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestDebugEndpointsRequireOperatorAndRenderErrorPage(t *testing.T) {
	secretFile := os.Getenv("E2E_OPERATOR_SECRET_FILE")
	if secretFile == "" {
		t.Fatal("E2E_OPERATOR_SECRET_FILE is not configured")
	}
	secretData, err := os.ReadFile(secretFile)
	if err != nil {
		t.Fatalf("read operator secret file: %v", err)
	}
	var secrets struct {
		Server struct {
			Token string `yaml:"token"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal(secretData, &secrets); err != nil {
		t.Fatalf("parse operator secret file: %v", err)
	}
	if secrets.Server.Token == "" {
		t.Fatal("operator token is missing from the generated secret file")
	}

	client := &http.Client{Timeout: 15 * time.Second}
	unauthorized, err := client.Get(baseURL() + "/debug/error500")
	if err != nil {
		t.Fatalf("request unauthenticated debug endpoint: %v", err)
	}
	_, _ = io.Copy(io.Discard, unauthorized.Body)
	unauthorized.Body.Close()
	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated debug status = %d, want 401", unauthorized.StatusCode)
	}

	request, err := http.NewRequest(http.MethodGet, baseURL()+"/debug/error500", nil)
	if err != nil {
		t.Fatalf("create authenticated debug request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+secrets.Server.Token)
	request.Header.Set("Accept", "text/html")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("request authenticated debug endpoint: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read themed error response: %v", err)
	}
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("authenticated debug error status = %d, want 500", response.StatusCode)
	}
	if !strings.HasPrefix(response.Header.Get("Content-Type"), "text/html") || !strings.Contains(string(body), "Internal Server Error") {
		t.Fatal("debug error endpoint did not render the themed HTML 500 page")
	}
}

func TestDebugVariablesAndCommandLineRedactSecrets(t *testing.T) {
	secretFile := os.Getenv("E2E_OPERATOR_SECRET_FILE")
	secretData, err := os.ReadFile(secretFile)
	if err != nil {
		t.Fatalf("read operator secret file: %v", err)
	}
	var secrets struct {
		Server struct {
			Token string `yaml:"token"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal(secretData, &secrets); err != nil {
		t.Fatalf("parse operator secret file: %v", err)
	}
	if secrets.Server.Token == "" {
		t.Fatal("operator token is missing from the generated secret file")
	}
	client := &http.Client{Timeout: 15 * time.Second}
	for _, endpoint := range []string{"/debug/vars", "/debug/pprof/cmdline"} {
		request, err := http.NewRequest(http.MethodGet, baseURL()+endpoint, nil)
		if err != nil {
			t.Fatalf("create %s request: %v", endpoint, err)
		}
		request.Header.Set("Authorization", "Bearer "+secrets.Server.Token)
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("request %s: %v", endpoint, err)
		}
		body, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if readErr != nil {
			t.Fatalf("read %s response: %v", endpoint, readErr)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", endpoint, response.StatusCode)
		}
		if strings.Contains(string(body), secrets.Server.Token) {
			t.Fatalf("%s exposed the operator token", endpoint)
		}
	}
}
