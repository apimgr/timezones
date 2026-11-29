//go:build linux

package app

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestServiceIdentityOwnershipMarkerRoundTrip(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root-owned system identity marker directory")
	}
	oldMarkerPath := serviceIdentityMarkerPath
	t.Cleanup(func() { serviceIdentityMarkerPath = oldMarkerPath })
	directory := t.TempDir()
	marker := filepath.Join(directory, ".service-identity")
	serviceIdentityMarkerPath = func() string { return marker }

	initial, err := readServiceIdentityOwnership()
	if err != nil {
		t.Fatalf("read missing marker: %v", err)
	}
	if initial != (serviceIdentityOwnership{}) {
		t.Fatalf("missing marker returned ownership %#+v", initial)
	}
	want := serviceIdentityOwnership{UserCreated: true, GroupCreated: false}
	want.UserID = 899
	want.LegacyMigrationCompleted = true
	if err := writeServiceIdentityOwnership(want); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	info, err := os.Stat(marker)
	if err != nil {
		t.Fatalf("stat marker: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("marker mode = %o, want 600", info.Mode().Perm())
	}
	got, err := readServiceIdentityOwnership()
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ownership = %#v, want %#v", got, want)
	}
}

func TestSelectAvailableServiceIDUsesHighestSharedUnreservedID(t *testing.T) {
	uidUsed := map[int]bool{899: true}
	gidUsed := map[int]bool{898: true}
	id, err := selectAvailableServiceID(897, 899, func(id int) (bool, error) { return uidUsed[id], nil }, func(id int) (bool, error) { return gidUsed[id], nil })
	if err != nil {
		t.Fatalf("select service ID: %v", err)
	}
	if id != 897 {
		t.Fatalf("selected ID = %d, want 897", id)
	}
}

func TestSelectAvailableServiceIDSkipsReservedAndReportsExhaustion(t *testing.T) {
	used := func(int) (bool, error) { return false, nil }
	if id, err := selectAvailableServiceID(998, 999, used, used); err == nil || id != 0 {
		t.Fatalf("reserved range result = (%d, %v), want no available ID", id, err)
	}
	alwaysUsed := func(int) (bool, error) { return true, nil }
	if id, err := selectAvailableServiceID(200, 201, alwaysUsed, used); err == nil || id != 0 {
		t.Fatalf("exhausted range result = (%d, %v), want no available ID", id, err)
	}
}

func TestValidServiceAccountShell(t *testing.T) {
	for _, shell := range []string{"/sbin/nologin", "/usr/sbin/nologin", "/bin/false", "/usr/bin/false"} {
		if !validServiceAccountShell(shell) {
			t.Errorf("rejected non-login shell %q", shell)
		}
	}
	for _, shell := range []string{"/bin/sh", "", "/sbin/nologin/extra"} {
		if validServiceAccountShell(shell) {
			t.Errorf("accepted login-capable shell %q", shell)
		}
	}
}

func TestServiceIdentityAccountCommandArguments(t *testing.T) {
	if got, want := systemGroupArgs("timezones", 899), []string{"--system", "--gid", "899", "timezones"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("system group args = %v, want %v", got, want)
	}
	if got, want := busyboxGroupArgs("timezones", 899), []string{"-S", "-g", "899", "timezones"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("BusyBox group args = %v, want %v", got, want)
	}
	if got, want := systemUserArgs("timezones", "899", "/var/lib/apimgr/timezones"), []string{"--system", "--uid", "899", "--no-create-home", "--home-dir", "/var/lib/apimgr/timezones", "--gid", "899", "--shell", "/sbin/nologin", "--comment", "timezones service account", "timezones"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("system user args = %v, want %v", got, want)
	}
	if got, want := busyboxUserArgs("timezones", "899", "/var/lib/apimgr/timezones"), []string{"-S", "-D", "-H", "-u", "899", "-h", "/var/lib/apimgr/timezones", "-G", "timezones", "-s", "/sbin/nologin", "-g", "timezones service account", "timezones"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("BusyBox user args = %v, want %v", got, want)
	}
}

func TestServiceIdentityOwnershipMarkerRejectsWritableParent(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root-owned system identity marker directory")
	}
	oldMarkerPath := serviceIdentityMarkerPath
	t.Cleanup(func() { serviceIdentityMarkerPath = oldMarkerPath })
	directory := t.TempDir()
	if err := os.Chmod(directory, 0777); err != nil {
		t.Fatal(err)
	}
	serviceIdentityMarkerPath = func() string { return filepath.Join(directory, ".service-identity") }
	if err := writeServiceIdentityOwnership(serviceIdentityOwnership{UserCreated: true}); err == nil {
		t.Fatal("writable marker directory was accepted")
	}
}
