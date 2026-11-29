package server

import (
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/config"
)

func TestRotateInstallationSecretKeepsPreviousSecurityIDsValidDuringGrace(t *testing.T) {
	ctx := context.Background()
	store := openRotationTestStore(t)
	configDir, logsDir := t.TempDir(), t.TempDir()
	cfg := config.DefaultConfig()
	before := New(nil, cfg, "", "", "", "", "")
	before.SetDatabase(store)
	before.SetConfigDir(configDir)
	now := time.Now().UTC()
	window := now.Unix() / securityIDWindowSeconds
	priorID, err := before.securityIDForWindow(window)
	if err != nil {
		t.Fatal(err)
	}
	if err := RotateInstallationSecret(ctx, configDir, logsDir, cfg, store, "local", "rotation test"); err != nil {
		t.Fatal(err)
	}
	after := New(nil, cfg, "", "", "", "", "")
	after.SetDatabase(store)
	after.SetConfigDir(configDir)
	if gotWindow, valid := after.validSecurityID(priorID, now); !valid || gotWindow != window {
		t.Fatalf("previous security id validation = (%d, %t), want (%d, true)", gotWindow, valid, window)
	}
	previous, until, actorIP, reason, err := store.InstallationRotationState(ctx)
	if err != nil || previous == "" || actorIP != "local" || reason != "rotation test" {
		t.Fatalf("previous installation secret state = %q, %q, %q, %q, %v", previous, until, actorIP, reason, err)
	}
	expires, err := time.Parse(time.RFC3339, until)
	if err != nil || expires.Before(time.Now().Add(6*24*time.Hour)) || expires.After(time.Now().Add(8*24*time.Hour)) {
		t.Fatalf("previous installation secret expiry = %q, %v", until, err)
	}
	if err := RecoverInstallationSecretRotation(ctx, after, logsDir); err != nil {
		t.Fatalf("repeat installation rotation recovery: %v", err)
	}
}

func TestDecryptPGPPrivateKeyFallsBackToPreviousInstallationSecret(t *testing.T) {
	ctx := context.Background()
	store := openRotationTestStore(t)
	cfg := config.DefaultConfig()
	application := New(nil, cfg, "", "", "", "", "")
	application.SetDatabase(store)
	application.SetConfigDir(t.TempDir())
	plaintext := []byte("private-key-payload")
	envelope, err := application.encryptPGPPrivateKey(plaintext)
	if err != nil {
		t.Fatal(err)
	}
	previous, err := store.GetSecret(ctx, "installation_secret")
	if err != nil {
		t.Fatal(err)
	}
	newSecret := make([]byte, 32)
	for index := range newSecret {
		newSecret[index] = byte(index + 1)
	}
	if err := store.RotateInstallationSecret(ctx, previous, encodeTestInstallationSecret(newSecret), time.Now().UTC().Add(installationSecretGrace).Format(time.RFC3339), "local", "test recovery"); err != nil {
		t.Fatal(err)
	}
	decrypted, err := application.decryptPGPPrivateKey(envelope)
	if err != nil || string(decrypted) != string(plaintext) {
		t.Fatalf("decrypt with previous installation secret = %q, %v", decrypted, err)
	}
	clear(decrypted)
}

func encodeTestInstallationSecret(value []byte) string {
	return base64.StdEncoding.EncodeToString(value)
}
