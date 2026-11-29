//go:build linux

package service

import (
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/apimgr/timezones/src/paths"
)

func TestRemoveOnlyServiceIdentityCreatedByApplication(t *testing.T) {
	oldRoot := sysRoot
	oldLookupUser, oldLookupGroup, oldDelete := lookupServiceUser, lookupServiceGroup, deleteSystemAccount
	t.Cleanup(func() {
		sysRoot = oldRoot
		lookupServiceUser, lookupServiceGroup, deleteSystemAccount = oldLookupUser, oldLookupGroup, oldDelete
	})
	sysRoot = t.TempDir()
	marker := withRoot(paths.ServiceIdentityMarkerPath())
	if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte(`{"user_created":true,"group_created":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	lookupServiceUser = func(name string) (*user.User, error) { return &user.User{Username: name}, nil }
	lookupServiceGroup = func(name string) (*user.Group, error) { return &user.Group{Name: name}, nil }
	var deleted []string
	deleteSystemAccount = func(kind, name string) error {
		deleted = append(deleted, kind+":"+name)
		return nil
	}
	ownership, err := loadServiceIdentityOwnership()
	if err != nil {
		t.Fatalf("load ownership marker: %v", err)
	}
	if err := removeServiceIdentity(ownership); err != nil {
		t.Fatalf("remove service identity: %v", err)
	}
	if !reflect.DeepEqual(deleted, []string{"user:timezones"}) {
		t.Fatalf("removed accounts = %v", deleted)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("ownership marker remains after cleanup: %v", err)
	}
}

func TestServiceIdentityOwnershipMarkerValidation(t *testing.T) {
	oldRoot := sysRoot
	t.Cleanup(func() { sysRoot = oldRoot })
	sysRoot = t.TempDir()
	marker := withRoot(paths.ServiceIdentityMarkerPath())
	if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte(`{"user_created":true}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadServiceIdentityOwnership(); err == nil {
		t.Fatal("insecure ownership marker permissions were accepted")
	}
}

func TestRemoveServiceIdentityRefusesChangedUserID(t *testing.T) {
	oldRoot := sysRoot
	oldUser, oldDelete := lookupServiceUser, deleteSystemAccount
	t.Cleanup(func() { sysRoot = oldRoot; lookupServiceUser = oldUser; deleteSystemAccount = oldDelete })
	sysRoot = t.TempDir()
	marker := withRoot(paths.ServiceIdentityMarkerPath())
	if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte(`{"user_created":true,"user_id":899}`), 0600); err != nil {
		t.Fatal(err)
	}
	lookupServiceUser = func(name string) (*user.User, error) { return &user.User{Username: name, Uid: "900"}, nil }
	deleted := false
	deleteSystemAccount = func(string, string) error { deleted = true; return nil }
	ownership, err := loadServiceIdentityOwnership()
	if err != nil {
		t.Fatalf("load marker: %v", err)
	}
	if err := removeServiceIdentity(ownership); err == nil || deleted {
		t.Fatalf("changed user removal result err=%v deleted=%v", err, deleted)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("marker was removed after account conflict: %v", err)
	}
}
