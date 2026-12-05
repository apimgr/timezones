// Package blocklist loads, updates, and matches configured IP and domain lists.
package blocklist

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/timezones/src/common/datasource"
	"github.com/apimgr/timezones/src/health"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

const (
	BuiltinID   = "firehol_level1"
	BuiltinURL  = "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level1.netset"
	MaxAge      = 72 * time.Hour
	MaxBytes    = 64 << 20
	maxLineSize = 16 << 10
)

type Type string

const (
	TypeIP     Type = "ip"
	TypeDomain Type = "domain"
)

// Source has exactly the four fields permitted for an operator-added source.
type Source struct {
	ID      string `yaml:"id" json:"id"`
	Type    Type   `yaml:"type" json:"type"`
	URL     string `yaml:"url" json:"url"`
	Enabled bool   `yaml:"enabled" json:"enabled"`
}

// Config carries blocklist master enablement and operator-added sources.
type Config struct {
	Enabled       bool     `yaml:"enabled"`
	AutoUpdate    bool     `yaml:"auto_update"`
	Action        string   `yaml:"action"`
	RejectMessage string   `yaml:"reject_message"`
	LogBlocked    bool     `yaml:"log_blocked"`
	ExtraSources  []Source `yaml:"extra_sources"`
}

type ParseResult struct {
	IPPrefixes   []netip.Prefix
	Domains      []string
	ValidCount   int
	SkippedCount int
}

type SourceHealth struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	Entries   int       `json:"entries"`
	Skipped   int       `json:"skipped"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

type loadedSource struct {
	config  Source
	parsed  ParseResult
	loaded  bool
	updated time.Time
}

type Option func(*Manager)

func WithHTTPClient(client *http.Client) Option {
	return func(manager *Manager) {
		if client != nil {
			manager.client = client
		}
	}
}

// WithBuiltinURL permits a local test endpoint or an operator controlled mirror.
func WithBuiltinURL(sourceURL string) Option {
	return func(manager *Manager) {
		if sourceURL != "" {
			manager.builtinURL = sourceURL
		}
	}
}

func WithTrustedNetworks(networks []netip.Prefix) Option {
	return func(manager *Manager) { manager.trusted = append(manager.trusted, networks...) }
}

func WithLogger(logger func(string, ...any)) Option {
	return func(manager *Manager) {
		if logger != nil {
			manager.logger = logger
		}
	}
}

// Manager atomically publishes parsed source data while updates run off-lock.
type Manager struct {
	mu         sync.RWMutex
	updateMu   sync.Mutex
	dir        string
	config     Config
	sources    map[string]loadedSource
	client     *http.Client
	builtinURL string
	trusted    []netip.Prefix
	logger     func(string, ...any)
	clock      func() time.Time
	gone       map[string]goneSourceState
}

type goneSourceState struct {
	url      string
	status   int
	lastWarn time.Time
}

func New(dir string, config Config, options ...Option) (*Manager, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("blocklist directory is required")
	}
	manager := &Manager{
		dir: dir, sources: make(map[string]loadedSource),
		client: &http.Client{Timeout: 45 * time.Second}, builtinURL: BuiltinURL,
		logger: func(string, ...any) {}, clock: time.Now, gone: make(map[string]goneSourceState),
	}
	for _, option := range options {
		if option != nil {
			option(manager)
		}
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		manager.logger("create blocklist directory failed: %v", err)
	}
	if err := ValidateConfig(config); err != nil {
		manager.logger("invalid blocklist configuration; using built-in defaults: %v", err)
		config = Config{Enabled: config.Enabled}
	}
	_ = manager.Reload(config)
	return manager, nil
}

var sourceIDPattern = regexp.MustCompile(`^[a-z0-9_]+$`)

func ValidateConfig(config Config) error {
	if config.Action != "" && config.Action != "reject" && config.Action != "drop" {
		return errors.New("server.security.blocklists.action must be reject or drop")
	}
	seen := map[string]struct{}{BuiltinID: {}}
	for index, source := range config.ExtraSources {
		if !sourceIDPattern.MatchString(source.ID) {
			return fmt.Errorf("extra_sources[%d].id must contain lowercase letters, digits, and underscores", index)
		}
		if source.ID == BuiltinID {
			return fmt.Errorf("extra_sources[%d].id %q is reserved", index, BuiltinID)
		}
		if _, exists := seen[source.ID]; exists {
			return fmt.Errorf("duplicate blocklist source id %q", source.ID)
		}
		seen[source.ID] = struct{}{}
		if source.Type != TypeIP && source.Type != TypeDomain {
			return fmt.Errorf("extra_sources[%d].type must be ip or domain", index)
		}
		parsed, err := url.Parse(strings.TrimSpace(source.URL))
		if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil {
			return fmt.Errorf("extra_sources[%d].url must be an HTTPS URL without userinfo", index)
		}
	}
	return nil
}

// Settings returns a copy of the current master blocklist settings.
func (manager *Manager) Settings() Config {
	if manager == nil {
		return Config{}
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	return cloneConfig(manager.config)
}

// Reload applies hot-reloaded config and valid on-disk source data.
func (manager *Manager) Reload(config Config) error {
	if manager == nil {
		return errors.New("blocklist manager is unavailable")
	}
	if err := ValidateConfig(config); err != nil {
		return err
	}
	manager.updateMu.Lock()
	defer manager.updateMu.Unlock()
	configured := activeSources(config, manager.builtinURL)
	manager.mu.RLock()
	previous := manager.sources
	manager.mu.RUnlock()
	next := make(map[string]loadedSource, len(configured))
	var errs []error
	for _, source := range configured {
		current := loadedSource{config: source}
		path := filepath.Join(manager.dir, source.ID+".txt")
		file, err := os.Open(path)
		if err == nil {
			parsed, parseErr := Parse(source.Type, file, manager.trusted)
			closeErr := file.Close()
			if parseErr == nil && closeErr == nil {
				current.parsed, current.loaded = parsed, true
				current.updated = readUpdatedAt(filepath.Join(manager.dir, source.ID+".last_updated"))
			} else {
				if parseErr != nil {
					errs = append(errs, fmt.Errorf("load blocklist %s: %w", source.ID, parseErr))
				}
				if closeErr != nil {
					errs = append(errs, fmt.Errorf("close blocklist %s: %w", source.ID, closeErr))
				}
			}
		} else if !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("open blocklist %s: %w", source.ID, err))
		}
		if !current.loaded {
			if old, exists := previous[source.ID]; exists && old.config == source && old.loaded {
				current = old
			}
		}
		next[source.ID] = current
	}
	manager.mu.Lock()
	manager.config = cloneConfig(config)
	manager.sources = next
	for id, state := range manager.gone {
		if source, ok := next[id]; !ok || source.config.URL != state.url {
			delete(manager.gone, id)
		}
	}
	manager.mu.Unlock()
	for _, err := range errs {
		manager.logger("blocklist reload retained last good data: %v", err)
	}
	return errors.Join(errs...)
}

// Update refreshes every active source independently, retaining each old copy on failure.
func (manager *Manager) Update(ctx context.Context) error {
	if manager == nil {
		return errors.New("blocklist manager is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	manager.updateMu.Lock()
	defer manager.updateMu.Unlock()
	manager.mu.RLock()
	if !manager.config.Enabled {
		manager.mu.RUnlock()
		return nil
	}
	sources := activeSources(manager.config, manager.builtinURL)
	trusted := append([]netip.Prefix(nil), manager.trusted...)
	manager.mu.RUnlock()
	var errs []error
	for _, source := range sources {
		manager.mu.RLock()
		state, previouslyGone := manager.gone[source.ID]
		manager.mu.RUnlock()
		if previouslyGone && state.url == source.URL {
			manager.mu.Lock()
			manager.warnGoneLocked(source.ID, state, manager.clock().UTC())
			manager.mu.Unlock()
			continue
		}
		payload, err := manager.download(ctx, source)
		if err == nil {
			var parsed ParseResult
			parsed, err = Parse(source.Type, strings.NewReader(string(payload)), trusted)
			if err == nil {
				err = manager.install(source, parsed)
				if err == nil {
					manager.mu.Lock()
					manager.sources[source.ID] = loadedSource{config: source, parsed: parsed, loaded: true, updated: manager.clock().UTC()}
					delete(manager.gone, source.ID)
					manager.mu.Unlock()
					continue
				}
			}
		}
		wrapped := fmt.Errorf("update blocklist %s: %w", source.ID, err)
		var gone *datasource.GoneError
		if errors.As(err, &gone) {
			manager.mu.Lock()
			state := manager.gone[source.ID]
			state.url, state.status = gone.URL, gone.StatusCode
			manager.warnGoneLocked(source.ID, state, manager.clock().UTC())
			manager.mu.Unlock()
			continue
		}
		manager.logger("%v", wrapped)
		errs = append(errs, wrapped)
	}
	return errors.Join(errs...)
}

func (manager *Manager) warnGoneLocked(id string, state goneSourceState, now time.Time) bool {
	if !state.lastWarn.IsZero() && now.Sub(state.lastWarn) < 24*time.Hour {
		return false
	}
	state.lastWarn = now
	manager.gone[id] = state
	manager.logger("Data source %s is gone: HTTP %d for %s", id, state.status, state.url)
	return true
}

// WarnGoneSources emits at most one permanent-source warning per source per day.
func (manager *Manager) WarnGoneSources(now time.Time) {
	if manager == nil {
		return
	}
	if now.IsZero() {
		now = manager.clock().UTC()
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	for id, state := range manager.gone {
		manager.warnGoneLocked(id, state, now.UTC())
	}
}

func (manager *Manager) CheckIP(ip net.IP) (sourceID string, blocked bool) {
	if manager == nil || ip == nil {
		return "", false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return "", false
	}
	addr = addr.Unmap()
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	if !manager.config.Enabled {
		return "", false
	}
	for _, id := range sortedSourceIDs(manager.sources) {
		source := manager.sources[id]
		if !source.loaded || !source.config.Enabled || source.config.Type != TypeIP {
			continue
		}
		for _, prefix := range source.parsed.IPPrefixes {
			if prefix.Contains(addr) {
				return id, true
			}
		}
	}
	return "", false
}

func (manager *Manager) CheckDomains(targets []string) (sourceID string, blocked bool) {
	if manager == nil || len(targets) == 0 {
		return "", false
	}
	normalized := make([]string, 0, len(targets))
	for _, target := range targets {
		if domain, ok := NormalizeDomain(target); ok {
			normalized = append(normalized, domain)
		}
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	if !manager.config.Enabled {
		return "", false
	}
	for _, id := range sortedSourceIDs(manager.sources) {
		source := manager.sources[id]
		if !source.loaded || !source.config.Enabled || source.config.Type != TypeDomain {
			continue
		}
		for _, target := range normalized {
			for _, entry := range source.parsed.Domains {
				if domainMatches(entry, target) {
					return id, true
				}
			}
		}
	}
	return "", false
}

// CheckRequestDomains uses Origin or Referer, an email domain, and fetch/store URL hosts.
func (manager *Manager) CheckRequestDomains(origin, referer, email string, urls []string) (sourceID string, blocked bool) {
	targets := make([]string, 0, len(urls)+2)
	origin = strings.TrimSpace(origin)
	if origin != "" && origin != "null" {
		targets = append(targets, origin)
	} else if strings.TrimSpace(referer) != "" {
		targets = append(targets, referer)
	}
	if address, err := mail.ParseAddress(strings.TrimSpace(email)); err == nil {
		if _, domain, ok := strings.Cut(address.Address, "@"); ok {
			targets = append(targets, domain)
		}
	}
	targets = append(targets, urls...)
	return manager.CheckDomains(targets)
}

func (manager *Manager) Health(now time.Time) map[string]SourceHealth {
	result := make(map[string]SourceHealth)
	if manager == nil {
		return result
	}
	if now.IsZero() {
		now = time.Now()
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	if !manager.config.Enabled {
		return result
	}
	for id, source := range manager.sources {
		if !source.config.Enabled {
			continue
		}
		health := SourceHealth{ID: id, Status: "error", UpdatedAt: source.updated, Skipped: source.parsed.SkippedCount, Entries: source.parsed.ValidCount}
		if source.loaded && source.parsed.ValidCount > 0 {
			health.Status = "degraded"
			_, gone := manager.gone[id]
			if !gone && !source.updated.IsZero() && now.Sub(source.updated) <= MaxAge && !source.updated.After(now.Add(5*time.Minute)) {
				health.Status = "ok"
			}
		}
		result["blocklist_"+id] = health
	}
	return result
}

// RegisterHealthChecks registers each enabled source in stable key order.
func (manager *Manager) RegisterHealthChecks(registry *health.Registry) error {
	if manager == nil || registry == nil {
		return errors.New("blocklist manager and health registry are required")
	}
	checks := manager.Health(time.Now())
	keys := make([]string, 0, len(checks))
	for key := range checks {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		checkKey := key
		if err := registry.Register(checkKey, false, func() string { return manager.Health(time.Now())[checkKey].Status }); err != nil {
			return err
		}
	}
	return nil
}

func (manager *Manager) Close() error { return nil }

// Parse handles comments, inline annotations, validation, special-network filtering,
// and wildcard public-suffix rejection.
func Parse(sourceType Type, reader io.Reader, trusted []netip.Prefix) (ParseResult, error) {
	if sourceType != TypeIP && sourceType != TypeDomain {
		return ParseResult{}, fmt.Errorf("unsupported blocklist type %q", sourceType)
	}
	if reader == nil {
		return ParseResult{}, errors.New("blocklist reader is required")
	}
	result := ParseResult{}
	protected := append(alwaysTrustedPrefixes(), trusted...)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maxLineSize)
	for scanner.Scan() {
		value, ignored := parseLine(scanner.Text())
		if ignored {
			continue
		}
		if sourceType == TypeIP {
			prefix, err := parseIPPrefix(value)
			if err != nil || excludedPrefix(prefix, protected) {
				result.SkippedCount++
				continue
			}
			result.IPPrefixes = append(result.IPPrefixes, prefix)
			result.ValidCount++
			continue
		}
		domain, wildcard, ok := normalizeEntryDomain(value)
		if !ok {
			result.SkippedCount++
			continue
		}
		if wildcard {
			suffix, _ := publicsuffix.PublicSuffix(domain)
			if suffix == domain {
				result.SkippedCount++
				continue
			}
			domain = "*." + domain
		}
		result.Domains = append(result.Domains, domain)
		result.ValidCount++
	}
	if err := scanner.Err(); err != nil {
		return ParseResult{}, fmt.Errorf("read blocklist: %w", err)
	}
	if result.ValidCount == 0 {
		return ParseResult{}, errors.New("blocklist contains no valid entries")
	}
	result.IPPrefixes = dedupePrefixes(result.IPPrefixes)
	result.Domains = dedupeStrings(result.Domains)
	result.ValidCount = len(result.IPPrefixes) + len(result.Domains)
	return result, nil
}

func parseLine(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
		return "", true
	}
	if index := strings.IndexByte(line, ';'); index >= 0 {
		line = line[:index]
	}
	if index := strings.IndexAny(line, " \t\r\n"); index >= 0 {
		line = line[:index]
	}
	line = strings.TrimSpace(line)
	return line, line == ""
}

func NormalizeDomain(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" || value == "null" {
		return "", false
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		parsed, err = url.Parse("//" + strings.TrimPrefix(value, "//"))
		if err != nil {
			return "", false
		}
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(parsed.Hostname())), ".")
	if host == "" || net.ParseIP(host) != nil {
		return "", false
	}
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil {
		return "", false
	}
	ascii = strings.ToLower(strings.TrimSuffix(ascii, "."))
	if !validHostname(ascii) {
		return "", false
	}
	return ascii, true
}

func normalizeEntryDomain(value string) (string, bool, bool) {
	wildcard := strings.HasPrefix(value, "*.")
	if wildcard {
		value = strings.TrimPrefix(value, "*.")
	}
	domain, ok := NormalizeDomain(value)
	return domain, wildcard, ok
}

func validHostname(host string) bool {
	if len(host) > 253 || host == "" {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, character := range label {
			if !(character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '-') {
				return false
			}
		}
	}
	return true
}

func parseIPPrefix(value string) (netip.Prefix, error) {
	if prefix, err := netip.ParsePrefix(value); err == nil {
		addr := prefix.Addr().Unmap()
		if addr.Is4() && prefix.Addr().Is6() {
			bits := prefix.Bits() - 96
			if bits < 0 {
				return netip.Prefix{}, errors.New("IPv4-mapped CIDR is wider than IPv4")
			}
			prefix = netip.PrefixFrom(addr, bits)
		} else {
			prefix = netip.PrefixFrom(addr, prefix.Bits())
		}
		return prefix.Masked(), nil
	}
	addr, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Prefix{}, err
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

func excludedPrefix(candidate netip.Prefix, trusted []netip.Prefix) bool {
	if !candidate.IsValid() {
		return true
	}
	for _, excluded := range trusted {
		if excluded.IsValid() && excluded.Addr().Is4() == candidate.Addr().Is4() && prefixesOverlap(candidate, excluded) {
			return true
		}
	}
	return false
}

func prefixesOverlap(left, right netip.Prefix) bool {
	return left.Contains(right.Addr()) || right.Contains(left.Addr())
}

func alwaysTrustedPrefixes() []netip.Prefix {
	return []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("::/128"),
		netip.MustParsePrefix("::1/128"), netip.MustParsePrefix("fc00::/7"),
		netip.MustParsePrefix("fe80::/10"),
	}
}

func domainMatches(entry, target string) bool {
	if strings.HasPrefix(entry, "*.") {
		base := strings.TrimPrefix(entry, "*.")
		return strings.HasSuffix(target, "."+base) && target != base
	}
	return target == entry
}

func activeSources(config Config, builtinURL string) []Source {
	if !config.Enabled {
		return nil
	}
	sources := []Source{{ID: BuiltinID, Type: TypeIP, URL: builtinURL, Enabled: true}}
	for _, source := range config.ExtraSources {
		if source.Enabled {
			sources = append(sources, source)
		}
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].ID < sources[j].ID })
	return sources
}

func sortedSourceIDs(sources map[string]loadedSource) []string {
	ids := make([]string, 0, len(sources))
	for id := range sources {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func cloneConfig(config Config) Config {
	return Config{
		Enabled: config.Enabled, AutoUpdate: config.AutoUpdate, Action: config.Action,
		RejectMessage: config.RejectMessage, LogBlocked: config.LogBlocked,
		ExtraSources: append([]Source(nil), config.ExtraSources...),
	}
}

func readUpdatedAt(path string) time.Time {
	data, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}
	}
	updated, err := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	if err != nil {
		return time.Time{}
	}
	return updated.UTC()
}

func dedupePrefixes(prefixes []netip.Prefix) []netip.Prefix {
	seen := make(map[netip.Prefix]struct{}, len(prefixes))
	result := make([]netip.Prefix, 0, len(prefixes))
	for _, prefix := range prefixes {
		if _, exists := seen[prefix]; !exists {
			seen[prefix] = struct{}{}
			result = append(result, prefix)
		}
	}
	return result
}

func dedupeStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, exists := seen[value]; !exists {
			seen[value] = struct{}{}
			result = append(result, value)
		}
	}
	return result
}
