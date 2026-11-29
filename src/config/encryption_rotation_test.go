package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStageEncryptionKeyReencryptsConfigSecretsAndPreservesOtherValues(t *testing.T) {
	directory := t.TempDir()
	oldKey, newKey := []byte("01234567890123456789012345678901"), []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
	dnsCiphertext, err := encryptCredential(oldKey, "dns-provider-secret")
	if err != nil {
		t.Fatal(err)
	}
	backupCiphertext, err := encryptCredential(oldKey, "backup-passphrase")
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]any{"server": map[string]any{
		"security": map[string]any{"encryption_key": base64.RawStdEncoding.EncodeToString(oldKey), "encryption_key_version": 4},
		"ssl":      map[string]any{"letsencrypt": map[string]any{"dns_credentials": map[string]any{"DNS_API_TOKEN": "enc:v1:" + dnsCiphertext}}},
		"backup":   map[string]any{"encryption_password": "enc:v1:" + backupCiphertext},
		"token":    "operator-secret",
	}}
	if err := writeYAMLAtomic(filepath.Join(directory, "secrets.yml"), values, ""); err != nil {
		t.Fatal(err)
	}
	if err := StageEncryptionKey(directory, oldKey, newKey); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(directory, "secrets.yml.new")
	info, err := os.Stat(stage)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("staged secrets mode = %o, want 600", info.Mode().Perm())
	}
	parsed, err := readConfigFile(stage)
	if err != nil {
		t.Fatal(err)
	}
	keyValue, exists := valueAt(parsed.values, encryptionKeyConfigPath)
	if !exists || valueString(keyValue) != base64.RawStdEncoding.EncodeToString(newKey) {
		t.Fatal("staged encryption key does not match the new key")
	}
	if got := valueString(mustValueAt(parsed.values, "server.token")); got != "operator-secret" {
		t.Fatalf("staged unrelated secret = %q", got)
	}
	for path, want := range map[string]string{
		"server.ssl.letsencrypt.dns_credentials.DNS_API_TOKEN": "dns-provider-secret",
		"server.backup.encryption_password":                    "backup-passphrase",
	} {
		stored := valueString(mustValueAt(parsed.values, path))
		if !strings.HasPrefix(stored, "enc:v1:") {
			t.Fatalf("staged %s is not encrypted", path)
		}
		plaintext, err := decryptCredential(newKey, strings.TrimPrefix(stored, "enc:v1:"))
		if err != nil || plaintext != want {
			t.Fatalf("staged %s decrypt = %q, %v", path, plaintext, err)
		}
		if _, err := decryptCredential(oldKey, strings.TrimPrefix(stored, "enc:v1:")); err == nil {
			t.Fatalf("staged %s still decrypts with the previous key", path)
		}
	}
	if err := CommitStagedEncryptionKey(directory); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatalf("staged file remains after promotion: %v", err)
	}
}

func TestStageEncryptionKeyRejectsUnknownEncryptedConfigFormat(t *testing.T) {
	directory := t.TempDir()
	values := map[string]any{"server": map[string]any{
		"security": map[string]any{"encryption_key": base64.RawStdEncoding.EncodeToString([]byte("01234567890123456789012345678901"))},
		"backup":   map[string]any{"encryption_password": "enc:v2:unrecognized"},
	}}
	if err := writeYAMLAtomic(filepath.Join(directory, "secrets.yml"), values, ""); err != nil {
		t.Fatal(err)
	}
	if err := StageEncryptionKey(directory, []byte("01234567890123456789012345678901"), []byte("abcdefghijklmnopqrstuvwxyzABCDEF")); err == nil {
		t.Fatal("rotation accepted an unknown encrypted config value format")
	}
	if _, err := os.Stat(filepath.Join(directory, "secrets.yml.new")); !os.IsNotExist(err) {
		t.Fatalf("failed rotation wrote staged file: %v", err)
	}
}

func TestStagedEncryptionKeyRejectsInvalidAndMissingKeys(t *testing.T) {
	directory := t.TempDir()
	if _, found, err := StagedEncryptionKey(directory); err != nil || found {
		t.Fatalf("missing staged key = found %t, error %v", found, err)
	}
	if err := os.WriteFile(filepath.Join(directory, "secrets.yml.new"), []byte("server:\n  security:\n    encryption_key: invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, found, err := StagedEncryptionKey(directory); err == nil || !found {
		t.Fatalf("invalid staged key = found %t, error %v", found, err)
	}
	if err := os.WriteFile(filepath.Join(directory, "secrets.yml.new"), []byte("server:\n  security:\n    encryption_key: MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE=\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(directory, "secrets.yml.new"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, found, err := StagedEncryptionKey(directory); err == nil || !found {
		t.Fatalf("unsafe staged key = found %t, error %v", found, err)
	}
}

func TestValidateEncryptionKeyPreservesPositiveRotationVersions(t *testing.T) {
	for _, version := range []int{1, 2, 3, 42} {
		values := map[string]any{"server": map[string]any{"security": map[string]any{
			"encryption_key":         base64.RawStdEncoding.EncodeToString([]byte("01234567890123456789012345678901")),
			"encryption_key_version": version,
		}}}
		validateEncryptionKey(values, cloneMap(values), map[string]sourceInfo{})
		if got := mustValueAt(values, "server.security.encryption_key_version"); got != version {
			t.Fatalf("version %d was reset to %v", version, got)
		}
	}
}

func TestSecureBackupEncryptionPasswordEncryptsAtRestAndFailsClosedOnUnreadableValue(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "secrets.yml")
	key := []byte("01234567890123456789012345678901")
	values := map[string]any{"server": map[string]any{
		"security": map[string]any{"encryption_key": base64.RawStdEncoding.EncodeToString(key)},
		"backup":   map[string]any{"encryption_password": "backup-passphrase"},
	}}
	secureBackupEncryptionPassword(path, values)
	if got := valueString(mustValueAt(values, "server.backup.encryption_password")); got != "backup-passphrase" {
		t.Fatalf("runtime backup password = %q", got)
	}
	parsed, err := readConfigFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stored := valueString(mustValueAt(parsed.values, "server.backup.encryption_password"))
	if !strings.HasPrefix(stored, "enc:v1:") {
		t.Fatalf("stored backup password is not encrypted: %q", stored)
	}

	wrongKey := []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
	values = map[string]any{"server": map[string]any{
		"security": map[string]any{"encryption_key": base64.RawStdEncoding.EncodeToString(wrongKey)},
		"backup":   map[string]any{"encryption_password": stored},
	}}
	secureBackupEncryptionPassword(path, values)
	if got := valueString(mustValueAt(values, "server.backup.encryption_password")); got != stored {
		t.Fatalf("unreadable encrypted backup password was changed: %q", got)
	}
}

func TestRecoverEncryptionKeySecretsUpgradesDNSAndBackupCiphertexts(t *testing.T) {
	directory := t.TempDir()
	oldKey := []byte("01234567890123456789012345678901")
	newKey := []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
	dns, err := encryptCredential(oldKey, "dns-secret")
	if err != nil {
		t.Fatal(err)
	}
	backup, err := encryptCredential(oldKey, "backup-secret")
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]any{"server": map[string]any{
		"ssl":    map[string]any{"letsencrypt": map[string]any{"dns_credentials": map[string]any{"DNS_TOKEN": "enc:v1:" + dns}}},
		"backup": map[string]any{"encryption_password": "enc:v1:" + backup},
	}}
	if err := writeYAMLAtomic(filepath.Join(directory, "secrets.yml"), stored, ""); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	setValue(cfg.Values, "server.security.encryption_key", base64.RawStdEncoding.EncodeToString(newKey))
	if err := RecoverEncryptionKeySecrets(directory, cfg, newKey, oldKey); err != nil {
		t.Fatal(err)
	}
	if got := valueString(mustValueAt(cfg.Values, "server.ssl.letsencrypt.dns_credentials.DNS_TOKEN")); got != "dns-secret" {
		t.Fatalf("runtime DNS secret = %q", got)
	}
	if got := valueString(mustValueAt(cfg.Values, "server.backup.encryption_password")); got != "backup-secret" {
		t.Fatalf("runtime backup secret = %q", got)
	}
	parsed, err := readConfigFile(filepath.Join(directory, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"server.ssl.letsencrypt.dns_credentials.DNS_TOKEN": "dns-secret",
		"server.backup.encryption_password":                "backup-secret",
	} {
		value := valueString(mustValueAt(parsed.values, path))
		if !strings.HasPrefix(value, "enc:v1:") {
			t.Fatalf("stored %s is not encrypted", path)
		}
		got, err := decryptCredential(newKey, strings.TrimPrefix(value, "enc:v1:"))
		if err != nil || got != want {
			t.Fatalf("stored %s = %q, %v", path, got, err)
		}
	}
}
