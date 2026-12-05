package geoip

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/timezones/src/common/datasource"
	"github.com/oschwald/maxminddb-golang"
)

const (
	defaultLatestURL   = "https://github.com/sapics/ip-location-db/releases/download/latest/"
	defaultChecksumURL = "https://github.com/sapics/ip-location-db/releases/download/checksum/"
	maxDatasetBytes    = 256 << 20
	maxChecksumBytes   = 4096
)

type dataset struct {
	name string
	url  string
}

// RemoteSources lists each default GeoIP data and checksum URL for availability checks.
func RemoteSources() []datasource.Source {
	updater := NewUpdater(nil, "", "")
	result := make([]datasource.Source, 0, len(updater.files)*2)
	for _, item := range updater.files {
		id := sourceID(item.name)
		result = append(result,
			datasource.Source{ID: id, URL: updater.latestURL + item.url},
			datasource.Source{ID: id, URL: updater.checksumURL + item.url + ".sha256"},
		)
	}
	return result
}

func sourceID(name string) string {
	switch name {
	case ASNFile:
		return "geoip_asn"
	case CountryFile:
		return "geoip_country"
	case CityIPv4File:
		return "geoip_city_ipv4"
	case CityIPv6File:
		return "geoip_city_ipv6"
	default:
		return "geoip_unknown"
	}
}

type responseStatusError struct{ code int }

func (err *responseStatusError) Error() string {
	return fmt.Sprintf("unexpected HTTP status %d", err.code)
}

func sourceFailure(id, sourceURL string, err error) error {
	var status *responseStatusError
	if errors.As(err, &status) && (status.code == http.StatusNotFound || status.code == http.StatusGone) {
		return &datasource.GoneError{SourceID: id, URL: sourceURL, StatusCode: status.code}
	}
	return err
}

// Updater fetches the canonical ip-location-db assets and their SHA-256 files.
// Non-HTTPS base URLs are accepted only for explicit local test mirrors.
type Updater struct {
	goneMu      sync.Mutex
	client      *http.Client
	latestURL   string
	checksumURL string
	files       []dataset
	clock       func() time.Time
	gone        map[string]datasource.GoneError
}

// NewUpdater creates an updater. Empty URLs select the canonical GitHub
// release endpoints; a nil client selects a timeout-bounded default client.
func NewUpdater(client *http.Client, latestURL, checksumURL string) *Updater {
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	if latestURL == "" {
		latestURL = defaultLatestURL
	}
	if checksumURL == "" {
		checksumURL = defaultChecksumURL
	}
	return &Updater{
		client: client, latestURL: strings.TrimRight(latestURL, "/") + "/",
		checksumURL: strings.TrimRight(checksumURL, "/") + "/",
		files:       []dataset{{ASNFile, "iptoasn-asn.mmdb"}, {CountryFile, "iptoasn-country.mmdb"}, {CityIPv4File, "dbip-city-ipv4.mmdb"}, {CityIPv6File, "dbip-city-ipv6.mmdb"}},
		clock:       time.Now, gone: make(map[string]datasource.GoneError),
	}
}

// GoneSources returns the permanent source removals observed by this updater.
func (u *Updater) GoneSources() map[string]datasource.GoneError {
	if u == nil {
		return nil
	}
	u.goneMu.Lock()
	defer u.goneMu.Unlock()
	result := make(map[string]datasource.GoneError, len(u.gone))
	for id, source := range u.gone {
		result[id] = source
	}
	return result
}

func (u *Updater) goneSource(name string) (datasource.GoneError, bool) {
	u.goneMu.Lock()
	defer u.goneMu.Unlock()
	source, ok := u.gone[name]
	return source, ok
}

func (u *Updater) markGone(name string, source *datasource.GoneError) {
	u.goneMu.Lock()
	defer u.goneMu.Unlock()
	u.gone[name] = *source
}

// Update verifies every dataset and checksum before changing live files. If a
// replacement fails, previous datasets are restored from the staging area.
func (u *Updater) Update(ctx context.Context, dir string) error {
	if u == nil || u.client == nil {
		return errors.New("GeoIP updater is not configured")
	}
	if strings.TrimSpace(dir) == "" {
		return errors.New("GeoIP directory is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create GeoIP directory: %w", err)
	}
	stage, err := os.MkdirTemp(dir, ".geoip-update-*")
	if err != nil {
		return fmt.Errorf("create GeoIP staging directory: %w", err)
	}
	defer os.RemoveAll(stage)
	if err := os.Chmod(stage, 0700); err != nil {
		return err
	}
	for _, item := range u.files {
		stagedPath := filepath.Join(stage, item.name)
		if gone, known := u.goneSource(item.name); known {
			previousPath := filepath.Join(dir, item.name)
			if err := copyDataset(previousPath, stagedPath, maxDatasetBytes); err != nil {
				return fmt.Errorf("preserve last-known-good %s after %w: %v", item.name, &gone, err)
			}
			reader, err := maxminddb.Open(stagedPath)
			if err != nil {
				return fmt.Errorf("validate preserved %s: %w", item.name, err)
			}
			if err := reader.Close(); err != nil {
				return fmt.Errorf("close preserved %s: %w", item.name, err)
			}
			continue
		}
		datasetURL := u.latestURL + item.url
		payload, err := u.download(ctx, datasetURL, maxDatasetBytes)
		if err != nil {
			failure := sourceFailure(sourceID(item.name), datasetURL, err)
			var gone *datasource.GoneError
			if errors.As(failure, &gone) {
				u.markGone(item.name, gone)
			}
			return fmt.Errorf("download %s: %w", item.name, failure)
		}
		checksumURL := u.checksumURL + item.url + ".sha256"
		checksumPayload, err := u.download(ctx, checksumURL, maxChecksumBytes)
		if err != nil {
			failure := sourceFailure(sourceID(item.name), checksumURL, err)
			var gone *datasource.GoneError
			if errors.As(failure, &gone) {
				u.markGone(item.name, gone)
			}
			return fmt.Errorf("download checksum for %s: %w", item.name, failure)
		}
		want, err := parseChecksum(checksumPayload)
		if err != nil {
			return fmt.Errorf("parse checksum for %s: %w", item.name, err)
		}
		got := sha256.Sum256(payload)
		if !strings.EqualFold(hex.EncodeToString(got[:]), want) {
			return fmt.Errorf("checksum mismatch for %s", item.name)
		}
		path := filepath.Join(stage, item.name)
		if err := os.WriteFile(path, payload, 0600); err != nil {
			return fmt.Errorf("stage %s: %w", item.name, err)
		}
		reader, err := maxminddb.Open(path)
		if err != nil {
			return fmt.Errorf("validate %s: %w", item.name, err)
		}
		if err := reader.Close(); err != nil {
			return fmt.Errorf("close staged %s: %w", item.name, err)
		}
	}
	return u.install(stage, dir)
}

func copyDataset(source, destination string, limit int64) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, io.LimitReader(input, limit+1)); err != nil {
		_ = output.Close()
		return err
	}
	info, err := output.Stat()
	if err != nil {
		_ = output.Close()
		return err
	}
	if info.Size() > limit {
		_ = output.Close()
		return errors.New("preserved source exceeds the size limit")
	}
	if err := output.Sync(); err != nil {
		_ = output.Close()
		return err
	}
	return output.Close()
}

func (u *Updater) download(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &responseStatusError{code: resp.StatusCode}
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(payload)) > limit {
		return nil, errors.New("response exceeds configured size limit")
	}
	return payload, nil
}

func parseChecksum(data []byte) (string, error) {
	fields := strings.Fields(string(data))
	if len(fields) == 0 || len(fields[0]) != sha256.Size*2 {
		return "", errors.New("expected a SHA-256 hexadecimal digest")
	}
	if _, err := hex.DecodeString(fields[0]); err != nil {
		return "", errors.New("checksum is not hexadecimal")
	}
	return fields[0], nil
}

func (u *Updater) install(stage, dir string) error {
	backups := make(map[string]string, len(u.files))
	installed := make([]string, 0, len(u.files))
	rollback := func() {
		for _, name := range installed {
			_ = os.Remove(filepath.Join(dir, name))
		}
		for name, backup := range backups {
			_ = os.Rename(backup, filepath.Join(dir, name))
		}
	}
	for _, item := range u.files {
		live := filepath.Join(dir, item.name)
		if _, err := os.Lstat(live); err == nil {
			backup := filepath.Join(stage, item.name+".previous")
			if err := os.Rename(live, backup); err != nil {
				rollback()
				return fmt.Errorf("preserve previous %s: %w", item.name, err)
			}
			backups[item.name] = backup
		} else if !os.IsNotExist(err) {
			rollback()
			return fmt.Errorf("inspect previous %s: %w", item.name, err)
		}
		if err := os.Rename(filepath.Join(stage, item.name), live); err != nil {
			rollback()
			return fmt.Errorf("install %s: %w", item.name, err)
		}
		installed = append(installed, item.name)
	}
	updatedAt := u.clock().UTC().Format(lastUpdatedFormat) + "\n"
	stamp := filepath.Join(dir, LastUpdated)
	temporary := filepath.Join(stage, LastUpdated)
	if err := os.WriteFile(temporary, []byte(updatedAt), 0600); err != nil {
		rollback()
		return fmt.Errorf("write GeoIP update timestamp: %w", err)
	}
	if err := os.Rename(temporary, stamp); err != nil {
		rollback()
		return fmt.Errorf("install GeoIP update timestamp: %w", err)
	}
	return nil
}
