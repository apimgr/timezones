//go:build darwin

package app

import (
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

const platformIsDarwin = true

func migrateLegacyDarwinIdentity(name string, uid, gid int, directories []string) (bool, error) {
	legacyName := "_" + name
	legacy, err := userLookup(legacyName)
	if err != nil {
		if _, missing := err.(user.UnknownUserError); missing {
			return false, nil
		}
		return false, fmt.Errorf("look up legacy service account %q: %w", legacyName, err)
	}
	legacyUID, err := strconv.Atoi(legacy.Uid)
	if err != nil {
		return false, fmt.Errorf("parse legacy service account UID: %w", err)
	}
	for _, root := range directories {
		if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			var stat unix.Stat_t
			if err := unix.Lstat(path, &stat); err != nil {
				return err
			}
			if int(stat.Uid) != legacyUID {
				return nil
			}
			if err := os.Lchown(path, uid, gid); err != nil {
				return err
			}
			return nil
		}); err != nil {
			return false, fmt.Errorf("reassign legacy service account files under %s: %w", root, err)
		}
	}
	fmt.Fprintf(os.Stderr, "WARN: legacy service account %q remains; application data was reassigned to %q, remove the legacy account manually when no longer needed\n", legacyName, name)
	return true, nil
}

var userLookup = user.Lookup
