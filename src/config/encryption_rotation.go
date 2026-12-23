package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const encryptionKeyConfigPath = "server.security.encryption_key"

// EncryptionKey decodes the configured AES-256 key for trusted server components.
func EncryptionKey(values map[string]any) ([]byte, error) {
	return decodeEncryptionKey(nestedString(values, "server.security.encryption_key"))
}

// RecoverEncryptionKeySecrets upgrades DNS and backup secrets still encrypted by the grace key.
func RecoverEncryptionKeySecrets(configDir string, cfg *Config, currentKey, previousKey []byte) error {
	if cfg == nil || len(currentKey) != 32 || len(previousKey) != 32 {
		return errors.New("invalid encryption key recovery input")
	}
	path := filepath.Join(configDir, "secrets.yml")
	parsed, err := readConfigFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	stored := cloneMap(parsed.values)
	runtimeValues := cloneMap(cfg.Values)
	changed := false
	for _, keyPath := range []string{"server.ssl.letsencrypt.dns_credentials", "server.backup.encryption_password"} {
		value, exists := valueAt(stored, keyPath)
		if !exists {
			continue
		}
		runtimeValue, storedValue, didChange, transformErr := recoverSecretValue(value, currentKey, previousKey)
		if transformErr != nil {
			return fmt.Errorf("recover %s: %w", keyPath, transformErr)
		}
		setValue(runtimeValues, keyPath, runtimeValue)
		setValue(stored, keyPath, storedValue)
		changed = changed || didChange
	}
	if changed {
		contents, err := marshalOrderedYAML(stored)
		if err != nil {
			return err
		}
		if err := writeAtomic(path, contents, 0600); err != nil {
			return err
		}
	}
	mu.Lock()
	updated := configFromValues(runtimeValues, cfg.Sources)
	updated.ValueSources = cloneValueSources(cfg.ValueSources)
	updated.DegradedReasons = append([]string(nil), cfg.DegradedReasons...)
	*cfg = *updated
	if current == cfg {
		current = cfg
	}
	mu.Unlock()
	return nil
}

func recoverSecretValue(value any, currentKey, previousKey []byte) (runtimeValue, storedValue any, changed bool, err error) {
	switch typed := value.(type) {
	case string:
		if typed == "" {
			return typed, typed, false, nil
		}
		if strings.HasPrefix(typed, "enc:") && !strings.HasPrefix(typed, "enc:v1:") {
			return nil, nil, false, errors.New("unknown encrypted value format")
		}
		if strings.HasPrefix(typed, "enc:v1:") {
			encoded := strings.TrimPrefix(typed, "enc:v1:")
			plaintext, decryptErr := decryptCredential(currentKey, encoded)
			if decryptErr == nil {
				return plaintext, typed, false, nil
			}
			plaintext, decryptErr = decryptCredential(previousKey, encoded)
			if decryptErr != nil {
				return nil, nil, false, errors.New("cannot decrypt value with the active or grace key")
			}
			ciphertext, encryptErr := encryptCredential(currentKey, plaintext)
			if encryptErr != nil {
				return nil, nil, false, encryptErr
			}
			return plaintext, "enc:v1:" + ciphertext, true, nil
		}
		ciphertext, encryptErr := encryptCredential(currentKey, typed)
		if encryptErr != nil {
			return nil, nil, false, encryptErr
		}
		return typed, "enc:v1:" + ciphertext, true, nil
	case map[string]any:
		runtimeMap, storedMap := make(map[string]any, len(typed)), make(map[string]any, len(typed))
		for key, child := range typed {
			runtimeChild, storedChild, childChanged, childErr := recoverSecretValue(child, currentKey, previousKey)
			if childErr != nil {
				return nil, nil, false, childErr
			}
			runtimeMap[key], storedMap[key] = runtimeChild, storedChild
			changed = changed || childChanged
		}
		return runtimeMap, storedMap, changed, nil
	case []any:
		runtimeSlice, storedSlice := make([]any, len(typed)), make([]any, len(typed))
		for index, child := range typed {
			runtimeChild, storedChild, childChanged, childErr := recoverSecretValue(child, currentKey, previousKey)
			if childErr != nil {
				return nil, nil, false, childErr
			}
			runtimeSlice[index], storedSlice[index] = runtimeChild, storedChild
			changed = changed || childChanged
		}
		return runtimeSlice, storedSlice, changed, nil
	default:
		return typed, typed, false, nil
	}
}

// StageEncryptionKey writes a complete secrets.yml.new containing the new key.
// The file is private, synced, and durable before database rotation state changes.
func StageEncryptionKey(configDir string, currentKey, key []byte) error {
	if len(currentKey) != 32 || len(key) != 32 {
		return errors.New("encryption key must contain 32 bytes")
	}
	path := filepath.Join(configDir, "secrets.yml")
	values := map[string]any{}
	if parsed, err := readConfigFile(path); err == nil {
		values = cloneMap(parsed.values)
		filterSecretConfig(values, "", parsed.lines, path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read secrets.yml: %w", err)
	}
	setValue(values, encryptionKeyConfigPath, base64.RawStdEncoding.EncodeToString(key))
	if version, ok := valueAt(values, "server.security.encryption_key_version"); ok {
		if number, valid := version.(int); valid {
			setValue(values, "server.security.encryption_key_version", number+1)
		}
	} else {
		setValue(values, "server.security.encryption_key_version", 2)
	}
	for _, path := range []string{"server.ssl.letsencrypt.dns_credentials", "server.backup.encryption_password"} {
		if stored, exists := valueAt(values, path); exists {
			rotated, err := reencryptConfigValue(stored, currentKey, key)
			if err != nil {
				return fmt.Errorf("rotate %s: %w", path, err)
			}
			setValue(values, path, rotated)
		}
	}
	contents, err := marshalOrderedYAML(values)
	if err != nil {
		return fmt.Errorf("encode staged secrets: %w", err)
	}
	dir := filepath.Clean(configDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	stage := filepath.Join(dir, "secrets.yml.new")
	if info, err := os.Lstat(stage); err == nil && !info.Mode().IsRegular() {
		return errors.New("staged secrets path is not a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeAtomic(stage, contents, 0600)
}

func reencryptConfigValue(value any, oldKey, newKey []byte) (any, error) {
	switch current := value.(type) {
	case string:
		if current == "" {
			return current, nil
		}
		plaintext := current
		if strings.HasPrefix(current, "enc:") && !strings.HasPrefix(current, "enc:v1:") {
			return nil, errors.New("cannot rotate an unknown encrypted value format")
		}
		if strings.HasPrefix(current, "enc:v1:") {
			var err error
			plaintext, err = decryptCredential(oldKey, strings.TrimPrefix(current, "enc:v1:"))
			if err != nil {
				return nil, errors.New("cannot decrypt a stored value with the active key")
			}
		}
		ciphertext, err := encryptCredential(newKey, plaintext)
		if err != nil {
			return nil, err
		}
		return "enc:v1:" + ciphertext, nil
	case map[string]any:
		rotated := make(map[string]any, len(current))
		for name, nested := range current {
			value, err := reencryptConfigValue(nested, oldKey, newKey)
			if err != nil {
				return nil, err
			}
			rotated[name] = value
		}
		return rotated, nil
	case []any:
		rotated := make([]any, len(current))
		for index, nested := range current {
			value, err := reencryptConfigValue(nested, oldKey, newKey)
			if err != nil {
				return nil, err
			}
			rotated[index] = value
		}
		return rotated, nil
	default:
		return value, nil
	}
}

// StagedEncryptionKey reads and validates the key from the recovery file.
func StagedEncryptionKey(configDir string) ([]byte, bool, error) {
	path := filepath.Join(configDir, "secrets.yml.new")
	info, statErr := os.Lstat(path)
	if errors.Is(statErr, os.ErrNotExist) {
		return nil, false, nil
	}
	if statErr != nil {
		return nil, false, statErr
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, true, errors.New("staged secrets file has unsafe type or permissions")
	}
	parsed, err := readConfigFile(path)
	if err != nil {
		return nil, true, fmt.Errorf("read staged secrets: %w", err)
	}
	value, exists := valueAt(parsed.values, encryptionKeyConfigPath)
	if !exists {
		return nil, true, errors.New("staged encryption key is missing")
	}
	encoded := valueString(value)
	key, err := decodeEncryptionKey(encoded)
	if err != nil {
		return nil, true, errors.New("staged encryption key is invalid")
	}
	return key, true, nil
}

// CommitStagedEncryptionKey atomically promotes secrets.yml.new to secrets.yml.
func CommitStagedEncryptionKey(configDir string) error {
	dir := filepath.Clean(configDir)
	stage := filepath.Join(dir, "secrets.yml.new")
	info, err := os.Lstat(stage)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return errors.New("staged secrets file has unsafe type or permissions")
	}
	if err := os.Rename(stage, filepath.Join(dir, "secrets.yml")); err != nil {
		return err
	}
	return syncConfigDirectory(dir)
}

// SetEncryptionKey updates the in-memory snapshot after a staged key is committed.
func SetEncryptionKey(cfg *Config, key []byte) error {
	if cfg == nil || len(key) != 32 {
		return errors.New("invalid encryption key configuration")
	}
	mu.Lock()
	defer mu.Unlock()
	setValue(cfg.Values, encryptionKeyConfigPath, base64.RawStdEncoding.EncodeToString(key))
	version, valid := valueAt(cfg.Values, "server.security.encryption_key_version")
	if number, ok := version.(int); valid && ok {
		setValue(cfg.Values, "server.security.encryption_key_version", number+1)
	}
	if current == cfg {
		updated := configFromValues(cfg.Values, cfg.Sources)
		updated.ValueSources = cloneValueSources(cfg.ValueSources)
		updated.DegradedReasons = append([]string(nil), cfg.DegradedReasons...)
		*cfg = *updated
		current = cfg
	} else {
		updated := configFromValues(cfg.Values, cfg.Sources)
		updated.ValueSources = cloneValueSources(cfg.ValueSources)
		updated.DegradedReasons = append([]string(nil), cfg.DegradedReasons...)
		*cfg = *updated
	}
	return nil
}

func syncConfigDirectory(dir string) error {
	file, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}
