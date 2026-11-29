package server

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/apimgr/timezones/src/config"
)

func TestRecordSecurityAuditFileEventWritesChainedAuditAndMirror(t *testing.T) {
	ctx := context.Background()
	store := openRotationTestStore(t)
	logsDir := t.TempDir()
	cfg := rotationTestConfig([]byte("01234567890123456789012345678901"), 1)
	if err := RecordSecurityAuditFileEvent(ctx, store, logsDir, cfg, "security.private_key_exported", "operator", "local", "pgp_key", "security", map[string]string{"reason": "disaster recovery"}); err != nil {
		t.Fatalf("RecordSecurityAuditFileEvent(): %v", err)
	}
	contents, err := os.ReadFile(filepath.Join(logsDir, "audit.log"))
	if err != nil {
		t.Fatalf("read audit.log: %v", err)
	}
	var event encryptionAuditEvent
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(contents))), &event); err != nil {
		t.Fatalf("decode audit.log event: %v", err)
	}
	if event.Event != "security.private_key_exported" || event.Previous != strings.Repeat("0", 64) || event.Actor["id"] != "operator" || event.Actor["ip"] != "local" || event.Details["os_user"] != "operator" || event.Details["reason"] != "disaster recovery" {
		t.Fatalf("unexpected audit event: %#v", event)
	}
	found, err := store.HasSecurityAuditEvent(ctx, event.Event, "pgp_key", "security", event.ID)
	if err != nil || !found {
		t.Fatalf("database audit mirror found=%v, err=%v", found, err)
	}
}

func TestAppendSecurityReportStatusLogFormatsAndPermissions(t *testing.T) {
	for _, test := range []struct {
		format string
		want   string
	}{
		{format: "fail2ban", want: "[security] security.report_updated"},
		{format: "syslog", want: "<134>1 "},
		{format: "cef", want: "CEF:0|apimgr|timezones|1|security.report_updated"},
		{format: "json", want: `"event":"security.report_updated"`},
		{format: "text", want: "[SECURITY] security.report_updated"},
	} {
		t.Run(test.format, func(t *testing.T) {
			logsDir := t.TempDir()
			cfg := &config.Config{Values: map[string]any{"server": map[string]any{"logs": map[string]any{"security": map[string]any{"format": test.format}}}}}
			if err := AppendSecurityReportStatusLog(logsDir, cfg, "sec_0123456789abcdef", "received", "triaged"); err != nil {
				t.Fatalf("AppendSecurityReportStatusLog(): %v", err)
			}
			path := filepath.Join(logsDir, "security.log")
			contents, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read security.log: %v", err)
			}
			line := string(contents)
			if !strings.Contains(line, test.want) || !strings.Contains(line, "sec_0123456789abcdef") || !strings.Contains(line, "received") || !strings.Contains(line, "triaged") {
				t.Fatalf("security.log line %q missing expected status event fields", line)
			}
			if !strings.HasSuffix(line, "\n") || strings.HasSuffix(line, "\n\n") || strings.Contains(line, "\r") || strings.ContainsAny(line, "\x1b\x00") {
				t.Fatalf("security.log line has invalid newline or control characters: %q", line)
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("security.log permissions = %v, %v; want 0600", info, err)
			}
			if test.format == "json" {
				var event map[string]any
				if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &event); err != nil {
					t.Fatalf("decode JSON security.log line: %v", err)
				}
				if event["old_status"] != "received" || event["new_status"] != "triaged" {
					t.Fatalf("JSON security event = %#v", event)
				}
			}
		})
	}
}

func TestAppendSecurityReportStatusLogRejectsMalformedFields(t *testing.T) {
	logsDir := t.TempDir()
	for _, event := range [][3]string{
		{"sec_0123456789abcdef\nforged", "received", "triaged"},
		{"sec_0123456789abcdef", "received\nforged", "triaged"},
		{"sec_0123456789abcdef", "received", "unknown"},
	} {
		if err := AppendSecurityReportStatusLog(logsDir, nil, event[0], event[1], event[2]); err == nil {
			t.Errorf("AppendSecurityReportStatusLog(%q, %q, %q) unexpectedly succeeded", event[0], event[1], event[2])
		}
	}
}

func TestCertifySecurityPGPKey(t *testing.T) {
	retiring, err := openpgp.NewEntity("Retiring Security", "", "security@example.test", nil)
	if err != nil {
		t.Fatalf("generate retiring key: %v", err)
	}
	rotated, err := openpgp.NewEntity("Rotated Security", "", "security@example.test", nil)
	if err != nil {
		t.Fatalf("generate rotated key: %v", err)
	}
	if err := certifySecurityPGPKey(rotated, retiring); err != nil {
		t.Fatalf("certify rotated key: %v", err)
	}

	public := new(bytes.Buffer)
	writer, err := armor.Encode(public, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatalf("create public armor: %v", err)
	}
	if err := rotated.Serialize(writer); err != nil {
		t.Fatalf("serialize rotated public key: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close public armor: %v", err)
	}
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(public.Bytes()))
	if err != nil || len(ring) != 1 {
		t.Fatalf("read rotated public key: ring=%d err=%v", len(ring), err)
	}
	newKey := ring[0]
	newIdentity := newKey.PrimaryIdentity()
	if newIdentity == nil || newIdentity.UserId == nil {
		t.Fatal("rotated public key has no primary identity")
	}
	oldIdentity := retiring.PrimaryIdentity()
	if oldIdentity == nil || oldIdentity.UserId == nil {
		t.Fatal("retiring key has no primary identity")
	}

	var certified bool
	for _, signature := range newIdentity.Signatures {
		if signature == nil || signature.IssuerKeyId == nil || *signature.IssuerKeyId != retiring.PrimaryKey.KeyId || signature.SigType != packet.SigTypeGenericCert {
			continue
		}
		if signature.SignerUserId == nil || *signature.SignerUserId != oldIdentity.UserId.Id {
			t.Fatalf("rotation certification signer identity = %v, want %q", signature.SignerUserId, oldIdentity.UserId.Id)
		}
		if err := retiring.PrimaryKey.VerifyUserIdSignature(newIdentity.UserId.Id, newKey.PrimaryKey, signature); err != nil {
			t.Fatalf("verify retiring-key certification: %v", err)
		}
		certified = true
	}
	if !certified {
		t.Fatal("rotated public key does not contain a certification from the retiring key")
	}
}
