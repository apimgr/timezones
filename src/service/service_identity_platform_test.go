//go:build darwin || freebsd

package service

import (
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/apimgr/timezones/src/paths"
)

func TestRemoveServiceIdentityDeletesOnlyMarkedPlatformAccounts(t *testing.T) {
	oldRoot := sysRoot
	oldUser, oldGroup, oldDelete := lookupPlatformServiceUser, lookupPlatformServiceGroup, deletePlatformServiceIdentity
	t.Cleanup(func() {
		sysRoot = oldRoot
		lookupPlatformServiceUser = oldUser
		lookupPlatformServiceGroup = oldGroup
		deletePlatformServiceIdentity = oldDelete
	})
	sysRoot = t.TempDir()
	marker := withRoot(paths.ServiceIdentityMarkerPath())
	if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte(`{"user_created":true,"group_created":false,"user_id":899,"legacy_migration_completed":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	lookupPlatformServiceUser = func(name string) (*user.User, error) { return &user.User{Username: name, Uid: "899"}, nil }
	lookupPlatformServiceGroup = func(name string) (*user.Group, error) { return &user.Group{Name: name, Gid: "899"}, nil }
	var deleted []string
	deletePlatformServiceIdentity = func(kind, name string) error { deleted = append(deleted, kind+":"+name); return nil }
	ownership, err := loadServiceIdentityOwnership()
	if err != nil {
		t.Fatalf("load ownership: %v", err)
	}
	if !ownership.LegacyMigrationCompleted {
		t.Fatal("legacy migration state was not preserved")
	}
	if err := removeServiceIdentity(ownership); err != nil {
		t.Fatalf("remove identity: %v", err)
	}
	if !reflect.DeepEqual(deleted, []string{"user:timezones"}) {
		t.Fatalf("deleted accounts = %v", deleted)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("marker remains: %v", err)
	}
}

func TestRemoveServiceIdentityPreservesChangedPlatformAccount(t *testing.T) {
	oldRoot := sysRoot
	oldUser, oldDelete := lookupPlatformServiceUser, deletePlatformServiceIdentity
	t.Cleanup(func() {
		sysRoot = oldRoot
		lookupPlatformServiceUser = oldUser
		deletePlatformServiceIdentity = oldDelete
	})
	sysRoot = t.TempDir()
	lookupPlatformServiceUser = func(name string) (*user.User, error) { return &user.User{Username: name, Uid: "900"}, nil }
	deleted := false
	deletePlatformServiceIdentity = func(string, string) error { deleted = true; return nil }
	err := removeServiceIdentity(serviceIdentityOwnership{UserCreated: true, UserID: 899})
	if err == nil || deleted {
		t.Fatalf("changed account result err=%v deleted=%v", err, deleted)
	}
}
