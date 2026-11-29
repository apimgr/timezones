package server

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/timezones/src/config"
)

// RotateAuditLog verifies the active chain, anchors its final entry, and only
// then archives the file so the next append can continue that chain.
func RotateAuditLog(dir string, cfg *config.Config, rotate, keep string, compress bool, now time.Time) error {
	encryptionAuditMu.Lock()
	defer encryptionAuditMu.Unlock()
	return rotateAuditLogLocked(dir, cfg, rotate, keep, compress, now)
}

func rotateAuditLogLocked(dir string, cfg *config.Config, rotate, keep string, compress bool, now time.Time) error {
	path := filepath.Join(dir, "audit.log")
	if err := validateAuditFilePath(path); err != nil {
		return err
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	info, statErr := file.Stat()
	closeErr := file.Close()
	if err := errors.Join(statErr, closeErr); err != nil {
		return err
	}
	if info.Size() == 0 {
		return nil
	}
	last, err := readAuditRotationState(dir)
	if err != nil {
		return err
	}
	if last.IsZero() {
		last = info.ModTime().UTC()
	}
	if !auditRotationDue(info.Size(), rotate, last, now) {
		return nil
	}
	_, _, lastHash, chainReason, chainLine, chainReported, err := scanEncryptionAudit(dir, path, "")
	if err != nil {
		return err
	}
	fileMode, ownerUID, groupID, err := configureEncryptionAuditPermissions(dir, cfg)
	if err != nil {
		return err
	}
	if chainReason != "" && !chainReported {
		identifier, err := newAuditULID(now.UTC())
		if err != nil {
			return err
		}
		line, err := json.Marshal(encryptionAuditEvent{
			ID: identifier, Time: now.UTC().Format("2006-01-02T15:04:05.000Z"), Event: "security.audit_chain_broken",
			Category: "security", Severity: "critical", Actor: map[string]string{"type": "system"},
			Target:  map[string]string{"type": "file", "id": "audit.log"},
			Details: map[string]string{"reason": chainReason, "line": fmt.Sprint(chainLine)},
			Result:  "failure", Previous: lastHash,
		})
		if err != nil {
			return err
		}
		if err := appendEncryptionAuditLine(path, fileMode, ownerUID, groupID, line); err != nil {
			return err
		}
		_, _, lastHash, _, _, _, err = scanEncryptionAudit(dir, path, "")
		if err != nil {
			return err
		}
	}
	if len(lastHash) != 64 {
		return errors.New("audit log has no valid final hash")
	}
	anchor := filepath.Join(dir, "audit.anchor")
	temporary := anchor + ".tmp"
	if err := os.WriteFile(temporary, []byte(lastHash+"\n"), 0600); err != nil {
		return err
	}
	if err := os.Chmod(temporary, 0600); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	if err := os.Rename(temporary, anchor); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	if os.Geteuid() == 0 && (ownerUID >= 0 || groupID >= 0) {
		if err := os.Chown(anchor, ownerUID, groupID); err != nil {
			return err
		}
	}
	date := now.UTC().Format("2006-01-02")
	archive := filepath.Join(dir, "audit.log."+date)
	for suffix := 1; ; suffix++ {
		_, archiveErr := os.Lstat(archive)
		_, gzipErr := os.Lstat(archive + ".gz")
		if errors.Is(archiveErr, os.ErrNotExist) && errors.Is(gzipErr, os.ErrNotExist) {
			break
		} else if archiveErr != nil && !errors.Is(archiveErr, os.ErrNotExist) {
			return archiveErr
		} else if gzipErr != nil && !errors.Is(gzipErr, os.ErrNotExist) {
			return gzipErr
		}
		archive = filepath.Join(dir, fmt.Sprintf("audit.log.%s.%d", date, suffix))
	}
	if err := os.Rename(path, archive); err != nil {
		return err
	}
	active, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, fileMode)
	if err != nil {
		return err
	}
	if err := active.Chmod(fileMode); err != nil {
		_ = active.Close()
		return err
	}
	if os.Geteuid() == 0 && (ownerUID >= 0 || groupID >= 0) {
		if err := active.Chown(ownerUID, groupID); err != nil {
			_ = active.Close()
			return err
		}
	}
	if err := active.Close(); err != nil {
		return err
	}
	if err := writeAuditRotationState(dir, now.UTC()); err != nil {
		return err
	}
	if keep == "none" {
		if err := os.Remove(archive); err != nil {
			return err
		}
		return nil
	}
	if compress {
		if err := compressAuditArchive(archive); err != nil {
			return err
		}
	}
	return pruneAuditArchives(dir, keep, now.UTC())
}

func rotateAuditAfterAppend(dir string, cfg *config.Config) error {
	if cfg == nil {
		return nil
	}
	rotate := configStringAt(cfg.Values, "server", "logs", "audit", "rotate")
	if rotate == "" {
		rotate = "daily"
	}
	keep := configStringAt(cfg.Values, "server", "logs", "audit", "keep")
	if keep == "" {
		keep = "none"
	}
	compress := configBoolAt(cfg.Values, "server", "logs", "audit", "compress")
	return rotateAuditLogLocked(dir, cfg, rotate, keep, compress, time.Now().UTC())
}

func auditRotationDue(size int64, policy string, last, now time.Time) bool {
	for _, item := range strings.Split(policy, ",") {
		item = strings.TrimSpace(item)
		if strings.HasSuffix(item, "MB") || strings.HasSuffix(item, "GB") {
			unit := int64(1024 * 1024)
			if strings.HasSuffix(item, "GB") {
				unit *= 1024
			}
			count, err := strconv.ParseInt(item[:len(item)-2], 10, 64)
			if err == nil && size >= count*unit {
				return true
			}
		}
		boundary := time.Time{}
		switch item {
		case "daily":
			boundary = time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
		case "weekly":
			utc := now.UTC()
			boundary = time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
			boundary = boundary.AddDate(0, 0, -((int(boundary.Weekday()) + 6) % 7))
		case "monthly":
			utc := now.UTC()
			boundary = time.Date(utc.Year(), utc.Month(), 1, 0, 0, 0, 0, time.UTC)
		case "yearly":
			utc := now.UTC()
			boundary = time.Date(utc.Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
		}
		if !boundary.IsZero() && last.Before(boundary) && !now.UTC().Before(boundary) {
			return true
		}
	}
	return false
}

func readAuditRotationState(dir string) (time.Time, error) {
	path := filepath.Join(dir, ".audit.log.rotated_at")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	seconds, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse audit rotation state: %w", err)
	}
	return time.Unix(seconds, 0).UTC(), nil
}

func writeAuditRotationState(dir string, at time.Time) error {
	path := filepath.Join(dir, ".audit.log.rotated_at")
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, []byte(strconv.FormatInt(at.Unix(), 10)+"\n"), 0600); err != nil {
		return err
	}
	if err := os.Chmod(temporary, 0600); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

func compressAuditArchive(path string) error {
	input, err := os.Open(path)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(path+".gz", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	writer := gzip.NewWriter(output)
	_, copyErr := io.Copy(writer, input)
	closeWriterErr := writer.Close()
	closeOutputErr := output.Close()
	if err := errors.Join(copyErr, closeWriterErr, closeOutputErr); err != nil {
		_ = os.Remove(path + ".gz")
		return err
	}
	return os.Remove(path)
}

func pruneAuditArchives(dir, keep string, now time.Time) error {
	archives, err := filepath.Glob(filepath.Join(dir, "audit.log.20*"))
	if err != nil {
		return err
	}
	sort.Strings(archives)
	if keep == "forever" {
		return nil
	}
	if count, err := strconv.Atoi(keep); err == nil {
		for len(archives) > count {
			if err := os.Remove(archives[0]); err != nil {
				return err
			}
			archives = archives[1:]
		}
		return nil
	}
	if len(keep) < 2 {
		return fmt.Errorf("invalid audit retention %q", keep)
	}
	count, err := strconv.Atoi(keep[:len(keep)-1])
	if err != nil {
		return err
	}
	cutoff := now
	switch keep[len(keep)-1] {
	case 'd':
		cutoff = now.AddDate(0, 0, -count)
	case 'w':
		cutoff = now.AddDate(0, 0, -7*count)
	case 'm':
		cutoff = now.AddDate(0, -count, 0)
	default:
		return fmt.Errorf("invalid audit retention %q", keep)
	}
	var errs []error
	for _, archive := range archives {
		info, err := os.Stat(archive)
		if err != nil {
			errs = append(errs, err)
		} else if info.ModTime().Before(cutoff) {
			errs = append(errs, os.Remove(archive))
		}
	}
	return errors.Join(errs...)
}
