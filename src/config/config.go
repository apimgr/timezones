package config

import (
	"strconv"
	"strings"
	"sync"
)

// Config is the merged server configuration. Values retains the complete
// nested configuration tree while the named fields preserve the existing
// server package API.
type Config struct {
	Server          ServerConfig           `yaml:"server"`
	WebUI           WebUIConfig            `yaml:"web-ui"`
	WebRobots       WebRobotsConfig        `yaml:"web-robots"`
	WebSecurity     WebSecurityConfig      `yaml:"web-security"`
	Values          map[string]any         `yaml:"-"`
	Sources         []string               `yaml:"-"`
	ValueSources    map[string]ValueSource `yaml:"-"`
	DegradedReasons []string               `yaml:"-"`
}

// ValueSource identifies the layer supplying one effective configuration key.
// It intentionally contains no value, so secret values cannot leak through
// provenance diagnostics.
type ValueSource struct {
	Layer string `json:"layer"`
	Name  string `json:"name,omitempty"`
	Line  int    `json:"line,omitempty"`
}

// DiagnosticSetting pairs a configuration value with its effective source.
type DiagnosticSetting struct {
	Value  any         `json:"value"`
	Source ValueSource `json:"source"`
}

// ApplyRuntimeOverride returns a copy with a validated command-line override
// and records its source without changing the source configuration files.
func ApplyRuntimeOverride(cfg *Config, key string, value any, source ValueSource) *Config {
	if cfg == nil {
		cfg = DefaultConfig()
	}
	values := cloneMap(cfg.Values)
	setValue(values, key, cloneValue(value))
	result := configFromValues(values, cfg.Sources)
	result.ValueSources = cloneValueSources(cfg.ValueSources)
	if result.ValueSources == nil {
		result.ValueSources = defaultValueSources(values)
	}
	result.ValueSources[key] = source
	result.DegradedReasons = append([]string(nil), cfg.DegradedReasons...)
	return result
}

// DiagnosticSettings returns flattened values and effective sources. Secret
// keys and credential-bearing connection URLs are fully masked.
func (c *Config) DiagnosticSettings() map[string]DiagnosticSetting {
	result := map[string]DiagnosticSetting{}
	if c == nil {
		c = DefaultConfig()
	}
	canonical := runtimeConfigValuesToCanonical(c.Values)
	sources := make(map[string]ValueSource, len(c.ValueSources))
	for runtimePath, source := range c.ValueSources {
		canonicalPath := canonicalPathForRuntimePath(runtimePath)
		if canonicalPath != "" {
			sources[canonicalPath] = source
		}
	}
	var visit func(map[string]any, string)
	visit = func(values map[string]any, prefix string) {
		for key, value := range values {
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			if nested, ok := value.(map[string]any); ok {
				visit(nested, path)
				continue
			}
			if isSecretPath(path, value) {
				value = "********"
			} else {
				value = cloneValue(value)
			}
			source, ok := sources[path]
			if !ok {
				source = ValueSource{Layer: "default", Name: "built-in defaults"}
			}
			result[path] = DiagnosticSetting{Value: value, Source: source}
		}
	}
	visit(canonical, "")
	return result
}

func cloneValueSources(sources map[string]ValueSource) map[string]ValueSource {
	if len(sources) == 0 {
		return nil
	}
	cloned := make(map[string]ValueSource, len(sources))
	for key, source := range sources {
		cloned[key] = source
	}
	return cloned
}

func defaultValueSources(values map[string]any) map[string]ValueSource {
	sources := map[string]ValueSource{}
	var visit func(map[string]any, string)
	visit = func(current map[string]any, prefix string) {
		for key, value := range current {
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			if nested, ok := value.(map[string]any); ok {
				visit(nested, path)
				continue
			}
			sources[path] = ValueSource{Layer: "default", Name: "built-in defaults"}
		}
	}
	visit(values, "")
	return sources
}

// ServerConfig contains listener settings and common subsystem settings.
type ServerConfig struct {
	Port          string         `yaml:"port"`
	FQDN          string         `yaml:"fqdn"`
	Address       string         `yaml:"address"`
	Mode          string         `yaml:"mode"`
	UpdateBranch  string         `yaml:"update_branch"`
	APIVersion    string         `yaml:"api_version"`
	BaseURL       string         `yaml:"baseurl"`
	PIDFile       bool           `yaml:"pidfile"`
	Daemonize     bool           `yaml:"daemonize"`
	Metrics       MetricsConfig  `yaml:"metrics"`
	Logging       LoggingConfig  `yaml:"logs"`
	Database      map[string]any `yaml:"database"`
	Cache         map[string]any `yaml:"cache"`
	SSL           map[string]any `yaml:"ssl"`
	Limits        map[string]any `yaml:"limits"`
	Compression   map[string]any `yaml:"compression"`
	TrustedProxy  map[string]any `yaml:"trusted_proxies"`
	CORS          map[string]any `yaml:"cors"`
	CSRF          map[string]any `yaml:"csrf"`
	URLDetection  map[string]any `yaml:"url_detection"`
	Healthz       map[string]any `yaml:"healthz"`
	Tor           map[string]any `yaml:"tor"`
	I2P           map[string]any `yaml:"i2p"`
	Branding      map[string]any `yaml:"branding"`
	SEO           map[string]any `yaml:"seo"`
	Tracking      map[string]any `yaml:"tracking"`
	Privacy       map[string]any `yaml:"privacy"`
	Contact       map[string]any `yaml:"contact"`
	Security      map[string]any `yaml:"security"`
	RateLimit     map[string]any `yaml:"rate_limit"`
	Scheduler     map[string]any `yaml:"scheduler"`
	Backup        map[string]any `yaml:"backup"`
	Notifications map[string]any `yaml:"notifications"`
	I18N          map[string]any `yaml:"i18n"`
	Debug         map[string]any `yaml:"debug"`
}

// MetricsConfig is retained for callers using the original settings shape.
type MetricsConfig struct {
	Enabled       bool   `yaml:"enabled"`
	Endpoint      string `yaml:"endpoint"`
	IncludeSystem bool   `yaml:"include_system"`
	IncludeApp    bool   `yaml:"include_app"`
}

// LoggingConfig retains common log settings used by existing callers.
type LoggingConfig struct {
	AccessFormat string `yaml:"access_format"`
	Level        string `yaml:"level"`
}

// WebUIConfig contains browser theme and announcement settings.
type WebUIConfig struct {
	Theme         string              `yaml:"theme"`
	Logo          string              `yaml:"logo"`
	Favicon       string              `yaml:"favicon"`
	Notifications NotificationsConfig `yaml:"notifications"`
}

// NotificationsConfig contains legacy announcement settings.
type NotificationsConfig struct {
	Enabled       bool     `yaml:"enabled"`
	Announcements []string `yaml:"announcements"`
}

// WebRobotsConfig contains robots.txt path policy.
type WebRobotsConfig struct {
	Allow []string `yaml:"allow"`
	Deny  []string `yaml:"deny"`
}

// WebSecurityConfig contains legacy public-web settings.
type WebSecurityConfig struct {
	Admin string `yaml:"admin"`
	CORS  string `yaml:"cors"`
}

var (
	current    *Config
	mu         sync.RWMutex
	configPath string
)

// DefaultConfig returns a fresh config with the built-in settings required by
// the current server consumers. The complete untyped tree is retained so new
// sections can be consumed without lossy unmarshalling.
func DefaultConfig() *Config {
	values := defaultValues()
	return configFromValues(values, nil)
}

// Get returns the current configuration or the built-in defaults.
func Get() *Config {
	mu.RLock()
	defer mu.RUnlock()
	if current == nil {
		return DefaultConfig()
	}
	return current
}

// GetTheme returns the current UI theme.
func GetTheme() string {
	return Get().WebUI.Theme
}

// GetCORS returns the configured CORS policy.
func GetCORS() string {
	value := Get().WebSecurity.CORS
	value = strings.TrimSpace(value)
	if value == "" {
		origins := stringSliceAt(Get().Values, "server.cors.allowed_origins")
		if len(origins) == 1 && origins[0] == "" {
			return ""
		}
		return "*"
	}
	return value
}

func formatStringSlice(values []string) string {
	if len(values) == 0 {
		return "[]"
	}

	var result strings.Builder
	result.WriteByte('[')
	for index, value := range values {
		if index > 0 {
			result.WriteString(", ")
		}
		result.WriteString(strconv.Quote(value))
	}
	result.WriteByte(']')
	return result.String()
}
