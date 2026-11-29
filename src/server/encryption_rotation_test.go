package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
)

func TestRotateEncryptionKeyReencryptsEveryDatabaseCiphertextAndAudits(t *testing.T) {
	ctx := context.Background()
	configDir, logsDir := t.TempDir(), t.TempDir()
	store := openRotationTestStore(t)
	oldKey := []byte("01234567890123456789012345678901")
	cfg := rotationTestConfig(oldKey, 1)
	writeRotationSecrets(t, configDir, oldKey)
	rawToken := "own_rotation_test_secret"
	tokenCiphertext, err := encryptToken(oldKey, rawToken)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(rawToken))
	if err := store.CreateOwnerPrimary(ctx, database.TokenIssue{ID: "token-rotation-1", OwnerID: "owner-rotation-1", Kind: "primary", Hash: hex.EncodeToString(hash[:]), Prefix: rawToken[:12], Last4: rawToken[len(rawToken)-4:], Encrypted: tokenCiphertext}, "test"); err != nil {
		t.Fatal(err)
	}
	body, err := encryptSecurityValue(oldKey, []byte("private report body"))
	if err != nil {
		t.Fatal(err)
	}
	contact, err := encryptSecurityValue(oldKey, []byte(`{"email":"researcher@example.test"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertSecurityReport(ctx, "sec_0123456789abcdef", 1, "high", "API", body, "aes-256-gcm", contact, "no", nil, false, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if err := RotateEncryptionKey(ctx, configDir, logsDir, cfg, store, "127.0.0.1", "rotation test"); err != nil {
		t.Fatal(err)
	}
	newKey, err := encryptionKey(cfg.Values)
	if err != nil {
		t.Fatal(err)
	}
	if string(newKey) == string(oldKey) {
		t.Fatal("rotation retained the old encryption key")
	}
	for _, test := range []struct {
		kind string
		want string
	}{
		{kind: "token_enc", want: rawToken},
		{kind: "report_body_enc", want: "private report body"},
		{kind: "contact_enc", want: `{"email":"researcher@example.test"}`},
	} {
		values, err := store.ListEncryptionValues(ctx, test.kind, "", 10)
		if err != nil || len(values) != 1 {
			t.Fatalf("list %s = %d rows, %v", test.kind, len(values), err)
		}
		plaintext, err := decryptCiphertext(test.kind, newKey, values[0].Value)
		if err != nil || string(plaintext) != test.want {
			t.Fatalf("decrypt rotated %s = %q, %v", test.kind, plaintext, err)
		}
		if _, err := decryptCiphertext(test.kind, oldKey, values[0].Value); err == nil {
			t.Fatalf("rotated %s is still readable with previous key", test.kind)
		}
	}
	wrapped, until, err := store.EncryptionRotationState(ctx)
	if err != nil || wrapped == "" {
		t.Fatalf("previous key state = %q, %q, %v", wrapped, until, err)
	}
	previous, err := unwrapEncryptionKey(newKey, wrapped)
	if err != nil || string(previous) != string(oldKey) {
		t.Fatalf("unwrap previous key = %x, %v", previous, err)
	}
	if expiry, err := time.Parse(time.RFC3339, until); err != nil || expiry.Before(time.Now().Add(29*24*time.Hour)) || expiry.After(time.Now().Add(31*24*time.Hour)) {
		t.Fatalf("previous key expiry = %q, %v", until, err)
	}
	audit, err := os.ReadFile(filepath.Join(logsDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(audit))), &event); err != nil {
		t.Fatal(err)
	}
	if event["event"] != "security.encryption_key_rotated" || event["prev"] != strings.Repeat("0", 64) || len(event["id"].(string)) != 26 {
		t.Fatalf("rotation audit event = %#v", event)
	}
	actor, _ := event["actor"].(map[string]any)
	details, _ := event["details"].(map[string]any)
	if actor["ip"] != "127.0.0.1" || details["reason"] != "rotation test" {
		t.Fatalf("rotation audit actor/reason = %#v / %#v", actor, details)
	}
}

func TestRecoverEncryptionKeyRotationResumesStagedPromotionAndBatches(t *testing.T) {
	ctx := context.Background()
	configDir, logsDir := t.TempDir(), t.TempDir()
	store := openRotationTestStore(t)
	oldKey := []byte("01234567890123456789012345678901")
	newKey := []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
	cfg := rotationTestConfig(oldKey, 3)
	writeRotationSecrets(t, configDir, oldKey)
	for index := 0; index < 3; index++ {
		raw := "own_recovery_token_" + string(rune('a'+index))
		ciphertext, err := encryptToken(oldKey, raw)
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256([]byte(raw))
		if err := store.CreateOwnerPrimary(ctx, database.TokenIssue{ID: "token-recovery-" + string(rune('a'+index)), OwnerID: "owner-recovery-" + string(rune('a'+index)), Kind: "primary", Hash: hex.EncodeToString(hash[:]), Prefix: raw[:12], Last4: raw[len(raw)-4:], Encrypted: ciphertext}, "test"); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.StageEncryptionKey(configDir, oldKey, newKey); err != nil {
		t.Fatal(err)
	}
	if err := persistPreviousEncryptionKey(ctx, store, oldKey, newKey, time.Now().UTC(), "127.0.0.1", "recovery test"); err != nil {
		t.Fatal(err)
	}
	if err := RecoverEncryptionKeyRotation(ctx, configDir, logsDir, cfg, store); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(configDir, "secrets.yml.new")); !os.IsNotExist(err) {
		t.Fatalf("staged file remains after recovery: %v", err)
	}
	for _, value := range mustListEncryptionValues(t, store, "token_enc") {
		if _, err := decryptToken(newKey, string(value.Value)); err != nil {
			t.Fatalf("recovered token %s is not readable with promoted key: %v", value.ID, err)
		}
	}
	if err := RecoverEncryptionKeyRotation(ctx, configDir, logsDir, cfg, store); err != nil {
		t.Fatal(err)
	}
	audit, err := os.ReadFile(filepath.Join(logsDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(audit), "security.encryption_key_rotated") != 1 {
		t.Fatalf("recovery duplicated the audit event: %s", audit)
	}
	var mirrored int
	if err := store.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		return db.QueryRowContext(readCtx, "SELECT COUNT(*) FROM audit_log WHERE action='security.encryption_key_rotated'").Scan(&mirrored)
	}); err != nil {
		t.Fatal(err)
	}
	if mirrored != 1 {
		t.Fatalf("repeated recovery created %d database audit mirrors", mirrored)
	}
}

func TestRecoverEncryptionKeyRotationRecreatesMissingPreviousState(t *testing.T) {
	ctx := context.Background()
	configDir, logsDir := t.TempDir(), t.TempDir()
	store := openRotationTestStore(t)
	oldKey := []byte("01234567890123456789012345678901")
	newKey := []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
	cfg := rotationTestConfig(oldKey, 1)
	writeRotationSecrets(t, configDir, oldKey)
	if err := config.StageEncryptionKey(configDir, oldKey, newKey); err != nil {
		t.Fatal(err)
	}
	if err := RecoverEncryptionKeyRotation(ctx, configDir, logsDir, cfg, store); err != nil {
		t.Fatal(err)
	}
	active, err := encryptionKey(cfg.Values)
	if err != nil || string(active) != string(newKey) {
		t.Fatalf("recovered active key = %x, %v", active, err)
	}
	wrapped, until, err := store.EncryptionRotationState(ctx)
	if err != nil || wrapped == "" || until == "" {
		t.Fatalf("recovered previous key state = %q, %q, %v", wrapped, until, err)
	}
	previous, err := unwrapEncryptionKey(newKey, wrapped)
	if err != nil || string(previous) != string(oldKey) {
		t.Fatalf("recovered previous key = %x, %v", previous, err)
	}
}

func TestRecoverEncryptionKeyRotationCompletesAfterPromotionBeforeBatches(t *testing.T) {
	ctx := context.Background()
	configDir, logsDir := t.TempDir(), t.TempDir()
	store := openRotationTestStore(t)
	oldKey := []byte("01234567890123456789012345678901")
	newKey := []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
	cfg := rotationTestConfig(oldKey, 1)
	writeRotationSecrets(t, configDir, oldKey)
	if err := config.StageEncryptionKey(configDir, oldKey, newKey); err != nil {
		t.Fatal(err)
	}
	if err := persistPreviousEncryptionKey(ctx, store, oldKey, newKey, time.Now().UTC(), "127.0.0.1", "crash recovery test"); err != nil {
		t.Fatal(err)
	}
	if err := config.CommitStagedEncryptionKey(configDir); err != nil {
		t.Fatal(err)
	}
	if err := config.SetEncryptionKey(cfg, newKey); err != nil {
		t.Fatal(err)
	}
	raw := "own_promoted_before_batch"
	ciphertext, err := encryptToken(oldKey, raw)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(raw))
	if err := store.CreateOwnerPrimary(ctx, database.TokenIssue{ID: "token-post-promote", OwnerID: "owner-post-promote", Kind: "primary", Hash: hex.EncodeToString(hash[:]), Prefix: raw[:12], Last4: raw[len(raw)-4:], Encrypted: ciphertext}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := RecoverEncryptionKeyRotation(ctx, configDir, logsDir, cfg, store); err != nil {
		t.Fatal(err)
	}
	values := mustListEncryptionValues(t, store, "token_enc")
	if len(values) != 1 {
		t.Fatalf("post-promote token rows = %d", len(values))
	}
	if got, err := decryptToken(newKey, string(values[0].Value)); err != nil || got != raw {
		t.Fatalf("post-promote token = %q, %v", got, err)
	}
}

func TestRecoverEncryptionKeyRotationFailsClosedWithoutPreviousState(t *testing.T) {
	ctx := context.Background()
	configDir, logsDir := t.TempDir(), t.TempDir()
	store := openRotationTestStore(t)
	oldKey := []byte("01234567890123456789012345678901")
	newKey := []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
	cfg := rotationTestConfig(newKey, 2)
	writeRotationSecrets(t, configDir, newKey)
	raw := "own_missing_previous_state"
	ciphertext, err := encryptToken(oldKey, raw)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(raw))
	if err := store.CreateOwnerPrimary(ctx, database.TokenIssue{ID: "token-missing-previous", OwnerID: "owner-missing-previous", Kind: "primary", Hash: hex.EncodeToString(hash[:]), Prefix: raw[:12], Last4: raw[len(raw)-4:], Encrypted: ciphertext}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := RecoverEncryptionKeyRotation(ctx, configDir, logsDir, cfg, store); err == nil || !strings.Contains(err.Error(), "token-missing-previous") {
		t.Fatalf("recovery error = %v, want unreadable row id", err)
	}
}

func TestRecoverEncryptionKeyRotationRetiresExpiredOrInvalidPreviousKey(t *testing.T) {
	for _, test := range []struct {
		name    string
		wrapped string
		until   string
	}{
		{name: "expired", until: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)},
		{name: "invalid wrapper", wrapped: "not-a-wrapped-key", until: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			configDir, logsDir := t.TempDir(), t.TempDir()
			store := openRotationTestStore(t)
			oldKey := []byte("01234567890123456789012345678901")
			newKey := []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
			cfg := rotationTestConfig(newKey, 2)
			writeRotationSecrets(t, configDir, newKey)
			raw := "own_expired_previous_key"
			ciphertext, err := encryptToken(oldKey, raw)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256([]byte(raw))
			if err := store.CreateOwnerPrimary(ctx, database.TokenIssue{ID: "token-expired-previous", OwnerID: "owner-expired-previous", Kind: "primary", Hash: hex.EncodeToString(hash[:]), Prefix: raw[:12], Last4: raw[len(raw)-4:], Encrypted: ciphertext}, "test"); err != nil {
				t.Fatal(err)
			}
			wrapped := test.wrapped
			if wrapped == "" {
				wrapped, err = wrapEncryptionKey(newKey, oldKey)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := store.SetEncryptionRotationPrevious(ctx, wrapped, test.until, "127.0.0.1", "expiry test"); err != nil {
				t.Fatal(err)
			}
			if err := RecoverEncryptionKeyRotation(ctx, configDir, logsDir, cfg, store); err == nil || !strings.Contains(err.Error(), "token-expired-previous") {
				t.Fatalf("recovery error = %v, want unreadable row id", err)
			}
			remaining, _, err := store.EncryptionRotationState(ctx)
			if err != nil || remaining != "" {
				t.Fatalf("retired previous state = %q, %v", remaining, err)
			}
		})
	}
}

func TestRecoverEncryptionKeyRotationRetiresExpiredKeyOnlyAfterConfigSecretsAreChecked(t *testing.T) {
	ctx := context.Background()
	configDir, logsDir := t.TempDir(), t.TempDir()
	store := openRotationTestStore(t)
	oldKey := []byte("01234567890123456789012345678901")
	newKey := []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
	configValue := func(plaintext string) string {
		ciphertext, err := encryptSecurityValue(oldKey, []byte(plaintext))
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(ciphertext)
	}
	dnsValue := configValue("dns-token")
	backupValue := configValue("backup-password")
	secrets := "server:\n" +
		"  security:\n" +
		"    encryption_key: " + base64.RawStdEncoding.EncodeToString(newKey) + "\n" +
		"    encryption_key_version: 2\n" +
		"  ssl:\n" +
		"    letsencrypt:\n" +
		"      dns_credentials:\n" +
		"        DNS_API_TOKEN: \"enc:v1:" + dnsValue + "\"\n" +
		"  backup:\n" +
		"    encryption_password: \"enc:v1:" + backupValue + "\"\n"
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if err := os.WriteFile(secretsPath, []byte(secrets), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := rotationTestConfig(newKey, 2)
	wrapped, err := wrapEncryptionKey(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	expiredAt := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	if err := store.SetEncryptionRotationPrevious(ctx, wrapped, expiredAt, "local", "expiry config test"); err != nil {
		t.Fatal(err)
	}
	err = RecoverEncryptionKeyRotation(ctx, configDir, logsDir, cfg, store)
	if err == nil || !strings.Contains(err.Error(), "server.ssl.letsencrypt.dns_credentials") {
		t.Fatalf("expired config secret recovery error = %v, want DNS credential path", err)
	}
	remaining, _, err := store.EncryptionRotationState(ctx)
	if err != nil || remaining != "" {
		t.Fatalf("expired key state = %q, %v", remaining, err)
	}
	contents, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "enc:v1:"+dnsValue) || !strings.Contains(string(contents), "enc:v1:"+backupValue) {
		t.Fatalf("expired-key failure modified encrypted config values: %s", contents)
	}
}

func TestDecryptStoredTokenUsesPreviousKeyAndUpgradesCiphertext(t *testing.T) {
	ctx := context.Background()
	store := openRotationTestStore(t)
	oldKey := []byte("01234567890123456789012345678901")
	newKey := []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
	raw := "own_previous_key_fallback"
	ciphertext, err := encryptToken(oldKey, raw)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(raw))
	if err := store.CreateOwnerPrimary(ctx, database.TokenIssue{ID: "token-fallback-1", OwnerID: "owner-fallback-1", Kind: "primary", Hash: hex.EncodeToString(hash[:]), Prefix: raw[:12], Last4: raw[len(raw)-4:], Encrypted: ciphertext}, "test"); err != nil {
		t.Fatal(err)
	}
	if err := persistPreviousEncryptionKey(ctx, store, oldKey, newKey, time.Now().UTC(), "127.0.0.1", "fallback test"); err != nil {
		t.Fatal(err)
	}
	got, err := DecryptStoredToken(ctx, store, "token-fallback-1", ciphertext, newKey)
	if err != nil || got != raw {
		t.Fatalf("fallback token = %q, %v", got, err)
	}
	values := mustListEncryptionValues(t, store, "token_enc")
	if len(values) != 1 {
		t.Fatalf("token rows = %d", len(values))
	}
	if _, err := decryptToken(newKey, string(values[0].Value)); err != nil {
		t.Fatalf("fallback did not upgrade stored token: %v", err)
	}
}

func TestExportSecurityReportUsesPreviousKeyAndUpgradesAESBody(t *testing.T) {
	ctx := context.Background()
	store := openRotationTestStore(t)
	oldKey := []byte("01234567890123456789012345678901")
	newKey := []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
	body, err := encryptSecurityValue(oldKey, []byte("private report content"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertSecurityReport(ctx, "sec_1123456789abcdef", 1, "high", "API", body, "aes-256-gcm", nil, "no", nil, false, strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
	if err := persistPreviousEncryptionKey(ctx, store, oldKey, newKey, time.Now().UTC(), "127.0.0.1", "body fallback test"); err != nil {
		t.Fatal(err)
	}
	exported, err := ExportSecurityReportCiphertext(ctx, store, "sec_1123456789abcdef", newKey)
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := decryptSecurityValue(newKey, exported.Body)
	if err != nil || string(plaintext) != "private report content" {
		t.Fatalf("exported body = %q, %v", plaintext, err)
	}
	values := mustListEncryptionValues(t, store, "report_body_enc")
	if len(values) != 1 {
		t.Fatalf("AES report rows = %d", len(values))
	}
	if _, err := decryptSecurityValue(newKey, values[0].Value); err != nil {
		t.Fatalf("stored report body was not upgraded: %v", err)
	}
}

func TestDecryptStoredContactUsesPreviousKeyAndUpgradesCiphertext(t *testing.T) {
	ctx := context.Background()
	store := openRotationTestStore(t)
	oldKey := []byte("01234567890123456789012345678901")
	newKey := []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
	contact, err := encryptSecurityValue(oldKey, []byte(`{"email":"person@example.test"}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertSecurityReport(ctx, "sec_2123456789abcdef", 1, "high", "API", []byte("body"), "pgp", contact, "no", nil, false, strings.Repeat("c", 64)); err != nil {
		t.Fatal(err)
	}
	if err := persistPreviousEncryptionKey(ctx, store, oldKey, newKey, time.Now().UTC(), "127.0.0.1", "contact fallback test"); err != nil {
		t.Fatal(err)
	}
	plaintext, err := decryptStoredContact(ctx, store, "sec_2123456789abcdef", contact, newKey)
	if err != nil || string(plaintext) != `{"email":"person@example.test"}` {
		t.Fatalf("contact fallback = %q, %v", plaintext, err)
	}
	clear(plaintext)
	values := mustListEncryptionValues(t, store, "contact_enc")
	if len(values) != 1 {
		t.Fatalf("contact rows = %d", len(values))
	}
	upgraded, err := decryptSecurityValue(newKey, values[0].Value)
	if err != nil || string(upgraded) != `{"email":"person@example.test"}` {
		t.Fatalf("upgraded contact = %q, %v", upgraded, err)
	}
}

func TestEncryptionAuditReportsTamperedChainOnceAndResumesAppending(t *testing.T) {
	ctx := context.Background()
	logsDir := t.TempDir()
	store := openRotationTestStore(t)
	first, err := json.Marshal(encryptionAuditEvent{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Time: "2026-01-01T00:00:00.000Z", Event: "test.first", Category: "test", Severity: "info", Previous: strings.Repeat("0", 64)})
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(first)
	second, err := json.Marshal(encryptionAuditEvent{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAW", Time: "2026-01-01T00:00:01.000Z", Event: "test.second", Category: "test", Severity: "info", Previous: hex.EncodeToString(hash[:])})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(logsDir, "audit.log")
	contents := append(append(append([]byte(nil), first...), '\n'), append(second, '\n')...)
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	contents = bytes.Replace(contents, []byte("test.first"), []byte("test.tamper"), 1)
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := rotationTestConfig([]byte("01234567890123456789012345678901"), 2)
	if err := recordEncryptionRotation(ctx, store, logsDir, "2", cfg, "local", "chain test"); err != nil {
		t.Fatal(err)
	}
	if err := recordEncryptionRotation(ctx, store, logsDir, "2", cfg, "local", "chain test"); err != nil {
		t.Fatal(err)
	}
	final, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(final), `"event":"security.audit_chain_broken"`) != 1 || strings.Count(string(final), `"event":"security.encryption_key_rotated"`) != 1 {
		t.Fatalf("chain recovery events are not unique: %s", final)
	}
	var chainEvent map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(final), []byte{'\n'}) {
		var event map[string]any
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		if event["event"] == "security.audit_chain_broken" {
			chainEvent = event
		}
	}
	if chainEvent == nil {
		t.Fatal("missing audit chain break event")
	}
	if _, exists := chainEvent["source"]; exists {
		t.Fatalf("autonomous audit event has invalid source: %#v", chainEvent["source"])
	}
	actor, _ := chainEvent["actor"].(map[string]any)
	if actor["type"] != "system" || actor["ip"] != nil || actor["id"] != nil {
		t.Fatalf("autonomous audit actor = %#v", actor)
	}
}

func TestEncryptionAuditReportsMissingAnchorForNonzeroFirstPrevious(t *testing.T) {
	logsDir := t.TempDir()
	entry, err := json.Marshal(encryptionAuditEvent{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Event: "test.first", Previous: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "audit.log"), append(entry, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	_, _, _, reason, line, reported, err := scanEncryptionAudit(logsDir, filepath.Join(logsDir, "audit.log"), "2")
	if err != nil || reason != "anchor_missing" || line != 1 || reported {
		t.Fatalf("missing-anchor scan = reason %q line %d reported %t error %v", reason, line, reported, err)
	}
}

func openRotationTestStore(t *testing.T) *database.Store {
	t.Helper()
	store, err := database.Open(context.Background(), database.Options{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func rotationTestConfig(key []byte, version int) *config.Config {
	cfg := config.DefaultConfig()
	serverValues := cfg.Values["server"].(map[string]any)
	security := serverValues["security"].(map[string]any)
	security["encryption_key"] = base64.RawStdEncoding.EncodeToString(key)
	security["encryption_key_version"] = version
	return cfg
}

func writeRotationSecrets(t *testing.T, configDir string, key []byte) {
	t.Helper()
	contents := "server:\n  security:\n    encryption_key: " + base64.RawStdEncoding.EncodeToString(key) + "\n    encryption_key_version: 1\n"
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func mustListEncryptionValues(t *testing.T, store *database.Store, kind string) []database.EncryptedValue {
	t.Helper()
	values, err := store.ListEncryptionValues(context.Background(), kind, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	return values
}
