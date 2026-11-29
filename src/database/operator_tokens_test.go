package database

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOperatorTokenListingAndPrefixResolution(t *testing.T) {
	store := openOperatorTestStore(t)
	created := time.Now().Unix()
	issue := TokenIssue{ID: "token-primary", OwnerID: "owner-primary", Kind: "primary", Hash: "primary-hash", Prefix: "own_AbCdEfGh", Last4: "EfGh", Encrypted: "ciphertext", CreatedAt: created}
	if err := store.CreateOwnerPrimary(context.Background(), issue, "test"); err != nil {
		t.Fatalf("CreateOwnerPrimary() error = %v", err)
	}
	entries, err := store.ListOperatorTokens(context.Background())
	if err != nil {
		t.Fatalf("ListOperatorTokens() error = %v", err)
	}
	if len(entries) != 1 || entries[0].OwnerID != issue.OwnerID || entries[0].Prefix != issue.Prefix || entries[0].Kind != "primary" {
		t.Fatalf("operator token entries = %#v", entries)
	}
	if entries[0].ID != issue.ID || entries[0].CreatedAt != created || entries[0].Name != nil {
		t.Fatalf("operator token metadata = %#v", entries[0])
	}
	resolved, err := store.FindOperatorTokenByPrefix(context.Background(), "own_AbCd")
	if err != nil || resolved.ID != issue.ID {
		t.Fatalf("FindOperatorTokenByPrefix() = %#v, %v", resolved, err)
	}
	if _, err := store.FindOperatorTokenByPrefix(context.Background(), "own_%"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("invalid prefix error = %v, want ErrTokenNotFound", err)
	}
	if _, err := store.FindOperatorTokenByPrefix(context.Background(), "own_ZzZz"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("missing prefix error = %v, want ErrTokenNotFound", err)
	}
}

func TestOperatorTokenPrefixAmbiguity(t *testing.T) {
	store := openOperatorTestStore(t)
	for _, owner := range []string{"owner-one", "owner-two"} {
		issue := TokenIssue{ID: owner + "-token", OwnerID: owner, Kind: "primary", Hash: owner + "-hash", Prefix: "own_AbCdEfGh", Last4: "EfGh", Encrypted: "ciphertext"}
		if err := store.CreateOwnerPrimary(context.Background(), issue, "test"); err != nil {
			t.Fatalf("CreateOwnerPrimary(%s) error = %v", owner, err)
		}
	}
	if _, err := store.FindOperatorTokenByPrefix(context.Background(), "own_AbCd"); !errors.Is(err, ErrTokenPrefixAmbiguous) {
		t.Fatalf("ambiguous prefix error = %v, want ErrTokenPrefixAmbiguous", err)
	}
}

func openOperatorTestStore(t *testing.T) *Store {
	t.Helper()
	root := filepath.Join(os.TempDir(), "apimgr")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatalf("create project temp root: %v", err)
	}
	dir, err := os.MkdirTemp(root, "timezones-")
	if err != nil {
		t.Fatalf("create database temp directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	store, err := Open(context.Background(), Options{Driver: "sqlite", Path: filepath.Join(dir, "server.db")})
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}
