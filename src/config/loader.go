package config

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"log"
	"log/slog"
	"math/big"
	"net"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/apimgr/timezones/src/paths"
	"gopkg.in/yaml.v3"
)

type sourceInfo struct {
	file    string
	line    int
	stack   []sourceValue
	invalid bool
}

type sourceValue struct {
	file  string
	line  int
	value any
}

var environmentReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)
var lastGoodFiles = map[string]parsedFile{}
var refusedDropIns = map[string]bool{}
var refusedDropInsMu sync.RWMutex
var auditMu sync.RWMutex
var auditSecretGenerated func(string, string)
var disclosureMu sync.RWMutex
var firstStartDisclosure func(string)
var legacySecretMu sync.RWMutex
var importLegacySecret func(name string, value any) error
var migrationBackupWriter = func(path string, content []byte) error {
	return writeAtomic(path, content, 0600)
}

// SetAuditSecretGeneratedWriter installs the server audit integration for
// first-start secret creation. The callback receives only the event name and
// config key, never the secret value. A nil callback disables integration.
func SetAuditSecretGeneratedWriter(writer func(event, key string)) {
	auditMu.Lock()
	auditSecretGenerated = writer
	auditMu.Unlock()
}

// SetFirstStartDisclosure installs the console-only disclosure for a newly
// generated operator token. Library and test callers leave it unset.
func SetFirstStartDisclosure(disclosure func(string)) {
	disclosureMu.Lock()
	firstStartDisclosure = disclosure
	disclosureMu.Unlock()
}

// SetLegacySecretImporter installs the database migration hook for legacy
// secrets that the current specification stores in app_secrets.
func SetLegacySecretImporter(importer func(name string, value any) error) {
	legacySecretMu.Lock()
	importLegacySecret = importer
	legacySecretMu.Unlock()
}

// Load loads the complete configuration tree, creating a minimal server.yml
// on first start. Invalid individual values fall back to their defaults;
// unreadable files are ignored with a warning.
func Load(path string) (*Config, error) {
	mu.Lock()
	defer mu.Unlock()
	resolvedPath, resolveErr := paths.ResolveOwnedPath(path, false, false)
	if resolveErr != nil {
		return nil, fmt.Errorf("resolve configuration file: %w", resolveErr)
	}
	path = resolvedPath
	if !strings.HasSuffix(path, ".yml") {
		return nil, fmt.Errorf("configuration path must end in .yml: %s", path)
	}
	if err := migrateYamlToYml(path); err != nil {
		log.Printf("WARN: config migration skipped: %v", err)
		yamlPath := strings.TrimSuffix(path, ".yml") + ".yaml"
		if _, ymlErr := os.Lstat(path); errors.Is(ymlErr, os.ErrNotExist) {
			if _, yamlErr := os.Lstat(yamlPath); yamlErr == nil {
				path = yamlPath
			}
		}
	}
	if err := ensureConfigDirectories(path); err != nil {
		return nil, fmt.Errorf("prepare configuration paths: %w", err)
	}
	if err := migrateDropInDirectory(path); err != nil {
		log.Printf("WARN: configuration directory migration skipped: %v", err)
	}
	firstRun := false
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		firstRun = true
		if err := writeAtomic(path, []byte(defaultServerYAML()), 0600); err != nil {
			return nil, fmt.Errorf("create default server.yml: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("inspect server.yml: %w", err)
	}
	if err := enforcePrivateConfig(path); err != nil {
		return nil, fmt.Errorf("secure configuration files: %w", err)
	}
	if err := migrateConfigLayout(path); err != nil {
		log.Printf("WARN: configuration migration skipped: %v", err)
	}

	cfg, err := loadMerged(path, firstRun)
	if err != nil {
		return nil, err
	}
	configPath = path
	current = cfg
	return cfg, nil
}

// StartupSettings contains only values needed before the full config load.
// ReadStartupSettings never creates files, migrates config, or opens secrets.yml.
type StartupSettings struct {
	Port      string
	Address   string
	Daemonize bool
	PIDFile   bool
}

// ReadStartupSettings peeks only the listener and process-lifecycle keys from
// server.yml and the same validated, sorted drop-ins used by Load.
func ReadStartupSettings(path string) StartupSettings {
	defaults := map[string]any{"server": map[string]any{
		"port": "", "address": "[::]", "daemonize": false, "pidfile": true,
	}}
	values := cloneMap(defaults)
	origins := map[string]sourceInfo{}
	read := func(file string) {
		parsed, err := readConfigFile(file)
		if err != nil {
			return
		}
		root, _ := parsed.values["server"].(map[string]any)
		filtered := map[string]any{}
		serverValues := map[string]any{}
		for _, key := range []string{"port", "address", "daemonize", "pid", "pidfile"} {
			if value, ok := root[key]; ok {
				serverValues[key] = value
			}
		}
		if len(serverValues) == 0 {
			return
		}
		if _, hasPID := serverValues["pid"]; hasPID {
			delete(serverValues, "pidfile")
		}
		filtered["server"] = serverValues
		filtered = substituteEnvironment(filtered)
		values = mergeValues(values, filtered, defaults, "", origins, parsed.lines, file)
	}
	read(path)
	if dropIns, err := configDropIns(activeDropInDir(filepath.Dir(path))); err == nil {
		for _, dropIn := range dropIns {
			read(dropIn)
		}
	}
	settings := StartupSettings{Address: "[::]", PIDFile: true}
	serverValues, _ := values["server"].(map[string]any)
	if value, ok := serverValues["port"].(string); ok {
		settings.Port = strings.TrimSpace(value)
	}
	if settings.Port != "" && !validPortSetting(settings.Port) {
		settings.Port = ""
	}
	if value, ok := serverValues["address"].(string); ok && strings.TrimSpace(value) != "" {
		settings.Address = strings.TrimSpace(value)
	}
	if !validListenAddress(settings.Address) {
		settings.Address = "[::]"
	}
	settings.Daemonize, _ = serverValues["daemonize"].(bool)
	if value, ok := serverValues["pidfile"].(bool); ok {
		settings.PIDFile = value
	}
	return settings
}

// Reload re-reads the files previously loaded by Load.
func Reload() (*Config, error) {
	mu.Lock()
	defer mu.Unlock()
	if configPath == "" {
		return nil, errors.New("no configuration path has been loaded")
	}
	if err := enforcePrivateConfig(configPath); err != nil {
		return nil, fmt.Errorf("secure configuration files: %w", err)
	}
	cfg, err := loadMerged(configPath, false)
	if err != nil {
		return nil, err
	}
	cfg = preserveRestartRequired(current, cfg)
	current = cfg
	return cfg, nil
}

func preserveRestartRequired(previous, next *Config) *Config {
	if previous == nil || next == nil {
		return next
	}
	for _, path := range []string{"server.port", "server.address", "server.daemonize", "server.pidfile"} {
		preserveConfigPath(previous, next, path)
	}
	for _, prefix := range []string{"server.ssl", "server.database", "server.tor"} {
		oldValue, oldExists := valueAt(previous.Values, prefix)
		newValue, newExists := valueAt(next.Values, prefix)
		if oldExists && newExists && !reflect.DeepEqual(oldValue, newValue) {
			setValue(next.Values, prefix, cloneValue(oldValue))
			preserveValueSources(previous, next, prefix)
			log.Printf("WARN: configuration change to %s requires a restart; keeping the active value", prefix)
		}
	}
	for _, path := range []string{"server.port", "server.address", "server.daemonize", "server.pidfile"} {
		oldValue, oldExists := valueAt(previous.Values, path)
		newValue, newExists := valueAt(next.Values, path)
		if oldExists && newExists && !reflect.DeepEqual(oldValue, newValue) {
			log.Printf("WARN: configuration change to %s requires a restart; keeping the active value", path)
		}
	}
	updated := configFromValues(next.Values, next.Sources)
	updated.ValueSources = cloneValueSources(next.ValueSources)
	return updated
}

func preserveConfigPath(previous, next *Config, path string) {
	oldValue, oldExists := valueAt(previous.Values, path)
	newValue, newExists := valueAt(next.Values, path)
	if oldExists && newExists && !reflect.DeepEqual(oldValue, newValue) {
		setValue(next.Values, path, cloneValue(oldValue))
		preserveValueSources(previous, next, path)
	}
}

func preserveValueSources(previous, next *Config, path string) {
	if next.ValueSources == nil {
		next.ValueSources = map[string]ValueSource{}
	}
	for key, source := range previous.ValueSources {
		if key == path || strings.HasPrefix(key, path+".") {
			next.ValueSources[key] = source
		}
	}
}

// Save writes generated listener settings without replacing the base file's
// other operator-managed settings.
func Save() error {
	mu.Lock()
	defer mu.Unlock()
	if current == nil || configPath == "" {
		return errors.New("no configuration loaded")
	}
	key := "server.port"
	target, err := configValueSource(configPath, key)
	if err != nil {
		return err
	}
	if err := writeConfigValue(target, key, current.Server.Port); err != nil {
		return fmt.Errorf("write %s to %s: %w", key, target, err)
	}
	return nil
}

func configValueSource(basePath, dotted string) (string, error) {
	target := basePath
	files, err := configDropIns(activeDropInDir(filepath.Dir(basePath)))
	if err != nil {
		return "", fmt.Errorf("list configuration drop-ins: %w", err)
	}
	for _, file := range files {
		parsed, readErr := readConfigFile(file)
		if readErr != nil {
			if errors.Is(readErr, os.ErrNotExist) {
				continue
			}
			return "", fmt.Errorf("read configuration source %s: %w", file, readErr)
		}
		value, ok := valueAt(parsed.values, dotted)
		if ok && value != nil && value != "" {
			target = file
		}
	}
	return target, nil
}

func writeConfigValue(path, dotted string, value any) error {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 && filepath.Base(filepath.Dir(path)) == "server.d" {
		return fmt.Errorf("configuration source is a read-only symlink: %s", path)
	}
	var document yaml.Node
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(data) == 0 {
		document = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	} else if err := yaml.Unmarshal(data, &document); err != nil {
		return err
	}
	root := document.Content[0]
	parts := strings.Split(dotted, ".")
	for i, part := range parts {
		if root.Kind != yaml.MappingNode {
			return fmt.Errorf("%s is not a mapping", strings.Join(parts[:i], "."))
		}
		var child *yaml.Node
		for j := 0; j+1 < len(root.Content); j += 2 {
			if root.Content[j].Value == part {
				child = root.Content[j+1]
				break
			}
		}
		if child == nil {
			key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: part}
			child = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			if i == len(parts)-1 {
				child, err = valueYAMLNode(value)
				if err != nil {
					return err
				}
			}
			root.Content = append(root.Content, key, child)
			if i != len(parts)-1 {
				root = child
			}
		} else if i == len(parts)-1 {
			node, nodeErr := valueYAMLNode(value)
			if nodeErr != nil {
				return nodeErr
			}
			node.HeadComment = child.HeadComment
			node.LineComment = child.LineComment
			node.FootComment = child.FootComment
			*child = *node
		} else {
			root = child
		}
	}
	encoded, err := yaml.Marshal(&document)
	if err != nil {
		return err
	}
	return writeAtomic(path, encoded, 0600)
}

func valueYAMLNode(value any) (*yaml.Node, error) {
	var node yaml.Node
	if err := node.Encode(value); err != nil {
		return nil, err
	}
	return &node, nil
}

// Watch reloads configuration after a file change. It watches server.yml,
// secrets.yml, server.d/, and assets/ using bounded polling and stops on context
// cancellation. The callback is invoked only after a successful reload.
func Watch(ctx context.Context, interval time.Duration, callback func(*Config)) error {
	if interval <= 0 {
		interval = time.Second
	}
	mu.RLock()
	path := configPath
	mu.RUnlock()
	if path == "" {
		return errors.New("no configuration path has been loaded")
	}
	previous := configFingerprint(path)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			fingerprint := configFingerprint(path)
			if fingerprint == previous {
				continue
			}
			previous = fingerprint
			cfg, err := Reload()
			if err != nil {
				log.Printf("WARN: config reload failed; keeping last good configuration: %v", err)
				continue
			}
			if callback != nil {
				callback(cfg)
			}
		}
	}
}

func loadMerged(path string, firstRun bool) (*Config, error) {
	values := defaultValues()
	origins := defaultSourceInfo(values)
	sources := []string{}
	secretPath := filepath.Join(filepath.Dir(path), "secrets.yml")
	migrationSecretValues := map[string]any{}
	if parsedSecrets, secretErr := readConfigFile(secretPath); secretErr == nil {
		migrationSecretValues = canonicalConfigValuesToRuntime(parsedSecrets.values)
		migrationSecretValues = migrateLegacyValues(migrationSecretValues)
		filterSecretConfig(migrationSecretValues, "", parsedSecrets.lines, secretPath)
	}
	degradedReasons := []string{}
	addDegradedReason := func(reason string) {
		for _, existing := range degradedReasons {
			if existing == reason {
				return
			}
		}
		degradedReasons = append(degradedReasons, reason)
	}
	base, err := readConfigFile(path)
	if err != nil {
		log.Printf("WARN: ignoring unreadable config file %s: %v", path, err)
		if !errors.Is(err, os.ErrNotExist) {
			if previous, ok := lastGoodFiles[path]; ok {
				base = previous
				err = nil
			}
		} else {
			base = parsedFile{values: map[string]any{}, lines: map[string]int{}}
			err = nil
		}
	} else {
		lastGoodFiles[path] = base
	}
	dropIns, dropInErr := configDropIns(activeDropInDir(filepath.Dir(path)))
	if dropInErr != nil {
		log.Printf("WARN: cannot list server.d: %v", dropInErr)
	}
	dnsState := dnsProviderLayerState{}
	if err == nil {
		dnsState.observe(base.values)
	}
	for _, dropIn := range dropIns {
		parsed, parseErr := readConfigFile(dropIn)
		if parseErr != nil {
			parsed = lastGoodFiles[dropIn]
		}
		if parsed.values != nil {
			dnsState.observe(parsed.values)
		}
	}
	dnsMigrationValues := map[string]any{}
	dnsMigrationOrigins := map[string]sourceInfo{}
	if err == nil {
		dnsMigrationValues = mergeValues(dnsMigrationValues, canonicalConfigValuesToRuntime(base.values), defaultValues(), "", dnsMigrationOrigins, nil, path)
	}
	for _, dropIn := range dropIns {
		if layer, layerErr := readConfigFile(dropIn); layerErr == nil {
			dnsMigrationValues = mergeValues(dnsMigrationValues, canonicalConfigValuesToRuntime(layer.values), defaultValues(), "", dnsMigrationOrigins, nil, dropIn)
		}
	}
	if layer, layerErr := readConfigFile(secretPath); layerErr == nil {
		dnsMigrationValues = mergeValues(dnsMigrationValues, canonicalConfigValuesToRuntime(layer.values), defaultValues(), "", dnsMigrationOrigins, nil, secretPath)
	}
	applyMigrationEncryptionKey(dnsMigrationValues, migrationSecretValues)
	if _, hasCanonicalProvider := valueAt(dnsMigrationValues, "server.ssl.letsencrypt.dns_provider"); !hasCanonicalProvider {
		for _, legacyPath := range []string{"server.ssl.letsencrypt.provider", "server.ssl.dns01.provider"} {
			if provider, exists := valueAt(dnsMigrationValues, legacyPath); exists {
				setValue(dnsMigrationValues, "server.ssl.letsencrypt.dns_provider", cloneValue(provider))
				break
			}
		}
	}
	dnsMigrationError := legacyDNSCredentialMigrationError(dnsMigrationValues)
	dnsMigrationBlocked := dnsMigrationError != nil
	if dnsMigrationBlocked {
		addDegradedReason("config_migration_failed")
		log.Printf("ERROR: cannot migrate legacy DNS credentials; key server.ssl.letsencrypt.credentials_encrypted; health degraded: %v", dnsMigrationError)
	}
	if dnsState.conflicts() {
		addDegradedReason("config_conflict")
		log.Printf("ERROR: conflicting legacy DNS provider aliases server.ssl.dns01.provider and server.ssl.letsencrypt.provider; health degraded")
	}
	if err == nil {
		base.values = canonicalConfigValuesToRuntime(base.values)
		base.lines = canonicalConfigLinesToRuntime(base.lines)
		_, sourceHasEncryptionKey := valueAt(base.values, "server.security.encryption_key")
		applyMigrationEncryptionKey(base.values, migrationSecretValues)
		if dnsState.hasCanonical {
			removeLegacyDNSProviderAliases(base.values)
		}
		warningValues := base.values
		if dnsState.conflicts() {
			warningValues = cloneMap(base.values)
			removeLegacyDNSProviderAliases(warningValues)
		}
		warnUnknownConfigKeys(warningValues, path, base.lines)
		base.values = migrateLegacyValuesForDNSStateAndCredentials(base.values, dnsState, dnsMigrationBlocked)
		if !sourceHasEncryptionKey {
			deleteValue(base.values, "server.security.encryption_key")
		}
		if dnsState.conflicts() && hasLegacyDNSCredentials(base.values) {
			addDegradedReason("config_migration_failed")
			log.Printf("ERROR: cannot migrate legacy DNS credentials in %s; key server.ssl.letsencrypt.credentials_encrypted; health degraded: provider aliases conflict", path)
		}
		values = mergeValues(values, base.values, defaultValues(), "", origins, base.lines, path)
		sources = append(sources, path)
	}
	for _, dropIn := range dropIns {
		parsed, parseErr := readConfigFile(dropIn)
		if parseErr != nil {
			log.Printf("WARN: ignoring unreadable config file %s: %v", dropIn, parseErr)
			parsed = lastGoodFiles[dropIn]
			if parsed.values == nil {
				continue
			}
		} else {
			lastGoodFiles[dropIn] = parsed
		}
		parsed.values = canonicalConfigValuesToRuntime(parsed.values)
		parsed.lines = canonicalConfigLinesToRuntime(parsed.lines)
		_, sourceHasEncryptionKey := valueAt(parsed.values, "server.security.encryption_key")
		applyMigrationEncryptionKey(parsed.values, migrationSecretValues)
		if dnsState.hasCanonical {
			removeLegacyDNSProviderAliases(parsed.values)
		}
		warningValues := parsed.values
		if dnsState.conflicts() {
			warningValues = cloneMap(parsed.values)
			removeLegacyDNSProviderAliases(warningValues)
		}
		warnUnknownConfigKeys(warningValues, dropIn, parsed.lines)
		parsed.values = migrateLegacyValuesForDNSStateAndCredentials(parsed.values, dnsState, dnsMigrationBlocked)
		if !sourceHasEncryptionKey {
			deleteValue(parsed.values, "server.security.encryption_key")
		}
		if dnsState.conflicts() && hasLegacyDNSCredentials(parsed.values) {
			addDegradedReason("config_migration_failed")
			log.Printf("ERROR: cannot migrate legacy DNS credentials in %s; key server.ssl.letsencrypt.credentials_encrypted; health degraded: provider aliases conflict", dropIn)
		}
		slog.Info("loaded configuration drop-in", "file", dropIn)
		values = mergeValues(values, parsed.values, defaultValues(), "", origins, parsed.lines, dropIn)
		sources = append(sources, dropIn)
	}
	if parsed, parseErr := readConfigFile(secretPath); parseErr == nil {
		lastGoodFiles[secretPath] = parsed
		secretValues := canonicalConfigValuesToRuntime(cloneMap(parsed.values))
		parsed.lines = canonicalConfigLinesToRuntime(parsed.lines)
		warnUnknownConfigKeys(secretValues, secretPath, parsed.lines)
		secretValues = migrateLegacyValues(secretValues)
		filterSecretConfig(secretValues, "", parsed.lines, secretPath)
		values = mergeValues(values, secretValues, defaultValues(), "", origins, parsed.lines, secretPath)
		sources = append(sources, secretPath)
	} else if !errors.Is(parseErr, os.ErrNotExist) {
		addDegradedReason("secrets_unreadable")
		log.Printf("WARN: ignoring unreadable secrets.yml: %v", parseErr)
		if previous, ok := lastGoodFiles[secretPath]; ok {
			secretValues := canonicalConfigValuesToRuntime(cloneMap(previous.values))
			previous.lines = canonicalConfigLinesToRuntime(previous.lines)
			warnUnknownConfigKeys(secretValues, secretPath, previous.lines)
			secretValues = migrateLegacyValues(secretValues)
			filterSecretConfig(secretValues, "", previous.lines, secretPath)
			values = mergeValues(values, secretValues, defaultValues(), "", origins, previous.lines, secretPath)
			sources = append(sources, secretPath)
		}
	}
	values = substituteEnvironmentWithOrigins(values, origins)
	values = applyEnvironmentOverrides(values, path, firstRun, origins)
	encryptionVersion, validEncryptionVersion := integerValue(mustValueAt(values, "server.security.encryption_key_version"))
	if nestedString(values, "server.security.encryption_key") != "" && (!validEncryptionVersion || encryptionVersion < 1) {
		setValue(values, "server.security.encryption_key_version", 1)
	}
	if token := nestedString(values, "server.token"); token != "" && !validServerToken(token) {
		addDegradedReason("server_token_invalid")
		log.Printf("ERROR: invalid server token in configuration; authentication fails closed; health degraded")
	}
	values = validateValuesLayered(values, defaultValues(), origins, filepath.Dir(path))
	beforeGenerated := cloneMap(values)
	values = generateSecrets(secretPath, values)
	markChangedSources(beforeGenerated, values, origins, "file", secretPath)
	values = secureDNSCredentials(secretPath, values, origins)
	values = secureBackupEncryptionPassword(secretPath, values)
	values = validateDNSCredentials(values, origins)
	if _, err := os.Stat(secretPath); err == nil {
		found := false
		for _, source := range sources {
			if source == secretPath {
				found = true
				break
			}
		}
		if !found {
			sources = append(sources, secretPath)
		}
	}
	cfg := configFromValues(values, sources, origins)
	sort.Strings(degradedReasons)
	cfg.DegradedReasons = degradedReasons
	return cfg, nil
}

func validServerToken(token string) bool {
	if !strings.HasPrefix(token, "adm_") || len(token) != len("adm_")+32 {
		return false
	}
	for _, char := range token[len("adm_"):] {
		if !(char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' || char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}

func defaultSourceInfo(values map[string]any) map[string]sourceInfo {
	origins := map[string]sourceInfo{}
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
			origins[path] = sourceInfo{file: "defaults", stack: []sourceValue{{file: "defaults", value: cloneValue(value)}}}
		}
	}
	visit(values, "")
	return origins
}

func setValueSource(origins map[string]sourceInfo, path, source string, value any, line int) {
	previous := origins[path]
	stack := append([]sourceValue(nil), previous.stack...)
	stack = append(stack, sourceValue{file: source, line: line, value: cloneValue(value)})
	origins[path] = sourceInfo{file: source, line: line, stack: stack}
}

func markChangedSources(before, after map[string]any, origins map[string]sourceInfo, layer, name string) {
	var visit func(map[string]any, map[string]any, string)
	visit = func(oldValues, newValues map[string]any, prefix string) {
		for key, newValue := range newValues {
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			oldValue, existed := oldValues[key]
			newMap, newIsMap := newValue.(map[string]any)
			oldMap, oldIsMap := oldValue.(map[string]any)
			if newIsMap && oldIsMap {
				visit(oldMap, newMap, path)
				continue
			}
			if existed && reflect.DeepEqual(oldValue, newValue) {
				continue
			}
			setValueSource(origins, path, layer+":"+name, newValue, 0)
		}
	}
	visit(before, after, "")
}

func secureBackupEncryptionPassword(secretPath string, values map[string]any) map[string]any {
	raw, exists := valueAt(values, "server.backup.encryption_password")
	if !exists {
		return values
	}
	password := valueString(raw)
	if password == "" {
		return values
	}
	key, err := decodeEncryptionKey(nestedString(values, "server.security.encryption_key"))
	if err != nil {
		log.Printf("WARN: cannot protect server.backup.encryption_password: encryption key is invalid")
		return values
	}
	if strings.HasPrefix(password, "enc:v1:") {
		plaintext, decryptErr := decryptCredential(key, strings.TrimPrefix(password, "enc:v1:"))
		if decryptErr != nil {
			log.Printf("ERROR: backup.password_unreadable")
			return values
		}
		setValue(values, "server.backup.encryption_password", plaintext)
		return values
	}
	ciphertext, err := encryptCredential(key, password)
	if err != nil {
		log.Printf("WARN: cannot protect server.backup.encryption_password")
		return values
	}
	parsed, err := readConfigFile(secretPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("WARN: cannot persist server.backup.encryption_password")
		return values
	}
	secrets := map[string]any{}
	if err == nil {
		secrets = cloneMap(parsed.values)
		filterSecretConfig(secrets, "", parsed.lines, secretPath)
	}
	setValue(secrets, "server.backup.encryption_password", "enc:v1:"+ciphertext)
	if err := writeYAMLAtomic(secretPath, runtimeConfigValuesToCanonical(secrets), ""); err != nil {
		log.Printf("WARN: cannot persist server.backup.encryption_password")
		return values
	}
	return values
}

func warnUnknownConfigKeys(values map[string]any, source string, lines map[string]int) {
	schema := defaultValues()
	setValue(schema, "server.branding.content", map[string]any{})
	setValue(schema, "web.security", map[string]any{
		"report_url": "", "keyservers": []any{}, "expires": "", "policy": "",
	})
	schema["cli"] = map[string]any{"binary_download": map[string]any{"dir": "", "require_auth": false}}
	if torSchema, ok := valueAt(schema, "server.tor"); ok {
		schema["tor"] = cloneValue(torSchema)
	}
	allowProjectSections := filepath.Base(source) == "app.yml" || filepath.Base(source) == "app.yaml"
	unknown := []string{}
	var visit func(map[string]any, map[string]any, string)
	visit = func(actual, expected map[string]any, prefix string) {
		for key, value := range actual {
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			expectedValue, known := expected[key]
			if !known {
				if legacyDNSProviderConflict(values) && (path == "server.ssl.dns01.provider" || path == "server.ssl.letsencrypt.provider") {
					continue
				}
				if prefix == "" && allowProjectSections {
					continue
				}
				if isLegacyUnknownKey(path) {
					origin := sourceInfo{file: source, line: lines[path]}
					log.Printf("WARN: unknown legacy configuration key in %s line %d key %s; preserving it", origin.file, origin.line, path)
					continue
				}
				unknown = append(unknown, path)
				continue
			}
			actualMap, actualIsMap := value.(map[string]any)
			expectedMap, expectedIsMap := expectedValue.(map[string]any)
			if !actualIsMap || !expectedIsMap {
				continue
			}
			if path == "server.seo.meta_tags" {
				continue
			}
			if path == "server.branding.content" {
				for name, rawEntry := range actualMap {
					entryPath := path + "." + name
					entry, ok := rawEntry.(map[string]any)
					if !ok || (name != "header" && name != "about" && name != "privacy" && name != "terms" && name != "footer") {
						unknown = append(unknown, entryPath)
						continue
					}
					for entryKey := range entry {
						if entryKey != "format" && entryKey != "body" {
							unknown = append(unknown, entryPath+"."+entryKey)
							continue
						}
					}
				}
				continue
			}
			if len(expectedMap) == 0 {
				continue
			}
			visit(actualMap, expectedMap, path)
		}
	}
	visit(values, schema, "")
	if len(unknown) > 0 {
		sort.Strings(unknown)
		for _, path := range unknown {
			log.Printf("WARN: unknown configuration key in %s line %d key %s; ignoring it", source, lines[path], path)
		}
	}
}

func isLegacyUnknownKey(path string) bool {
	for _, prefix := range []string{
		"server.logging.", "server.schedule.", "server.web.", "server.security_headers.",
		"server.security.hsts.", "server.security.nel.", "server.security.headers.clear_site_data.",
		"server.security.csrf.", "web.csrf.", "database.",
	} {
		if path == strings.TrimSuffix(prefix, ".") || strings.HasPrefix(path, prefix) {
			return true
		}
	}
	for _, exact := range []string{
		"server.seo.default_title", "server.seo.default_description", "server.seo.opengraph.image",
		"server.seo.opengraph.description", "server.seo.twitter.site", "server.seo.enabled",
		"server.seo.sitemap.enabled", "server.seo.feed.enabled", "server.branding.logo_url",
		"server.branding.favicon_url", "server.branding.primary_color", "server.branding.footer_text",
		"server.branding.theme_color", "server.branding.source_code_url", "web.favicon_url",
		"web.ui.favicon", "web.ui.logo", "web.footer.custom_html",
	} {
		if path == exact {
			return true
		}
	}
	return false
}

func filterSecretConfig(values map[string]any, prefix string, lines map[string]int, source string) {
	for key, value := range values {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if isSecretPath(path, value) {
			continue
		}
		if nested, ok := value.(map[string]any); ok {
			filterSecretConfig(nested, path, lines, source)
			if len(nested) == 0 {
				delete(values, key)
			}
			continue
		}
		log.Printf("WARN: non-secret configuration key in %s line %d key %s; ignoring", source, lines[path], path)
		delete(values, key)
	}
}

func validateCacheTLSFiles(configDir string, values, defaults map[string]any, origins map[string]sourceInfo) map[string]any {
	result := cloneMap(values)
	sslDir := filepath.Join(configDir, "ssl")
	for _, key := range []string{"tls_ca", "tls_cert", "tls_key"} {
		configKey := "server.cache." + key
		name := nestedString(result, configKey)
		if name == "" {
			continue
		}
		candidate := name
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(sslDir, candidate)
		}
		candidate, _ = filepath.Abs(candidate)
		root, _ := filepath.Abs(sslDir)
		relative, err := filepath.Rel(root, candidate)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			resetInvalid(result, defaults, origins, configKey)
			continue
		}
		if err := os.MkdirAll(sslDir, 0700); err != nil {
			resetInvalid(result, defaults, origins, configKey)
			continue
		}
		if err := os.Chmod(sslDir, 0700); err != nil {
			resetInvalid(result, defaults, origins, configKey)
			continue
		}
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			resetInvalid(result, defaults, origins, configKey)
			continue
		}
		resolved, _ = filepath.Abs(resolved)
		relative, err = filepath.Rel(root, resolved)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			resetInvalid(result, defaults, origins, configKey)
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() || os.Chmod(resolved, 0600) != nil {
			resetInvalid(result, defaults, origins, configKey)
			continue
		}
		setValue(result, configKey, resolved)
	}
	return result
}

func applyEnvironmentOverrides(values map[string]any, configPath string, firstRun bool, origins map[string]sourceInfo) map[string]any {
	result := cloneMap(values)
	before := cloneMap(values)
	if mode, ok := os.LookupEnv("MODE"); ok && mode != "" {
		setValue(result, "server.mode", mode)
	}
	if firstRun {
		for _, pair := range [][2]string{
			{"SMTP_HOST", "server.notifications.email.smtp.host"},
			{"SMTP_USERNAME", "server.notifications.email.smtp.username"},
			{"SMTP_PASSWORD", "server.notifications.email.smtp.password"},
			{"SMTP_FROM_NAME", "server.notifications.email.from.name"},
			{"SMTP_FROM_EMAIL", "server.notifications.email.from.email"},
			{"SMTP_TLS", "server.notifications.email.smtp.tls"},
		} {
			if value, ok := os.LookupEnv(pair[0]); ok && value != "" {
				setValue(result, pair[1], value)
				persistConnectionSeed(configPath, pair[1], value)
			}
		}
		if value, ok := os.LookupEnv("SMTP_PORT"); ok {
			if port, err := strconv.Atoi(value); err == nil {
				setValue(result, "server.notifications.email.smtp.port", port)
				persistConnectionSeed(configPath, "server.notifications.email.smtp.port", strconv.Itoa(port))
			}
		}
		if value, ok := os.LookupEnv("I2P_ENABLED"); ok && strings.TrimSpace(value) != "" {
			if enabled, err := ParseBool(value, false); err == nil {
				setValue(result, "server.i2p.enabled", enabled)
				persistConnectionSeed(configPath, "server.i2p.enabled", strconv.FormatBool(enabled))
			}
		}
		for _, item := range []struct{ name, path string }{{"APPLICATION_NAME", "server.branding.title"}, {"APPLICATION_TAGLINE", "server.branding.tagline"}} {
			if value, ok := os.LookupEnv(item.name); ok && strings.TrimSpace(value) != "" {
				setValue(result, item.path, strings.TrimSpace(value))
				persistConnectionSeed(configPath, item.path, strings.TrimSpace(value))
			}
		}
	}
	for _, item := range []struct{ name, path string }{{"DATABASE_URL", "server.database.url"}, {"CACHE_URL", "server.cache.url"}} {
		value, exists := os.LookupEnv(item.name)
		if !firstRun || !exists || value == "" {
			continue
		}
		stored := valueString(mustValueAt(result, item.path))
		if stored != "" {
			if stored != value {
				log.Printf("WARN: %s differs from the saved connection; ignoring the environment value", item.name)
			}
			continue
		}
		setValue(result, item.path, value)
		persistConnectionSeed(configPath, item.path, value)
		parsed, _ := url.Parse(value)
		if item.path == "server.database.url" {
			driver := databaseDriverForURL(parsed.Scheme)
			if driver == "" {
				if configured, ok := os.LookupEnv("DATABASE_DRIVER"); ok {
					driver = configured
				}
			}
			if driver != "" {
				setValue(result, "server.database.driver", driver)
				persistConnectionSeed(configPath, "server.database.driver", driver)
			}
		} else if item.path == "server.cache.url" {
			switch parsed.Scheme {
			case "redis", "rediss":
				setValue(result, "server.cache.type", "redis")
				persistConnectionSeed(configPath, "server.cache.type", "redis")
			case "valkey", "valkeys":
				setValue(result, "server.cache.type", "valkey")
				persistConnectionSeed(configPath, "server.cache.type", "valkey")
			}
		}
	}
	applyDatabaseEnvironment(result, configPath, firstRun)
	applyCacheEnvironment(result, configPath, firstRun)
	markChangedSources(before, result, origins, "file", configPath)
	if mode, ok := os.LookupEnv("MODE"); ok && mode != "" {
		setValueSource(origins, "server.mode", "env:MODE", mode, 0)
	}
	return result
}

func applyCacheEnvironment(values map[string]any, configPath string, firstRun bool) {
	names := []string{"CACHE_TYPE", "CACHE_HOST", "CACHE_PORT", "CACHE_DB", "CACHE_USER", "CACHE_PASSWORD"}
	provided := map[string]string{}
	for _, name := range names {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			provided[name] = value
		}
	}
	if len(provided) == 0 {
		return
	}
	if !firstRun {
		differing := map[string]string{}
		for name, value := range provided {
			if cacheEnvironmentValueDiffers(values, name, value) {
				differing[name] = value
			}
		}
		if len(differing) > 0 {
			log.Printf("WARN: init-only cache environment variables differ from the saved connection and are ignored: %s", joinSortedKeys(differing))
		}
		return
	}
	if os.Getenv("CACHE_URL") != "" {
		log.Printf("WARN: cache environment variables are ignored when CACHE_URL is set: %s", joinSortedKeys(provided))
		return
	}
	if nestedString(values, "server.cache.url") != "" {
		log.Printf("WARN: separate cache environment variables are ignored because server.cache.url is set: %s", joinSortedKeys(provided))
		return
	}
	typeName := strings.ToLower(provided["CACHE_TYPE"])
	if typeName == "" && provided["CACHE_HOST"] != "" {
		typeName = "valkey"
	}
	if typeName != "" {
		setValue(values, "server.cache.type", typeName)
		persistConnectionSeed(configPath, "server.cache.type", typeName)
	}
	if host := provided["CACHE_HOST"]; host != "" {
		if strings.HasPrefix(strings.ToLower(host), "unix://") {
			setValue(values, "server.cache.url", host)
			persistConnectionSeed(configPath, "server.cache.url", host)
		} else {
			setValue(values, "server.cache.host", host)
			persistConnectionSeed(configPath, "server.cache.host", host)
		}
	}
	for _, item := range []struct {
		name string
		path string
		min  int
	}{
		{name: "CACHE_PORT", path: "server.cache.port", min: 1},
		{name: "CACHE_DB", path: "server.cache.db", min: 0},
	} {
		text := provided[item.name]
		if text == "" {
			continue
		}
		parsed, err := strconv.Atoi(text)
		if err != nil || parsed < item.min || item.name == "CACHE_PORT" && parsed > 65535 {
			log.Printf("WARN: invalid %s value; ignoring the environment setting", item.name)
			continue
		}
		setValue(values, item.path, parsed)
		persistConnectionSeed(configPath, item.path, text)
	}
	for _, item := range []struct{ name, path string }{{"CACHE_USER", "server.cache.username"}, {"CACHE_PASSWORD", "server.cache.password"}} {
		if value := provided[item.name]; value != "" {
			setValue(values, item.path, value)
			persistConnectionSeed(configPath, item.path, value)
		}
	}
}

func cacheEnvironmentValueDiffers(values map[string]any, name, value string) bool {
	switch name {
	case "CACHE_TYPE":
		return !strings.EqualFold(nestedString(values, "server.cache.type"), value)
	case "CACHE_HOST":
		if strings.HasPrefix(strings.ToLower(value), "unix://") {
			return nestedString(values, "server.cache.url") != value
		}
		return nestedString(values, "server.cache.host") != value
	case "CACHE_PORT", "CACHE_DB":
		stored, err := strconv.Atoi(value)
		path := "server.cache.port"
		if name == "CACHE_DB" {
			path = "server.cache.db"
		}
		current, ok := mustValueAt(values, path).(int)
		return err != nil || !ok || current != stored
	case "CACHE_USER":
		return nestedString(values, "server.cache.username") != value
	case "CACHE_PASSWORD":
		return nestedString(values, "server.cache.password") != value
	default:
		return true
	}
}

func applyDatabaseEnvironment(values map[string]any, configPath string, firstRun bool) {
	names := []string{"DB_TYPE", "DB_HOST", "DB_TOKEN", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DATABASE_DRIVER"}
	provided := map[string]string{}
	legacy := map[string]string{}
	for _, name := range names {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			if name == "DB_PORT" || name == "DB_NAME" || name == "DB_USER" || name == "DB_PASSWORD" {
				legacy[name] = value
				continue
			}
			provided[name] = value
		}
	}
	if len(provided) == 0 && len(legacy) == 0 {
		return
	}
	if os.Getenv("DATABASE_URL") != "" {
		ignored := make(map[string]string, len(provided)+len(legacy))
		for name, value := range provided {
			ignored[name] = value
		}
		for name, value := range legacy {
			ignored[name] = value
		}
		if len(ignored) > 0 {
			log.Printf("WARN: database environment variables are ignored when DATABASE_URL is set: %s", joinSortedKeys(ignored))
		}
		return
	}
	if len(legacy) > 0 {
		log.Printf("WARN: database environment variables are unsupported and ignored: %s", joinSortedKeys(legacy))
	}
	if !firstRun {
		differing := map[string]string{}
		for name, value := range provided {
			if databaseEnvironmentValueDiffers(values, name, value) {
				differing[name] = value
			}
		}
		if len(differing) > 0 {
			log.Printf("WARN: init-only database environment variables differ from the saved connection and are ignored: %s", joinSortedKeys(differing))
		}
		return
	}
	if len(provided) == 0 {
		return
	}
	if valueString(mustValueAt(values, "server.database.url")) != "" {
		log.Printf("WARN: separate database environment variables are ignored because server.database.url is set: %s", joinSortedKeys(provided))
		return
	}
	driver := strings.ToLower(provided["DB_TYPE"])
	legacyDriver := strings.ToLower(provided["DATABASE_DRIVER"])
	if driver == "" {
		driver = legacyDriver
	} else if legacyDriver != "" && !sameDatabaseDriver(driver, legacyDriver) {
		log.Printf("WARN: DB_TYPE and DATABASE_DRIVER differ; using DB_TYPE")
	}
	host := provided["DB_HOST"]
	if driver == "" && host != "" && (filepath.IsAbs(host) || strings.HasPrefix(strings.ToLower(host), "file:")) {
		driver = "sqlite"
	}
	if driver == "" {
		message := "DB_TYPE is required for DB_HOST unless DB_HOST is a SQLite file path"
		log.Printf("ERROR: %s", message)
		setValue(values, "server.database.init_error", message)
		return
	}
	switch driver {
	case "sqlite", "sqlite2", "sqlite3":
		setValue(values, "server.database.driver", "sqlite")
		persistConnectionSeed(configPath, "server.database.driver", "sqlite")
		if host != "" {
			connection := host
			if filepath.IsAbs(host) {
				connection = (&url.URL{Scheme: "file", Path: host}).String()
			}
			if !strings.HasPrefix(strings.ToLower(connection), "file:") {
				log.Printf("WARN: DB_HOST must be a file URL or absolute path for SQLite; ignoring DB_HOST")
			} else {
				setValue(values, "server.database.url", connection)
				persistConnectionSeed(configPath, "server.database.url", connection)
			}
		}
		warnIgnoredDatabaseFields(provided, "DB_TOKEN")
	case "libsql", "turso":
		setValue(values, "server.database.driver", "libsql")
		persistConnectionSeed(configPath, "server.database.driver", "libsql")
		if host != "" {
			connection := host
			if !strings.Contains(connection, "://") {
				connection = "libsql://" + connection
			}
			setValue(values, "server.database.url", connection)
			persistConnectionSeed(configPath, "server.database.url", connection)
		}
		if token := provided["DB_TOKEN"]; token != "" {
			setValue(values, "server.database.token", token)
			persistConnectionSeed(configPath, "server.database.token", token)
		}
		warnIgnoredDatabaseFields(provided, "DB_PORT", "DB_NAME", "DB_USER")
	default:
		message := fmt.Sprintf("unsupported DB_TYPE %q; supported values are sqlite and libsql", driver)
		log.Printf("ERROR: %s", message)
		setValue(values, "server.database.init_error", message)
	}
}

func databaseEnvironmentValueDiffers(values map[string]any, name, value string) bool {
	driver := nestedString(values, "server.database.driver")
	connection := nestedString(values, "server.database.url")
	switch name {
	case "DB_TYPE", "DATABASE_DRIVER":
		return !sameDatabaseDriver(driver, value)
	case "DB_HOST":
		expected := value
		if strings.EqualFold(driver, "libsql") && !strings.Contains(expected, "://") {
			expected = "libsql://" + expected
		} else if strings.EqualFold(driver, "sqlite") && filepath.IsAbs(expected) {
			expected = (&url.URL{Scheme: "file", Path: expected}).String()
		}
		return connection != expected
	case "DB_TOKEN":
		return nestedString(values, "server.database.token") != value
	default:
		return false
	}
}

func warnIgnoredDatabaseFields(provided map[string]string, fields ...string) {
	ignored := []string{}
	for _, name := range fields {
		if provided[name] != "" {
			ignored = append(ignored, name)
		}
	}
	if len(ignored) > 0 {
		log.Printf("WARN: database environment variables are not used by the selected driver: %s", strings.Join(ignored, ", "))
	}
}

func joinSortedKeys(values map[string]string) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

func validPortSetting(value string) bool {
	ports := strings.Split(value, ",")
	if len(ports) == 0 || len(ports) > 2 {
		return false
	}
	for _, item := range ports {
		port, err := strconv.Atoi(strings.TrimSpace(item))
		if err != nil || port < 1 || port > 65535 {
			return false
		}
	}
	return true
}

func databaseDriverForURL(scheme string) string {
	switch strings.ToLower(scheme) {
	case "libsql", "turso", "https":
		return "libsql"
	case "sqlite", "sqlite2", "sqlite3", "file":
		return "sqlite"
	default:
		return ""
	}
}

func sameDatabaseDriver(left, right string) bool {
	canonical := func(driver string) string {
		switch strings.ToLower(driver) {
		case "sqlite", "sqlite2", "sqlite3":
			return "sqlite"
		case "libsql", "turso":
			return "libsql"
		default:
			return strings.ToLower(driver)
		}
	}
	return canonical(left) == canonical(right)
}

func persistConnectionSeed(configPath, key, value string) {
	if isSecretPath(key, value) {
		path := filepath.Join(filepath.Dir(configPath), "secrets.yml")
		secrets := map[string]any{}
		if parsed, err := readConfigFile(path); err == nil {
			secrets = cloneMap(parsed.values)
			filterSecretConfig(secrets, "", parsed.lines, path)
		}
		setValue(secrets, key, value)
		if err := writeYAMLAtomic(path, runtimeConfigValuesToCanonical(secrets), ""); err != nil {
			log.Printf("WARN: cannot save %s from environment to secrets.yml: %v", key, err)
		}
		return
	}
	parsed, err := readConfigFile(configPath)
	if err != nil {
		log.Printf("WARN: cannot save %s from environment to server.yml: %v", key, err)
		return
	}
	setValue(parsed.values, key, value)
	if err := writeYAMLAtomic(configPath, parsed.values, "# Base configuration. Files in server.d/ override it, credentials are in secrets.yml; see docs/configuration.md."); err != nil {
		log.Printf("WARN: cannot save %s from environment to server.yml: %v", key, err)
	}
}

func generateSecrets(path string, values map[string]any) map[string]any {
	generated := map[string]string{}
	ensure := func(key, prefix string, byteCount int) string {
		if value := valueString(mustValueAt(values, key)); value != "" {
			return value
		}
		var secret string
		var err error
		if prefix == "enc:" {
			bytes := make([]byte, byteCount)
			_, err = rand.Read(bytes)
			secret = base64.RawStdEncoding.EncodeToString(bytes)
		} else {
			secret, err = randomBase62(byteCount)
			secret = prefix + secret
		}
		if err != nil {
			log.Printf("WARN: cannot generate configuration secret %s: %v", key, err)
			return ""
		}
		setValue(values, key, secret)
		generated[key] = secret
		return secret
	}
	ensure("server.token", "adm_", 32)
	if ensure("server.security.encryption_key", "enc:", 32) != "" {
		if value, exists := valueAt(values, "server.security.encryption_key_version"); !exists || value == nil || value == 0 {
			setValue(values, "server.security.encryption_key_version", 1)
			generated["server.security.encryption_key_version"] = "1"
		}
	}
	for _, key := range []string{"server.metrics.auth.tokens.prometheus", "server.metrics.auth.tokens.grafana", "server.metrics.auth.tokens.loki"} {
		ensure(key, "mtr_", 32)
	}
	generateWebhookSecrets(values, ensure)
	if len(generated) == 0 {
		return values
	}
	if _, err := readConfigFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("WARN: cannot persist generated configuration secrets: secrets.yml is unreadable")
		return values
	}
	secretValues := map[string]any{}
	for key := range generated {
		if value, exists := valueAt(values, key); exists {
			setValue(secretValues, key, cloneValue(value))
		}
	}
	if existing, err := readConfigFile(path); err == nil {
		existingValues := cloneMap(existing.values)
		filterSecretConfig(existingValues, "", existing.lines, path)
		secretValues = mergeValues(secretValues, existingValues, defaultValues(), "", map[string]sourceInfo{}, existing.lines, path)
	}
	if err := writeYAMLAtomic(path, runtimeConfigValuesToCanonical(secretValues), ""); err != nil {
		log.Printf("WARN: cannot persist generated configuration secrets: %v", err)
	} else {
		auditMu.RLock()
		writer := auditSecretGenerated
		auditMu.RUnlock()
		for key := range generated {
			if writer != nil {
				writer("config.secret_generated", key)
			}
		}
		if token, ok := generated["server.token"]; ok {
			disclosureMu.RLock()
			disclosure := firstStartDisclosure
			disclosureMu.RUnlock()
			if disclosure != nil {
				disclosure(token)
			}
		}
	}
	return values
}

func secureDNSCredentials(secretPath string, values map[string]any, origins map[string]sourceInfo) map[string]any {
	credentials, exists := valueAt(values, "server.ssl.letsencrypt.dns_credentials")
	if !exists || credentials == nil {
		return values
	}
	key, err := decodeEncryptionKey(nestedString(values, "server.security.encryption_key"))
	if err != nil {
		log.Printf("WARN: cannot protect server.ssl.letsencrypt.dns_credentials: encryption key is invalid")
		return values
	}
	changed := false
	var transform func(any, string) (any, any)
	transform = func(value any, path string) (any, any) {
		switch typed := value.(type) {
		case string:
			if typed == "" {
				return typed, typed
			}
			if strings.HasPrefix(typed, "enc:v1:") {
				plaintext, decryptErr := decryptCredential(key, strings.TrimPrefix(typed, "enc:v1:"))
				if decryptErr != nil {
					origin := origins[path]
					log.Printf("WARN: invalid encrypted configuration in %s line %d key %s", origin.file, origin.line, path)
					return "", typed
				}
				return plaintext, typed
			}
			ciphertext, encryptErr := encryptCredential(key, typed)
			if encryptErr != nil {
				origin := origins[path]
				log.Printf("WARN: cannot encrypt configuration in %s line %d key %s", origin.file, origin.line, path)
				return typed, typed
			}
			changed = true
			return typed, "enc:v1:" + ciphertext
		case map[string]any:
			runtimeValues := map[string]any{}
			storedValues := map[string]any{}
			for name, nested := range typed {
				runtimeChild, storedChild := transform(nested, path+"."+name)
				runtimeValues[name] = runtimeChild
				storedValues[name] = storedChild
			}
			return runtimeValues, storedValues
		case []any:
			runtimeValues := make([]any, len(typed))
			storedValues := make([]any, len(typed))
			for index, nested := range typed {
				runtimeValues[index], storedValues[index] = transform(nested, fmt.Sprintf("%s[%d]", path, index))
			}
			return runtimeValues, storedValues
		default:
			return value, value
		}
	}
	runtimeValue, storedValue := transform(credentials, "server.ssl.letsencrypt.dns_credentials")
	setValue(values, "server.ssl.letsencrypt.dns_credentials", runtimeValue)
	if !changed {
		return values
	}
	secretValues := map[string]any{}
	if parsed, readErr := readConfigFile(secretPath); readErr == nil {
		secretValues = cloneMap(parsed.values)
		filterSecretConfig(secretValues, "", parsed.lines, secretPath)
	}
	setValue(secretValues, "server.ssl.letsencrypt.dns_credentials", storedValue)
	if writeErr := writeYAMLAtomic(secretPath, runtimeConfigValuesToCanonical(secretValues), ""); writeErr != nil {
		log.Printf("WARN: cannot persist encrypted DNS credentials to secrets.yml: %v", writeErr)
	}
	return values
}

func validateDNSCredentials(values map[string]any, origins map[string]sourceInfo) map[string]any {
	credentials, exists := valueAt(values, "server.ssl.letsencrypt.dns_credentials")
	if !exists || credentials == nil {
		return values
	}
	fields, ok := credentials.(map[string]any)
	if !ok {
		origin := origins["server.ssl.letsencrypt.dns_credentials"]
		log.Printf("WARN: invalid configuration value in %s line %d key server.ssl.letsencrypt.dns_credentials; using default", origin.file, origin.line)
		setValue(values, "server.ssl.letsencrypt.dns_credentials", map[string]any{})
		return values
	}
	for name, value := range fields {
		if name == "" || strings.ContainsAny(name, "=\x00\r\n") {
			origin := origins["server.ssl.letsencrypt.dns_credentials."+name]
			log.Printf("WARN: invalid configuration value in %s line %d key server.ssl.letsencrypt.dns_credentials; using default", origin.file, origin.line)
			setValue(values, "server.ssl.letsencrypt.dns_credentials", map[string]any{})
			return values
		}
		if _, ok := value.(string); !ok {
			origin := origins["server.ssl.letsencrypt.dns_credentials."+name]
			log.Printf("WARN: invalid configuration value in %s line %d key server.ssl.letsencrypt.dns_credentials; using default", origin.file, origin.line)
			setValue(values, "server.ssl.letsencrypt.dns_credentials", map[string]any{})
			return values
		}
	}
	return values
}

func decodeEncryptionKey(value string) ([]byte, error) {
	key, err := base64.RawStdEncoding.DecodeString(value)
	if err != nil {
		key, err = base64.StdEncoding.DecodeString(value)
	}
	if err != nil || len(key) != 32 {
		return nil, errors.New("encryption key must be 32 bytes")
	}
	return key, nil
}

func encryptCredential(key []byte, plaintext string) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ciphertext := aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

func decryptCredential(key []byte, encoded string) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) < aead.NonceSize() {
		return "", errors.New("invalid encrypted credential")
	}
	nonce, ciphertext := data[:aead.NonceSize()], data[aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}

func generateWebhookSecrets(values map[string]any, ensure func(string, string, int) string) {
	contacts := mapAt(values, "server.contact")
	for role, rawRole := range contacts {
		roleValues, _ := rawRole.(map[string]any)
		webhooks, _ := roleValues["webhooks"].(map[string]any)
		for transport, rawURL := range webhooks {
			if transport == "" || strings.HasSuffix(transport, "_secret") || valueString(rawURL) == "" {
				continue
			}
			ensure("server.contact."+role+".webhooks."+transport+"_secret", "", 32)
		}
	}
}

func randomBase62(length int) (string, error) {
	const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	var result strings.Builder
	for index := 0; index < length; index++ {
		value, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		result.WriteByte(alphabet[value.Int64()])
	}
	return result.String(), nil
}

func mustValueAt(values map[string]any, path string) any {
	value, _ := valueAt(values, path)
	return value
}

func ensureConfigDirectories(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	return nil
}

func enforcePrivateConfig(path string) error {
	for _, name := range []string{path, filepath.Join(filepath.Dir(path), "secrets.yml")} {
		info, err := os.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, resolveErr := filepath.EvalSymlinks(name)
			if resolveErr != nil {
				return fmt.Errorf("resolve private configuration path %s: %w", name, resolveErr)
			}
			name = resolved
			info, err = os.Stat(name)
			if err != nil {
				return err
			}
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("private configuration path is not a regular file: %s", name)
		}
		if err := os.Chmod(name, 0600); err != nil {
			return fmt.Errorf("chmod %s: %w", name, err)
		}
	}
	dropInDir := activeDropInDir(filepath.Dir(path))
	if info, err := os.Lstat(dropInDir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		resolved, resolveErr := filepath.EvalSymlinks(dropInDir)
		if resolveErr != nil {
			return fmt.Errorf("resolve configuration drop-in directory %s: %w", dropInDir, resolveErr)
		}
		dropInDir = resolved
		info, err = os.Stat(dropInDir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("configuration drop-in path is not a directory: %s", dropInDir)
		}
	}
	if err := os.Chmod(dropInDir, 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("chmod %s: %w", dropInDir, err)
	}
	for _, entryPath := range configFileNames(dropInDir) {
		name := filepath.Base(entryPath)
		entryInfo, statErr := os.Lstat(entryPath)
		resolved, err := resolveDropIn(dropInDir, entryPath)
		if err != nil {
			log.Printf("WARN: refusing unsafe server.d entry %s: %v", name, err)
			continue
		}
		targetInfo, err := os.Stat(resolved)
		if err != nil {
			log.Printf("WARN: refusing unreadable server.d entry %s: %v", name, err)
			continue
		}
		if statErr == nil && entryInfo.Mode()&os.ModeSymlink != 0 {
			refusedDropInsMu.Lock()
			refusedDropIns[resolved] = targetInfo.Mode().Perm()&0022 != 0
			refusedDropInsMu.Unlock()
			if targetInfo.Mode().Perm()&0022 != 0 {
				log.Printf("WARN: refusing group or world-writable symlinked drop-in %s", entryPath)
			} else {
				log.Printf("WARN: using read-only symlinked drop-in %s", entryPath)
			}
			continue
		}
		refusedDropInsMu.Lock()
		delete(refusedDropIns, resolved)
		if err := os.Chmod(resolved, 0600); err != nil {
			refusedDropIns[resolved] = targetInfo.Mode().Perm()&0022 != 0
			refusedDropInsMu.Unlock()
			if targetInfo.Mode().Perm()&0022 != 0 {
				log.Printf("WARN: refusing group or world-writable drop-in %s: %v", name, err)
			} else {
				log.Printf("WARN: using read-only drop-in %s: %v", name, err)
			}
			continue
		}
		refusedDropInsMu.Unlock()
	}
	return nil
}

type parsedFile struct {
	values map[string]any
	lines  map[string]int
}

func readConfigFile(path string) (parsedFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return parsedFile{}, err
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return parsedFile{}, err
	}
	if len(root.Content) == 0 {
		return parsedFile{values: map[string]any{}, lines: map[string]int{}}, nil
	}
	lines := map[string]int{}
	value, err := decodeYAMLNode(root.Content[0], "", lines)
	if err != nil {
		return parsedFile{}, err
	}
	values, ok := value.(map[string]any)
	if !ok {
		return parsedFile{}, errors.New("configuration root must be a YAML mapping")
	}
	return parsedFile{values: values, lines: lines}, nil
}

func decodeYAMLNode(node *yaml.Node, prefix string, lines map[string]int) (any, error) {
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) == 0 {
			return map[string]any{}, nil
		}
		return decodeYAMLNode(node.Content[0], prefix, lines)
	case yaml.MappingNode:
		values := map[string]any{}
		for index := 0; index+1 < len(node.Content); index += 2 {
			keyNode := node.Content[index]
			if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" {
				return nil, fmt.Errorf("configuration key at line %d must be a string", keyNode.Line)
			}
			key := keyNode.Value
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			lines[path] = keyNode.Line
			if _, exists := values[key]; exists {
				values[key] = nil
				continue
			}
			value, err := decodeYAMLNode(node.Content[index+1], path, lines)
			if err != nil {
				return nil, err
			}
			values[key] = value
		}
		return values, nil
	case yaml.SequenceNode:
		values := make([]any, 0, len(node.Content))
		for index, child := range node.Content {
			value, err := decodeYAMLNode(child, fmt.Sprintf("%s[%d]", prefix, index), lines)
			if err != nil {
				return nil, err
			}
			values = append(values, value)
		}
		return values, nil
	case yaml.ScalarNode:
		if node.Tag == "!!null" {
			return nil, nil
		}
		var value any
		if err := node.Decode(&value); err != nil {
			return nil, err
		}
		return value, nil
	case yaml.AliasNode:
		return decodeYAMLNode(node.Alias, prefix, lines)
	default:
		return nil, fmt.Errorf("unsupported YAML node at line %d", node.Line)
	}
}

func configDropIns(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	paths := []string{}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !isConfigExtension(name) {
			continue
		}
		path := filepath.Join(dir, name)
		resolved, err := resolveDropIn(dir, path)
		if err != nil {
			continue
		}
		refusedDropInsMu.RLock()
		refused := refusedDropIns[resolved]
		refusedDropInsMu.RUnlock()
		if refused {
			continue
		}
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths, nil
}

func configFileNames(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ".") && isConfigExtension(entry.Name()) {
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}
	}
	return paths
}

func isConfigExtension(name string) bool {
	if strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, ".orig") {
		return false
	}
	extension := filepath.Ext(name)
	return extension == ".yml" || extension == ".yaml"
}

func resolveDropIn(dir, name string) (string, error) {
	resolved, err := filepath.EvalSymlinks(name)
	if err != nil {
		return "", err
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("entry is not a regular file")
	}
	return resolved, nil
}

func mergeValues(base, overlay, defaults map[string]any, prefix string, origins map[string]sourceInfo, lines map[string]int, source string) map[string]any {
	result := cloneMap(base)
	for key, value := range overlay {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if value == nil || containsNullValue(value) {
			continue
		}
		if isEmptyConfigValue(value) && !emptyConfigValueIsMeaningful(path) {
			continue
		}
		if child, ok := value.(map[string]any); ok {
			if len(child) == 0 {
				previous := origins[path]
				result[key] = map[string]any{}
				stack := append([]sourceValue(nil), previous.stack...)
				stack = append(stack, sourceValue{file: source, line: lines[path], value: map[string]any{}})
				origins[path] = sourceInfo{file: source, line: lines[path], stack: stack}
				continue
			}
			baseChild, _ := result[key].(map[string]any)
			result[key] = mergeValues(baseChild, child, defaults, path, origins, lines, source)
			continue
		}
		previous := origins[path]
		if previous.file != "" && previous.file != source {
			slog.Debug("configuration key overridden", "key", path, "previous_file", previous.file, "file", source)
		}
		result[key] = cloneValue(value)
		stack := append([]sourceValue(nil), previous.stack...)
		stack = append(stack, sourceValue{file: source, line: lines[path], value: cloneValue(value)})
		origins[path] = sourceInfo{file: source, line: lines[path], stack: stack}
	}
	return result
}

func isEmptyConfigValue(value any) bool {
	switch typed := value.(type) {
	case string:
		return typed == ""
	case []any:
		return len(typed) == 0
	case map[string]any:
		return len(typed) == 0
	default:
		return false
	}
}

func emptyConfigValueIsMeaningful(path string) bool {
	if isSecretPath(path, "") || strings.HasPrefix(path, "server.contact.") && strings.HasSuffix(path, ".email") {
		return true
	}
	switch path {
	case "server.port", "server.branding.content.footer.body", "server.branding.favicon", "server.branding.logo", "server.geoip.allow_countries", "server.geoip.content_restrictions", "server.geoip.deny_countries", "server.geoip.presets", "server.logs.audit.group", "server.notifications.email.smtp.host", "server.seo.canonical", "server.seo.og_image", "server.seo.opengraph.site_name", "server.ssl.letsencrypt.domains", "server.tor.binary", "server.tor.contact_email", "server.i2p.binary", "server.update.cli_min_version", "web.ui.accent":
		return true
	default:
		return false
	}
}

func containsNullValue(value any) bool {
	switch typed := value.(type) {
	case []any:
		for _, item := range typed {
			if item == nil || containsNullValue(item) {
				return true
			}
		}
	}
	return false
}

func validateValues(values, defaults map[string]any, origins map[string]sourceInfo) map[string]any {
	return validateValuesLayered(values, defaults, origins, "")
}

func validateValuesLayered(values, defaults map[string]any, origins map[string]sourceInfo, configDir string) map[string]any {
	baseValues := cloneMap(values)
	rejected := map[string]map[int]bool{}
	reported := map[string]bool{}
	maxAttempts := 2
	for _, origin := range origins {
		maxAttempts += len(origin.stack)
	}
	for attempt := 0; attempt < maxAttempts; attempt++ {
		result := cloneMap(baseValues)
		workingOrigins := cloneSourceInfoMap(origins)
		for path, rejectedIndices := range rejected {
			origin := workingOrigins[path]
			selected := -1
			for index := len(origin.stack) - 1; index >= 0; index-- {
				if !rejectedIndices[index] {
					selected = index
					break
				}
			}
			if selected >= 0 {
				candidate := origin.stack[selected]
				candidateValues := map[string]any{}
				setValue(candidateValues, path, cloneValue(candidate.value))
				candidateValues = substituteEnvironment(candidateValues)
				candidateValue, _ := valueAt(candidateValues, path)
				setValue(result, path, cloneValue(candidateValue))
				origin.file, origin.line = candidate.file, candidate.line
			} else {
				defaultValue, _ := valueAt(defaults, path)
				setValue(result, path, cloneValue(defaultValue))
				origin.file, origin.line = "", 0
			}
			origin.invalid = false
			workingOrigins[path] = origin
		}
		if configDir != "" {
			result = validateCacheTLSFiles(configDir, result, defaults, workingOrigins)
		}
		result = validateValuesOnce(result, defaults, workingOrigins)
		invalidPaths := []string{}
		for path, origin := range workingOrigins {
			if origin.invalid {
				currentValue, _ := valueAt(result, path)
				defaultValue, _ := valueAt(defaults, path)
				if origin.file == "" && len(origin.stack) == 0 && reflect.DeepEqual(currentValue, defaultValue) {
					origin.invalid = false
					workingOrigins[path] = origin
					continue
				}
				invalidPaths = append(invalidPaths, path)
			}
		}
		if len(invalidPaths) == 0 {
			for path, origin := range workingOrigins {
				origins[path] = origin
			}
			if nestedString(result, "server.contact.admin.email") == "" {
				origin := workingOrigins["server.contact.admin.email"]
				log.Printf("WARN: server.contact.admin.email is unset in %s line %d; email notifications are disabled", origin.file, origin.line)
			}
			return result
		}
		sort.Strings(invalidPaths)
		for _, path := range invalidPaths {
			origin := workingOrigins[path]
			index := -1
			for candidateIndex := len(origin.stack) - 1; candidateIndex >= 0; candidateIndex-- {
				candidate := origin.stack[candidateIndex]
				if candidate.file == origin.file && candidate.line == origin.line {
					index = candidateIndex
					break
				}
			}
			if rejected[path] == nil {
				rejected[path] = map[int]bool{}
			}
			rejected[path][index] = true
			reportKey := fmt.Sprintf("%s:%d:%s", origin.file, origin.line, path)
			if !reported[reportKey] {
				log.Printf("WARN: invalid configuration value for key %s from %s; using the next lower layer", path, describeConfigSource(origin.file, origin.line))
				reported[reportKey] = true
			}
		}
	}
	log.Printf("WARN: configuration validation exceeded the fallback limit; using built-in defaults for invalid values")
	return validateValuesOnce(cloneMap(defaults), defaults, map[string]sourceInfo{})
}

func describeConfigSource(source string, line int) string {
	info := configValueSourceInfo(source, line)
	switch info.Layer {
	case "environment":
		return "environment variable " + info.Name
	case "environment reference":
		return "environment reference " + info.Name
	case "flag":
		return "command-line flag " + info.Name
	default:
		if line > 0 {
			return fmt.Sprintf("%s line %d", info.Name, line)
		}
		return info.Name
	}
}

func cloneSourceInfoMap(sources map[string]sourceInfo) map[string]sourceInfo {
	cloned := make(map[string]sourceInfo, len(sources))
	for path, source := range sources {
		source.stack = append([]sourceValue(nil), source.stack...)
		cloned[path] = source
	}
	return cloned
}

func validateValuesOnce(values, defaults map[string]any, origins map[string]sourceInfo) map[string]any {
	result := cloneMap(values)
	validateTypes(result, defaults, origins, "")
	validateEncryptionKey(result, defaults, origins)
	validateString(result, defaults, origins, "server.port", func(value string) bool {
		if value == "" {
			return true
		}
		for _, item := range strings.Split(value, ",") {
			port, err := strconv.Atoi(strings.TrimSpace(item))
			if err != nil || port < 1 || port > 65535 {
				return false
			}
		}
		return len(strings.Split(value, ",")) <= 2
	})
	validateString(result, defaults, origins, "server.address", validListenAddress)
	if mode, ok := scalarString(mustValueAt(result, "server.mode")); ok {
		if normalized, valid := normalizeMode(mode); valid {
			setValue(result, "server.mode", normalized)
		}
	}
	validateString(result, defaults, origins, "server.mode", func(value string) bool {
		return value == "production" || value == "development" || value == "debug"
	})
	validateString(result, defaults, origins, "server.api_version", validAPIVersion)
	normalizeBaseURL(result, defaults, origins)
	validateString(result, defaults, origins, "server.database.driver", func(value string) bool {
		switch value {
		case "sqlite", "sqlite2", "sqlite3", "libsql", "turso", "postgres", "mysql", "mariadb", "mssql":
			return true
		default:
			return false
		}
	})
	validateString(result, defaults, origins, "server.database.cache.sync_interval", validPositiveDuration)
	validateString(result, defaults, origins, "server.database.cache.max_age", validPositiveDuration)
	validateString(result, defaults, origins, "server.cache.type", func(value string) bool {
		return value == "none" || value == "memory" || value == "valkey" || value == "redis"
	})
	validateString(result, defaults, origins, "server.ssl.min_version", func(value string) bool { return value == "TLS1.2" || value == "TLS1.3" })
	validateString(result, defaults, origins, "server.ssl.letsencrypt.challenge", func(value string) bool { return value == "http-01" || value == "tls-alpn-01" || value == "dns-01" })
	validateString(result, defaults, origins, "server.notifications.email.smtp.tls", func(value string) bool {
		return value == "auto" || value == "starttls" || value == "tls" || value == "none"
	})
	validateDatabaseConnection(result, origins)
	validateCacheConnection(result, origins)
	validateString(result, defaults, origins, "web.ui.theme", func(value string) bool {
		return value == "dark" || value == "light" || value == "auto"
	})
	validateString(result, defaults, origins, "server.limits.read_timeout", validPositiveDuration)
	validateString(result, defaults, origins, "server.limits.write_timeout", validPositiveDuration)
	validateString(result, defaults, origins, "server.limits.idle_timeout", validPositiveDuration)
	validateString(result, defaults, origins, "server.limits.max_body_size", validPositiveSize)
	validateString(result, defaults, origins, "server.trusted_proxies.client_ip_header", func(value string) bool {
		for _, header := range []string{"auto", "X-Forwarded-For", "Forwarded", "CF-Connecting-IP", "True-Client-IP", "X-Real-IP", "X-Client-IP"} {
			if strings.EqualFold(value, header) {
				return true
			}
		}
		return false
	})
	validateCompression(result, defaults, origins)
	validateTrustedProxyAddresses(result, defaults, origins)
	validatePositiveIntegers(result, defaults, origins, "server.rate_limit")
	validateCacheValues(result, defaults, origins)
	validateSMTPPort(result, defaults, origins)
	validateSchedulerTasks(result, defaults, origins)
	validateString(result, defaults, origins, "server.scheduler.timezone", func(value string) bool {
		_, err := time.LoadLocation(value)
		return err == nil
	})
	validateString(result, defaults, origins, "server.scheduler.catch_up_window", validPositiveDuration)
	validateBackupRetention(result, defaults, origins)
	validateUpdateSettings(result, defaults, origins)
	validateRestoreImportSettings(result, defaults, origins)
	validateWebSecuritySettings(result, defaults, origins)
	validateTokenSettings(result, defaults, origins)
	validateGeoIP(result, defaults, origins)
	validateSecurityReportSettings(result, defaults, origins)
	validateNotificationSettings(result, defaults, origins)
	validateString(result, defaults, origins, "server.i18n.default_language", func(value string) bool {
		return regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})*$`).MatchString(value)
	})
	validateAvailableLanguages(result, defaults, origins)
	validateDebug(result, defaults, origins)
	validateBranding(result, defaults, origins)
	validateContact(result, defaults, origins)
	validatePrivacy(result, defaults, origins)
	validateCORS(result, defaults, origins)
	validateCompressionTypes(result, defaults, origins)
	validateTracking(result, defaults, origins)
	return result
}

func validateUpdateSettings(values, defaults map[string]any, origins map[string]sourceInfo) {
	branch := strings.ToLower(strings.TrimSpace(nestedString(values, "server.update.branch")))
	switch branch {
	case "daily", "rolling", "dev", "development":
		branch = "devel"
	}
	if branch == "stable" || branch == "beta" || branch == "devel" {
		setValue(values, "server.update.branch", branch)
	} else {
		resetInvalid(values, defaults, origins, "server.update.branch")
	}
	if value, ok := mustValueAt(values, "server.update.defer_days").(int); !ok || value < 0 || value > 365 {
		resetInvalid(values, defaults, origins, "server.update.defer_days")
	}
}

func validateRestoreImportSettings(values, defaults map[string]any, origins map[string]sourceInfo) {
	for _, prefix := range []string{"server.restore", "server.import"} {
		for _, key := range []string{"max_archive_size", "max_expanded_size"} {
			path := prefix + "." + key
			validateString(values, defaults, origins, path, validPositiveSize)
		}
		for _, key := range []string{"max_files", "max_file_size", "max_ratio", "max_path_length"} {
			path := prefix + "." + key
			if _, exists := valueAt(values, path); !exists {
				continue
			}
			switch key {
			case "max_file_size":
				validateString(values, defaults, origins, path, validPositiveSize)
			default:
				value, ok := integerValue(mustValueAt(values, path))
				if !ok || value < 1 {
					resetInvalid(values, defaults, origins, path)
				} else {
					setValue(values, path, value)
				}
			}
		}
	}
}

func validateWebSecuritySettings(values, defaults map[string]any, origins map[string]sourceInfo) {
	secure := nestedString(values, "server.csrf.secure")
	if secure != "auto" && secure != "true" && secure != "false" {
		resetInvalid(values, defaults, origins, "server.csrf.secure")
	}
	if samples, ok := integerValue(mustValueAt(values, "server.url_detection.min_samples")); !ok || samples < 1 {
		resetInvalid(values, defaults, origins, "server.url_detection.min_samples")
	}
	validateString(values, defaults, origins, "server.url_detection.sample_window", validPositiveDuration)
	if paths, exists := valueAt(values, "server.csrf.exempt_paths"); exists {
		items, ok := paths.([]any)
		if !ok {
			resetInvalid(values, defaults, origins, "server.csrf.exempt_paths")
			return
		}
		for _, item := range items {
			path, ok := item.(string)
			if !ok || !strings.HasPrefix(path, "/") {
				resetInvalid(values, defaults, origins, "server.csrf.exempt_paths")
				return
			}
		}
	}
}

func validateTokenSettings(values, defaults map[string]any, origins map[string]sourceInfo) {
	for _, path := range []string{"server.tokens.max_linked", "server.tokens.idle_purge_days"} {
		minimum := 0
		if path == "server.tokens.max_linked" {
			minimum = 1
		}
		value, ok := integerValue(mustValueAt(values, path))
		if !ok || value < minimum {
			resetInvalid(values, defaults, origins, path)
		} else {
			setValue(values, path, value)
		}
	}
	validateString(values, defaults, origins, "server.tokens.cookie_max_age", func(value string) bool {
		if value == "1y" {
			return true
		}
		return validPositiveDuration(value)
	})
}

func validateGeoIP(values, defaults map[string]any, origins map[string]sourceInfo) {
	validCodes := func(raw any) bool {
		codes, ok := raw.([]any)
		if !ok {
			return false
		}
		seen := map[string]bool{}
		for _, item := range codes {
			code, ok := item.(string)
			if !ok || len(code) != 2 || code != strings.ToUpper(code) || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' || seen[code] {
				return false
			}
			seen[code] = true
		}
		return true
	}
	for _, path := range []string{"server.geoip.deny_countries", "server.geoip.allow_countries"} {
		if raw, exists := valueAt(values, path); exists && !validCodes(raw) {
			resetInvalid(values, defaults, origins, path)
		}
	}
	presets, _ := valueAt(values, "server.geoip.presets")
	if typed, ok := presets.(map[string]any); ok {
		for name, raw := range typed {
			if strings.TrimSpace(name) == "" || !validCodes(raw) {
				resetInvalid(values, defaults, origins, "server.geoip.presets")
				return
			}
		}
	}
}

func validateSecurityReportSettings(values, defaults map[string]any, origins map[string]sourceInfo) {
	path := "server.security.reports.retention_days"
	value, ok := integerValue(mustValueAt(values, path))
	if !ok || value < 1 {
		resetInvalid(values, defaults, origins, path)
	} else {
		setValue(values, path, value)
	}
}

func validateNotificationSettings(values, defaults map[string]any, origins map[string]sourceInfo) {
	validateString(values, defaults, origins, "server.notifications.database_error.repeat", validPositiveDuration)
	validateString(values, defaults, origins, "server.notifications.disk_low.repeat", validPositiveDuration)
	for _, path := range []string{"server.notifications.database_error.failures", "server.notifications.disk_low.threshold_percent"} {
		value, ok := integerValue(mustValueAt(values, path))
		maximum := int(^uint(0) >> 1)
		if strings.HasSuffix(path, "threshold_percent") {
			maximum = 100
		}
		if !ok || value < 1 || value > maximum {
			resetInvalid(values, defaults, origins, path)
		} else {
			setValue(values, path, value)
		}
	}
	position := nestedString(values, "server.notifications.webui.position")
	if position != "top-right" && position != "top-left" && position != "bottom-right" && position != "bottom-left" {
		resetInvalid(values, defaults, origins, "server.notifications.webui.position")
	}
	for _, path := range []string{"server.notifications.webui.duration", "server.notifications.webui.warning_duration"} {
		value, ok := integerValue(mustValueAt(values, path))
		if !ok || value < 0 {
			resetInvalid(values, defaults, origins, path)
		} else {
			setValue(values, path, value)
		}
	}
}

func validateBackupRetention(values, defaults map[string]any, origins map[string]sourceInfo) {
	cleanup := mapAt(values, "server.maintenance.cleanup")
	defaultCleanup := mapAt(defaults, "server.maintenance.cleanup")
	if threshold, exists := cleanup["disk_threshold"]; exists {
		parsed, ok := integerValue(threshold)
		if !ok || parsed < 1 || parsed > 100 {
			cleanup["disk_threshold"] = defaultCleanup["disk_threshold"]
			origin := origins["server.maintenance.cleanup.disk_threshold"]
			log.Printf("WARN: disk_threshold: invalid value in %s line %d; using default %v", origin.file, origin.line, defaultCleanup["disk_threshold"])
		} else {
			cleanup["disk_threshold"] = parsed
		}
	}
	retention := mapAt(values, "server.backup.retention")
	defaultRetention := mapAt(defaults, "server.backup.retention")
	for _, key := range []string{"max_backups", "keep_weekly", "keep_monthly", "keep_yearly"} {
		path := "server.backup.retention." + key
		value, exists := retention[key]
		if !exists {
			continue
		}
		minimum := 0
		if key == "max_backups" {
			minimum = 1
		}
		parsed, ok := integerValue(value)
		if !ok || parsed < minimum {
			fallback := defaultRetention[key]
			retention[key] = fallback
			origin := origins[path]
			log.Printf("WARN: %s: invalid value in %s line %d; using default %v", key, origin.file, origin.line, fallback)
			continue
		}
		retention[key] = parsed
		thresholds := map[string]int{"max_backups": 7, "keep_weekly": 8, "keep_monthly": 12, "keep_yearly": 2}
		if threshold, exists := thresholds[key]; exists && parsed > threshold {
			log.Printf("WARN: %s: %d exceeds recommended %d", key, parsed, threshold)
		}
	}
	value, exists := retention["max_total_size"]
	if !exists {
		return
	}
	text := strings.TrimSpace(fmt.Sprint(value))
	if text == "0" || strings.EqualFold(text, "false") || strings.EqualFold(text, "no") || strings.EqualFold(text, "none") || strings.EqualFold(text, "disable") || strings.EqualFold(text, "disabled") || strings.EqualFold(text, "off") {
		retention["max_total_size"] = "0"
		return
	}
	valid := false
	if strings.HasSuffix(text, "%") {
		percent, err := strconv.Atoi(strings.TrimSuffix(text, "%"))
		valid = err == nil && percent >= 1 && percent <= 100
	} else {
		valid = validBackupSizeText(text)
	}
	if valid {
		return
	}
	retention["max_total_size"] = defaultRetention["max_total_size"]
	origin := origins["server.backup.retention.max_total_size"]
	log.Printf("WARN: max_total_size: invalid value in %s line %d; using default %v", origin.file, origin.line, defaultRetention["max_total_size"])
}

func integerValue(value any) (int, bool) {
	switch number := value.(type) {
	case int:
		return number, true
	case int64:
		if number < int64(-int(^uint(0)>>1)-1) || number > int64(int(^uint(0)>>1)) {
			return 0, false
		}
		return int(number), true
	case uint64:
		if number > uint64(int(^uint(0)>>1)) {
			return 0, false
		}
		return int(number), true
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(number))
		return parsed, err == nil
	default:
		return 0, false
	}
}

func validBackupSizeText(value string) bool {
	if number, err := strconv.ParseUint(value, 10, 64); err == nil {
		return number > 0
	}
	if validPositiveSize(value) {
		return true
	}
	match := regexp.MustCompile(`(?i)^([1-9][0-9]*)(K|M|G|T|KiB|MiB|GiB|TiB)$`).FindStringSubmatch(value)
	if len(match) != 3 {
		return false
	}
	amount, err := strconv.ParseUint(match[1], 10, 64)
	if err != nil {
		return false
	}
	unit := strings.ToUpper(match[2])
	shift := uint(0)
	switch unit {
	case "K", "KIB":
		shift = 10
	case "M", "MIB":
		shift = 20
	case "G", "GIB":
		shift = 30
	case "T", "TIB":
		shift = 40
	}
	return amount <= ^uint64(0)>>shift
}

func validateEncryptionKey(values, defaults map[string]any, origins map[string]sourceInfo) {
	key := nestedString(values, "server.security.encryption_key")
	if key != "" {
		if _, err := decodeEncryptionKey(key); err != nil {
			resetInvalid(values, defaults, origins, "server.security.encryption_key")
		}
	}
	version, ok := mustValueAt(values, "server.security.encryption_key_version").(int)
	if key == "" && ok && version == 0 {
		return
	}
	if !ok || version < 1 {
		resetInvalid(values, defaults, origins, "server.security.encryption_key_version")
	}
}

func validateAvailableLanguages(values, defaults map[string]any, origins map[string]sourceInfo) {
	path := "server.i18n.available_languages"
	languages, ok := mustValueAt(values, path).([]any)
	if !ok || len(languages) == 0 {
		resetInvalid(values, defaults, origins, path)
		return
	}
	seen := map[string]bool{}
	for _, raw := range languages {
		language, ok := raw.(string)
		if !ok || !regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})*$`).MatchString(language) || seen[strings.ToLower(language)] {
			resetInvalid(values, defaults, origins, path)
			return
		}
		seen[strings.ToLower(language)] = true
	}
	if !seen[strings.ToLower(nestedString(values, "server.i18n.default_language"))] {
		resetInvalid(values, defaults, origins, path)
	}
}

func validateDebug(values, defaults map[string]any, origins map[string]sourceInfo) {
	validateString(values, defaults, origins, "server.debug.max_body_log_size", validPositiveSize)
	for _, path := range []string{"server.debug.block_profile_rate", "server.debug.mutex_profile_fraction"} {
		value, ok := mustValueAt(values, path).(int)
		if !ok || value < 0 {
			resetInvalid(values, defaults, origins, path)
		}
	}
}

func validateCORS(values, defaults map[string]any, origins map[string]sourceInfo) {
	originsList, ok := mustValueAt(values, "server.cors.allowed_origins").([]any)
	if !ok {
		return
	}
	for _, raw := range originsList {
		origin, ok := raw.(string)
		if !ok {
			resetInvalid(values, defaults, origins, "server.cors.allowed_origins")
			return
		}
		if origin == "*" || origin == "" {
			continue
		}
		parsed, err := url.Parse(origin)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			resetInvalid(values, defaults, origins, "server.cors.allowed_origins")
			return
		}
	}
	if maxAge, ok := mustValueAt(values, "server.cors.max_age").(int); ok && maxAge < 0 {
		resetInvalid(values, defaults, origins, "server.cors.max_age")
	}
}

func validateCompressionTypes(values, defaults map[string]any, origins map[string]sourceInfo) {
	types, ok := mustValueAt(values, "server.compression.types").([]any)
	if !ok {
		return
	}
	for _, raw := range types {
		mimeType, ok := raw.(string)
		if !ok || !regexp.MustCompile(`^[A-Za-z0-9!#$&^_.+-]+/[A-Za-z0-9!#$&^_.+-]+$`).MatchString(mimeType) {
			resetInvalid(values, defaults, origins, "server.compression.types")
			return
		}
	}
}

func validateSchedulerTasks(values, defaults map[string]any, origins map[string]sourceInfo) {
	tasks := mapAt(values, "server.scheduler.tasks")
	defaultTasks := mapAt(defaults, "server.scheduler.tasks")
	for taskName, raw := range tasks {
		task, ok := raw.(map[string]any)
		if !ok {
			delete(tasks, taskName)
			continue
		}
		for key, value := range task {
			path := "server.scheduler.tasks." + taskName + "." + key
			if key != "enabled" && key != "schedule" && key != "retry_on_fail" && key != "retry_delay" && key != "timeout" {
				origin := origins[path]
				log.Printf("WARN: invalid configuration value in %s line %d key %s; ignoring unknown task key", origin.file, origin.line, path)
				delete(task, key)
				continue
			}
			valid := true
			switch key {
			case "enabled", "retry_on_fail":
				_, valid = value.(bool)
			case "schedule":
				text, ok := value.(string)
				valid = ok && validCronExpression(text)
			case "retry_delay":
				text, ok := value.(string)
				valid = ok && validPositiveDuration(text)
			case "timeout":
				text, ok := value.(string)
				valid = ok && validPositiveDuration(text)
			}
			if !valid {
				if defaultTask, exists := defaultTasks[taskName].(map[string]any); exists {
					if defaultValue, exists := defaultTask[key]; exists {
						task[key] = cloneValue(defaultValue)
						continue
					}
				}
				origin := origins[path]
				log.Printf("WARN: invalid configuration value in %s line %d key %s; ignoring invalid task value", origin.file, origin.line, path)
				delete(task, key)
			}
		}
	}
	if len(tasks) == 0 {
		deleteValue(values, "server.scheduler.tasks")
	}
}

func validCronExpression(value string) bool {
	switch value {
	case "@hourly", "@daily", "@weekly", "@monthly":
		return true
	}
	if strings.HasPrefix(value, "@every ") {
		duration, err := time.ParseDuration(strings.TrimSpace(strings.TrimPrefix(value, "@every ")))
		return err == nil && duration > 0 && (!strings.HasSuffix(value, "s") || duration >= 10*time.Second)
	}
	fields := strings.Fields(value)
	if len(fields) != 5 {
		return false
	}
	limits := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for index, field := range fields {
		if !validCronField(field, limits[index][0], limits[index][1]) {
			return false
		}
	}
	return true
}

func validCronField(field string, minimum, maximum int) bool {
	for _, item := range strings.Split(field, ",") {
		if item == "" {
			return false
		}
		parts := strings.Split(item, "/")
		if len(parts) > 2 {
			return false
		}
		if len(parts) == 2 {
			step, err := strconv.Atoi(parts[1])
			if err != nil || step < 1 || step > maximum-minimum+1 {
				return false
			}
		}
		base := parts[0]
		if base == "*" {
			continue
		}
		rangeParts := strings.Split(base, "-")
		if len(rangeParts) > 2 {
			return false
		}
		start, err := strconv.Atoi(rangeParts[0])
		if err != nil || start < minimum || start > maximum {
			return false
		}
		if len(rangeParts) == 2 {
			end, err := strconv.Atoi(rangeParts[1])
			if err != nil || end < start || end > maximum {
				return false
			}
		}
	}
	return true
}

func validateBranding(values, defaults map[string]any, origins map[string]sourceInfo) {
	if separator := nestedString(values, "server.seo.title_separator"); len(separator) > 8 {
		resetInvalid(values, defaults, origins, "server.seo.title_separator")
	}
	if accent := nestedString(values, "web.ui.accent"); accent != "" && !regexp.MustCompile(`^#[0-9a-fA-F]{6}$`).MatchString(accent) {
		resetInvalid(values, defaults, origins, "web.ui.accent")
	}
	canonical := nestedString(values, "server.seo.canonical")
	if canonical != "" {
		parsed, err := url.Parse(canonical)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			resetInvalid(values, defaults, origins, "server.seo.canonical")
		}
	}
	meta, ok := mustValueAt(values, "server.seo.meta_tags").(map[string]any)
	if !ok {
		return
	}
	valid := len(meta) <= 20
	for name := range meta {
		if !regexp.MustCompile(`^[a-z0-9:_.-]+$`).MatchString(name) || name == "description" || name == "keywords" || name == "author" || name == "robots" || name == "viewport" {
			valid = false
			break
		}
	}
	if !valid {
		resetInvalid(values, defaults, origins, "server.seo.meta_tags")
	}
	for _, path := range []string{"server.branding.logo", "server.branding.favicon", "server.seo.og_image"} {
		image := nestedString(values, path)
		if image != "" && !validBrandingImage(image) {
			resetInvalid(values, defaults, origins, path)
		}
	}
	validateBrandingContent(values, origins)
}

func validBrandingImage(value string) bool {
	if strings.HasPrefix(value, "https://") {
		return validHTTPSURL(value)
	}
	if strings.HasPrefix(value, "data:image/") {
		return strings.Contains(value, ",")
	}
	return !filepath.IsAbs(value) && filepath.Base(value) == value && value != "." && value != ".." && !strings.ContainsAny(value, `/\\`)
}

func validateBrandingContent(values map[string]any, origins map[string]sourceInfo) {
	content, ok := mustValueAt(values, "server.branding.content").(map[string]any)
	if !ok {
		return
	}
	for name, raw := range content {
		path := "server.branding.content." + name
		entry, ok := raw.(map[string]any)
		if !ok || (name != "header" && name != "about" && name != "privacy" && name != "terms" && name != "footer") {
			warnInvalidAndRemove(values, origins, path)
			continue
		}
		format, _ := entry["format"].(string)
		if format == "" {
			format = "md"
		}
		formatValid := format == "md" || format == "html" || format == "txt"
		if name == "header" || name == "footer" {
			formatValid = format == "html"
		}
		if !formatValid {
			warnInvalidAndRemove(values, origins, path)
			continue
		}
		body, exists := entry["body"]
		if !exists || !validContentBody(body) {
			warnInvalidAndRemove(values, origins, path)
		}
	}
}

func validContentBody(value any) bool {
	validString := func(text string) bool { return len([]byte(text)) <= 256*1024 }
	switch body := value.(type) {
	case string:
		return validString(body)
	case map[string]any:
		for language, raw := range body {
			if language != "default" && !regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})*$`).MatchString(language) {
				return false
			}
			text, ok := raw.(string)
			if !ok || !validString(text) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func warnInvalidAndRemove(values map[string]any, origins map[string]sourceInfo, path string) {
	origin := origins[path]
	if origin.file == "" {
		origin = origins[path+".format"]
	}
	if origin.file == "" {
		origin = origins[path+".body"]
	}
	log.Printf("WARN: invalid configuration value in %s line %d key %s; using built-in content", origin.file, origin.line, path)
	deleteValue(values, path)
}

func validateContact(values, defaults map[string]any, origins map[string]sourceInfo) {
	for _, path := range []string{"server.contact.admin.email", "server.contact.security.email", "server.contact.abuse.email", "server.contact.general.email", "server.contact.dpo.email", "server.tor.contact_email", "server.ssl.letsencrypt.email", "server.notifications.email.from.email"} {
		address := nestedString(values, path)
		if address == "" || strings.Contains(address, "{fqdn}") {
			continue
		}
		parsed, err := mail.ParseAddress(address)
		if err != nil || parsed.Address != address || !strings.Contains(parsed.Address, "@") {
			resetInvalid(values, defaults, origins, path)
		}
	}
	contacts := mapAt(values, "server.contact")
	for role, rawRole := range contacts {
		roleConfig, ok := rawRole.(map[string]any)
		if !ok {
			continue
		}
		webhooks, _ := roleConfig["webhooks"].(map[string]any)
		for transport, rawURL := range webhooks {
			if strings.HasSuffix(transport, "_secret") || valueString(rawURL) == "" {
				continue
			}
			path := "server.contact." + role + ".webhooks." + transport
			if !validHTTPSURL(valueString(rawURL)) {
				origin := origins[path]
				log.Printf("WARN: invalid configuration value in %s line %d key %s; using default", origin.file, origin.line, path)
				setValue(values, path, "")
			}
		}
	}
}

func validHTTPSURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && parsed.Scheme == "https" && parsed.Host != ""
}

func validatePrivacy(values, defaults map[string]any, origins map[string]sourceInfo) {
	validateString(values, defaults, origins, "server.privacy.consent.position", func(value string) bool { return value == "top" || value == "bottom" })
	validateString(values, defaults, origins, "server.seo.twitter.card", func(value string) bool { return value == "summary" || value == "summary_large_image" })
	if value, ok := mustValueAt(values, "server.privacy.cookies.essential.enabled").(bool); !ok || !value {
		resetInvalid(values, defaults, origins, "server.privacy.cookies.essential.enabled")
	}
	sharing, ok := mustValueAt(values, "server.privacy.data.sharing").([]any)
	if ok {
		valid := true
		for _, item := range sharing {
			entry, ok := item.(map[string]any)
			if !ok {
				valid = false
				break
			}
			condition, _ := entry["condition"].(string)
			_, hasWhen := entry["when"].(string)
			_, hasData := entry["data"].(string)
			if (condition != "analytics" && condition != "email" && condition != "user_initiated") || !hasWhen || !hasData {
				valid = false
				break
			}
		}
		if !valid {
			resetInvalid(values, defaults, origins, "server.privacy.data.sharing")
		}
	}
}

func validateSMTPPort(values, defaults map[string]any, origins map[string]sourceInfo) {
	port, ok := mustValueAt(values, "server.notifications.email.smtp.port").(int)
	if !ok || port < 1 || port > 65535 {
		resetInvalid(values, defaults, origins, "server.notifications.email.smtp.port")
	}
}

func validateCacheValues(values, defaults map[string]any, origins map[string]sourceInfo) {
	for path, valid := range map[string]func(int) bool{
		"server.cache.port":      func(value int) bool { return value >= 1 && value <= 65535 },
		"server.cache.db":        func(value int) bool { return value >= 0 },
		"server.cache.pool_size": func(value int) bool { return value > 0 },
		"server.cache.min_idle":  func(value int) bool { return value >= 0 },
	} {
		value, ok := mustValueAt(values, path).(int)
		if !ok || !valid(value) {
			resetInvalid(values, defaults, origins, path)
		}
	}
	validateString(values, defaults, origins, "server.cache.timeout", validPositiveDuration)
	validateString(values, defaults, origins, "server.cache.ttl", validPositiveDuration)
	poolSize, poolOK := mustValueAt(values, "server.cache.pool_size").(int)
	minIdle, idleOK := mustValueAt(values, "server.cache.min_idle").(int)
	if poolOK && idleOK && minIdle > poolSize {
		resetInvalid(values, defaults, origins, "server.cache.min_idle")
	}
}

func validateDatabaseConnection(values map[string]any, origins map[string]sourceInfo) {
	driver := nestedString(values, "server.database.driver")
	if driver == "sqlite2" || driver == "sqlite3" {
		setValue(values, "server.database.driver", "sqlite")
		driver = "sqlite"
	} else if driver == "turso" {
		setValue(values, "server.database.driver", "libsql")
		driver = "libsql"
	}
	connection := nestedString(values, "server.database.url")
	if connection == "" {
		if driver == "libsql" {
			logInvalidConnection(origins, "server.database.url")
		}
		return
	}
	if driver == "sqlite" && strings.HasPrefix(connection, "file:") {
		if strings.TrimPrefix(connection, "file:") == "" {
			logInvalidConnection(origins, "server.database.url")
		}
		return
	}
	if driver == "sqlite" && !strings.Contains(connection, "://") {
		if strings.ContainsAny(connection, ";=") && !strings.HasPrefix(connection, "file:") {
			logInvalidConnection(origins, "server.database.url")
		}
		return
	}
	parsed, ok := parseConnectionURL(connection)
	if !ok || parsed.host == "" {
		logInvalidConnection(origins, "server.database.url")
		return
	}
	resolvedDriver := ""
	switch parsed.scheme {
	case "libsql", "turso", "https", "http":
		resolvedDriver = "libsql"
	case "file":
		resolvedDriver = "sqlite"
	default:
		logInvalidConnection(origins, "server.database.url")
		return
	}
	if parsed.scheme == "http" && !isPrivateHost(parsed.host) {
		logInvalidConnection(origins, "server.database.url")
		return
	}
	if resolvedDriver != driver {
		slog.Warn("database URL scheme selects a different driver; using the scheme", "key", "server.database.url", "configured_driver", driver, "resolved_driver", resolvedDriver)
		setValue(values, "server.database.driver", resolvedDriver)
	}
}

func validateCacheConnection(values map[string]any, origins map[string]sourceInfo) {
	connection := nestedString(values, "server.cache.url")
	if connection == "" {
		return
	}
	if strings.HasPrefix(strings.ToLower(connection), "unix://") {
		parsed, err := url.Parse(connection)
		if err != nil || !filepath.IsAbs(parsed.Path) || parsed.RawQuery != "" || parsed.Fragment != "" {
			logInvalidConnection(origins, "server.cache.url")
			return
		}
		if typeName := nestedString(values, "server.cache.type"); typeName != "redis" && typeName != "valkey" {
			setValue(values, "server.cache.type", "valkey")
		}
		setValue(values, "server.cache.tls", false)
		return
	}
	parsed, ok := parseConnectionURL(connection)
	if !ok || parsed.host == "" {
		logInvalidConnection(origins, "server.cache.url")
		return
	}
	resolvedType := ""
	switch parsed.scheme {
	case "redis", "rediss":
		resolvedType = "redis"
	case "valkey", "valkeys":
		resolvedType = "valkey"
	default:
		logInvalidConnection(origins, "server.cache.url")
		return
	}
	if configured := nestedString(values, "server.cache.type"); configured != resolvedType {
		slog.Warn("cache URL scheme selects a different type; using the scheme", "key", "server.cache.url", "configured_type", configured, "resolved_type", resolvedType)
		setValue(values, "server.cache.type", resolvedType)
	}
	secureScheme := parsed.scheme == "rediss" || parsed.scheme == "valkeys"
	setValue(values, "server.cache.tls", secureScheme)
	if option := parsed.query["tls"]; option != "" {
		if enabled, err := ParseBool(option, false); err == nil {
			setValue(values, "server.cache.tls", enabled)
		} else {
			logInvalidConnection(origins, "server.cache.url")
		}
	}
	if option := parsed.query["tls_skip_verify"]; option != "" {
		if skip, err := ParseBool(option, true); err == nil {
			setValue(values, "server.cache.tls_skip_verify", skip)
		} else {
			logInvalidConnection(origins, "server.cache.url")
		}
	}
	if parsed.query["tls_ca"] != "" || nestedString(values, "server.cache.tls_ca") != "" {
		setValue(values, "server.cache.tls", true)
		setValue(values, "server.cache.tls_skip_verify", false)
	}
}

type parsedConnectionURL struct {
	scheme string
	host   string
	query  map[string]string
}

func parseConnectionURL(value string) (parsedConnectionURL, bool) {
	separator := strings.Index(value, "://")
	if separator <= 0 {
		return parsedConnectionURL{}, false
	}
	scheme := strings.ToLower(value[:separator])
	rest := value[separator+3:]
	hostStart := 0
	if candidate := connectionUserInfoHostStart(rest); candidate >= 0 {
		hostStart = candidate
	}
	end := strings.IndexAny(rest[hostStart:], "/?#")
	if end < 0 {
		end = len(rest) - hostStart
	}
	hostPort := rest[hostStart : hostStart+end]
	host := hostPort
	if strings.HasPrefix(hostPort, "[") {
		closing := strings.IndexByte(hostPort, ']')
		if closing < 0 {
			return parsedConnectionURL{}, false
		}
		host = hostPort[1:closing]
		if suffix := hostPort[closing+1:]; suffix != "" {
			if !strings.HasPrefix(suffix, ":") || !validPortSuffix(suffix[1:]) {
				return parsedConnectionURL{}, false
			}
		}
	} else if strings.Count(hostPort, ":") == 1 {
		parts := strings.SplitN(hostPort, ":", 2)
		host = parts[0]
		if !validPortSuffix(parts[1]) {
			return parsedConnectionURL{}, false
		}
	} else if strings.Contains(hostPort, ":") {
		return parsedConnectionURL{}, false
	}
	if host == "" || (net.ParseIP(host) == nil && !regexp.MustCompile(`(?i)^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`).MatchString(host)) {
		return parsedConnectionURL{}, false
	}
	tail := rest[hostStart+end:]
	query := map[string]string{}
	if index := strings.IndexByte(tail, '?'); index >= 0 {
		raw := tail[index+1:]
		if hash := strings.IndexByte(raw, '#'); hash >= 0 {
			raw = raw[:hash]
		}
		for _, part := range strings.Split(raw, "&") {
			pair := strings.SplitN(part, "=", 2)
			if len(pair) == 2 {
				key, keyErr := url.QueryUnescape(pair[0])
				val, valErr := url.QueryUnescape(pair[1])
				if keyErr == nil && valErr == nil {
					query[strings.ToLower(key)] = val
				} else {
					query[strings.ToLower(pair[0])] = pair[1]
				}
			}
		}
	}
	return parsedConnectionURL{scheme: scheme, host: host, query: query}, true
}

func connectionUserInfoHostStart(rest string) int {
	for index := len(rest) - 1; index >= 0; index-- {
		if rest[index] != '@' {
			continue
		}
		start := index + 1
		end := strings.IndexAny(rest[start:], "/?#")
		if end < 0 {
			end = len(rest) - start
		}
		candidate := rest[start : start+end]
		if candidate == "" {
			continue
		}
		if strings.HasPrefix(candidate, "[") || !strings.ContainsAny(candidate, "@= ") {
			return start
		}
	}
	return -1
}

func validPortSuffix(value string) bool {
	port, err := strconv.Atoi(value)
	return err == nil && port >= 1 && port <= 65535
}

func logInvalidConnection(origins map[string]sourceInfo, path string) {
	origin := origins[path]
	log.Printf("WARN: invalid configuration in %s line %d key %s; use the URL form", origin.file, origin.line, path)
}

func isPrivateHost(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return isPrivateIP(ip)
	}
	addresses, err := net.LookupIP(host)
	if err != nil || len(addresses) == 0 {
		return false
	}
	for _, address := range addresses {
		if !isPrivateIP(address) {
			return false
		}
	}
	return true
}

func isPrivateIP(ip net.IP) bool {
	if ip.IsLoopback() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 10 || v4[0] == 172 && v4[1]&0xf0 == 16 || v4[0] == 192 && v4[1] == 168
	}
	return ip[0]&0xfe == 0xfc
}

func validPositiveDuration(value string) bool {
	duration, err := time.ParseDuration(value)
	return err == nil && duration > 0
}

func validPositiveSize(value string) bool {
	match := regexp.MustCompile(`(?i)^([1-9][0-9]*)(B|K|KB|KIB|M|MB|MIB|G|GB|GIB|T|TB|TIB)?$`).FindStringSubmatch(strings.TrimSpace(value))
	if len(match) != 3 {
		return false
	}
	amount, err := strconv.ParseUint(match[1], 10, 64)
	if err != nil {
		return false
	}
	unit := strings.ToUpper(match[2])
	multiplier := uint64(1)
	switch unit {
	case "K", "KIB":
		multiplier = 1024
	case "KB":
		multiplier = 1024
	case "M", "MIB":
		multiplier = 1024 * 1024
	case "MB":
		multiplier = 1024 * 1024
	case "G", "GIB":
		multiplier = 1024 * 1024 * 1024
	case "GB":
		multiplier = 1024 * 1024 * 1024
	case "T", "TB", "TIB":
		multiplier = 1024 * 1024 * 1024 * 1024
	}
	return amount <= ^uint64(0)/multiplier
}

func validateCompression(values, defaults map[string]any, origins map[string]sourceInfo) {
	value := mustValueAt(values, "server.compression.level")
	level, ok := value.(int)
	if !ok || level < 1 || level > 9 {
		resetInvalid(values, defaults, origins, "server.compression.level")
	}
}

func validateTrustedProxyAddresses(values, defaults map[string]any, origins map[string]sourceInfo) {
	items, ok := mustValueAt(values, "server.trusted_proxies.additional").([]any)
	if !ok {
		return
	}
	for index, item := range items {
		address, ok := item.(string)
		if !ok || !validProxyAddress(address) {
			log.Printf("WARN: invalid configuration value in %s line %d key server.trusted_proxies.additional[%d]; using default", origins["server.trusted_proxies.additional"].file, origins["server.trusted_proxies.additional"].line, index)
			setValue(values, "server.trusted_proxies.additional", cloneValue(mustValueAt(defaults, "server.trusted_proxies.additional")))
			return
		}
	}
}

func validProxyAddress(value string) bool {
	if net.ParseIP(value) != nil {
		return true
	}
	if _, _, err := net.ParseCIDR(value); err == nil {
		return true
	}
	return regexp.MustCompile(`(?i)^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`).MatchString(value)
}

func validatePositiveIntegers(values, defaults map[string]any, origins map[string]sourceInfo, prefix string) {
	mapping := mapAt(values, prefix)
	for key, value := range mapping {
		path := prefix + "." + key
		if nested, ok := value.(map[string]any); ok {
			validatePositiveIntegers(values, defaults, origins, path)
			_ = nested
			continue
		}
		if number, ok := value.(int); ok && number <= 0 {
			resetInvalid(values, defaults, origins, path)
		}
	}
}

func validateTracking(values, defaults map[string]any, origins map[string]sourceInfo) {
	typeName := nestedString(values, "server.tracking.type")
	id := nestedString(values, "server.tracking.id")
	trackingURL := nestedString(values, "server.tracking.url")
	validTypes := map[string]bool{"": true, "none": true, "google": true, "matomo": true, "piwik": true, "owa": true, "fathom": true, "plausible": true, "umami": true, "simple": true, "cloudflare": true}
	if !validTypes[typeName] {
		resetInvalid(values, defaults, origins, "server.tracking.type")
		return
	}
	validID := true
	switch typeName {
	case "google":
		validID, _ = regexp.MatchString(`^(UA-[0-9]+-[0-9]+|G-[A-Z0-9]+)$`, id)
	case "matomo", "piwik":
		_, err := strconv.Atoi(id)
		validID = err == nil
	case "owa", "fathom", "cloudflare":
		validID = id != ""
	case "plausible":
		validID = strings.Contains(id, ".") && !strings.ContainsAny(id, "/ :")
	case "umami":
		validID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`).MatchString(id)
	}
	if !validID {
		resetInvalid(values, defaults, origins, "server.tracking.id")
	}
	urlRequired := typeName == "matomo" || typeName == "piwik" || typeName == "owa" || typeName == "umami"
	if typeName == "fathom" || typeName == "plausible" {
		urlRequired = false
	}
	if (urlRequired && trackingURL == "") || (trackingURL != "" && !validAbsoluteHTTPURL(trackingURL)) {
		resetInvalid(values, defaults, origins, "server.tracking.url")
	}
}

func validAbsoluteHTTPURL(value string) bool {
	parsed, err := url.ParseRequestURI(value)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
}

func validateTypes(values, defaults map[string]any, origins map[string]sourceInfo, prefix string) {
	for key, expected := range defaults {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		actual, exists := valueAt(values, path)
		if !exists {
			continue
		}
		if expectedMap, ok := expected.(map[string]any); ok {
			_, valid := actual.(map[string]any)
			if !valid {
				resetInvalid(values, defaultValues(), origins, path)
				continue
			}
			validateTypes(values, expectedMap, origins, path)
			continue
		}
		if expectedBool, ok := expected.(bool); ok {
			if _, ok := actual.(bool); ok {
				continue
			}
			if text, ok := scalarString(actual); ok {
				parsed, parseErr := ParseBool(text, expectedBool)
				if parseErr != nil {
					resetInvalid(values, defaultValues(), origins, path)
					continue
				}
				setValue(values, path, parsed)
				continue
			}
			resetInvalid(values, defaultValues(), origins, path)
			continue
		}
		if path == "server.port" {
			if text, ok := scalarString(actual); ok {
				setValue(values, path, text)
				continue
			}
		}
		if path == "server.csrf.secure" {
			if value, ok := actual.(bool); ok {
				setValue(values, path, strconv.FormatBool(value))
				continue
			}
		}
		_, isExpectedString := expected.(string)
		if isExpectedString && (strings.HasPrefix(path, "server.restore.") || strings.HasPrefix(path, "server.import.")) {
			if number, ok := integerValue(actual); ok && number > 0 {
				setValue(values, path, strconv.FormatInt(int64(number), 10))
				continue
			}
		}
		if !sameConfigType(actual, expected) {
			resetInvalid(values, defaultValues(), origins, path)
		}
	}
}

func sameConfigType(value, expected any) bool {
	switch expected.(type) {
	case string:
		_, ok := value.(string)
		return ok
	case bool:
		_, ok := value.(bool)
		return ok
	case int, int64, uint64:
		switch value.(type) {
		case int, int64, uint64:
			return true
		default:
			return false
		}
	case []any:
		_, ok := value.([]any)
		return ok
	default:
		return true
	}
}

func resetInvalid(values, defaults map[string]any, origins map[string]sourceInfo, path string) {
	defaultValue, _ := valueAt(defaults, path)
	setValue(values, path, cloneValue(defaultValue))
	origin := origins[path]
	origin.invalid = true
	origins[path] = origin
}

func validateString(values, defaults map[string]any, origins map[string]sourceInfo, path string, valid func(string) bool) {
	value, exists := valueAt(values, path)
	if !exists {
		return
	}
	text, ok := scalarString(value)
	if ok && valid(text) {
		setValue(values, path, text)
		return
	}
	defaultValue, _ := valueAt(defaults, path)
	setValue(values, path, cloneValue(defaultValue))
	origin := origins[path]
	origin.invalid = true
	origins[path] = origin
}

func validListenAddress(value string) bool {
	if value == "" {
		return false
	}
	value = strings.Trim(value, "[]")
	return value == "localhost" || net.ParseIP(value) != nil
}

func validAPIVersion(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func normalizeMode(value string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "production", "prod":
		return "production", true
	case "development", "dev", "devel":
		return "development", true
	case "debug":
		return "debug", true
	default:
		return "", false
	}
}

func normalizeBaseURL(values, defaults map[string]any, origins map[string]sourceInfo) {
	value := nestedString(values, "server.baseurl")
	if value == "" {
		setValue(values, "server.baseurl", "/")
		return
	}
	normalized, err := paths.SafePath(value)
	if err != nil {
		resetInvalid(values, defaults, origins, "server.baseurl")
		return
	}
	if normalized == "" {
		setValue(values, "server.baseurl", "/")
		return
	}
	setValue(values, "server.baseurl", "/"+normalized)
}

func scalarString(value any) (string, bool) {
	switch typed := value.(type) {
	case string:
		return typed, true
	case int:
		return strconv.Itoa(typed), true
	case int64:
		return strconv.FormatInt(typed, 10), true
	case uint64:
		return strconv.FormatUint(typed, 10), true
	default:
		return "", false
	}
}

func substituteEnvironment(values map[string]any) map[string]any {
	result := cloneMap(values)
	var visit func(any) any
	visit = func(value any) any {
		switch typed := value.(type) {
		case string:
			return environmentReference.ReplaceAllStringFunc(typed, func(reference string) string {
				parts := environmentReference.FindStringSubmatch(reference)
				if value, exists := os.LookupEnv(parts[1]); exists {
					return value
				}
				return parts[2]
			})
		case map[string]any:
			for key, nested := range typed {
				typed[key] = visit(nested)
			}
		case []any:
			for index, nested := range typed {
				typed[index] = visit(nested)
			}
		}
		return value
	}
	return visit(result).(map[string]any)
}

func substituteEnvironmentWithOrigins(values map[string]any, origins map[string]sourceInfo) map[string]any {
	result := cloneMap(values)
	var visit func(any, string) any
	visit = func(value any, prefix string) any {
		switch typed := value.(type) {
		case string:
			used := []string{}
			resolved := environmentReference.ReplaceAllStringFunc(typed, func(reference string) string {
				parts := environmentReference.FindStringSubmatch(reference)
				if variable, exists := os.LookupEnv(parts[1]); exists {
					used = append(used, parts[1])
					return variable
				}
				return parts[2]
			})
			if len(used) == 0 {
				return resolved
			}
			sort.Strings(used)
			used = compactStrings(used)
			source := "envref:" + strings.Join(used, ",")
			origin := origins[prefix]
			if resolved == "" && !emptyConfigValueIsMeaningful(prefix) {
				if len(origin.stack) > 1 {
					previous := origin.stack[len(origin.stack)-2]
					origin.stack = origin.stack[:len(origin.stack)-1]
					origin.file, origin.line = previous.file, previous.line
					origins[prefix] = origin
					return visit(cloneValue(previous.value), prefix)
				} else {
					setValue(result, prefix, resolved)
				}
				origins[prefix] = origin
				return resolved
			}
			origin.stack = append(origin.stack, sourceValue{file: source, line: 0, value: resolved})
			origin.file, origin.line = source, 0
			origins[prefix] = origin
			return resolved
		case map[string]any:
			for key, nested := range typed {
				path := key
				if prefix != "" {
					path = prefix + "." + key
				}
				typed[key] = visit(nested, path)
			}
		case []any:
			for index, nested := range typed {
				typed[index] = visit(nested, prefix)
			}
		}
		return value
	}
	return visit(result, "").(map[string]any)
}

func compactStrings(values []string) []string {
	if len(values) < 2 {
		return values
	}
	result := values[:1]
	for _, value := range values[1:] {
		if value != result[len(result)-1] {
			result = append(result, value)
		}
	}
	return result
}

func migrateLegacyValues(values map[string]any) map[string]any {
	result := cloneMap(values)
	dnsProviderConflict := legacyDNSProviderConflict(result)
	move := func(oldPath, newPath string) {
		if value, ok := valueAt(result, oldPath); ok {
			if _, exists := valueAt(result, newPath); !exists {
				setValue(result, newPath, cloneValue(value))
			}
			deleteValue(result, oldPath)
		}
	}
	moveIfEmpty := func(oldPath, newPath string) {
		if value, ok := valueAt(result, oldPath); ok {
			if current, exists := valueAt(result, newPath); !exists || valueString(current) == "" {
				setValue(result, newPath, cloneValue(value))
			}
			deleteValue(result, oldPath)
		}
	}
	movePrefix := func(oldPrefix, newPrefix string) {
		if value, ok := valueAt(result, oldPrefix); ok {
			moveLegacyTree(result, oldPrefix, newPrefix, value)
			deleteValue(result, oldPrefix)
		}
	}
	moveContent := func(oldPath, newPath, format string, escape bool) {
		if value, ok := valueAt(result, oldPath); ok {
			if _, exists := valueAt(result, newPath); !exists {
				body := valueString(value)
				if escape {
					body = "<p>" + html.EscapeString(body) + "</p>"
				}
				setValue(result, newPath, map[string]any{"format": format, "body": body})
			}
			deleteValue(result, oldPath)
		}
	}
	move("server.logging.level", "server.logs.level")
	move("server.logging.access_format", "server.logs.access.format")
	movePrefix("server.logging", "server.logs")
	movePrefix("server.schedule", "server.scheduler")
	move("server.web.cookie_consent.message", "server.privacy.consent.message")
	move("server.web.cookie_consent.policy_url", "server.privacy.consent.policy.url")
	deleteValue(result, "server.web.cookie_consent.enabled")
	movePrefix("server.web", "web")
	movePrefix("server.security.hsts", "web.hsts")
	movePrefix("server.security.nel", "web.headers.nel")
	movePrefix("server.security.headers.clear_site_data", "web.headers.clear_site_data")
	movePrefix("server.security.csrf", "server.csrf")
	movePrefix("web.csrf", "server.csrf")
	move("server.security_headers.hsts", "web.hsts.enabled")
	move("server.security_headers.hsts_max_age", "web.hsts.max_age_seconds")
	moveIfEmpty("server.seo.default_title", "server.branding.title")
	moveIfEmpty("server.seo.default_description", "server.branding.description")
	move("server.seo.opengraph.image", "server.seo.og_image")
	moveIfEmpty("server.seo.twitter.site", "server.seo.twitter_handle")
	move("server.branding.logo_url", "server.branding.logo")
	move("server.branding.favicon_url", "server.branding.favicon")
	move("server.branding.primary_color", "web.ui.accent")
	moveContent("server.branding.footer_text", "server.branding.content.footer", "html", true)
	moveContent("web.footer.custom_html", "server.branding.content.footer", "html", false)
	moveContent("server.pages.about.content", "server.branding.content.about", "md", false)
	moveContent("server.pages.privacy.content", "server.branding.content.privacy", "md", false)
	moveContent("server.pages.terms.content", "server.branding.content.terms", "md", false)
	move("server.title", "server.branding.title")
	move("server.description", "server.branding.description")
	move("server.admin.email", "server.contact.admin.email")
	move("web.favicon_url", "server.branding.favicon")
	move("web.ui.logo", "server.branding.logo")
	move("web.ui.favicon", "server.branding.favicon")
	movePrefix("database", "server.database")
	if _, ok := valueAt(result, "server.database.type"); ok {
		move("server.database.type", "server.database.driver")
	}
	if primary, ok := valueAt(result, "server.database.primary"); ok {
		if primaryValues, ok := primary.(map[string]any); ok {
			for key, value := range primaryValues {
				if _, exists := valueAt(result, "server.database."+key); !exists {
					setValue(result, "server.database."+key, cloneValue(value))
				}
			}
		}
		deleteValue(result, "server.database.primary")
	}
	for _, path := range []string{"server.seo.enabled", "server.seo.sitemap.enabled", "server.seo.feed.enabled", "server.seo.opengraph.description", "server.branding.theme_color", "server.branding.source_code_url", "server.admin.path", "server.admin.password", "server.admin.token", "server.admin.username", "server.admin.two_factor", "server.rate_limit.enabled", "server.rate_limit.requests", "server.rate_limit.window", "server.scheduler.enabled", "server.maintenance_mode", "server.i18n.auto_detect", "server.i18n.rtl_languages", "server.i18n.show_selector", "server.i18n.translations_dir", "server.geoip.dir", "server.geoip.databases", "server.geoip.country_mode", "server.database.sqlite", "server.metrics.endpoint", "server.notifications.email_enabled", "server.notifications.webhook_enabled", "server.security.webhook_secret", "server.secret_key", "web.llms.enabled", "web.permissions_policy", "web.honor_dnt", "web.robots.ai_bots", "server.mcp", "server.privacy.content"} {
		deleteValue(result, path)
	}
	deleteValue(result, "server.security_headers")
	securityHeaders := mapAt(result, "server.security.headers")
	for key := range securityHeaders {
		if key != "clear_site_data" {
			delete(securityHeaders, key)
		}
	}
	if len(securityHeaders) == 0 {
		deleteValue(result, "server.security.headers")
	}
	if value, ok := valueAt(result, "server.ssl.dns01"); ok && !dnsProviderConflict {
		legacyDNS, _ := value.(map[string]any)
		if provider, exists := legacyDNS["provider"]; exists {
			setValueIfMissing(result, "server.ssl.letsencrypt.dns_provider", provider)
		}
		if _, hasEncrypted := legacyDNS["credentials_encrypted"]; !hasEncrypted {
			if credentials, exists := legacyDNS["credentials"]; exists {
				setValueIfMissing(result, "server.ssl.letsencrypt.dns_credentials", credentials)
			}
		}
	}
	if !dnsProviderConflict {
		move("server.ssl.letsencrypt.provider", "server.ssl.letsencrypt.dns_provider")
	}
	_ = migrateLegacyDNSCredentials(result)
	if _, exists := valueAt(result, "server.ssl.dns01.credentials_encrypted"); !exists {
		deleteValue(result, "server.ssl.dns01")
	}
	if _, exists := valueAt(result, "server.ssl.letsencrypt.credentials_encrypted"); !exists {
		deleteValue(result, "server.ssl.letsencrypt.credentials_encrypted")
	}
	for _, oldPath := range []string{"server.ssl.letsencrypt.validated_at", "server.ssl.letsencrypt.domain", "server.ssl.letsencrypt.domains"} {
		deleteValue(result, oldPath)
	}
	if https, ok := valueAt(result, "server.https_port"); ok {
		port := valueString(https)
		currentPort := valueString(mapAt(result, "server")["port"])
		_, currentPortErr := strconv.Atoi(currentPort)
		if currentPortErr == nil && !strings.Contains(currentPort, ",") {
			if parsed, err := strconv.Atoi(port); err == nil && parsed > 0 {
				setValue(result, "server.port", currentPort+","+port)
			}
		}
		deleteValue(result, "server.https_port")
	}
	if compress, ok := valueAt(result, "server.scheduler.tasks.log_rotation.compress"); ok {
		_, globalExists := valueAt(result, "server.logs.compress")
		_, auditExists := valueAt(result, "server.logs.audit.compress")
		if !globalExists && !auditExists {
			setValue(result, "server.logs.compress", cloneValue(compress))
		}
		deleteValue(result, "server.scheduler.tasks.log_rotation.compress")
	}
	migrateSchedulerTasks(result)
	return result
}

func legacyDNSProviderConflict(values map[string]any) bool {
	legacy, legacyExists := valueAt(values, "server.ssl.dns01.provider")
	alternate, alternateExists := valueAt(values, "server.ssl.letsencrypt.provider")
	_, canonicalExists := valueAt(values, "server.ssl.letsencrypt.dns_provider")
	return legacyExists && alternateExists && !canonicalExists && !reflect.DeepEqual(legacy, alternate)
}

type dnsProviderLayerState struct {
	hasDNS01     bool
	dns01        any
	hasLets      bool
	lets         any
	hasCanonical bool
	canonical    any
}

func (state *dnsProviderLayerState) observe(values map[string]any) {
	runtime := canonicalConfigValuesToRuntime(cloneMap(values))
	if value, ok := valueAt(runtime, "server.ssl.dns01.provider"); ok {
		state.hasDNS01 = true
		state.dns01 = cloneValue(value)
	}
	if value, ok := valueAt(runtime, "server.ssl.letsencrypt.provider"); ok {
		state.hasLets = true
		state.lets = cloneValue(value)
	}
	if value, ok := valueAt(runtime, "server.ssl.letsencrypt.dns_provider"); ok {
		state.hasCanonical = true
		state.canonical = cloneValue(value)
	}
}

func (state dnsProviderLayerState) conflicts() bool {
	return !state.hasCanonical && state.hasDNS01 && state.hasLets && !reflect.DeepEqual(state.dns01, state.lets)
}

func hasLegacyDNSProviderAlias(values map[string]any) bool {
	_, hasDNS01 := valueAt(values, "server.ssl.dns01.provider")
	_, hasLets := valueAt(values, "server.ssl.letsencrypt.provider")
	return hasDNS01 || hasLets
}

func hasLegacyDNSCredentials(values map[string]any) bool {
	_, hasDNS01 := valueAt(values, "server.ssl.dns01.credentials_encrypted")
	_, hasLets := valueAt(values, "server.ssl.letsencrypt.credentials_encrypted")
	return hasDNS01 || hasLets
}

func removeLegacyDNSProviderAliases(values map[string]any) {
	deleteValue(values, "server.ssl.dns01.provider")
	deleteValue(values, "server.ssl.letsencrypt.provider")
}

func migrateLegacyValuesForDNSState(values map[string]any, state dnsProviderLayerState) map[string]any {
	if state.hasCanonical {
		removeLegacyDNSProviderAliases(values)
		return migrateLegacyValues(values)
	}
	if !state.conflicts() {
		return migrateLegacyValues(values)
	}
	legacyValues := map[string]any{}
	for _, path := range []string{"server.ssl.dns01.provider", "server.ssl.letsencrypt.provider"} {
		if value, exists := valueAt(values, path); exists {
			legacyValues[path] = cloneValue(value)
			deleteValue(values, path)
		}
	}
	result := migrateLegacyValues(values)
	deleteValue(result, "server.ssl.letsencrypt.dns_provider")
	for path, value := range legacyValues {
		setValue(result, path, value)
	}
	return result
}

func migrateLegacyValuesForDNSStateAndCredentials(values map[string]any, state dnsProviderLayerState, credentialsBlocked bool) map[string]any {
	if !credentialsBlocked {
		return migrateLegacyValuesForDNSState(values, state)
	}
	result := cloneMap(values)
	legacy := map[string]any{}
	for _, path := range []string{"server.ssl.dns01.credentials_encrypted", "server.ssl.letsencrypt.credentials_encrypted"} {
		if value, exists := valueAt(result, path); exists {
			legacy[path] = cloneValue(value)
			deleteValue(result, path)
		}
	}
	result = migrateLegacyValuesForDNSState(result, state)
	for path, value := range legacy {
		setValue(result, path, value)
	}
	return result
}

func legacyDNSCredentialMigrationError(values map[string]any) error {
	if !hasLegacyDNSCredentials(values) {
		return nil
	}
	if legacyDNSProviderConflict(values) {
		return errors.New("DNS provider aliases conflict")
	}
	pending := map[string]struct{}{}
	for _, legacyPath := range []string{"server.ssl.dns01.credentials_encrypted", "server.ssl.letsencrypt.credentials_encrypted"} {
		if _, exists := valueAt(values, legacyPath); !exists {
			continue
		}
		provider, exists := valueAt(values, "server.ssl.letsencrypt.dns_provider")
		if !exists {
			provider, exists = valueAt(values, "server.ssl.dns01.provider")
		}
		providerID, validType := provider.(string)
		if !exists || !validType || !regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(providerID) {
			return errors.New("DNS provider is missing or invalid")
		}
		encoded, validType := valueAt(values, legacyPath)
		ciphertext, validString := encoded.(string)
		if !validType || !validString || !strings.HasPrefix(ciphertext, "enc:v1:") {
			return errors.New("legacy DNS credentials are not enc:v1 data")
		}
		key, err := decodeEncryptionKey(nestedString(values, "server.security.encryption_key"))
		if err != nil {
			return errors.New("security encryption key is unavailable")
		}
		plaintext, err := decryptCredential(key, strings.TrimPrefix(ciphertext, "enc:v1:"))
		if err != nil {
			return errors.New("legacy DNS credentials could not be decrypted")
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(plaintext), &decoded); err != nil || decoded == nil {
			return errors.New("legacy DNS credentials are not a JSON object")
		}
		for name, raw := range decoded {
			if !regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`).MatchString(name) {
				return errors.New("legacy DNS credential name is invalid")
			}
			if _, ok := raw.(string); !ok {
				return errors.New("legacy DNS credential value is not a string")
			}
			if _, exists := valueAt(values, "server.ssl.letsencrypt.dns_credentials."+name); exists {
				return errors.New("legacy DNS credential collides with a canonical credential")
			}
			if _, exists := pending[name]; exists {
				return errors.New("legacy DNS credential aliases collide")
			}
			pending[name] = struct{}{}
		}
	}
	return nil
}

func migrateLegacyDNSCredentials(values map[string]any) error {
	if err := legacyDNSCredentialMigrationError(values); err != nil {
		return err
	}
	for _, legacyPath := range []string{"server.ssl.dns01.credentials_encrypted", "server.ssl.letsencrypt.credentials_encrypted"} {
		raw, exists := valueAt(values, legacyPath)
		if !exists {
			continue
		}
		key, _ := decodeEncryptionKey(nestedString(values, "server.security.encryption_key"))
		encoded := strings.TrimPrefix(valueString(raw), "enc:v1:")
		plaintext, _ := decryptCredential(key, encoded)
		decoded := map[string]any{}
		_ = json.Unmarshal([]byte(plaintext), &decoded)
		for name, value := range decoded {
			setValue(values, "server.ssl.letsencrypt.dns_credentials."+name, cloneValue(value))
		}
		deleteValue(values, legacyPath)
	}
	return nil
}

func moveLegacyTree(values map[string]any, oldPath, newPath string, raw any) {
	if mapping, ok := raw.(map[string]any); ok && len(mapping) > 0 {
		if newPath == "server.branding.tagline" || newPath == "server.branding.description" || strings.HasPrefix(newPath, "server.branding.content.") && strings.HasSuffix(newPath, ".body") {
			if _, exists := valueAt(values, newPath); !exists {
				setValue(values, newPath, cloneValue(raw))
			}
			return
		}
		for key, value := range mapping {
			moveLegacyTree(values, oldPath+"."+key, newPath+"."+key, value)
		}
		return
	}
	parts := strings.Split(newPath, ".")
	if len(parts) > 4 {
		newPath = strings.Join(parts[:3], ".") + "." + strings.Join(parts[3:], "_")
	}
	if _, exists := valueAt(values, newPath); !exists {
		setValue(values, newPath, cloneValue(raw))
	}
}

func importLegacySecurityValues(values map[string]any) error {
	migrations := map[string]string{
		"server.security.installation_secret":                  "installation_secret",
		"server.security.installation_secret_previous":         "installation_secret_previous",
		"server.security.installation_secret_previous_expires": "installation_secret_previous_until",
		"server.security.encryption_key_previous":              "encryption_key_previous",
		"server.security.encryption_key_previous_expires":      "encryption_key_previous_until",
	}
	pending := map[string]any{}
	for configKey, databaseKey := range migrations {
		if value, exists := valueAt(values, configKey); exists {
			pending[databaseKey] = substituteEnvironment(map[string]any{"value": value})["value"]
		}
	}
	if len(pending) == 0 {
		return nil
	}
	legacySecretMu.RLock()
	importer := importLegacySecret
	legacySecretMu.RUnlock()
	if importer == nil {
		return errors.New("legacy security secrets require the app_secrets database importer")
	}
	for name, value := range pending {
		if err := importer(name, value); err != nil {
			return fmt.Errorf("import legacy security secret %s: %w", name, err)
		}
	}
	for configKey := range migrations {
		deleteValue(values, configKey)
	}
	return nil
}

func migrateSchedulerTasks(values map[string]any) {
	tasks, ok := valueAt(values, "server.scheduler.tasks")
	if !ok {
		return
	}
	taskMap, ok := tasks.(map[string]any)
	if !ok {
		return
	}
	defaults := mapAt(defaultValues(), "server.scheduler.tasks")
	for name, rawTask := range taskMap {
		current, ok := rawTask.(map[string]any)
		if !ok {
			delete(taskMap, name)
			continue
		}
		for key := range current {
			if key != "enabled" && key != "schedule" && key != "retry_on_fail" && key != "retry_delay" && key != "timeout" {
				delete(current, key)
			}
		}
		if defaultTask, exists := defaults[name]; exists && reflect.DeepEqual(current, defaultTask) {
			delete(taskMap, name)
		}
	}
}

func activeDropInDir(configDir string) string {
	current := filepath.Join(configDir, "server.d")
	if info, err := os.Stat(current); err == nil && info.IsDir() {
		return current
	}
	legacy := filepath.Join(configDir, "yaml.d")
	if info, err := os.Stat(legacy); err == nil && info.IsDir() {
		return legacy
	}
	return current
}

func migrateDropInDirectory(path string) error {
	dir := filepath.Dir(path)
	current := filepath.Join(dir, "server.d")
	legacy := filepath.Join(dir, "yaml.d")
	_, currentErr := os.Lstat(current)
	currentInfo, _ := os.Lstat(current)
	legacyInfo, legacyErr := os.Lstat(legacy)
	if currentErr == nil {
		if currentInfo.Mode()&os.ModeSymlink == 0 && !currentInfo.IsDir() {
			return fmt.Errorf("server.d must be a directory")
		}
		if legacyErr == nil {
			log.Printf("WARN: ignoring legacy yaml.d because server.d exists")
		}
		return nil
	}
	if !errors.Is(currentErr, os.ErrNotExist) || legacyErr != nil {
		return nil
	}
	if legacyInfo.Mode()&os.ModeSymlink == 0 && !legacyInfo.IsDir() {
		return fmt.Errorf("legacy yaml.d must be a directory")
	}
	if err := os.Rename(legacy, current); err != nil {
		log.Printf("WARN: reading legacy yaml.d as server.d: %v", err)
		return nil
	}
	return nil
}

func migrateConfigLayout(path string) error {
	secretPath := filepath.Join(filepath.Dir(path), "secrets.yml")
	dropIns, err := configDropIns(activeDropInDir(filepath.Dir(path)))
	if err != nil {
		return err
	}
	dnsState := dnsProviderLayerState{}
	for _, file := range append([]string{path}, dropIns...) {
		parsed, readErr := readConfigFile(file)
		if readErr == nil {
			dnsState.observe(parsed.values)
		}
	}
	existingSecretFileValues := map[string]any{}
	existingSecrets := map[string]any{}
	secretData, secretReadErr := os.ReadFile(secretPath)
	if secretReadErr == nil {
		parsed, err := readConfigFile(secretPath)
		if err != nil {
			return fmt.Errorf("read secrets file before migration: %w", err)
		}
		existingSecretFileValues = cloneMap(parsed.values)
		existingSecrets = canonicalConfigValuesToRuntime(cloneMap(parsed.values))
		existingSecrets = migrateLegacyValues(existingSecrets)
		filterSecretConfig(existingSecrets, "", parsed.lines, secretPath)
	} else if !errors.Is(secretReadErr, os.ErrNotExist) {
		return fmt.Errorf("read secrets file before migration: %w", secretReadErr)
	}
	migratedSecrets := map[string]any{}
	type fileChange struct {
		path   string
		data   []byte
		values map[string]any
	}
	changes := []fileChange{}
	process := func(file string) error {
		if file != path {
			if info, linkErr := os.Lstat(file); linkErr == nil && info.Mode()&os.ModeSymlink != 0 {
				return nil
			}
		}
		if file != path {
			resolved, resolveErr := resolveDropIn(activeDropInDir(filepath.Dir(path)), file)
			if resolveErr != nil {
				return resolveErr
			}
			file = resolved
		}
		originalData, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		parsed, err := readConfigFile(file)
		if err != nil {
			return nil
		}
		values := canonicalConfigValuesToRuntime(cloneMap(parsed.values))
		parsed.lines = canonicalConfigLinesToRuntime(parsed.lines)
		applyMigrationEncryptionKey(values, existingSecrets)
		if dnsState.hasCanonical {
			removeLegacyDNSProviderAliases(values)
		}
		if dnsState.conflicts() && (hasLegacyDNSProviderAlias(values)) {
			if err := migrationBackupWriter(file+".bak", originalData); err != nil {
				return err
			}
			return nil
		}
		if legacyDNSProviderConflict(values) {
			if err := migrationBackupWriter(file+".bak", originalData); err != nil {
				return err
			}
			return nil
		}
		if legacyDNSCredentialMigrationError(values) != nil {
			if err := migrationBackupWriter(file+".bak", originalData); err != nil {
				return err
			}
			return nil
		}
		values = migrateLegacyValues(values)
		if err := importLegacySecurityValues(values); err != nil {
			return err
		}
		moved := extractSecretValues(values, "")
		if len(moved) > 0 {
			migratedSecrets = mergeValues(migratedSecrets, moved, defaultValues(), "", map[string]sourceInfo{}, nil, file)
		}
		canonicalValues := runtimeConfigValuesToCanonical(values)
		if !reflect.DeepEqual(parsed.values, canonicalValues) {
			changes = append(changes, fileChange{path: file, data: originalData, values: canonicalValues})
		}
		return nil
	}
	if err := process(path); err != nil {
		return err
	}
	for _, file := range dropIns {
		if err := process(file); err != nil {
			return err
		}
	}
	normalizedSecretFileValues := runtimeConfigValuesToCanonical(canonicalConfigValuesToRuntime(existingSecretFileValues))
	secretChange := len(migratedSecrets) > 0 || !reflect.DeepEqual(existingSecretFileValues, normalizedSecretFileValues)
	if secretChange {
		mergedSecretValues := mergeValues(migratedSecrets, existingSecrets, defaultValues(), "", map[string]sourceInfo{}, nil, secretPath)
		if err := encryptDNSCredentialsForSecrets(mergedSecretValues); err != nil {
			return fmt.Errorf("encrypt migrated DNS credentials before writing secrets: %w", err)
		}
		canonicalMergedSecretValues := runtimeConfigValuesToCanonical(mergedSecretValues)
		secrets := cloneMap(normalizedSecretFileValues)
		for key, value := range canonicalMergedSecretValues {
			setValue(secrets, key, cloneValue(value))
		}
		changes = append([]fileChange{{path: secretPath, data: secretData, values: secrets}}, changes...)
	}
	for _, change := range changes {
		if change.path == secretPath && errors.Is(secretReadErr, os.ErrNotExist) {
			continue
		}
		if err := migrationBackupWriter(change.path+".bak", change.data); err != nil {
			return err
		}
	}
	for _, change := range changes {
		parsed := parsedFile{values: map[string]any{}, lines: map[string]int{}}
		if change.path != secretPath || !errors.Is(secretReadErr, os.ErrNotExist) {
			var err error
			parsed, err = readConfigFile(change.path)
			if err != nil {
				return fmt.Errorf("read config file before migration rewrite: %w", err)
			}
		}
		if err := writeConfigPreservingComments(change.path, change.data, parsed.values, change.values); err != nil {
			return err
		}
	}
	return nil
}

func applyMigrationEncryptionKey(values, secrets map[string]any) {
	if key, exists := valueAt(secrets, "server.security.encryption_key"); exists {
		setValue(values, "server.security.encryption_key", cloneValue(key))
	}
}

func encryptDNSCredentialsForSecrets(values map[string]any) error {
	credentials, exists := valueAt(values, "server.ssl.letsencrypt.dns_credentials")
	if !exists || credentials == nil {
		return nil
	}
	fields, ok := credentials.(map[string]any)
	if !ok {
		return errors.New("DNS credentials must be a flat map")
	}
	key, err := decodeEncryptionKey(nestedString(values, "server.security.encryption_key"))
	if err != nil {
		return errors.New("security encryption key is unavailable")
	}
	encrypted := map[string]any{}
	for name, raw := range fields {
		value, ok := raw.(string)
		if !ok {
			return errors.New("DNS credential values must be strings")
		}
		if value == "" || strings.HasPrefix(value, "enc:v1:") {
			encrypted[name] = value
			continue
		}
		ciphertext, err := encryptCredential(key, value)
		if err != nil {
			return errors.New("DNS credential encryption failed")
		}
		encrypted[name] = "enc:v1:" + ciphertext
	}
	setValue(values, "server.ssl.letsencrypt.dns_credentials", encrypted)
	return nil
}

func writeConfigPreservingComments(path string, original []byte, before, after map[string]any) error {
	var document yaml.Node
	if len(original) > 0 {
		if err := yaml.Unmarshal(original, &document); err != nil {
			return err
		}
	} else {
		root, err := orderedYAMLNode(after)
		if err != nil {
			return err
		}
		document = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}}
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return errors.New("configuration root must be a mapping")
	}
	comments := map[string]yamlComment{}
	collectLegacyComments(document.Content[0], before, after, "", comments)
	if err := syncYAMLMapping(document.Content[0], before, after); err != nil {
		return err
	}
	applyLegacyComments(document.Content[0], comments)
	content, err := yaml.Marshal(&document)
	if err != nil {
		return err
	}
	return writeAtomic(path, content, 0600)
}

type yamlComment struct {
	head string
	line string
	foot string
}

func collectLegacyComments(node *yaml.Node, before, after map[string]any, prefix string, comments map[string]yamlComment) {
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		key := keyNode.Value
		oldValue, existedBefore := before[key]
		newValue, existsAfter := after[key]
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		oldMap, oldIsMap := oldValue.(map[string]any)
		newMap, newIsMap := newValue.(map[string]any)
		target := legacyCommentTarget(path)
		if target != "" && (!existsAfter || (newIsMap && len(newMap) == 0)) {
			mergeLegacyComment(comments, target, keyNode, valueNode)
			if oldIsMap && valueNode.Kind == yaml.MappingNode {
				collectRenamedLegacyComments(valueNode, oldMap, path, comments)
			}
			continue
		}
		if existedBefore && oldIsMap && newIsMap && valueNode.Kind == yaml.MappingNode {
			collectLegacyComments(valueNode, oldMap, newMap, path, comments)
		}
	}
}

func collectRenamedLegacyComments(node *yaml.Node, before map[string]any, prefix string, comments map[string]yamlComment) {
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		path := keyNode.Value
		if prefix != "" {
			path = prefix + "." + keyNode.Value
		}
		if target := legacyCommentTarget(path); target != "" {
			mergeLegacyComment(comments, target, keyNode, valueNode)
		}
		if nested, ok := before[keyNode.Value].(map[string]any); ok && valueNode.Kind == yaml.MappingNode {
			collectRenamedLegacyComments(valueNode, nested, path, comments)
		}
	}
}

func mergeLegacyComment(comments map[string]yamlComment, target string, keyNode, valueNode *yaml.Node) {
	comment := comments[target]
	if keyNode != nil {
		comment.head = appendComment(comment.head, keyNode.HeadComment)
		comment.line = appendComment(comment.line, keyNode.LineComment)
		comment.foot = appendComment(comment.foot, keyNode.FootComment)
	}
	if valueNode != nil {
		comment.head = appendComment(comment.head, valueNode.HeadComment)
		comment.line = appendComment(comment.line, valueNode.LineComment)
		comment.foot = appendComment(comment.foot, valueNode.FootComment)
	}
	comments[target] = comment
}

func appendComment(current, addition string) string {
	if addition == "" {
		return current
	}
	if current == "" {
		return addition
	}
	return current + "\n" + addition
}

func applyLegacyComments(root *yaml.Node, comments map[string]yamlComment) {
	for path, comment := range comments {
		keyNode := configYAMLKeyNode(root, path)
		if keyNode == nil {
			continue
		}
		keyNode.HeadComment = appendComment(comment.head, keyNode.HeadComment)
		keyNode.FootComment = appendComment(keyNode.FootComment, comment.foot)
		if valueNode := configYAMLValueNode(root, path); valueNode != nil {
			valueNode.LineComment = appendComment(valueNode.LineComment, comment.line)
		}
	}
}

func configYAMLKeyNode(root *yaml.Node, dotted string) *yaml.Node {
	node := root
	parts := strings.Split(dotted, ".")
	for index, part := range parts {
		if node == nil || node.Kind != yaml.MappingNode {
			return nil
		}
		for position := 0; position+1 < len(node.Content); position += 2 {
			if node.Content[position].Value != part {
				continue
			}
			if index == len(parts)-1 {
				return node.Content[position]
			}
			node = node.Content[position+1]
			break
		}
	}
	return nil
}

func configYAMLValueNode(root *yaml.Node, dotted string) *yaml.Node {
	node := root
	parts := strings.Split(dotted, ".")
	for index, part := range parts {
		if node == nil || node.Kind != yaml.MappingNode {
			return nil
		}
		var value *yaml.Node
		for position := 0; position+1 < len(node.Content); position += 2 {
			if node.Content[position].Value == part {
				value = node.Content[position+1]
				break
			}
		}
		if index == len(parts)-1 {
			return value
		}
		node = value
	}
	return nil
}

func legacyCommentTarget(path string) string {
	exact := map[string]string{
		"server.logging.access_format":                 "log.access.type",
		"server.logging.level":                         "log.level",
		"server.web.cookie_consent.message":            "server.privacy.consent.message",
		"server.web.cookie_consent.policy_url":         "server.privacy.consent.policy.url",
		"server.security_headers.hsts":                 "web.hsts.enabled",
		"server.security_headers.hsts_max_age":         "web.hsts.max_age_seconds",
		"server.security_headers.hsts_max_age_seconds": "web.hsts.max_age_seconds",
		"server.logging":                               "log",
		"server.schedule":                              "server.scheduler.tasks",
		"server.web":                                   "web",
		"server.security_headers":                      "web.headers",
		"database.type":                                "server.database.driver",
		"database.primary.type":                        "server.database.driver",
		"server.seo.default_title":                     "server.branding.title",
		"server.seo.default_description":               "server.branding.description",
		"server.seo.opengraph.image":                   "server.seo.og_image",
		"server.seo.twitter.site":                      "server.seo.twitter_handle",
		"server.branding.logo_url":                     "server.branding.logo",
		"server.branding.favicon_url":                  "server.branding.favicon",
		"server.branding.primary_color":                "web.ui.accent",
		"server.branding.footer_text":                  "server.branding.content.footer.body",
		"web.footer.custom_html":                       "server.branding.content.footer.body",
		"server.pages.about.content":                   "server.branding.content.about.body",
		"server.pages.privacy.content":                 "server.branding.content.privacy.body",
		"server.pages.terms.content":                   "server.branding.content.terms.body",
		"server.title":                                 "server.branding.title",
		"server.description":                           "server.branding.description",
		"server.admin.email":                           "server.contact.admin.email",
		"web.favicon_url":                              "server.branding.favicon",
		"web.ui.favicon":                               "server.branding.favicon",
		"web.ui.logo":                                  "server.branding.logo",
		"server.https_port":                            "server.port",
		"server.ssl.dns01.provider":                    "server.ssl.letsencrypt.dns_provider",
		"server.ssl.letsencrypt.provider":              "server.ssl.letsencrypt.dns_provider",
		"server.ssl.dns01.credentials_encrypted":       "server.ssl.letsencrypt.dns_credentials",
		"server.ssl.letsencrypt.credentials_encrypted": "server.ssl.letsencrypt.dns_credentials",
	}
	if target, ok := exact[path]; ok {
		return target
	}
	prefixes := [][2]string{
		{"server.logging.", "log."},
		{"server.schedule.", "server.scheduler.tasks."},
		{"server.web.", "web."},
		{"server.security.hsts.", "web.hsts."},
		{"server.security.nel.", "web.headers.nel."},
		{"server.security.headers.clear_site_data.", "web.headers.clear_site_data."},
		{"server.security.csrf.", "server.csrf."},
		{"web.csrf.", "server.csrf."},
		{"server.security.hsts", "web.hsts"},
		{"server.security.nel", "web.headers.nel"},
		{"server.security.headers.clear_site_data", "web.headers.clear_site_data"},
		{"server.security.csrf", "server.csrf"},
		{"web.csrf", "server.csrf"},
		{"server.web", "web"},
		{"database.primary.", "server.database."},
		{"database.", "server.database."},
		{"server.seo.opengraph.", "server.seo."},
		{"server.branding.", "server.branding."},
		{"web.ui.", "web.ui."},
		{"web.", "web."},
	}
	for _, pair := range prefixes {
		if strings.HasPrefix(path, pair[0]) {
			suffix := strings.TrimPrefix(path, pair[0])
			if pair[0] == "database." && suffix == "type" {
				suffix = "driver"
			}
			if pair[0] == "server.schedule." {
				suffix += ".schedule"
			}
			return pair[1] + suffix
		}
	}
	legacy := map[string]any{}
	setValue(legacy, path, true)
	canonical := runtimeConfigValuesToCanonical(canonicalConfigValuesToRuntime(legacy))
	var target string
	var find func(map[string]any, string)
	find = func(values map[string]any, prefix string) {
		for key, value := range values {
			candidate := key
			if prefix != "" {
				candidate = prefix + "." + key
			}
			if value == true {
				target = candidate
				return
			}
			if nested, ok := value.(map[string]any); ok {
				find(nested, candidate)
			}
		}
	}
	find(canonical, "")
	if target != path {
		return target
	}
	return ""
}

func syncYAMLMapping(node *yaml.Node, before, after map[string]any) error {
	if node.Kind != yaml.MappingNode {
		return errors.New("configuration value must be a mapping")
	}
	for index := 0; index+1 < len(node.Content); {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		key := keyNode.Value
		oldValue, existedBefore := before[key]
		newValue, existsAfter := after[key]
		if !existsAfter {
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			continue
		}
		if existedBefore && reflect.DeepEqual(oldValue, newValue) {
			index += 2
			continue
		}
		oldMap, oldIsMap := oldValue.(map[string]any)
		newMap, newIsMap := newValue.(map[string]any)
		if existedBefore && oldIsMap && newIsMap && valueNode.Kind == yaml.MappingNode {
			if err := syncYAMLMapping(valueNode, oldMap, newMap); err != nil {
				return err
			}
			index += 2
			continue
		}
		encoded, err := orderedYAMLNode(newValue)
		if err != nil {
			return err
		}
		copyYAMLComments(encoded, valueNode)
		node.Content[index+1] = encoded
		index += 2
	}
	missing := make([]string, 0, len(after))
	for key := range after {
		if _, exists := before[key]; !exists && configYAMLMappingValue(node, key) == nil {
			missing = append(missing, key)
		}
	}
	sort.Slice(missing, func(i, j int) bool {
		left, right := configKeyOrder(missing[i]), configKeyOrder(missing[j])
		if left != right {
			return left < right
		}
		return missing[i] < missing[j]
	})
	for _, key := range missing {
		valueNode, err := orderedYAMLNode(after[key])
		if err != nil {
			return err
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, valueNode)
	}
	return nil
}

func configYAMLMappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == key {
			return node.Content[index+1]
		}
	}
	return nil
}

func copyYAMLComments(target, source *yaml.Node) {
	target.HeadComment = source.HeadComment
	target.LineComment = source.LineComment
	target.FootComment = source.FootComment
}

func extractSecretValues(values map[string]any, prefix string) map[string]any {
	extracted := map[string]any{}
	for key, value := range values {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if isSecretPath(path, value) {
			setValue(extracted, path, cloneValue(value))
			delete(values, key)
			continue
		}
		if nested, ok := value.(map[string]any); ok {
			moved := extractSecretValues(nested, path)
			if len(moved) > 0 {
				extracted = mergeValues(extracted, moved, defaultValues(), "", map[string]sourceInfo{}, nil, "")
			}
			if len(nested) == 0 {
				delete(values, key)
			}
		}
	}
	return extracted
}

func isSecretPath(path string, value any) bool {
	for _, key := range []string{"server.token", "security.encryption_key", "security.encryption_key_version", "security.webhook_secret", "notify.email.smtp_password", "cache.password", "db.password", "db.token", "page.contact.captcha_secret_key", "ssl.letsencrypt.dns_credentials", "metrics.prometheus.token", "metrics.grafana.token", "metrics.loki.token.pull", "metrics.loki.token.push", "metrics.loki.username", "metrics.loki.password", "data.cve.api_key", "backup.encryption.password", "server.security.encryption_key", "server.security.encryption_key_version", "server.security.webhook_secret", "server.notifications.email.smtp.password", "server.cache.password", "server.database.password", "server.database.token", "server.pages.contact.captcha_secret_key", "server.ssl.letsencrypt.dns_credentials", "server.metrics.auth.tokens.prometheus", "server.metrics.auth.tokens.grafana", "server.metrics.auth.tokens.loki", "server.logs.remote.loki.auth.bearer_token", "server.logs.remote.loki.auth.username", "server.logs.remote.loki.auth.password", "server.backup.encryption_password"} {
		if path == key || strings.HasPrefix(path, key+".") {
			return true
		}
	}
	if path == "server.database.url" || path == "server.cache.url" || path == "db.url" || path == "cache.url" {
		text, _ := value.(string)
		return strings.Contains(text, "${") || hasURLCredential(text)
	}
	return strings.HasPrefix(path, "server.metrics.auth.tokens.") || strings.HasPrefix(path, "metrics.") && strings.HasSuffix(path, ".token") || (strings.Contains(path, ".webhooks.") && !strings.HasSuffix(path, ".webhooks")) || strings.Contains(path, ".webhooks_") || strings.HasSuffix(path, "_webhooks_secret")
}

func hasURLCredential(value string) bool {
	parsed, ok := parseConnectionURL(value)
	if ok && connectionUserInfoHostStart(value[strings.Index(value, "://")+3:]) >= 0 {
		return true
	}
	if question := strings.IndexByte(value, '?'); question >= 0 {
		rawQuery := value[question+1:]
		if hash := strings.IndexByte(rawQuery, '#'); hash >= 0 {
			rawQuery = rawQuery[:hash]
		}
		for _, option := range strings.Split(rawQuery, "&") {
			pair := strings.SplitN(option, "=", 2)
			if len(pair) == 2 && pair[1] != "" {
				name, err := url.QueryUnescape(pair[0])
				if err != nil {
					name = pair[0]
				}
				switch strings.ToLower(name) {
				case "password", "pwd", "token", "authtoken":
					return true
				}
			}
		}
	}
	if ok {
		for _, name := range []string{"password", "pwd", "token", "authtoken"} {
			if parsed.query[name] != "" {
				return true
			}
		}
	}
	return false
}

func configFromValues(values map[string]any, sources []string, originMaps ...map[string]sourceInfo) *Config {
	cloned := cloneMap(values)
	cfg := &Config{Values: cloned, Sources: append([]string(nil), sources...)}
	var origins map[string]sourceInfo
	if len(originMaps) > 0 {
		origins = originMaps[0]
	}
	cfg.ValueSources = valueSourcesFor(cloned, origins)
	server := mapAt(cloned, "server")
	cfg.Server.Port = valueString(server["port"])
	cfg.Server.FQDN = valueString(server["fqdn"])
	cfg.Server.Address = valueString(server["address"])
	cfg.Server.Mode = valueString(server["mode"])
	cfg.Server.APIVersion = valueString(server["api_version"])
	cfg.Server.BaseURL = valueString(server["baseurl"])
	cfg.Server.PIDFile = valueBool(server["pidfile"])
	cfg.Server.Daemonize = valueBool(server["daemonize"])
	cfg.Server.Metrics = decodeMetrics(mapAt(cloned, "server.metrics"))
	cfg.Server.Logging.Level = nestedString(cloned, "server.logs.level")
	cfg.Server.Logging.AccessFormat = nestedString(cloned, "server.logs.access.format")
	cfg.Server.Database = mapAt(cloned, "server.database")
	cfg.Server.Cache = mapAt(cloned, "server.cache")
	cfg.Server.SSL = mapAt(cloned, "server.ssl")
	cfg.Server.Limits = mapAt(cloned, "server.limits")
	cfg.Server.Compression = mapAt(cloned, "server.compression")
	cfg.Server.TrustedProxy = mapAt(cloned, "server.trusted_proxies")
	cfg.Server.CORS = mapAt(cloned, "server.cors")
	cfg.Server.CSRF = mapAt(cloned, "server.csrf")
	cfg.Server.URLDetection = mapAt(cloned, "server.url_detection")
	cfg.Server.Healthz = mapAt(cloned, "server.healthz")
	cfg.Server.Tor = mapAt(cloned, "server.tor")
	cfg.Server.I2P = mapAt(cloned, "server.i2p")
	cfg.Server.Branding = mapAt(cloned, "server.branding")
	cfg.Server.SEO = mapAt(cloned, "server.seo")
	cfg.Server.Tracking = mapAt(cloned, "server.tracking")
	cfg.Server.Privacy = mapAt(cloned, "server.privacy")
	cfg.Server.Contact = mapAt(cloned, "server.contact")
	cfg.Server.Security = mapAt(cloned, "server.security")
	cfg.Server.RateLimit = mapAt(cloned, "server.rate_limit")
	cfg.Server.Scheduler = mapAt(cloned, "server.scheduler")
	cfg.Server.Backup = mapAt(cloned, "server.backup")
	cfg.Server.Notifications = mapAt(cloned, "server.notifications")
	cfg.Server.I18N = mapAt(cloned, "server.i18n")
	cfg.Server.Debug = mapAt(cloned, "server.debug")
	cfg.WebUI.Theme = nestedString(cloned, "web.ui.theme")
	cfg.WebUI.Logo = nestedString(cloned, "server.branding.logo")
	cfg.WebUI.Favicon = nestedString(cloned, "server.branding.favicon")
	cfg.WebUI.Notifications = NotificationsConfig{Enabled: true, Announcements: []string{}}
	cfg.WebRobots.Allow = stringSliceAt(cloned, "web.robots.allow")
	cfg.WebRobots.Deny = stringSliceAt(cloned, "web.robots.deny")
	cfg.WebSecurity.Admin = nestedString(cloned, "server.contact.admin.email")
	cfg.WebSecurity.CORS = strings.Join(stringSliceAt(cloned, "server.cors.allowed_origins"), ",")
	return cfg
}

func valueSourcesFor(values map[string]any, origins map[string]sourceInfo) map[string]ValueSource {
	result := defaultValueSources(values)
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
			origin, ok := origins[path]
			if !ok || origin.file == "" || origin.file == "defaults" {
				continue
			}
			result[path] = configValueSourceInfo(origin.file, origin.line)
		}
	}
	visit(values, "")
	return result
}

func configValueSourceInfo(source string, line int) ValueSource {
	switch {
	case strings.HasPrefix(source, "env:"):
		return ValueSource{Layer: "environment", Name: strings.TrimPrefix(source, "env:")}
	case strings.HasPrefix(source, "envref:"):
		return ValueSource{Layer: "environment reference", Name: strings.TrimPrefix(source, "envref:")}
	case strings.HasPrefix(source, "flag:"):
		return ValueSource{Layer: "flag", Name: strings.TrimPrefix(source, "flag:")}
	case strings.HasPrefix(source, "file:"):
		return fileValueSource(strings.TrimPrefix(source, "file:"), line)
	default:
		return fileValueSource(source, line)
	}
}

func fileValueSource(file string, line int) ValueSource {
	layer := "file"
	if filepath.Base(file) == "secrets.yml" {
		layer = "secrets"
	} else if filepath.Base(filepath.Dir(file)) == "server.d" {
		layer = "drop-in"
	}
	return ValueSource{Layer: layer, Name: file, Line: line}
}

func defaultValues() map[string]any {
	values := map[string]any{
		"output": map[string]any{"color": true, "emoji": true},
		"server": map[string]any{
			"token": "",
			"port":  "", "fqdn": "", "address": "[::]", "mode": "production",
			"api_version": "v1", "baseurl": "/",
			"pidfile": true, "daemonize": false,
			"logs":     map[string]any{"level": "info", "access": map[string]any{"format": "apache"}},
			"database": map[string]any{"driver": "sqlite", "url": "", "token": "", "cache": map[string]any{"path": "", "sync_interval": "30s", "max_age": "1h"}},
			"cache":    map[string]any{"type": "memory", "url": "", "host": "localhost", "port": 6379, "username": "", "password": "", "db": 0, "tls": false, "tls_skip_verify": true, "tls_ca": "", "tls_cert": "", "tls_key": "", "pool_size": 10, "min_idle": 2, "timeout": "5s", "prefix": "{project_name}:", "ttl": "1h"},
			"ssl":      map[string]any{"enabled": false, "cert": "", "key": "", "min_version": "TLS1.2", "letsencrypt": map[string]any{"enabled": false, "email": "", "challenge": "http-01", "staging": false, "dns_provider": "", "dns_credentials": map[string]any{}}},
			"metrics": map[string]any{
				"enabled": true, "root": map[string]any{"enabled": true},
				"auth":           map[string]any{"allow_unauthenticated": false, "tokens": map[string]any{"prometheus": "", "grafana": "", "loki": ""}},
				"include_system": true, "include_runtime": true,
				"loki":             map[string]any{"max_entries": 1000, "max_age": "1h"},
				"duration_buckets": []any{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
				"size_buckets":     []any{100, 1000, 10000, 100000, 1000000, 10000000},
			},
			"debug":           map[string]any{"pprof": true, "log_queries": true, "log_cache": true, "log_bodies": false, "max_body_log_size": "10KB", "block_profile_rate": 1, "mutex_profile_fraction": 1, "runtime_endpoints": true},
			"limits":          map[string]any{"max_body_size": "10MB", "read_timeout": "30s", "write_timeout": "30s", "idle_timeout": "120s"},
			"compression":     map[string]any{"enabled": true, "level": 5, "types": []any{"text/html", "text/css", "text/javascript", "application/json", "application/xml"}},
			"trusted_proxies": map[string]any{"additional": []any{}, "client_ip_header": "auto"},
			"tor":             map[string]any{"binary": "", "expose": false, "contact_email": "", "use_network": false, "max_circuits": 32, "startup_timeout": 60, "circuit_timeout": 60, "bootstrap_timeout": 180, "safe_logging": true, "max_streams_per_circuit": 100, "close_circuit_on_stream_limit": true, "bandwidth_rate": "1 MB", "bandwidth_burst": "2 MB", "max_monthly_bandwidth": "100 GB", "num_intro_points": 3, "virtual_port": 80},
			"i2p":             map[string]any{"enabled": false, "expose": false, "binary": "", "sam_address": "127.0.0.1:7656", "virtual_port": 80, "inbound_length": 3, "outbound_length": 3, "inbound_quantity": 5, "outbound_quantity": 5, "signature_type": 7, "bootstrap_timeout": 300},
			"cors":            map[string]any{"allowed_origins": []any{"*"}, "allow_credentials": true, "max_age": 86400},
			"csrf":            map[string]any{"enabled": true, "secure": "auto", "exempt_paths": []any{}},
			"url_detection":   map[string]any{"learning": true, "min_samples": 3, "sample_window": "5m", "log_changes": true, "live_reload": true},
			"healthz":         map[string]any{"root": map[string]any{"enabled": false}},
			"rate_limit":      map[string]any{"read": map[string]any{"requests": 120, "window": 60}, "write": map[string]any{"requests": 10, "window": 60}, "health": map[string]any{"requests": 120, "window": 60}, "strict": map[string]any{"requests": 10, "window": 900}, "auth_failures": map[string]any{"requests": 5, "window": 900}, "global_burst": 240},
			"tracking":        map[string]any{"type": "", "id": "", "url": ""},
			"privacy": map[string]any{
				"data": map[string]any{"sold": false, "stored_on_server": true, "sharing": []any{
					map[string]any{"condition": "analytics", "when": "Tracking configured and visitor consents", "data": "Anonymized page views, browser type, and country"},
					map[string]any{"condition": "email", "when": "SMTP configured for sending email", "data": "Email address and message content"},
					map[string]any{"condition": "user_initiated", "when": "Visitor explicitly shares content", "data": "The content the visitor chooses to share"},
				}},
				"retention":   map[string]any{"period": "", "export_available": true, "deletion_available": true},
				"consent":     map[string]any{"show_until_acknowledged": true, "message": "", "message_if_sold": "", "policy": map[string]any{"text": "Privacy Policy", "url": "/server/privacy", "version": "1"}, "buttons": map[string]any{"decline": "Decline", "accept": "I Agree"}, "position": "bottom", "show_preferences": true, "preferences_text": "Manage Preferences"},
				"cookies":     map[string]any{"essential": map[string]any{"enabled": true, "description": ""}, "preferences": map[string]any{"enabled": true, "description": ""}, "analytics": map[string]any{"enabled": true, "description": "", "description_suffix_not_sold": "", "description_suffix_sold": ""}},
				"third_party": map[string]any{"services": []any{}},
			},
			"security": map[string]any{
				"encryption_key": "", "encryption_key_version": 0, "allowlist": []any{}, "blocked_ips": []any{},
				"reports":         map[string]any{"retention_days": 365},
				"abuse_detection": map[string]any{"request_flood": map[string]any{"multiplier": 10, "window": "60s", "block_duration": "1h"}, "auto_block_ip": true, "auto_alert": true},
				"blocklists":      map[string]any{"enabled": true, "auto_update": true, "action": "reject", "reject_message": "", "log_blocked": true, "extra_sources": []any{}},
			},
			"geoip":  map[string]any{"enabled": true, "deny_countries": []any{}, "allow_countries": []any{}, "presets": map[string]any{}},
			"tokens": map[string]any{"cookie_max_age": "1y", "idle_purge_days": 0, "max_linked": 25},
			"notifications": map[string]any{
				"webui": map[string]any{"position": "top-right", "duration": 3, "warning_duration": 5},
				"email": map[string]any{
					"smtp": map[string]any{"host": "", "port": 587, "username": "", "password": "", "tls": "auto"},
					"from": map[string]any{"name": "", "email": ""}, "reply_to": "",
					"events": map[string]any{"startup": false, "shutdown": false, "backup_complete": false, "backup_failed": true, "ssl_expiring": true, "ssl_renewed": false, "ssl_renewal_failed": true, "security_alert": true, "scheduler_error": true, "update_available": false, "update_installed": true, "update_failed": true, "update_staged": true},
				},
				"database_error": map[string]any{"enabled": true, "failures": 3, "repeat": "24h"},
				"disk_low":       map[string]any{"enabled": true, "threshold_percent": 85, "repeat": "24h"},
			},
			"pages": map[string]any{
				"contact": map[string]any{"captcha_secret_key": ""},
				"help":    map[string]any{"mcp": ""},
			},
			"backup":  map[string]any{"encryption_password": "", "retention": map[string]any{"max_backups": 1, "keep_weekly": 0, "keep_monthly": 0, "keep_yearly": 0, "max_total_size": "10%"}},
			"restore": map[string]any{"max_archive_size": "20GB", "max_expanded_size": "50GB", "max_files": 1000000, "max_path_length": 4096},
			"import":  map[string]any{"max_archive_size": "1G", "max_expanded_size": "4G", "max_files": 10000, "max_file_size": "512M", "max_ratio": 100},
			"update":  map[string]any{"branch": "stable", "auto_install": false, "defer_days": 0, "cli_min_version": ""},
			"maintenance": map[string]any{
				"self_healing": map[string]any{"retry_interval": "30s", "max_attempts": 0},
				"cleanup":      map[string]any{"disk_threshold": 90, "log_retention_days": 7},
				"notify":       map[string]any{"on_enter": true, "on_exit": true},
			},
			"contact": map[string]any{"admin": map[string]any{"email": "", "webhooks": webhookDefaults()}, "security": map[string]any{"email": "security@{fqdn}", "webhooks": webhookDefaults()}, "abuse": map[string]any{"email": "", "webhooks": webhookDefaults()}, "dpo": map[string]any{"name": "", "email": ""}, "general": map[string]any{"email": "", "webhooks": webhookDefaults()}},
			"i18n":    map[string]any{"default_language": "en", "available_languages": []any{"en", "es", "fr", "de", "it", "ar"}},
			"scheduler": map[string]any{
				"timezone":        "America/New_York",
				"catch_up_window": "1h",
				"tasks": map[string]any{
					"ssl_renewal":      map[string]any{"enabled": true, "schedule": "0 3 * * *", "timeout": "1h"},
					"geoip_update":     map[string]any{"enabled": true, "schedule": "0 3 * * 0", "timeout": "1h"},
					"blocklist_update": map[string]any{"enabled": true, "schedule": "0 4 * * *", "retry_on_fail": true, "retry_delay": "1h", "timeout": "1h"},
					"security_cleanup": map[string]any{"enabled": true, "schedule": "30 3 * * *", "timeout": "1h"},
					"keyserver_retry":  map[string]any{"enabled": true, "schedule": "@every 15m", "timeout": "1h"},
					"cve_update":       map[string]any{"enabled": true, "schedule": "0 5 * * *", "retry_on_fail": true, "retry_delay": "1h", "timeout": "1h"},
					"update_check":     map[string]any{"enabled": true, "schedule": "0 6 * * *", "timeout": "1h"},
					"token_cleanup":    map[string]any{"enabled": true, "schedule": "@every 15m", "timeout": "1h"},
					"ip_block_cleanup": map[string]any{"enabled": true, "schedule": "@every 1m", "timeout": "1h"},
					"log_rotation":     map[string]any{"enabled": true, "schedule": "0 0 * * *", "timeout": "1h"},
					"backup_daily":     map[string]any{"enabled": true, "schedule": "0 2 * * *", "timeout": "1h"},
					"backup_hourly":    map[string]any{"enabled": false, "schedule": "@hourly", "timeout": "1h"},
					"disk_check":       map[string]any{"enabled": true, "schedule": "@every 5m", "timeout": "1h"},
					"database_check":   map[string]any{"enabled": true, "schedule": "@every 1m", "timeout": "1h"},
					"healthcheck_self": map[string]any{"enabled": true, "schedule": "@every 5m", "timeout": "1h"},
					"tor_health":       map[string]any{"enabled": true, "schedule": "@every 10m", "timeout": "1h"},
					"i2p_health":       map[string]any{"enabled": true, "schedule": "@every 10m", "timeout": "1h"},
				},
			},
			"branding": map[string]any{"title": "{project_name}", "tagline": "", "description": "", "favicon": "", "logo": ""},
			"seo":      map[string]any{"keywords": []any{}, "author": "", "og_image": "", "twitter_handle": "", "title_separator": " - ", "meta_tags": map[string]any{}, "canonical": "", "noindex": false, "opengraph": map[string]any{"enabled": true, "type": "website", "site_name": ""}, "twitter": map[string]any{"enabled": true, "card": "summary_large_image", "creator": ""}},
		},
		"web":  map[string]any{"ui": map[string]any{"theme": "dark", "accent": ""}, "robots": map[string]any{"allow": []any{"/", "/api"}, "deny": []any{"/debug"}}},
		"data": map[string]any{"cve": map[string]any{"api_key": ""}},
	}
	privacy := mapAt(values, "server.privacy")
	setValue(privacy, "data.sharing", []any{
		map[string]any{"condition": "analytics", "when": "Tracking configured (server.tracking.type set) AND user consents", "data": "Anonymized: page views, browser type, country"},
		map[string]any{"condition": "email", "when": "SMTP configured for sending emails", "data": "Email address, message content"},
		map[string]any{"condition": "user_initiated", "when": "User explicitly shares content (social buttons, exports)", "data": "Whatever user chooses to share"},
	})
	setValue(privacy, "consent.message", "In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data is stored on our servers and is never sold.")
	setValue(privacy, "consent.message_if_sold", "In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data may be shared with or sold to third parties as described in our Privacy Policy.")
	setValue(privacy, "cookies.essential.description", "Required for the site to function. Includes the owner cookie, security tokens (CSRF) and the consent cookie itself. The theme and language preferences are NOT essential: they are the separate consent-controlled category below. These cookies are strictly necessary and cannot be disabled.")
	setValue(privacy, "cookies.preferences.description", "Remember your settings such as theme (dark/light), language, and UI preferences. Without it nothing is saved and the defaults apply on each visit.")
	setValue(privacy, "cookies.analytics.description", "Help us understand how visitors use our site to improve the experience.")
	setValue(privacy, "cookies.analytics.description_suffix_not_sold", "Analytics data is anonymized and never sold.")
	setValue(privacy, "cookies.analytics.description_suffix_sold", "Analytics data may be shared with third parties.")
	return values
}

func webhookDefaults() map[string]any {
	return map[string]any{"telegram": "", "discord": "", "slack": "", "generic": "", "telegram_secret": "", "discord_secret": "", "slack_secret": "", "generic_secret": ""}
}

func defaultServerYAML() string {
	return "# Base configuration. Files in server.d/ override it, credentials are in secrets.yml; see docs/configuration.md.\n\noutput:\n  color: true\n  emoji: true\n\nserver:\n  port: \"\"\n  fqdn: \"\"\n  address: \"[::]\"\n  mode: production\n  api_version: v1\n  baseurl: /\n  pidfile: true\n  daemonize: false\n"
}

func writeYAMLAtomic(path string, value any, header string) error {
	content, err := marshalOrderedYAML(value)
	if err != nil {
		return err
	}
	if header != "" {
		content = append([]byte(header+"\n\n"), content...)
	}
	return writeAtomic(path, content, 0600)
}

func writeAtomic(path string, content []byte, mode os.FileMode) error {
	resolved, resolveErr := paths.ResolveOwnedPath(path, false, false)
	if resolveErr != nil {
		return resolveErr
	}
	path = resolved
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if err := file.Chmod(mode); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(content); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func marshalOrderedYAML(value any) ([]byte, error) {
	node, err := orderedYAMLNode(value)
	if err != nil {
		return nil, err
	}
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(node); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func orderedYAMLNode(value any) (*yaml.Node, error) {
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Slice(keys, func(left, right int) bool {
			leftOrder := configKeyOrder(keys[left])
			rightOrder := configKeyOrder(keys[right])
			if leftOrder != rightOrder {
				return leftOrder < rightOrder
			}
			return keys[left] < keys[right]
		})
		node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, key := range keys {
			keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
			valueNode, err := orderedYAMLNode(typed[key])
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, keyNode, valueNode)
		}
		return node, nil
	case []any:
		node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, item := range typed {
			itemNode, err := orderedYAMLNode(item)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, itemNode)
		}
		return node, nil
	default:
		node := &yaml.Node{}
		if err := node.Encode(value); err != nil {
			return nil, err
		}
		return node, nil
	}
}

func configKeyOrder(key string) int {
	for index, known := range []string{"server", "port", "fqdn", "address", "mode", "api_version", "baseurl", "pidfile", "daemonize", "debug", "database", "cache", "ssl", "trusted_proxies", "branding", "seo", "ui", "web", "pages", "contact", "privacy", "security", "rate_limit", "limits", "logs", "metrics", "notifications", "tor", "i2p", "scheduler", "update", "backup", "restore", "cli", "data", "output"} {
		if key == known {
			return index
		}
	}
	return 1000
}

func configFingerprint(path string) string {
	paths := []string{path, filepath.Join(filepath.Dir(path), "secrets.yml"), activeDropInDir(filepath.Dir(path)), filepath.Join(filepath.Dir(path), "assets")}
	var parts []string
	for _, name := range paths {
		_ = filepath.WalkDir(name, func(current string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			info, err := entry.Info()
			if err == nil {
				parts = append(parts, current+":"+info.ModTime().UTC().Format(time.RFC3339Nano)+":"+strconv.FormatInt(info.Size(), 10))
			}
			return nil
		})
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

func valueAt(values map[string]any, path string) (any, bool) {
	parts := strings.Split(path, ".")
	var current any = values
	for _, part := range parts {
		mapping, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = mapping[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func setValue(values map[string]any, path string, value any) {
	parts := strings.Split(path, ".")
	current := values
	for _, part := range parts[:len(parts)-1] {
		child, ok := current[part].(map[string]any)
		if !ok {
			child = map[string]any{}
			current[part] = child
		}
		current = child
	}
	current[parts[len(parts)-1]] = value
}

func deleteValue(values map[string]any, path string) {
	parts := strings.Split(path, ".")
	current := values
	for _, part := range parts[:len(parts)-1] {
		child, ok := current[part].(map[string]any)
		if !ok {
			return
		}
		current = child
	}
	delete(current, parts[len(parts)-1])
}

func mapAt(values map[string]any, path string) map[string]any {
	value, ok := valueAt(values, path)
	if !ok {
		return map[string]any{}
	}
	mapping, _ := value.(map[string]any)
	if mapping == nil {
		return map[string]any{}
	}
	return mapping
}

func nestedString(values map[string]any, path string) string {
	value, _ := valueAt(values, path)
	return valueString(value)
}

func valueString(value any) string {
	if text, ok := scalarString(value); ok {
		return text
	}
	return ""
}

func valueBool(value any) bool {
	parsed, _ := ParseBool(valueString(value), false)
	if typed, ok := value.(bool); ok {
		return typed
	}
	return parsed
}

func stringSliceAt(values map[string]any, path string) []string {
	value, _ := valueAt(values, path)
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		result = append(result, valueString(item))
	}
	return result
}

func decodeMetrics(values map[string]any) MetricsConfig {
	return MetricsConfig{Enabled: valueBool(values["enabled"]), Endpoint: valueString(values["endpoint"]), IncludeSystem: valueBool(values["include_system"]), IncludeApp: valueBool(values["include_app"])}
}

func cloneMap(values map[string]any) map[string]any {
	cloned := make(map[string]any, len(values))
	for key, value := range values {
		cloned[key] = cloneValue(value)
	}
	return cloned
}

func cloneValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneMap(typed)
	case []any:
		cloned := make([]any, len(typed))
		for index, item := range typed {
			cloned[index] = cloneValue(item)
		}
		return cloned
	default:
		return typed
	}
}

func migrateYamlToYml(path string) error {
	if !strings.HasSuffix(path, ".yml") {
		return nil
	}
	if _, err := os.Lstat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	yamlPath := strings.TrimSuffix(path, ".yml") + ".yaml"
	if _, err := os.Lstat(yamlPath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := os.Rename(yamlPath, path); err != nil {
		return fmt.Errorf("rename %s to %s: %w", yamlPath, path, err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		return fmt.Errorf("chmod migrated config: %w", err)
	}
	log.Printf("INFO: migrated configuration file %s to %s", yamlPath, path)
	return nil
}
