package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/database"
)

func TestSchedulerMaintenanceHelpers(t *testing.T) {
	if got := schedulerTimestamp(nil); got != "-" {
		t.Fatalf("schedulerTimestamp(nil) = %q", got)
	}
	value := int64(1)
	if got := schedulerTimestamp(&value); got != "1970-01-01T00:00:01Z" {
		t.Fatalf("schedulerTimestamp() = %q", got)
	}
	if got := schedulerStatus(&database.SchedulerTask{}); got != "pending" {
		t.Fatalf("schedulerStatus(nil status) = %q", got)
	}
	lastStatus := "failed"
	if got := schedulerStatus(&database.SchedulerTask{LastStatus: &lastStatus}); got != lastStatus {
		t.Fatalf("schedulerStatus(status) = %q", got)
	}
	for _, id := range []string{"ssl_renewal", "security_cleanup", "keyserver_retry", "token_cleanup", "log_rotation", "healthcheck_self", "tor_health", "i2p_health"} {
		if schedulerTaskCanDisable(id) {
			t.Errorf("scheduler task %q can be disabled", id)
		}
	}
	if !schedulerTaskCanDisable("backup") {
		t.Fatal("ordinary scheduler task cannot be disabled")
	}

	path := filepath.Join(t.TempDir(), "nested", "maintenance.yml")
	if err := writeAtomic(path, []byte("atomic"), 0600); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil || string(content) != "atomic" {
		t.Fatalf("atomic content = %q, %v", content, err)
	}
	if err := saveSchedulerEnabled(filepath.Dir(filepath.Dir(path)), "database_check", false); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(path)), "yaml.d", "maintenance.yml"))
	if err != nil || !strings.Contains(string(config), "enabled: false") {
		t.Fatalf("saved scheduler config = %q, %v", config, err)
	}
}

func TestSecurityMaintenanceParsersAndFileSafety(t *testing.T) {
	validID := "sec_0123456789abcdef"
	for _, test := range []struct {
		command string
		args    []string
		valid   bool
	}{
		{"list", nil, true}, {"list", []string{"--status", "triaged"}, true},
		{"list", []string{"--status", "unknown"}, false}, {"show", []string{validID}, true},
		{"show", []string{validID, "extra"}, false}, {"export", []string{validID}, true},
		{"export", []string{validID, "--output", "report.json"}, true},
		{"update", []string{validID, "--status", "confirmed", "--severity", "high"}, true},
		{"update", []string{validID, "--comment", "reviewed"}, true},
		{"update", []string{validID}, false}, {"update", []string{validID, "--status"}, false},
		{"update", []string{validID, "--severity", "critical", "--severity", "high"}, false},
		{"update", []string{validID, "--disclosure-date", "not-a-date"}, false},
		{"unknown", []string{validID}, false},
	} {
		_, err := parseSecurityMaintenanceOptions(test.command, test.args)
		if (err == nil) != test.valid {
			t.Errorf("parseSecurityMaintenanceOptions(%q, %v) error = %v", test.command, test.args, err)
		}
	}
	if command, args := takeMaintenanceCommand([]string{"list", "--status", "open"}); command != "list" || strings.Join(args, ",") != "--status,open" {
		t.Fatalf("takeMaintenanceCommand() = %q, %v", command, args)
	}
	if command, args := takeMaintenanceCommand(nil); command != "" || args != nil {
		t.Fatalf("takeMaintenanceCommand(empty) = %q, %v", command, args)
	}
	for _, value := range []string{"received", "triaged", "confirmed", "patching", "disclosed", "wont_fix"} {
		if !validMaintenanceSecurityStatus(value) {
			t.Errorf("security status %q rejected", value)
		}
	}
	for _, value := range []string{"critical", "high", "medium", "low", "informational"} {
		if !validMaintenanceSeverity(value) {
			t.Errorf("security severity %q rejected", value)
		}
	}
	if !validSecurityTrackingID(validID) || validSecurityTrackingID("sec_0123456789ABCDEf") || validSecurityTrackingID("bad") {
		t.Fatal("security tracking ID validation failed")
	}

	path := filepath.Join(t.TempDir(), "report.json")
	if err := writeMaintenanceFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeMaintenanceFile(path, []byte("overwrite"), 0600); err == nil {
		t.Fatal("existing output file was overwritten")
	}
	link := filepath.Join(t.TempDir(), "report-link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := writeMaintenanceFile(link, []byte("overwrite"), 0600); err == nil {
		t.Fatal("symlink output was accepted")
	}
	if got := operatorTokenStatus(database.OperatorTokenSummary{}); got != "active" {
		t.Fatalf("operatorTokenStatus() = %q", got)
	}
	revokedAt := time.Now().Unix()
	if got := operatorTokenStatus(database.OperatorTokenSummary{RevokedAt: &revokedAt}); got != "revoked" {
		t.Fatalf("revoked token status = %q", got)
	}
	expired := time.Now().Add(-time.Hour).Unix()
	if got := operatorTokenStatus(database.OperatorTokenSummary{ExpiresAt: &expired}); got != "expired" {
		t.Fatalf("expired token status = %q", got)
	}
}
