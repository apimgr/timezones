package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SecurityReportSummary contains triage metadata without exposing encrypted report contents.
type SecurityReportSummary struct {
	TrackingID, Status, Severity, Component string
	CreatedAt, UpdatedAt                    string
	ResearcherComment                       string
	DisclosureDate                          *string
	ClosedAt                                *string
}

// SecurityReportCiphertext contains an encrypted report body for secure CLI export.
type SecurityReportCiphertext struct {
	Body      []byte
	Algorithm string
}

var securityStatusRank = map[string]int{
	"received": 1, "triaged": 2, "confirmed": 3, "patching": 4, "disclosed": 5,
}

// ListSecurityReports returns operator-visible report metadata, optionally filtered by status.
func (s *Store) ListSecurityReports(ctx context.Context, status string) ([]SecurityReportSummary, error) {
	result := make([]SecurityReportSummary, 0)
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		query := "SELECT tracking_id,status,severity,component,created_at,updated_at,researcher_comment,disclosure_date,closed_at FROM " + TableName(s.driver, "security_reports")
		args := []any{}
		if status != "" {
			query += " WHERE status=?"
			args = append(args, status)
		}
		query += " ORDER BY created_at DESC,tracking_id DESC"
		rows, err := db.QueryContext(readCtx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var report SecurityReportSummary
			var disclosureDate, closedAt sql.NullString
			if err := rows.Scan(&report.TrackingID, &report.Status, &report.Severity, &report.Component, &report.CreatedAt, &report.UpdatedAt, &report.ResearcherComment, &disclosureDate, &closedAt); err != nil {
				return err
			}
			report.DisclosureDate, report.ClosedAt = nullableString(disclosureDate), nullableString(closedAt)
			result = append(result, report)
		}
		return rows.Err()
	})
	return result, err
}

// GetSecurityReportSummary returns one report's safe operator metadata.
func (s *Store) GetSecurityReportSummary(ctx context.Context, trackingID string) (SecurityReportSummary, error) {
	var report SecurityReportSummary
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		var disclosureDate, closedAt sql.NullString
		err := db.QueryRowContext(readCtx, "SELECT tracking_id,status,severity,component,created_at,updated_at,researcher_comment,disclosure_date,closed_at FROM "+TableName(s.driver, "security_reports")+" WHERE tracking_id=?", trackingID).Scan(&report.TrackingID, &report.Status, &report.Severity, &report.Component, &report.CreatedAt, &report.UpdatedAt, &report.ResearcherComment, &disclosureDate, &closedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSecurityReportUnavailable
		}
		report.DisclosureDate, report.ClosedAt = nullableString(disclosureDate), nullableString(closedAt)
		return err
	})
	return report, err
}

// ExportSecurityReport returns only the encrypted report body and its encryption algorithm.
func (s *Store) ExportSecurityReport(ctx context.Context, trackingID string) (SecurityReportCiphertext, error) {
	var ciphertext SecurityReportCiphertext
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		err := db.QueryRowContext(readCtx, "SELECT body_enc,body_alg FROM "+TableName(s.driver, "security_reports")+" WHERE tracking_id=?", trackingID).Scan(&ciphertext.Body, &ciphertext.Algorithm)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSecurityReportUnavailable
		}
		return err
	})
	return ciphertext, err
}

// SecurityReportContactCiphertext returns only the encrypted researcher contact fields needed for a status notice.
func (s *Store) SecurityReportContactCiphertext(ctx context.Context, trackingID string) ([]byte, error) {
	var ciphertext []byte
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		err := db.QueryRowContext(readCtx, "SELECT contact_enc FROM "+TableName(s.driver, "security_reports")+" WHERE tracking_id=?", trackingID).Scan(&ciphertext)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSecurityReportUnavailable
		}
		return err
	})
	return ciphertext, err
}

// UpdateSecurityReport advances a report's triage state and records a public thanks entry on disclosure.
func (s *Store) UpdateSecurityReport(ctx context.Context, trackingID string, status, comment, disclosureDate, severity *string) (string, string, error) {
	oldStatus, newStatus := "", ""
	err := s.Write(ctx, func(tx *sql.Tx) error {
		table := TableName(s.driver, "security_reports")
		var currentSeverity, creditPref string
		var creditName sql.NullString
		if err := tx.QueryRowContext(ctx, "SELECT status,severity,credit_pref,credit_name FROM "+table+" WHERE tracking_id=?", trackingID).Scan(&oldStatus, &currentSeverity, &creditPref, &creditName); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSecurityReportUnavailable
			}
			return err
		}
		newStatus = oldStatus
		if status != nil {
			if !validSecurityTransition(oldStatus, *status) {
				return fmt.Errorf("invalid security report status transition")
			}
			newStatus = *status
		}
		if severity != nil && !validSecuritySeverity(*severity) {
			return fmt.Errorf("invalid security report severity")
		}
		if comment != nil && (len([]rune(*comment)) > 2000 || strings.ContainsRune(*comment, '\x00')) {
			return fmt.Errorf("invalid researcher comment")
		}
		if disclosureDate != nil {
			if _, err := time.Parse("2006-01-02", *disclosureDate); err != nil {
				return fmt.Errorf("invalid disclosure date")
			}
		}
		updates := []string{"status=?", "updated_at=CURRENT_TIMESTAMP"}
		args := []any{newStatus}
		if severity != nil {
			updates = append(updates, "severity=?")
			args = append(args, *severity)
		}
		if comment != nil {
			updates = append(updates, "researcher_comment=?")
			args = append(args, *comment)
		}
		if disclosureDate != nil {
			updates = append(updates, "disclosure_date=?")
			args = append(args, *disclosureDate)
		}
		if newStatus == "disclosed" || newStatus == "wont_fix" {
			updates = append(updates, "closed_at=COALESCE(closed_at,CURRENT_TIMESTAMP)")
		}
		args = append(args, trackingID)
		if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET "+strings.Join(updates, ",")+" WHERE tracking_id=?", args...); err != nil {
			return err
		}
		if newStatus == "disclosed" && oldStatus != "disclosed" && creditPref != "no" {
			disclosureSeverity := currentSeverity
			if severity != nil {
				disclosureSeverity = *severity
			}
			credit := ""
			if creditName.Valid {
				credit = creditName.String
			}
			if creditPref == "anon" {
				var count int
				if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+TableName(s.driver, "security_thanks")+" WHERE credit LIKE 'Anonymous Researcher #%'").Scan(&count); err != nil {
					return err
				}
				credit = fmt.Sprintf("Anonymous Researcher #%d", count+1)
			}
			if credit == "" || len([]rune(credit)) > 120 {
				return fmt.Errorf("invalid security report credit")
			}
			_, err := tx.ExecContext(ctx, "INSERT INTO "+TableName(s.driver, "security_thanks")+"(tracking_id,credit,severity,disclosed_on) VALUES(?,?,?,?) ON CONFLICT(tracking_id) DO NOTHING", trackingID, credit, disclosureSeverity, time.Now().UTC().Format("2006-01-02"))
			if err != nil {
				return err
			}
		}
		return nil
	})
	return oldStatus, newStatus, err
}

func validSecuritySeverity(value string) bool {
	switch value {
	case "critical", "high", "medium", "low", "informational":
		return true
	default:
		return false
	}
}

func validSecurityTransition(current, next string) bool {
	if next == "wont_fix" {
		return current != "disclosed" && current != "wont_fix"
	}
	currentRank, currentOK := securityStatusRank[current]
	nextRank, nextOK := securityStatusRank[next]
	return currentOK && nextOK && nextRank >= currentRank && current != "wont_fix"
}

// CleanupCaptchaChallenges removes expired single-use challenges.
func (s *Store) CleanupCaptchaChallenges(ctx context.Context, now int64) (int64, error) {
	var deleted int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "DELETE FROM "+TableName(s.driver, "captcha_challenges")+" WHERE expires_at<=?", time.Unix(now, 0).UTC().Format(time.RFC3339))
		if err != nil {
			return err
		}
		deleted, err = result.RowsAffected()
		return err
	})
	return deleted, err
}

// CleanupSecurityReports removes only closed reports older than the configured retention interval.
func (s *Store) CleanupSecurityReports(ctx context.Context, retentionDays int, now time.Time) (int64, error) {
	if retentionDays < 1 {
		return 0, fmt.Errorf("security report retention must be positive")
	}
	cutoff := now.UTC().AddDate(0, 0, -retentionDays).Format("2006-01-02 15:04:05")
	var deleted int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "DELETE FROM "+TableName(s.driver, "security_reports")+" WHERE closed_at IS NOT NULL AND closed_at<=?", cutoff)
		if err != nil {
			return err
		}
		deleted, err = result.RowsAffected()
		return err
	})
	return deleted, err
}
