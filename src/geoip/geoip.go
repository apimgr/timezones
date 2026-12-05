// Package geoip loads and updates the ip-location-db datasets used for risk
// signals. Missing or stale data is represented in health and never blocks a
// request by itself.
package geoip

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/timezones/src/common/datasource"
	"github.com/apimgr/timezones/src/health"
	"github.com/oschwald/maxminddb-golang"
)

const (
	ASNFile           = "iptoasn-asn.mmdb"
	CountryFile       = "iptoasn-country.mmdb"
	CityIPv4File      = "dbip-city-ipv4.mmdb"
	CityIPv6File      = "dbip-city-ipv6.mmdb"
	LastUpdated       = ".last_updated"
	StaleAfter        = 21 * 24 * time.Hour
	DatabaseDir       = "security/geoip"
	lastUpdatedFormat = time.RFC3339
)

type asnRecord struct {
	Number       uint   `maxminddb:"autonomous_system_number"`
	Organization string `maxminddb:"autonomous_system_organization"`
}

type countryRecord struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
	LegacyCountryCode string `maxminddb:"country_code"`
}

type cityRecord struct {
	City        string  `maxminddb:"city"`
	CountryCode string  `maxminddb:"country_code"`
	State1      string  `maxminddb:"state1"`
	State2      string  `maxminddb:"state2"`
	Postcode    string  `maxminddb:"postcode"`
	Latitude    float64 `maxminddb:"latitude"`
	Longitude   float64 `maxminddb:"longitude"`
	Timezone    string  `maxminddb:"timezone"`
}

// Location contains only fields supplied by the ip-location-db datasets.
type Location struct {
	CountryCode  string  `json:"country_code,omitempty"`
	ASN          uint    `json:"asn,omitempty"`
	Organization string  `json:"organization,omitempty"`
	City         string  `json:"city,omitempty"`
	State1       string  `json:"state1,omitempty"`
	State2       string  `json:"state2,omitempty"`
	Postcode     string  `json:"postcode,omitempty"`
	Latitude     float64 `json:"latitude,omitempty"`
	Longitude    float64 `json:"longitude,omitempty"`
	Timezone     string  `json:"timezone,omitempty"`
}

type readerSet struct {
	asn     *maxminddb.Reader
	country *maxminddb.Reader
	city4   *maxminddb.Reader
	city6   *maxminddb.Reader
}

// Database reads local GeoIP records. The directory should be
// {data_dir}/security/geoip.
type Database struct {
	mu       sync.RWMutex
	dir      string
	readers  readerSet
	updater  *Updater
	logger   func(string, ...any)
	warnOnce sync.Once
	gone     map[string]goneSourceState
}

type goneSourceState struct {
	url      string
	status   int
	lastWarn time.Time
}

// New opens every valid dataset found in dir. Missing or invalid files are
// omitted and reported by Health; callers can continue without GeoIP data.
func New(dir string) (*Database, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("GeoIP directory is required")
	}
	db := &Database{dir: dir, updater: NewUpdater(nil, "", ""), logger: func(string, ...any) {}, gone: make(map[string]goneSourceState)}
	if err := db.reloadLocked(); err != nil {
		return nil, err
	}
	return db, nil
}

// SetLogger installs a warning logger for corrupt datasets and fail-open
// country policy cases. Passing nil restores a no-op logger.
func (db *Database) SetLogger(logger func(string, ...any)) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if logger == nil {
		db.logger = func(string, ...any) {}
		return
	}
	db.logger = logger
}

// SetUpdater replaces the default updater, primarily for controlled mirrors
// and deterministic tests.
func (db *Database) SetUpdater(updater *Updater) error {
	if updater == nil {
		return errors.New("GeoIP updater is required")
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	db.updater = updater
	return nil
}

// Lookup returns the available location fields for a public IP. Private,
// internal, malformed, and unmapped addresses are not queried.
func (db *Database) Lookup(ip net.IP) (Location, bool, error) {
	location, known, _, err := db.lookup(ip)
	return location, known, err
}

func (db *Database) lookup(ip net.IP) (Location, bool, bool, error) {
	if db == nil || ip == nil {
		return Location{}, false, false, nil
	}
	if ipv4 := ip.To4(); ipv4 != nil {
		ip = ipv4
	}
	if isInternalIP(ip) {
		return Location{}, false, false, nil
	}
	db.mu.RLock()
	defer db.mu.RUnlock()
	var location Location
	var errs []error
	countryKnown := false
	if db.readers.country != nil {
		var record countryRecord
		if err := db.readers.country.Lookup(ip, &record); err != nil {
			errs = append(errs, fmt.Errorf("country lookup: %w", err))
		} else {
			location.CountryCode = strings.ToUpper(strings.TrimSpace(record.Country.ISOCode))
			if location.CountryCode == "" {
				location.CountryCode = strings.ToUpper(strings.TrimSpace(record.LegacyCountryCode))
			}
			countryKnown = location.CountryCode != ""
		}
	}
	if db.readers.asn != nil {
		var record asnRecord
		if err := db.readers.asn.Lookup(ip, &record); err != nil {
			errs = append(errs, fmt.Errorf("ASN lookup: %w", err))
		} else {
			location.ASN = record.Number
			location.Organization = strings.TrimSpace(record.Organization)
		}
	}
	reader := db.readers.city4
	if ip.To4() == nil {
		reader = db.readers.city6
	}
	if reader != nil {
		var record cityRecord
		if err := reader.Lookup(ip, &record); err != nil {
			errs = append(errs, fmt.Errorf("city lookup: %w", err))
		} else {
			location.City = strings.TrimSpace(record.City)
			location.CountryCode = firstNonEmpty(location.CountryCode, strings.ToUpper(strings.TrimSpace(record.CountryCode)))
			location.State1 = strings.TrimSpace(record.State1)
			location.State2 = strings.TrimSpace(record.State2)
			location.Postcode = strings.TrimSpace(record.Postcode)
			location.Latitude = record.Latitude
			location.Longitude = record.Longitude
			location.Timezone = strings.TrimSpace(record.Timezone)
		}
	}
	if len(errs) > 0 {
		return location, location != (Location{}), countryKnown, errors.Join(errs...)
	}
	return location, location != (Location{}), countryKnown, nil
}

// Update downloads and verifies all four canonical databases before atomically
// installing them, then reopens the local readers.
func (db *Database) Update(ctx context.Context) error {
	if db == nil {
		return errors.New("GeoIP database is unavailable")
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.updater == nil {
		return errors.New("GeoIP updater is unavailable")
	}
	if err := db.closeReadersLocked(); err != nil {
		_ = db.reloadLocked()
		return err
	}
	if err := db.updater.Update(ctx, db.dir); err != nil {
		var gone *datasource.GoneError
		if errors.As(err, &gone) {
			db.recordGoneLocked(*gone, time.Now().UTC())
			_ = db.reloadLocked()
			return nil
		}
		_ = db.reloadLocked()
		return err
	}
	db.refreshGoneSourcesLocked(time.Now().UTC())
	return db.reloadLocked()
}

func (db *Database) recordGoneLocked(gone datasource.GoneError, now time.Time) {
	state := db.gone[gone.SourceID]
	state.url, state.status = gone.URL, gone.StatusCode
	if state.lastWarn.IsZero() || now.Sub(state.lastWarn) >= 24*time.Hour {
		db.logger("Data source %s is gone: HTTP %d for %s", gone.SourceID, gone.StatusCode, gone.URL)
		state.lastWarn = now
	}
	db.gone[gone.SourceID] = state
}

func (db *Database) refreshGoneSourcesLocked(now time.Time) {
	active := make(map[string]goneSourceState)
	for _, gone := range db.updater.GoneSources() {
		state := db.gone[gone.SourceID]
		state.url, state.status = gone.URL, gone.StatusCode
		if state.lastWarn.IsZero() || now.Sub(state.lastWarn) >= 24*time.Hour {
			db.logger("Data source %s is gone: HTTP %d for %s", gone.SourceID, gone.StatusCode, gone.URL)
			state.lastWarn = now
		}
		active[gone.SourceID] = state
	}
	db.gone = active
}

// WarnGoneSources reports known permanent source removals at most once per day.
func (db *Database) WarnGoneSources(now time.Time) {
	if db == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	for id, state := range db.gone {
		if state.lastWarn.IsZero() || now.Sub(state.lastWarn) >= 24*time.Hour {
			db.logger("Data source %s is gone: HTTP %d for %s", id, state.status, state.url)
			state.lastWarn = now.UTC()
			db.gone[id] = state
		}
	}
}

// Health reports missing or corrupt datasets as errors and loaded stale data as
// degraded, keeping stale last-known-good data distinguishable from no data.
func (db *Database) Health(now time.Time) map[string]string {
	if db == nil {
		return map[string]string{"geoip_asn": "error", "geoip_country": "error", "geoip_city_ipv4": "error", "geoip_city_ipv6": "error"}
	}
	if now.IsZero() {
		now = time.Now()
	}
	db.mu.RLock()
	defer db.mu.RUnlock()
	entries := []struct {
		name string
		file string
		open bool
	}{{"geoip_asn", ASNFile, db.readers.asn != nil}, {"geoip_country", CountryFile, db.readers.country != nil}, {"geoip_city_ipv4", CityIPv4File, db.readers.city4 != nil}, {"geoip_city_ipv6", CityIPv6File, db.readers.city6 != nil}}
	updated, updatedErr := os.ReadFile(filepath.Join(db.dir, LastUpdated))
	updatedAt, parseErr := time.Parse(lastUpdatedFormat, strings.TrimSpace(string(updated)))
	stale := updatedErr != nil || parseErr != nil || now.Sub(updatedAt) > StaleAfter || updatedAt.After(now.Add(5*time.Minute))
	health := make(map[string]string, len(entries))
	for _, entry := range entries {
		status := "ok"
		if !entry.open {
			status = "error"
		} else if stale {
			status = "degraded"
		}
		if _, err := os.Stat(filepath.Join(db.dir, entry.file)); err != nil {
			status = "error"
		}
		if _, gone := db.gone[entry.name]; gone {
			status = "error"
		}
		health[entry.name] = status
	}
	return health
}

// RegisterHealthChecks registers each enabled GeoIP dataset in stable order.
func (db *Database) RegisterHealthChecks(registry *health.Registry) error {
	if db == nil || registry == nil {
		return errors.New("GeoIP database and health registry are required")
	}
	for _, key := range []string{"geoip_asn", "geoip_country", "geoip_city_ipv4", "geoip_city_ipv6"} {
		checkKey := key
		if err := registry.Register(checkKey, false, func() string { return db.Health(time.Now())[checkKey] }); err != nil {
			return err
		}
	}
	return nil
}

// Close releases the memory-mapped datasets.
func (db *Database) Close() error {
	if db == nil {
		return nil
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.closeReadersLocked()
}

func (db *Database) reloadLocked() error {
	var next readerSet
	for _, item := range []struct {
		path string
		dest **maxminddb.Reader
	}{{filepath.Join(db.dir, ASNFile), &next.asn}, {filepath.Join(db.dir, CountryFile), &next.country}, {filepath.Join(db.dir, CityIPv4File), &next.city4}, {filepath.Join(db.dir, CityIPv6File), &next.city6}} {
		reader, err := maxminddb.Open(item.path)
		if err != nil {
			if !os.IsNotExist(err) {
				db.logger("GeoIP dataset unavailable path=%s: %v", filepath.Base(item.path), err)
			}
			continue
		}
		*item.dest = reader
	}
	db.readers = next
	return nil
}

func (db *Database) closeReadersLocked() error {
	var errs []error
	for _, reader := range []*maxminddb.Reader{db.readers.asn, db.readers.country, db.readers.city4, db.readers.city6} {
		if reader != nil {
			if err := reader.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	db.readers = readerSet{}
	return errors.Join(errs...)
}

func isInternalIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
