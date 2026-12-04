package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSafePath(t *testing.T) {
	for _, test := range []struct {
		input string
		want  string
	}{
		{input: "/myadmin/", want: "myadmin"},
		{input: "//admin", want: "admin"},
		{input: "/my//admin", want: "my/admin"},
		{input: "///a//b///", want: "a/b"},
		{input: "", want: ""},
	} {
		got, err := SafePath(test.input)
		if err != nil || got != test.want {
			t.Errorf("SafePath(%q) = %q, %v; want %q, nil", test.input, got, err, test.want)
		}
	}
	for _, input := range []string{"/../admin", "/server/admin/../secret", "....", "/Admin", "/server/admin/<script>"} {
		if got, err := SafePath(input); err == nil {
			t.Errorf("SafePath(%q) = %q, nil; want an error", input, got)
		}
	}
}

func TestResolveOwnedPathResolvesExternalAndDanglingLinks(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "external", "data")
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "data")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	resolved, err := ResolveOwnedPath(link, true, true)
	if err != nil {
		t.Fatalf("ResolveOwnedPath(existing link): %v", err)
	}
	if resolved != target {
		t.Fatalf("resolved path = %q, want %q", resolved, target)
	}
	if info, err := os.Stat(link); err != nil || !info.IsDir() {
		t.Fatalf("dangling directory target was not created: info=%v err=%v", info, err)
	}
}

func TestResolveOwnedPathRejectsSymlinkLoop(t *testing.T) {
	root := t.TempDir()
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	if err := os.Symlink(second, first); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(first, second); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveOwnedPath(first, true, false); err == nil {
		t.Fatal("ResolveOwnedPath() accepted a symlink loop")
	}
}
