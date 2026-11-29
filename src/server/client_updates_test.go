package server

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/paths"
)

func TestAutoDiscoverPublishesOnlyVerifiedCLIArtifacts(t *testing.T) {
	directory := clientUpdateTempDir(t)
	server := newClientUpdateTestServer()
	setClientUpdateConfig(server, []string{"cli", "binary_download", "dir"}, directory)
	setClientUpdateConfig(server, []string{"server", "update", "cli_min_version"}, "1.2.0")
	server.config.Server.APIVersion = "v2"
	t.Setenv("DOMAIN", "public.example,api.example")

	writeCLIRelease(t, directory, "1.2.3", map[string]string{"linux-amd64": "linux binary"})
	request := httptest.NewRequest("GET", "http://service.example:8080/api/autodiscover", nil)
	response := httptest.NewRecorder()
	server.handleAutoDiscover(response, request)
	if response.Code != 200 || !strings.Contains(response.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("unexpected discovery response: status=%d headers=%v body=%s", response.Code, response.Header(), response.Body)
	}
	var envelope struct {
		OK   bool             `json:"ok"`
		Data autodiscoverData `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if !envelope.OK || envelope.Data.Name != paths.ProjectName || envelope.Data.Version != "test-version" || envelope.Data.API.CurrentVersion != "v2" {
		t.Fatalf("unexpected discovery data: %+v", envelope)
	}
	if envelope.Data.CLIMinVersion != "1.2.0" || len(envelope.Data.CLIVersions) != 1 {
		t.Fatalf("unexpected CLI release metadata: %+v", envelope.Data)
	}
	release := envelope.Data.CLIVersions["linux-amd64"]
	if release.Version != "1.2.3" || release.SHA256 != checksum("linux binary") {
		t.Fatalf("unexpected release: %+v", release)
	}
	if strings.Join(envelope.Data.URLs, ",") != "http://public.example:8080,http://api.example:8080" {
		t.Fatalf("unexpected public origins: %v", envelope.Data.URLs)
	}

	if err := os.WriteFile(filepath.Join(directory, "sha256.txt"), []byte(strings.Repeat("0", 64)+"  timezones-cli-linux-amd64\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := server.availableCLIReleases(); len(got) != 0 {
		t.Fatalf("checksum-mismatched release was published: %v", got)
	}
}

func TestCLIBinaryDownloadAuthAndChecksum(t *testing.T) {
	directory := clientUpdateTempDir(t)
	server := newClientUpdateTestServer()
	setClientUpdateConfig(server, []string{"cli", "binary_download", "dir"}, directory)
	writeCLIRelease(t, directory, "1.2.3", map[string]string{"linux-amd64": "linux binary"})

	request := httptest.NewRequest("GET", "/cli/binaries/timezones-cli-linux-amd64", nil)
	response := httptest.NewRecorder()
	server.handleCLIBinaryDownload(response, request)
	if response.Code != 200 || response.Body.String() != "linux binary" || response.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected download response: status=%d headers=%v body=%q", response.Code, response.Header(), response.Body.String())
	}

	setClientUpdateConfig(server, []string{"cli", "binary_download", "require_auth"}, true)
	response = httptest.NewRecorder()
	server.handleCLIBinaryDownload(response, httptest.NewRequest("GET", "/cli/binaries/timezones-cli-linux-amd64", nil))
	if response.Code != 401 || response.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("expected bearer authentication, got status=%d headers=%v", response.Code, response.Header())
	}

	if err := os.WriteFile(filepath.Join(directory, "sha256.txt"), []byte(strings.Repeat("0", 64)+"  timezones-cli-linux-amd64\n"), 0600); err != nil {
		t.Fatal(err)
	}
	setClientUpdateConfig(server, []string{"cli", "binary_download", "require_auth"}, false)
	response = httptest.NewRecorder()
	server.handleCLIBinaryDownload(response, httptest.NewRequest("GET", "/cli/binaries/timezones-cli-linux-amd64", nil))
	if response.Code != 404 {
		t.Fatalf("checksum-mismatched binary returned status %d", response.Code)
	}
}

func TestCLIBinaryDownloadRejectsUnsupportedPathsAndPlatforms(t *testing.T) {
	server := newClientUpdateTestServer()
	for _, path := range []string{
		"/cli/binaries/timezones-cli-plan9-amd64",
		"/cli/binaries/other-cli-linux-amd64",
		"/cli/binaries/timezones-cli-linux-amd64/extra",
	} {
		response := httptest.NewRecorder()
		server.handleCLIBinaryDownload(response, httptest.NewRequest("GET", path, nil))
		if response.Code != 404 {
			t.Errorf("path %q returned status %d", path, response.Code)
		}
	}
}

func TestLocalI2PAddressDerivation(t *testing.T) {
	dataDir := clientUpdateTempDir(t)
	t.Setenv("DATA_DIR", dataDir)
	directory := filepath.Join(dataDir, "i2p", "site")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	destination := make([]byte, 387+4)
	destination[385] = 0
	destination[386] = 4
	encoded := base64.StdEncoding.EncodeToString(destination)
	encoded = strings.NewReplacer("+", "-", "/", "~").Replace(encoded)
	if err := os.WriteFile(filepath.Join(directory, "site-keys.dat"), []byte(encoded), 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(destination)
	want := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(digest[:])) + ".b32.i2p"
	if got := newClientUpdateTestServer().localI2PAddress(); got != want {
		t.Fatalf("I2P address = %q, want %q", got, want)
	}
}

func TestCLIBinaryDirectoryUsesExplicitDataDirectory(t *testing.T) {
	dataDir := clientUpdateTempDir(t)
	server := newClientUpdateTestServer()
	server.SetDataDir(dataDir)
	if got, want := server.cliBinaryDirectory(), filepath.Join(dataDir, "cli"); got != want {
		t.Fatalf("cliBinaryDirectory() = %q, want %q", got, want)
	}
}

func newClientUpdateTestServer() *Server {
	return &Server{config: config.DefaultConfig(), version: "test-version", port: "8080"}
}

func clientUpdateTempDir(t *testing.T) string {
	t.Helper()
	root := filepath.Join(os.TempDir(), paths.OrgName)
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp(root, paths.ProjectName+"-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	return directory
}

func writeCLIRelease(t *testing.T, directory, version string, binaries map[string]string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, "version.txt"), []byte(version+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var manifest strings.Builder
	for platform, content := range binaries {
		filename := cliArtifactFilename(platform)
		if err := os.WriteFile(filepath.Join(directory, filename), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&manifest, "%s  %s\n", checksum(content), filename)
	}
	if err := os.WriteFile(filepath.Join(directory, "sha256.txt"), []byte(manifest.String()), 0600); err != nil {
		t.Fatal(err)
	}
}

func setClientUpdateConfig(server *Server, path []string, value any) {
	current := server.config.Values
	for _, key := range path[:len(path)-1] {
		next, ok := current[key].(map[string]any)
		if !ok {
			next = make(map[string]any)
			current[key] = next
		}
		current = next
	}
	current[path[len(path)-1]] = value
}

func checksum(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}
