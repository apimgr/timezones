package database

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"time"
)

var ErrSecurityReportUnavailable = errors.New("security report is unavailable")

var ErrSecretNotFound = errors.New("application secret not found")
var ErrCaptchaUnavailable = errors.New("captcha challenge is unavailable")

// SecurityReportStatus contains only the fields exposed on a one-use-per-day researcher status page.
type SecurityReportStatus struct {
	Status            string
	Severity          string
	ResearcherComment string
	DisclosureDate    *string
	ClosedAt          *string
}

// SecurityThanksEntry is the public, non-sensitive researcher acknowledgment record.
type SecurityThanksEntry struct {
	Credit      string
	Severity    string
	DisclosedOn string
}

// GetSecret retrieves one application secret by its canonical key.
func (s *Store) GetSecret(ctx context.Context, name string) (string, error) {
	var value string
	mirror := s.MirrorEngine()
	servedLocal := false
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		servedLocal = mirror != nil && db == mirror.LocalDB()
		err := db.QueryRowContext(readCtx, "SELECT value FROM "+TableName(s.driver, "app_secrets")+" WHERE name=?", name).Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSecretNotFound
		}
		return err
	})
	if err == nil && servedLocal {
		value, err = mirror.DecryptSecretValue(value)
	}
	return value, err
}

// InsertSecurityReport persists an encrypted report and its non-sensitive triage metadata.
func (s *Store) InsertSecurityReport(ctx context.Context, trackingID string, idWindow int64, severity, component string, bodyEnc []byte, bodyAlg string, contactEnc []byte, creditPref string, creditName *string, cveRequested bool, tokenHash string) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+TableName(s.driver, "security_reports")+"(tracking_id,id_window,severity,component,body_enc,body_alg,contact_enc,credit_pref,credit_name,cve_requested,token_hash) VALUES(?,?,?,?,?,?,?,?,?,?,?)", trackingID, idWindow, severity, component, bodyEnc, bodyAlg, contactEnc, creditPref, creditName, cveRequested, tokenHash)
		return err
	})
}

// GetSecurityReportStatus validates and consumes a status token for the current UTC day.
func (s *Store) GetSecurityReportStatus(ctx context.Context, trackingID, tokenHash, todayUTC string) (SecurityReportStatus, error) {
	var result SecurityReportStatus
	err := s.Write(ctx, func(tx *sql.Tx) error {
		var storedHash, lastUsed string
		var disclosureDate, closedAt sql.NullString
		query := "SELECT status,severity,researcher_comment,disclosure_date,closed_at,token_hash,COALESCE(token_last_used,'') FROM " + TableName(s.driver, "security_reports") + " WHERE tracking_id=?"
		if err := tx.QueryRowContext(ctx, query, trackingID).Scan(&result.Status, &result.Severity, &result.ResearcherComment, &disclosureDate, &closedAt, &storedHash, &lastUsed); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSecurityReportUnavailable
			}
			return err
		}
		if len(storedHash) != len(tokenHash) || subtle.ConstantTimeCompare([]byte(storedHash), []byte(tokenHash)) != 1 || lastUsed == todayUTC {
			return ErrSecurityReportUnavailable
		}
		if closedAt.Valid && closedAt.String != "" {
			closed, ok := parseSecurityClosedAt(closedAt.String)
			if !ok || !time.Now().UTC().Before(closed.Add(30*24*time.Hour)) {
				return ErrSecurityReportUnavailable
			}
		}
		result.DisclosureDate = nullableString(disclosureDate)
		result.ClosedAt = nullableString(closedAt)
		_, err := tx.ExecContext(ctx, "UPDATE "+TableName(s.driver, "security_reports")+" SET token_last_used=?,updated_at=CURRENT_TIMESTAMP WHERE tracking_id=?", todayUTC, trackingID)
		return err
	})
	return result, err
}

func parseSecurityClosedAt(value string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

// ListSecurityThanks returns public acknowledgment entries in disclosure-date order.
func (s *Store) ListSecurityThanks(ctx context.Context) ([]SecurityThanksEntry, error) {
	entries := make([]SecurityThanksEntry, 0)
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		rows, err := db.QueryContext(readCtx, "SELECT credit,severity,disclosed_on FROM "+TableName(s.driver, "security_thanks")+" ORDER BY disclosed_on DESC,tracking_id DESC")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var entry SecurityThanksEntry
			if err := rows.Scan(&entry.Credit, &entry.Severity, &entry.DisclosedOn); err != nil {
				return err
			}
			entries = append(entries, entry)
		}
		return rows.Err()
	})
	return entries, err
}

// CreateCaptchaChallenge stores a single-use challenge answer hash until its expiration time.
func (s *Store) CreateCaptchaChallenge(ctx context.Context, id, answerHash string, expiresAt int64) error {
	if id == "" || len(answerHash) != 64 || expiresAt <= time.Now().Unix() {
		return ErrCaptchaUnavailable
	}
	expires := time.Unix(expiresAt, 0).UTC().Format(time.RFC3339)
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+TableName(s.driver, "captcha_challenges")+"(id,answer_hash,expires_at) VALUES(?,?,?)", id, answerHash, expires)
		return err
	})
}

// ConsumeCaptchaChallenge deletes a challenge regardless of whether the supplied answer is correct.
func (s *Store) ConsumeCaptchaChallenge(ctx context.Context, id, answerHash string, now int64) error {
	valid := false
	err := s.Write(ctx, func(tx *sql.Tx) error {
		table := TableName(s.driver, "captcha_challenges")
		var storedHash, expiresAt string
		err := tx.QueryRowContext(ctx, "SELECT answer_hash,expires_at FROM "+table+" WHERE id=?", id).Scan(&storedHash, &expiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE id=?", id); err != nil {
			return err
		}
		expires, err := time.Parse(time.RFC3339, expiresAt)
		valid = err == nil && now < expires.Unix() && len(storedHash) == len(answerHash) && subtle.ConstantTimeCompare([]byte(storedHash), []byte(answerHash)) == 1
		return nil
	})
	if err != nil {
		return err
	}
	if !valid {
		return ErrCaptchaUnavailable
	}
	return nil
}
