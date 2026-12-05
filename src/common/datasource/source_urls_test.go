package datasource_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/app"
	"github.com/apimgr/timezones/src/blocklist"
	"github.com/apimgr/timezones/src/common/datasource"
	"github.com/apimgr/timezones/src/geoip"
)

func TestDefaultRemoteSourcesAreNotGone(t *testing.T) {
	client := &http.Client{Timeout: 8 * time.Second}
	probe, err := http.NewRequestWithContext(context.Background(), http.MethodHead, "https://github.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(probe)
	if err != nil {
		t.Skipf("remote source URL check skipped because network access is unavailable: %v", err)
	}
	_ = response.Body.Close()

	sources := geoip.RemoteSources()
	sources = append(sources,
		datasource.Source{ID: blocklist.BuiltinID, URL: blocklist.BuiltinURL},
		datasource.Source{ID: "github_releases_api", URL: app.ReleaseAPISourceURL},
	)
	for _, source := range sources {
		t.Run(source.ID+" "+source.URL, func(t *testing.T) {
			status, err := requestSourceStatus(client, source.URL)
			if err != nil {
				t.Fatalf("check source %s at %s: %v", source.ID, source.URL, err)
			}
			if status == http.StatusNotFound || status == http.StatusGone {
				t.Errorf("remote source %s is gone: HTTP %d for %s", source.ID, status, source.URL)
			}
		})
	}
}

func requestSourceStatus(client *http.Client, sourceURL string) (int, error) {
	request, err := http.NewRequest(http.MethodHead, sourceURL, nil)
	if err != nil {
		return 0, err
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	status := response.StatusCode
	_ = response.Body.Close()
	if status != http.StatusMethodNotAllowed && status != http.StatusNotImplemented {
		return status, nil
	}
	request, err = http.NewRequest(http.MethodGet, sourceURL, nil)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Range", "bytes=0-31")
	response, err = client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	return response.StatusCode, nil
}

func TestGoneErrorNamesSourceAndURL(t *testing.T) {
	err := (&datasource.GoneError{SourceID: "geoip_asn", URL: "https://example.invalid/asn", StatusCode: http.StatusGone}).Error()
	want := fmt.Sprintf("Data source geoip_asn is gone: HTTP %d for https://example.invalid/asn", http.StatusGone)
	if err != want {
		t.Fatalf("GoneError = %q, want %q", err, want)
	}
}
