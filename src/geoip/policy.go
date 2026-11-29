package geoip

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

// Policy configures deny-only country blocking. When both lists are present,
// AllowCountries takes precedence.
type Policy struct {
	Enabled        bool
	DenyCountries  []string
	AllowCountries []string
}

// NewPolicy normalizes ISO alpha-2 codes and rejects invalid or duplicate
// values. Presets are intentionally outside policy: they only edit file config.
func NewPolicy(enabled bool, denyCountries, allowCountries []string) (Policy, error) {
	deny, err := normalizeCountries(denyCountries)
	if err != nil {
		return Policy{}, fmt.Errorf("deny_countries: %w", err)
	}
	allow, err := normalizeCountries(allowCountries)
	if err != nil {
		return Policy{}, fmt.Errorf("allow_countries: %w", err)
	}
	return Policy{Enabled: enabled, DenyCountries: deny, AllowCountries: allow}, nil
}

func normalizeCountries(codes []string) ([]string, error) {
	seen := make(map[string]struct{}, len(codes))
	result := make([]string, 0, len(codes))
	for _, raw := range codes {
		code := strings.ToUpper(strings.TrimSpace(raw))
		if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
			return nil, fmt.Errorf("%q is not a two-letter country code", raw)
		}
		if _, exists := seen[code]; exists {
			return nil, fmt.Errorf("duplicate country code %q", code)
		}
		seen[code] = struct{}{}
		result = append(result, code)
	}
	return result, nil
}

// Blocks applies the deny-only policy to a known country result. Unknown
// locations fail open; they never grant authorization or bypass other checks.
func (p Policy) Blocks(location Location, known bool) bool {
	if !p.Enabled || !known || location.CountryCode == "" {
		return false
	}
	country := strings.ToUpper(strings.TrimSpace(location.CountryCode))
	if len(p.AllowCountries) > 0 {
		for _, allowed := range p.AllowCountries {
			if country == allowed {
				return false
			}
		}
		return true
	}
	for _, denied := range p.DenyCountries {
		if country == denied {
			return true
		}
	}
	return false
}

var ErrCountryUnavailable = errors.New("GeoIP country data is unavailable")

// Evaluate reports whether country policy blocks ip. An allowlisted address,
// private/internal address, lookup failure, or unavailable country data always
// fails open for GeoIP while leaving the caller's other security checks intact.
func (db *Database) Evaluate(ip net.IP, policy Policy, allowlisted bool) (blocked bool, location Location, err error) {
	if allowlisted || !policy.Enabled || (len(policy.DenyCountries) == 0 && len(policy.AllowCountries) == 0) || isInternalIP(ip) {
		return false, Location{}, nil
	}
	location, known, countryKnown, lookupErr := db.lookup(ip)
	if lookupErr != nil {
		err = lookupErr
	}
	if !known || !countryKnown {
		if db != nil {
			db.warnCountryUnavailable()
		}
		if err == nil {
			err = ErrCountryUnavailable
		}
		return false, location, err
	}
	return policy.Blocks(location, true), location, err
}

func (db *Database) warnCountryUnavailable() {
	db.warnOnce.Do(func() {
		db.mu.RLock()
		logger := db.logger
		db.mu.RUnlock()
		if logger != nil {
			logger("GeoIP country database is unavailable; country blocking is skipped")
		}
	})
}
