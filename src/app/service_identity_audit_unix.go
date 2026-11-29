//go:build linux || darwin || freebsd

package app

import (
	"fmt"
	"log"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
)

func setAuditLogOwnership(logsDir, auditGroup string, uid, serviceGID int) error {
	groupID := serviceGID
	if auditGroup != "" {
		group, err := user.LookupGroup(auditGroup)
		if err != nil {
			if _, unknown := err.(user.UnknownGroupError); !unknown {
				return fmt.Errorf("look up audit group %q: %w", auditGroup, err)
			}
			log.Printf("WARN: audit group %q is unavailable; using the service group", auditGroup)
		} else {
			groupID, err = strconv.Atoi(group.Gid)
			if err != nil {
				return fmt.Errorf("parse audit group id: %w", err)
			}
		}
	}
	if err := os.Chown(logsDir, uid, groupID); err != nil {
		return err
	}
	if err := os.Chmod(logsDir, 0750); err != nil {
		return err
	}
	auditPath := filepath.Join(logsDir, "audit.log")
	info, err := os.Lstat(auditPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("audit log path is not a regular file")
	}
	if err := os.Chown(auditPath, uid, groupID); err != nil {
		return err
	}
	return os.Chmod(auditPath, 0640)
}
