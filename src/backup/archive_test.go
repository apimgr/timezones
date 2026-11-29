package backup

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

func TestCreateOpenAndRestoreFullArchive(t *testing.T) {
	instant := time.Date(2026, time.June, 8, 2, 0, 0, 0, time.UTC)
	data, manifest, err := Create(context.Background(), CreateOptions{
		AppVersion: "1.2.3", CreatedBy: "operator", SnapshotAt: instant,
		Files: []File{{Path: "server.yml", Data: []byte("server: {}\n"), Mode: 0600, ModTime: instant}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Type != archiveTypeFull || len(manifest.Files) != 1 || manifest.Checksum == "" {
		t.Fatalf("returned manifest is incomplete: %#v", manifest)
	}
	files, restored, err := Restore(context.Background(), data, "", "", nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if restored.Type != archiveTypeFull || string(files["server.yml"].Data) != "server: {}\n" {
		t.Fatalf("restored full archive = %#v, %#v", restored, files)
	}
}

func TestEncryptedArchiveRoundTripAndTamperDetection(t *testing.T) {
	data, manifest, err := Create(context.Background(), CreateOptions{
		AppVersion: "1.2.3", Password: "correct horse battery staple",
		Files: []File{{Path: "secrets.yml", Data: []byte("auth: secret\n"), Mode: 0600}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !manifest.Encrypted || manifest.EncryptionMethod != "AES-256-GCM" {
		t.Fatalf("encrypted manifest = %#v", manifest)
	}
	keyID, baseName, err := InspectHeader(data)
	if err != nil || keyID == "" || baseName != "" {
		t.Fatalf("InspectHeader() = %q, %q, %v", keyID, baseName, err)
	}
	opened, err := Open(context.Background(), data, "correct horse battery staple", Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if string(opened.Files["secrets.yml"].Data) != "auth: secret\n" {
		t.Fatalf("decrypted file = %q", opened.Files["secrets.yml"].Data)
	}
	if _, err := Open(context.Background(), data, "wrong password", Limits{}); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("wrong-password error = %v", err)
	}
	tampered := append([]byte(nil), data...)
	tampered[5] ^= 1
	if _, err := Open(context.Background(), tampered, "correct horse battery staple", Limits{}); err == nil {
		t.Fatal("tampered encrypted header was accepted")
	}
}

func TestIncrementalRestoreAppliesChangesAndDeletes(t *testing.T) {
	instant := time.Date(2026, time.June, 8, 2, 0, 0, 0, time.UTC)
	baseData, _, err := Create(context.Background(), CreateOptions{
		SnapshotAt: instant.Add(-24 * time.Hour),
		Files: []File{
			{Path: "server.yml", Data: []byte("old config"), Mode: 0600, ModTime: instant.Add(-24 * time.Hour)},
			{Path: "removed.txt", Data: []byte("remove me"), Mode: 0600, ModTime: instant.Add(-24 * time.Hour)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	baseArchive, err := Open(context.Background(), baseData, "", Limits{})
	if err != nil {
		t.Fatal(err)
	}
	baseHash := baseArchive.Manifest.Checksum
	baseName := "timezones_backup_2026-06-07.tar.gz"
	incrementalData, incremental, err := Create(context.Background(), CreateOptions{
		SnapshotAt: instant, BaseArchive: baseData, BaseName: baseName,
		Files: []File{
			{Path: "server.yml", Data: []byte("new config"), Mode: 0600, ModTime: instant},
			{Path: "new.txt", Data: []byte("new file"), Mode: 0600, ModTime: instant},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if incremental.Type != archiveTypeIncremental || incremental.BaseSHA256 != baseHash || len(incremental.Deleted) != 1 || incremental.Deleted[0] != "removed.txt" {
		t.Fatalf("incremental manifest = %#v", incremental)
	}
	files, restored, err := Restore(context.Background(), incrementalData, "", baseName, baseData, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if restored.Type != archiveTypeIncremental || string(files["server.yml"].Data) != "new config" || string(files["new.txt"].Data) != "new file" {
		t.Fatalf("incremental files = %#v", files)
	}
	if _, exists := files["removed.txt"]; exists {
		t.Fatal("deleted file remained after restore")
	}
	if _, _, err := Restore(context.Background(), incrementalData, "", baseName, nil, Limits{}); !errors.Is(err, ErrBaseMissing) {
		t.Fatalf("missing-base error = %v", err)
	}
	corruptBase := append([]byte(nil), baseData...)
	corruptBase = append(corruptBase, 0)
	if _, _, err := Restore(context.Background(), incrementalData, "", baseName, corruptBase, Limits{}); !errors.Is(err, ErrBaseCorrupt) {
		t.Fatalf("corrupt-base error = %v", err)
	}
}

func TestRestoreEnforcesCombinedIncrementalLimits(t *testing.T) {
	instant := time.Date(2026, time.June, 8, 2, 0, 0, 0, time.UTC)
	baseData, _, err := Create(context.Background(), CreateOptions{
		SnapshotAt: instant.Add(-24 * time.Hour),
		Files:      []File{{Path: "base.txt", Data: []byte("base payload"), Mode: 0600}},
	})
	if err != nil {
		t.Fatal(err)
	}
	base, err := Open(context.Background(), baseData, "", Limits{})
	if err != nil {
		t.Fatal(err)
	}
	baseName := "timezones_backup_2026-06-07.tar.gz"
	incrementalData, _, err := Create(context.Background(), CreateOptions{
		SnapshotAt:  instant,
		BaseArchive: baseData,
		BaseName:    baseName,
		Files:       []File{{Path: "new.txt", Data: []byte("incremental payload"), Mode: 0600}},
	})
	if err != nil {
		t.Fatal(err)
	}
	incremental, err := Open(context.Background(), incrementalData, "", Limits{})
	if err != nil {
		t.Fatal(err)
	}
	limits := Limits{
		MaxExpandedSize: base.ExpandedSize + incremental.ExpandedSize - 1,
		MaxFiles:        100,
	}
	if _, _, err := Restore(context.Background(), incrementalData, "", baseName, baseData, limits); !errors.Is(err, ErrRestoreLimit) {
		t.Fatalf("combined expansion error = %v, want ERR_RESTORE_LIMIT", err)
	}

	limits.MaxExpandedSize = base.ExpandedSize + incremental.ExpandedSize
	limits.MaxFiles = 1
	if _, _, err := Restore(context.Background(), incrementalData, "", baseName, baseData, limits); !errors.Is(err, ErrRestoreLimit) {
		t.Fatalf("combined file-count error = %v, want ERR_RESTORE_LIMIT", err)
	}
}

func TestRestoreEnforcesConfiguredPathLength(t *testing.T) {
	data, _, err := Create(context.Background(), CreateOptions{
		Files: []File{{Path: "dir/long-name.txt", Data: []byte("payload"), Mode: 0600}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Restore(context.Background(), data, "", "", nil, Limits{MaxPathLength: 8}); !errors.Is(err, ErrRestoreLimit) {
		t.Fatalf("path length error = %v, want ERR_RESTORE_LIMIT", err)
	}
}

func TestRestoreMapsExpandedArchiveLimitToRestoreLimit(t *testing.T) {
	data, _, err := Create(context.Background(), CreateOptions{
		Files: []File{{Path: "large.bin", Data: bytes.Repeat([]byte("payload"), 512), Mode: 0600}},
	})
	if err != nil {
		t.Fatal(err)
	}
	limits := Limits{MaxExpandedSize: 1024, MaxRatio: int64(^uint64(0) >> 1)}
	if _, _, err := Restore(context.Background(), data, "", "", nil, limits); !errors.Is(err, ErrRestoreLimit) {
		t.Fatalf("expanded-size error = %v, want ERR_RESTORE_LIMIT", err)
	}
}

func TestDefaultRestoreLimitsMatchSpecification(t *testing.T) {
	limits := DefaultRestoreLimits()
	if limits.MaxArchiveSize != 20<<30 || limits.MaxExpandedSize != 50<<30 || limits.MaxFiles != 1_000_000 || limits.MaxPathLength != 4096 {
		t.Fatalf("restore defaults = %#v", limits)
	}
	if limits.MaxRatio < 50<<30 || limits.MaxFileSize < 50<<30 {
		t.Fatalf("restore defaults impose a smaller file or ratio cap: %#v", limits)
	}
	imports := DefaultLimits()
	if imports.MaxArchiveSize != 1<<30 || imports.MaxExpandedSize != 4<<30 || imports.MaxFiles != 10000 || imports.MaxFileSize != 512<<20 || imports.MaxRatio != 100 {
		t.Fatalf("import defaults changed: %#v", imports)
	}
}

func TestCreateRejectsUnsafePathsAndLimits(t *testing.T) {
	for _, name := range []string{"../escape", "/absolute", "a/../b", `a\b`, "manifest.json"} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := Create(context.Background(), CreateOptions{Files: []File{{Path: name, Data: []byte("x")}}}); err == nil {
				t.Fatalf("unsafe path %q was accepted", name)
			}
		})
	}
	if _, _, err := Create(context.Background(), CreateOptions{
		Files:  []File{{Path: "large", Data: bytes.Repeat([]byte("x"), 128)}},
		Limits: Limits{MaxFileSize: 64},
	}); err == nil {
		t.Fatal("file over MaxFileSize was accepted")
	}
}

func TestOpenEnforcesExpansionRatio(t *testing.T) {
	data, _, err := Create(context.Background(), CreateOptions{
		Files: []File{{Path: "repetitive", Data: bytes.Repeat([]byte("a"), 16*1024)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), data, "", Limits{MaxRatio: 2}); err == nil {
		t.Fatal("archive over MaxRatio was accepted")
	}
}
