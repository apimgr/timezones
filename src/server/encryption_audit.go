package server

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
	"github.com/apimgr/timezones/src/paths"
)

const auditBase32 = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var encryptionAuditMu sync.Mutex

type encryptionAuditEvent struct {
	ID       string            `json:"id"`
	Time     string            `json:"time"`
	Event    string            `json:"event"`
	Category string            `json:"category"`
	Severity string            `json:"severity"`
	Actor    map[string]string `json:"actor"`
	Target   map[string]string `json:"target"`
	Details  map[string]string `json:"details"`
	Result   string            `json:"result"`
	Source   string            `json:"source,omitempty"`
	Previous string            `json:"prev"`
}

func recordEncryptionRotation(ctx context.Context, store *database.Store, logsDir, version string, cfg *config.Config, actorIP, reason string) error {
	encryptionAuditMu.Lock()
	defer encryptionAuditMu.Unlock()
	path := filepath.Join(logsDir, "audit.log")
	if err := os.MkdirAll(logsDir, 0700); err != nil {
		return err
	}
	fileMode, ownerUID, groupID, err := configureEncryptionAuditPermissions(logsDir, cfg)
	if err != nil {
		return err
	}
	priorID, found, previous, chainReason, chainLine, chainReported, err := scanEncryptionAudit(logsDir, path, version)
	if err != nil {
		return err
	}
	if chainReason != "" && !chainReported {
		chainID, err := newAuditULID(time.Now().UTC())
		if err != nil {
			return err
		}
		broken := encryptionAuditEvent{
			ID: chainID, Time: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), Event: "security.audit_chain_broken",
			Category: "security", Severity: "critical", Actor: map[string]string{"type": "system"},
			Target:  map[string]string{"type": "file", "id": "audit.log"},
			Details: map[string]string{"reason": chainReason, "line": fmt.Sprint(chainLine)},
			Result:  "failure", Previous: previous,
		}
		line, err := json.Marshal(broken)
		if err != nil {
			return err
		}
		if err := appendEncryptionAuditLine(path, fileMode, ownerUID, groupID, line, cfg); err != nil {
			return err
		}
		hash := sha256.Sum256(line)
		previous = hex.EncodeToString(hash[:])
		if err := store.RecordSecurityAuditEvent(ctx, broken.Event, "file", "audit.log", "", map[string]string{"audit_id": chainID, "reason": chainReason, "line": fmt.Sprint(chainLine)}); err != nil {
			log.Printf("audit.mirror_failed event=%s audit_id=%s", broken.Event, chainID)
		}
	}
	if found {
		mirrored, mirrorErr := store.HasSecurityAuditEvent(ctx, "security.encryption_key_rotated", "encryption_key", version, priorID)
		if mirrorErr == nil && mirrored {
			return nil
		}
		if err := store.RecordSecurityAuditEvent(ctx, "security.encryption_key_rotated", "encryption_key", version, actorIP, map[string]string{"audit_id": priorID, "version": version, "reason": reason}); err != nil {
			log.Printf("audit.mirror_failed event=security.encryption_key_rotated audit_id=%s", priorID)
		}
		return nil
	}
	identifier, err := newAuditULID(time.Now().UTC())
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	event := encryptionAuditEvent{
		ID: identifier, Time: now.Format("2006-01-02T15:04:05.000Z"), Event: "security.encryption_key_rotated",
		Category: "security", Severity: "info", Actor: map[string]string{"type": "operator", "ip": actorIP},
		Target:  map[string]string{"type": "encryption_key", "id": version},
		Details: map[string]string{"version": version, "reason": reason}, Result: "success", Source: "cli", Previous: previous,
	}
	line, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if err := appendEncryptionAuditLine(path, fileMode, ownerUID, groupID, line, cfg); err != nil {
		return err
	}
	if err := store.RecordSecurityAuditEvent(ctx, event.Event, "encryption_key", version, actorIP, map[string]string{"audit_id": identifier, "version": version, "reason": reason}); err != nil {
		log.Printf("audit.mirror_failed event=%s audit_id=%s", event.Event, identifier)
	}
	return nil
}

func appendEncryptionAuditLine(path string, fileMode os.FileMode, ownerUID, groupID int, line []byte, cfg ...*config.Config) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, fileMode)
	if err != nil {
		return err
	}
	if err := file.Chmod(fileMode); err != nil {
		_ = file.Close()
		return err
	}
	if os.Geteuid() == 0 && (ownerUID >= 0 || groupID >= 0) {
		if err := file.Chown(ownerUID, groupID); err != nil {
			_ = file.Close()
			return err
		}
	}
	if info, statErr := file.Stat(); statErr != nil {
		_ = file.Close()
		return statErr
	} else if info.Size() > 0 {
		var last [1]byte
		if _, readErr := file.ReadAt(last[:], info.Size()-1); readErr != nil {
			_ = file.Close()
			return readErr
		}
		if last[0] != '\n' {
			if _, err := file.Write([]byte{'\n'}); err != nil {
				_ = file.Close()
				return err
			}
		}
	}
	if _, err := file.Write(append(line, '\n')); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if len(cfg) > 0 {
		return rotateAuditAfterAppend(filepath.Dir(path), cfg[0])
	}
	return nil
}

func recordEncryptionRotationVersion(ctx context.Context, store *database.Store, logsDir string, version int, cfg *config.Config, auditDetails ...string) error {
	actorIP, reason := "", ""
	if len(auditDetails) >= 2 {
		actorIP, reason = auditDetails[0], auditDetails[1]
	} else {
		var err error
		actorIP, reason, err = store.EncryptionRotationAuditDetails(ctx)
		if err != nil {
			return err
		}
	}
	if actorIP == "" {
		actorIP = "127.0.0.1"
	}
	if reason == "" {
		reason = "Interrupted rotation recovered at startup"
	}
	return recordEncryptionRotation(ctx, store, logsDir, fmt.Sprint(version), cfg, actorIP, reason)
}

func configureEncryptionAuditPermissions(logsDir string, cfg *config.Config) (os.FileMode, int, int, error) {
	info, err := os.Stat(logsDir)
	if err != nil {
		return 0, -1, -1, err
	}
	groupName := ""
	if cfg != nil {
		groupName = configStringAt(cfg.Values, "server", "logs", "audit", "group")
	}
	systemMode := os.Geteuid() == 0 || groupName != "" || info.Mode().Perm()&0040 != 0
	if !systemMode {
		if err := os.Chmod(logsDir, 0700); err != nil {
			return 0, -1, -1, err
		}
		return 0600, os.Geteuid(), -1, nil
	}
	groupID := -1
	ownerUID := os.Geteuid()
	if os.Geteuid() == 0 {
		if account, lookupErr := user.Lookup(paths.ProjectName); lookupErr == nil {
			if id, parseErr := strconv.Atoi(account.Uid); parseErr == nil {
				ownerUID = id
			}
		}
		if group, lookupErr := user.LookupGroup(paths.ProjectName); lookupErr == nil {
			if id, parseErr := strconv.Atoi(group.Gid); parseErr == nil {
				groupID = id
			}
		}
	}
	if groupName != "" {
		group, lookupErr := user.LookupGroup(groupName)
		if lookupErr != nil {
			log.Printf("WARN: audit group %q is unavailable; using the log directory group", groupName)
		} else if id, parseErr := strconv.Atoi(group.Gid); parseErr != nil {
			return 0, -1, -1, fmt.Errorf("parse audit group id: %w", parseErr)
		} else {
			groupID = id
		}
	}
	if err := os.Chmod(logsDir, 0750); err != nil {
		return 0, -1, -1, err
	}
	if os.Geteuid() == 0 && (ownerUID >= 0 || groupID >= 0) {
		if err := os.Chown(logsDir, ownerUID, groupID); err != nil {
			return 0, -1, -1, err
		}
	}
	return 0640, ownerUID, groupID, nil
}

func scanEncryptionAudit(logsDir, path, version string) (string, bool, string, string, int, bool, error) {
	if err := validateAuditFilePath(path); err != nil {
		return "", false, "", "", 0, false, err
	}
	anchorPath := filepath.Join(logsDir, "audit.anchor")
	if err := validateAuditFilePath(anchorPath); err != nil {
		return "", false, "", "", 0, false, err
	}
	anchorFile, err := os.Open(anchorPath)
	anchor := []byte(nil)
	if errors.Is(err, os.ErrNotExist) {
		anchorFile = nil
	} else if err != nil {
		return "", false, "", "", 0, false, err
	} else {
		anchor, err = io.ReadAll(io.LimitReader(anchorFile, 129))
		closeErr := anchorFile.Close()
		if err != nil {
			return "", false, "", "", 0, false, err
		}
		if closeErr != nil {
			return "", false, "", "", 0, false, closeErr
		}
	}
	expected := strings.Repeat("0", 64)
	chainReason := ""
	chainLine := 0
	if len(anchor) != 0 {
		expected = strings.TrimSpace(string(anchor))
		if len(expected) != 64 {
			chainReason, chainLine = "anchor_mismatch", 1
			expected = strings.Repeat("0", 64)
		} else if _, err := hex.DecodeString(expected); err != nil || strings.ToLower(expected) != expected {
			chainReason, chainLine = "anchor_mismatch", 1
			expected = strings.Repeat("0", 64)
		}
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		if len(anchor) != 0 {
			return "", false, expected, "anchor_mismatch", 1, false, nil
		}
		return "", false, expected, "", 0, false, nil
	}
	if err != nil {
		return "", false, "", "", 0, false, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	priorID := ""
	found := false
	chainReported := false
	lastHash := ""
	lineNumber := 0
	for scanner.Scan() {
		line := scanner.Bytes()
		lineNumber++
		var event struct {
			ID       string            `json:"id"`
			Event    string            `json:"event"`
			Previous string            `json:"prev"`
			Target   map[string]string `json:"target"`
			Details  map[string]string `json:"details"`
		}
		parseErr := json.Unmarshal(line, &event)
		if parseErr != nil || len(event.Previous) != 64 || event.Previous != expected {
			if chainReason == "" {
				switch {
				case lineNumber == 1 && anchorFile == nil && parseErr == nil && event.Previous != strings.Repeat("0", 64):
					chainReason = "anchor_missing"
				case lineNumber == 1 && len(anchor) != 0:
					chainReason = "anchor_mismatch"
				default:
					chainReason = "chain_mismatch"
				}
				chainLine = lineNumber
			}
		}
		if event.Event == "security.encryption_key_rotated" && event.Target["id"] == version {
			priorID, found = event.ID, true
		}
		if event.Event == "security.audit_chain_broken" && event.Details["reason"] == chainReason && event.Details["line"] == fmt.Sprint(chainLine) {
			chainReported = true
		}
		hash := sha256.Sum256(line)
		expected = hex.EncodeToString(hash[:])
		lastHash = expected
	}
	if err := scanner.Err(); err != nil {
		return "", false, "", "", 0, false, err
	}
	if lastHash == "" {
		lastHash = expected
	}
	return priorID, found, lastHash, chainReason, chainLine, chainReported, nil
}

func validateAuditFilePath(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("audit path is not a regular file")
	}
	return nil
}

func newAuditULID(now time.Time) (string, error) {
	var raw [16]byte
	millis := uint64(now.UnixMilli())
	for index := 5; index >= 0; index-- {
		raw[index] = byte(millis)
		millis >>= 8
	}
	if _, err := rand.Read(raw[6:]); err != nil {
		return "", err
	}
	value := new(big.Int).SetBytes(raw[:])
	base := big.NewInt(32)
	var encoded [26]byte
	for index := len(encoded) - 1; index >= 0; index-- {
		quotient, remainder := new(big.Int), new(big.Int)
		quotient.QuoRem(value, base, remainder)
		encoded[index] = auditBase32[remainder.Int64()]
		value = quotient
	}
	if value.Sign() != 0 {
		return "", fmt.Errorf("ULID overflow")
	}
	return string(encoded[:]), nil
}
