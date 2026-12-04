package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/apimgr/timezones/src/common/logging"
	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
)

var securityTrackingIDPattern = regexp.MustCompile(`^sec_[0-9a-f]{16}$`)
var securityReportStatusValues = map[string]struct{}{
	"received": {}, "triaged": {}, "confirmed": {}, "patching": {}, "disclosed": {}, "wont_fix": {},
}

// RecordSecurityAuditFileEvent appends a security event to the tamper-evident
// audit.log and mirrors its metadata into the database audit table.
func RecordSecurityAuditFileEvent(ctx context.Context, store *database.Store, logsDir string, cfg *config.Config, action, actorName, actorIP, targetType, targetID string, details map[string]string) error {
	complianceEvent := strings.HasPrefix(action, "compliance.")
	if (store == nil && !complianceEvent) || action == "" || targetType == "" {
		return errors.New("invalid security audit event")
	}
	encryptionAuditMu.Lock()
	defer encryptionAuditMu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(logsDir, 0700); err != nil {
		return fmt.Errorf("create audit log directory: %w", err)
	}
	path := filepath.Join(logsDir, "audit.log")
	mode, owner, group, err := configureEncryptionAuditPermissions(logsDir, cfg)
	if err != nil {
		return fmt.Errorf("configure audit log permissions: %w", err)
	}
	_, _, previous, chainReason, chainLine, chainReported, err := scanEncryptionAudit(logsDir, path, "")
	if err != nil {
		return fmt.Errorf("inspect audit log chain: %w", err)
	}
	if chainReason != "" && !chainReported {
		brokenID, err := newAuditULID(time.Now().UTC())
		if err != nil {
			return err
		}
		broken := encryptionAuditEvent{
			ID: brokenID, Time: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), Event: "security.audit_chain_broken",
			Category: "security", Severity: "critical", Actor: map[string]string{"type": "system"},
			Target:  map[string]string{"type": "file", "id": "audit.log"},
			Details: map[string]string{"reason": chainReason, "line": fmt.Sprint(chainLine)}, Result: "failure", Previous: previous,
		}
		line, err := json.Marshal(broken)
		if err != nil {
			return err
		}
		if err := appendEncryptionAuditLine(path, mode, owner, group, line, cfg); err != nil {
			return err
		}
		previous = auditLineHash(line)
		if store != nil {
			if err := store.RecordSecurityAuditEvent(ctx, broken.Event, "file", "audit.log", actorIP, map[string]string{"audit_id": brokenID, "reason": chainReason, "line": fmt.Sprint(chainLine)}); err != nil {
				return fmt.Errorf("mirror audit chain event: %w", err)
			}
		}
	}
	id, err := newAuditULID(time.Now().UTC())
	if err != nil {
		return err
	}
	eventDetails := make(map[string]string, len(details)+2)
	for key, value := range details {
		eventDetails[key] = value
	}
	if actorName != "" && !complianceEvent {
		eventDetails["os_user"] = actorName
	}
	eventDetails["audit_id"] = id
	actorType, category := "operator", "security"
	if complianceEvent {
		category = "compliance"
		actorType = "anonymous"
		if actorName != "" {
			actorType = "owner"
		}
	}
	actor := map[string]string{"type": actorType, "ip": actorIP}
	if actorName != "" {
		actor["id"] = actorName
	}
	source := "cli"
	if complianceEvent {
		source = "web"
	}
	event := encryptionAuditEvent{
		ID: id, Time: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), Event: action,
		Category: category, Severity: "info",
		Actor:   actor,
		Target:  map[string]string{"type": targetType, "id": targetID},
		Details: eventDetails, Result: "success", Source: source, Previous: previous,
	}
	line, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode audit event: %w", err)
	}
	if err := appendEncryptionAuditLine(path, mode, owner, group, line, cfg); err != nil {
		return fmt.Errorf("append audit event: %w", err)
	}
	if store != nil {
		if err := store.RecordSecurityAuditEvent(ctx, action, targetType, targetID, actorIP, eventDetails); err != nil {
			return fmt.Errorf("mirror audit event: %w", err)
		}
	}
	return nil
}

// AppendSecurityReportStatusLog writes a metadata-only status event using the
// configured security.log format and owner-only file permissions.
func AppendSecurityReportStatusLog(logsDir string, cfg *config.Config, trackingID, oldStatus, newStatus string, managers ...*logging.Manager) error {
	if !securityTrackingIDPattern.MatchString(trackingID) || !validSecurityLogStatus(oldStatus) || !validSecurityLogStatus(newStatus) {
		return errors.New("invalid security report status log event")
	}
	if len(managers) > 0 && managers[0] != nil {
		return managers[0].WriteSecurityReportStatus(trackingID, oldStatus, newStatus)
	}
	format := "fail2ban"
	if cfg != nil {
		if configured, ok := configValueAt(cfg.Values, "server", "logs", "security", "format").(string); ok {
			format = strings.ToLower(strings.TrimSpace(configured))
		}
	}
	if format == "" {
		format = "fail2ban"
	}
	now := time.Now().UTC()
	timestamp := now.Format("2006-01-02T15:04:05.000Z")
	line, err := formatSecurityReportStatusLog(format, timestamp, trackingID, oldStatus, newStatus)
	if err != nil {
		return err
	}
	if logsDir == "" {
		return errors.New("security log directory is unavailable")
	}
	if err := os.MkdirAll(logsDir, 0700); err != nil {
		return fmt.Errorf("create security log directory: %w", err)
	}
	path := filepath.Join(logsDir, "security.log")
	if err := validateAuditFilePath(path); err != nil {
		return fmt.Errorf("validate security log path: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("open security log: %w", err)
	}
	closeWithError := func(cause error) error {
		if closeErr := file.Close(); closeErr != nil {
			return errors.Join(cause, closeErr)
		}
		return cause
	}
	if err := file.Chmod(0600); err != nil {
		return closeWithError(fmt.Errorf("secure security log: %w", err))
	}
	if info, err := file.Stat(); err != nil {
		return closeWithError(fmt.Errorf("stat security log: %w", err))
	} else if info.Size() > 0 {
		var last [1]byte
		if _, err := file.ReadAt(last[:], info.Size()-1); err != nil {
			return closeWithError(fmt.Errorf("inspect security log ending: %w", err))
		}
		if last[0] != '\n' {
			if _, err := file.Write([]byte{'\n'}); err != nil {
				return closeWithError(fmt.Errorf("repair security log ending: %w", err))
			}
		}
	}
	if _, err := file.WriteString(line + "\n"); err != nil {
		return closeWithError(fmt.Errorf("append security log: %w", err))
	}
	if err := file.Sync(); err != nil {
		return closeWithError(fmt.Errorf("sync security log: %w", err))
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close security log: %w", err)
	}
	return nil
}

func validSecurityLogStatus(status string) bool {
	_, ok := securityReportStatusValues[status]
	return ok
}

func formatSecurityReportStatusLog(format, timestamp, trackingID, oldStatus, newStatus string) (string, error) {
	switch format {
	case "fail2ban":
		return fmt.Sprintf("%s [security] security.report_updated tracking_id=%s old_status=%s new_status=%s", timestamp, trackingID, oldStatus, newStatus), nil
	case "syslog":
		return fmt.Sprintf("<134>1 %s - timezones - SECURITY [security event=\"security.report_updated\" tracking_id=\"%s\" old_status=\"%s\" new_status=\"%s\"]", timestamp, trackingID, oldStatus, newStatus), nil
	case "cef":
		return fmt.Sprintf("CEF:0|apimgr|timezones|1|security.report_updated|Security report status updated|5|tracking_id=%s old_status=%s new_status=%s", trackingID, oldStatus, newStatus), nil
	case "json":
		line, err := json.Marshal(struct {
			Time       string `json:"time"`
			Level      string `json:"level"`
			Event      string `json:"event"`
			TrackingID string `json:"tracking_id"`
			OldStatus  string `json:"old_status"`
			NewStatus  string `json:"new_status"`
		}{timestamp, "INFO", "security.report_updated", trackingID, oldStatus, newStatus})
		return string(line), err
	case "text":
		return fmt.Sprintf("%s [SECURITY] security.report_updated tracking_id=%s old_status=%s new_status=%s", timestamp, trackingID, oldStatus, newStatus), nil
	default:
		return "", fmt.Errorf("unsupported security log format %q", format)
	}
}
