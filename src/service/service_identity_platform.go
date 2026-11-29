//go:build darwin || freebsd

package service

import (
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"strconv"

	"github.com/apimgr/timezones/src/paths"
)

var (
	lookupPlatformServiceUser     = user.Lookup
	lookupPlatformServiceGroup    = user.LookupGroup
	deletePlatformServiceIdentity = deletePlatformServiceAccount
)

type serviceIdentityOwnership struct {
	UserCreated              bool `json:"user_created"`
	GroupCreated             bool `json:"group_created"`
	UserID                   int  `json:"user_id,omitempty"`
	GroupID                  int  `json:"group_id,omitempty"`
	LegacyMigrationCompleted bool `json:"legacy_migration_completed,omitempty"`
}

func loadServiceIdentityOwnership() (serviceIdentityOwnership, error) {
	var ownership serviceIdentityOwnership
	marker := withRoot(paths.ServiceIdentityMarkerPath())
	info, err := os.Lstat(marker)
	if os.IsNotExist(err) {
		return ownership, nil
	}
	if err != nil {
		return ownership, fmt.Errorf("inspect service identity marker: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return ownership, fmt.Errorf("marker must be a regular mode 0600 file")
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		return ownership, fmt.Errorf("read service identity marker: %w", err)
	}
	if err := json.Unmarshal(data, &ownership); err != nil {
		return serviceIdentityOwnership{}, fmt.Errorf("parse service identity marker: %w", err)
	}
	return ownership, nil
}

func removeServiceIdentity(ownership serviceIdentityOwnership) error {
	name := appName
	if ownership.UserCreated {
		if account, err := lookupPlatformServiceUser(name); err == nil {
			if ownership.UserID != 0 && account.Uid != strconv.Itoa(ownership.UserID) {
				return fmt.Errorf("service user %q changed UID; refusing to delete an account not recorded by this application", name)
			}
			if err := deletePlatformServiceIdentity("user", name); err != nil {
				return err
			}
		} else if _, unknown := err.(user.UnknownUserError); !unknown {
			return fmt.Errorf("look up service user %q: %w", name, err)
		}
	}
	if ownership.GroupCreated {
		if group, err := lookupPlatformServiceGroup(name); err == nil {
			if ownership.GroupID != 0 && group.Gid != strconv.Itoa(ownership.GroupID) {
				return fmt.Errorf("service group %q changed GID; refusing to delete a group not recorded by this application", name)
			}
			if err := deletePlatformServiceIdentity("group", name); err != nil {
				return err
			}
		} else if _, unknown := err.(user.UnknownGroupError); !unknown {
			return fmt.Errorf("look up service group %q: %w", name, err)
		}
	}
	marker := withRoot(paths.ServiceIdentityMarkerPath())
	if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove service identity marker: %w", err)
	}
	return nil
}
