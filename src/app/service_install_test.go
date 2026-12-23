package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/timezones/src/paths"
)

func TestEnsureSharedServiceParentAllowsServiceTraversal(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "apimgr")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := ensureSharedServiceParent(parent); err != nil {
		t.Fatalf("ensure parent permissions: %v", err)
	}
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatalf("stat parent: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0711 {
		t.Fatalf("parent mode = %04o, want 0711", mode)
	}
}

func TestIsSharedServiceParentOnlyMatchesManagedOrganizationPaths(t *testing.T) {
	for _, test := range []struct {
		name string
		path string
		want bool
	}{
		{"data parent", filepath.Join("/var/lib", paths.OrgName), true},
		{"backup parent", filepath.Join("/mnt/Backups", paths.OrgName), true},
		{"custom parent", filepath.Join(t.TempDir(), paths.OrgName), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := isSharedServiceParent(test.path); got != test.want {
				t.Fatalf("isSharedServiceParent(%q) = %t, want %t", test.path, got, test.want)
			}
		})
	}
}
