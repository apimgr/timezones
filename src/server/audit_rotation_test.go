package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/config"
)

func TestRotateAuditLogAnchorsAndStartsNextChain(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(encryptionAuditEvent{
		ID: "01TEST", Time: "2026-01-01T00:00:00.000Z", Event: "test.event",
		Category: "security", Severity: "info", Actor: map[string]string{"type": "system"},
		Target: map[string]string{"type": "test"}, Details: map[string]string{}, Result: "success",
		Previous: strings.Repeat("0", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "audit.log")
	if err := os.WriteFile(path, append(line, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	previousDay := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, previousDay, previousDay); err != nil {
		t.Fatal(err)
	}
	rotatedAt := time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)
	policy := &config.Config{Values: map[string]any{"server": map[string]any{"logs": map[string]any{"audit": map[string]any{}}}}}
	if err := RotateAuditLog(dir, policy, "daily", "forever", false, rotatedAt); err != nil {
		t.Fatalf("RotateAuditLog(): %v", err)
	}
	hash := sha256.Sum256(line)
	wantAnchor := hex.EncodeToString(hash[:]) + "\n"
	anchor, err := os.ReadFile(filepath.Join(dir, "audit.anchor"))
	if err != nil || string(anchor) != wantAnchor {
		t.Fatalf("audit.anchor = %q, %v; want %q", anchor, err, wantAnchor)
	}
	if _, err := os.Stat(filepath.Join(dir, "audit.log.2026-01-02")); err != nil {
		t.Fatalf("rotated archive not found: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("new active audit.log not found: %v", err)
	}
	_, _, previous, reason, _, _, err := scanEncryptionAudit(dir, path, "")
	if err != nil || reason != "" || previous != hex.EncodeToString(hash[:]) {
		t.Fatalf("scan rotated chain = previous %q, reason %q, err %v", previous, reason, err)
	}
}

func TestAuditRotationWaitsForUTCPeriodBoundary(t *testing.T) {
	last := time.Date(2026, time.March, 8, 5, 0, 0, 0, time.UTC)
	before := time.Date(2026, time.March, 8, 23, 59, 59, 0, time.UTC)
	after := time.Date(2026, time.March, 9, 0, 0, 0, 0, time.UTC)
	if auditRotationDue(10, "daily", last, before) {
		t.Fatal("daily rotation triggered before UTC midnight")
	}
	if !auditRotationDue(10, "daily", last, after) {
		t.Fatal("daily rotation did not trigger at UTC midnight")
	}
}
