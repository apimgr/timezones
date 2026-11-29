// Package backup provides bounded, verifiable tar.gz snapshots and encrypted
// archive primitives. Files are represented in memory so callers can take a
// consistent database snapshot before combining it with configuration files.
package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	manifestName           = "manifest.json"
	archiveTypeFull        = "full"
	archiveTypeIncremental = "incremental"
	backupMagic            = "BKUP1"
	defaultMemoryKiB       = 64 * 1024
	defaultTimeCost        = 3
	defaultParallelism     = 2
	maxHeaderBaseName      = 4096
)

var (
	ErrInvalidArchive = errors.New("invalid backup archive")
	ErrWrongPassword  = errors.New("backup password is incorrect")
	ErrBaseMissing    = errors.New("ERR_BASE_MISSING")
	ErrBaseCorrupt    = errors.New("ERR_BASE_CORRUPT")
	ErrLimitExceeded  = errors.New("archive limit exceeded")
	ErrRestoreLimit   = errors.New("ERR_RESTORE_LIMIT")
)

// Limits bounds input archives and expanded content. Zero fields use defaults.
type Limits struct {
	MaxArchiveSize  int64
	MaxExpandedSize int64
	MaxFiles        int
	MaxFileSize     int64
	MaxRatio        int64
	MaxPathLength   int
}

// DefaultLimits returns the AI.md PART 11 limits for untrusted archive imports.
func DefaultLimits() Limits {
	return Limits{
		MaxArchiveSize:  1 << 30,
		MaxExpandedSize: 4 << 30,
		MaxFiles:        10000,
		MaxFileSize:     512 << 20,
		MaxRatio:        100,
	}
}

// DefaultRestoreLimits returns the larger, no-ratio limits for operator-owned
// disaster-recovery archives defined by AI.md PART 21.
func DefaultRestoreLimits() Limits {
	const maxExpandedSize = int64(50) << 30
	return Limits{
		MaxArchiveSize:  int64(20) << 30,
		MaxExpandedSize: maxExpandedSize,
		MaxFiles:        1_000_000,
		MaxFileSize:     maxExpandedSize,
		MaxRatio:        int64(^uint64(0) >> 1),
		MaxPathLength:   4096,
	}
}

// File is one regular file in a snapshot. Paths are slash-separated relative
// paths; directories and symbolic links are not accepted as archive entries.
type File struct {
	Path    string
	Data    []byte
	Mode    uint32
	ModTime time.Time
}

// FileRecord records a file in a full archive manifest.
type FileRecord struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	MTime  int64  `json:"mtime"`
	SHA256 string `json:"sha256"`
	Mode   uint32 `json:"mode,omitempty"`
}

// Manifest is the public, non-secret description stored in manifest.json.
type Manifest struct {
	Version          string       `json:"version"`
	CreatedAt        string       `json:"created_at"`
	CreatedBy        string       `json:"created_by"`
	AppVersion       string       `json:"app_version"`
	Type             string       `json:"type"`
	SnapshotAt       string       `json:"snapshot_at"`
	Contents         []string     `json:"contents"`
	Files            []FileRecord `json:"files"`
	Encrypted        bool         `json:"encrypted"`
	EncryptionMethod string       `json:"encryption_method,omitempty"`
	Checksum         string       `json:"sha256"`
	BaseBackup       string       `json:"base_backup,omitempty"`
	BaseSHA256       string       `json:"base_sha256,omitempty"`
	Deleted          []string     `json:"deleted,omitempty"`
}

// Archive is a fully authenticated and validated archive. Files contains the
// archived payload; for incremental archives it contains changed files only.
type Archive struct {
	Manifest     Manifest
	Files        map[string]File
	ExpandedSize int64
}

// CreateOptions controls archive metadata, encryption and optional incremental
// base information. For incrementals, BaseArchive is the existing full archive.
type CreateOptions struct {
	Files       []File
	AppVersion  string
	CreatedBy   string
	SnapshotAt  time.Time
	CreatedAt   time.Time
	Password    string
	BaseArchive []byte
	BaseName    string
	Limits      Limits
}

type encryptedHeader struct {
	encoded  []byte
	salt     []byte
	nonce    []byte
	memory   uint32
	timeCost uint32
	threads  uint8
	keyID    string
	baseName string
}

type boundedArchiveReader struct {
	ctx    context.Context
	reader io.Reader
	total  int64
	limit  int64
}

func (r *boundedArchiveReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.total > r.limit {
		return 0, ErrLimitExceeded
	}
	remaining := r.limit - r.total
	if remaining < int64(len(buffer)) {
		buffer = buffer[:remaining+1]
	}
	n, err := r.reader.Read(buffer)
	r.total += int64(n)
	if r.total > r.limit {
		return n, ErrLimitExceeded
	}
	return n, err
}

// Create builds a full archive or, when BaseArchive is provided, a cumulative
// incremental. The returned byte slice is either .tar.gz or .tar.gz.enc data.
func Create(ctx context.Context, options CreateOptions) ([]byte, Manifest, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, Manifest{}, err
	}
	limits := normalizeLimits(options.Limits)
	snapshot := options.SnapshotAt
	if snapshot.IsZero() {
		snapshot = time.Now().UTC()
	}
	created := options.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	if options.CreatedBy == "" {
		options.CreatedBy = "operator"
	}
	files, err := normalizeFiles(options.Files, limits)
	if err != nil {
		return nil, Manifest{}, err
	}
	manifest := Manifest{
		Version: "1.0.0", CreatedAt: created.UTC().Format(time.RFC3339), CreatedBy: options.CreatedBy,
		AppVersion: options.AppVersion, Type: archiveTypeFull,
		SnapshotAt: snapshot.UTC().Format(time.RFC3339),
	}
	if options.BaseArchive != nil {
		base, err := Open(ctx, options.BaseArchive, options.Password, limits)
		if err != nil {
			if errors.Is(err, ErrWrongPassword) {
				return nil, Manifest{}, fmt.Errorf("base archive cannot be opened with the current password: %w", err)
			}
			return nil, Manifest{}, fmt.Errorf("open incremental base: %w", err)
		}
		if base.Manifest.Type != archiveTypeFull {
			return nil, Manifest{}, fmt.Errorf("incremental base must be a full archive: %w", ErrBaseCorrupt)
		}
		manifest.Type = archiveTypeIncremental
		manifest.BaseBackup = options.BaseName
		if manifest.BaseBackup == "" {
			return nil, Manifest{}, errors.New("incremental base filename is required")
		}
		manifest.BaseSHA256 = base.Manifest.Checksum
		files, manifest.Deleted, err = changedFiles(base.Manifest.Files, files)
		if err != nil {
			return nil, Manifest{}, err
		}
	}
	if options.Password != "" {
		manifest.Encrypted = true
		manifest.EncryptionMethod = "AES-256-GCM"
	}
	content, manifest, err := encodeArchive(ctx, manifest, files, limits)
	if err != nil {
		return nil, Manifest{}, err
	}
	if options.Password != "" {
		content, err = encryptArchive(ctx, content, options.Password, manifest.BaseBackup)
		if err != nil {
			return nil, Manifest{}, err
		}
	}
	if int64(len(content)) > limits.MaxArchiveSize {
		return nil, Manifest{}, fmt.Errorf("archive exceeds maximum size %d", limits.MaxArchiveSize)
	}
	return content, manifest, nil
}

// Open decrypts, decompresses, and validates an archive without writing files.
func Open(ctx context.Context, data []byte, password string, configured Limits) (Archive, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	limits := normalizeLimits(configured)
	if int64(len(data)) == 0 || int64(len(data)) > limits.MaxArchiveSize {
		return Archive{}, fmt.Errorf("archive size is outside limits: %w: %w", ErrLimitExceeded, ErrInvalidArchive)
	}
	if err := ctx.Err(); err != nil {
		return Archive{}, err
	}
	compressed := data
	if bytes.HasPrefix(data, []byte(backupMagic)) {
		if password == "" {
			return Archive{}, errors.New("encrypted backup requires a password")
		}
		plain, err := decryptArchive(ctx, data, password)
		if err != nil {
			return Archive{}, err
		}
		compressed = plain
	}
	archive, err := decodeArchive(ctx, compressed, limits)
	if err != nil {
		return Archive{}, err
	}
	encrypted := bytes.HasPrefix(data, []byte(backupMagic))
	if archive.Manifest.Encrypted != encrypted {
		return Archive{}, fmt.Errorf("encryption state does not match archive envelope: %w", ErrInvalidArchive)
	}
	if encrypted {
		header, _, err := parseHeader(data)
		if err != nil || header.baseName != archive.Manifest.BaseBackup {
			return Archive{}, fmt.Errorf("encrypted header does not match manifest: %w", ErrInvalidArchive)
		}
	}
	return archive, nil
}

// InspectHeader returns the cleartext envelope metadata for retention and
// password-change decisions. It does not decrypt or authenticate the payload.
func InspectHeader(data []byte) (keyID, baseName string, err error) {
	if !bytes.HasPrefix(data, []byte(backupMagic)) {
		return "", "", fmt.Errorf("archive is not encrypted: %w", ErrInvalidArchive)
	}
	header, _, err := parseHeader(data)
	if err != nil {
		return "", "", err
	}
	return header.keyID, header.baseName, nil
}

// PasswordMatches compares a candidate password with the archive's cleartext
// key identifier using that archive's own salt and Argon2id parameters.
func PasswordMatches(data []byte, password string) (bool, error) {
	if password == "" {
		return false, errors.New("backup password is required")
	}
	header, _, err := parseHeader(data)
	if err != nil {
		return false, err
	}
	key := argon2.IDKey([]byte(password), header.salt, header.timeCost, header.memory, header.threads, 32)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("key-id"))
	computed := hex.EncodeToString(mac.Sum(nil)[:4])
	return hmac.Equal([]byte(header.keyID), []byte(computed)), nil
}

// VerifyIncrementalBase verifies the named full archive and its exact checksum.
func VerifyIncrementalBase(incremental Manifest, name string, data []byte, password ...string) error {
	secret := ""
	if len(password) > 0 {
		secret = password[0]
	}
	if incremental.Type != archiveTypeIncremental || incremental.BaseBackup == "" || incremental.BaseBackup != name {
		return ErrBaseMissing
	}
	base, err := Open(context.Background(), data, secret, Limits{})
	if err != nil || base.Manifest.Type != archiveTypeFull || base.Manifest.Checksum != incremental.BaseSHA256 {
		return ErrBaseCorrupt
	}
	return nil
}

// Restore opens a full archive or applies one cumulative incremental to its
// verified full base. It returns validated files in memory and performs no
// filesystem writes, allowing the caller to stage and atomically apply them.
func Restore(ctx context.Context, data []byte, password string, baseName string, baseData []byte, limits Limits) (map[string]File, Manifest, error) {
	limits = normalizeLimits(limits)
	archive, err := Open(ctx, data, password, limits)
	if err != nil {
		if errors.Is(err, ErrLimitExceeded) {
			return nil, Manifest{}, fmt.Errorf("%w: %v", ErrRestoreLimit, err)
		}
		return nil, Manifest{}, err
	}
	if archive.Manifest.Type == archiveTypeFull {
		return archive.Files, archive.Manifest, nil
	}
	if len(baseData) == 0 {
		return nil, Manifest{}, ErrBaseMissing
	}
	if archive.Manifest.BaseBackup != baseName {
		return nil, Manifest{}, ErrBaseMissing
	}
	remainingExpanded := limits.MaxExpandedSize - archive.ExpandedSize
	remainingFiles := limits.MaxFiles - len(archive.Files)
	if remainingExpanded < 1 || remainingFiles < 1 {
		return nil, Manifest{}, fmt.Errorf("%w: combined base and incremental exceed the configured expansion limits", ErrRestoreLimit)
	}
	baseLimits := limits
	baseLimits.MaxExpandedSize = remainingExpanded
	baseLimits.MaxFiles = remainingFiles
	base, err := Open(ctx, baseData, password, baseLimits)
	if err != nil {
		if errors.Is(err, ErrLimitExceeded) {
			return nil, Manifest{}, fmt.Errorf("%w: combined base and incremental exceed the configured expansion limits", ErrRestoreLimit)
		}
		if errors.Is(err, ErrWrongPassword) {
			return nil, Manifest{}, fmt.Errorf("incremental base cannot be opened: %w", ErrBaseCorrupt)
		}
		return nil, Manifest{}, fmt.Errorf("incremental base is corrupt: %w", ErrBaseCorrupt)
	}
	if base.Manifest.Type != archiveTypeFull {
		return nil, Manifest{}, ErrBaseCorrupt
	}
	if base.Manifest.Checksum != archive.Manifest.BaseSHA256 {
		return nil, Manifest{}, ErrBaseCorrupt
	}
	if base.ExpandedSize > remainingExpanded || len(base.Files) > remainingFiles {
		return nil, Manifest{}, fmt.Errorf("%w: combined base and incremental exceed the configured expansion limits", ErrRestoreLimit)
	}
	files := make(map[string]File, len(base.Files)+len(archive.Files))
	for name, file := range base.Files {
		files[name] = file
	}
	for name, file := range archive.Files {
		files[name] = file
	}
	for _, name := range archive.Manifest.Deleted {
		clean, err := cleanArchivePath(name)
		if err != nil || clean != name || name == manifestName {
			return nil, Manifest{}, fmt.Errorf("invalid deleted path %q: %w", name, ErrInvalidArchive)
		}
		if name != manifestName && limits.MaxPathLength > 0 && len(name) > limits.MaxPathLength {
			return nil, Manifest{}, fmt.Errorf("%w: restored path exceeds configured length", ErrRestoreLimit)
		}
		delete(files, name)
	}
	return files, archive.Manifest, nil
}

func normalizeLimits(limits Limits) Limits {
	defaults := DefaultLimits()
	if limits.MaxArchiveSize > 0 {
		defaults.MaxArchiveSize = limits.MaxArchiveSize
	}
	if limits.MaxExpandedSize > 0 {
		defaults.MaxExpandedSize = limits.MaxExpandedSize
	}
	if limits.MaxFiles > 0 {
		defaults.MaxFiles = limits.MaxFiles
	}
	if limits.MaxFileSize > 0 {
		defaults.MaxFileSize = limits.MaxFileSize
	}
	if limits.MaxRatio > 0 {
		defaults.MaxRatio = limits.MaxRatio
	}
	if limits.MaxPathLength > 0 {
		defaults.MaxPathLength = limits.MaxPathLength
	}
	return defaults
}

func normalizeFiles(input []File, limits Limits) (map[string]File, error) {
	files := make(map[string]File, len(input))
	var expanded int64
	for _, file := range input {
		name, err := cleanArchivePath(file.Path)
		if err != nil || name == manifestName {
			return nil, fmt.Errorf("invalid backup path %q: %w", file.Path, ErrInvalidArchive)
		}
		if name != manifestName && limits.MaxPathLength > 0 && len(name) > limits.MaxPathLength {
			return nil, fmt.Errorf("%w: backup path exceeds configured length", ErrLimitExceeded)
		}
		if _, exists := files[name]; exists {
			return nil, fmt.Errorf("duplicate backup path %q: %w", name, ErrInvalidArchive)
		}
		if int64(len(file.Data)) > limits.MaxFileSize {
			return nil, fmt.Errorf("%w: backup file %q exceeds maximum size", ErrLimitExceeded, name)
		}
		if file.Mode == 0 {
			file.Mode = 0600
		}
		file.Mode &= 0777
		if file.Mode&06000 != 0 || file.Mode == 0 {
			return nil, fmt.Errorf("unsafe file mode for %q", name)
		}
		if file.ModTime.IsZero() {
			file.ModTime = time.Unix(0, 0).UTC()
		}
		file.Path = name
		file.Data = append([]byte(nil), file.Data...)
		files[name] = file
		expanded += int64(len(file.Data))
		if expanded > limits.MaxExpandedSize {
			return nil, fmt.Errorf("%w: backup contents exceed expanded-size limit", ErrLimitExceeded)
		}
	}
	if len(files) > limits.MaxFiles {
		return nil, fmt.Errorf("%w: backup contains too many files", ErrLimitExceeded)
	}
	return files, nil
}

func cleanArchivePath(value string) (string, error) {
	if value == "" || strings.ContainsRune(value, '\\') || strings.ContainsRune(value, 0) || strings.HasPrefix(value, "/") {
		return "", ErrInvalidArchive
	}
	clean := path.Clean(value)
	first := strings.SplitN(clean, "/", 2)[0]
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || clean != value || strings.Contains(first, ":") {
		return "", ErrInvalidArchive
	}
	return clean, nil
}

func encodeArchive(ctx context.Context, manifest Manifest, files map[string]File, limits Limits) ([]byte, Manifest, error) {
	names := sortedFileNames(files)
	manifest.Files = make([]FileRecord, 0, len(names))
	manifest.Contents = make([]string, 0, len(names))
	for _, name := range names {
		file := files[name]
		manifest.Files = append(manifest.Files, FileRecord{Path: name, Size: int64(len(file.Data)), MTime: file.ModTime.Unix(), SHA256: checksum(file.Data), Mode: file.Mode})
		manifest.Contents = append(manifest.Contents, name)
	}
	manifest.Checksum = checksumManifest(manifest)
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return nil, Manifest{}, err
	}
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	gz.Header.ModTime = time.Unix(0, 0)
	tw := tar.NewWriter(gz)
	write := func(name string, mode int64, modTime time.Time, data []byte) error {
		h := &tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: modTime, Typeflag: tar.TypeReg, Format: tar.FormatPAX}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := write(manifestName, 0600, time.Unix(0, 0).UTC(), manifestBytes); err != nil {
		return nil, Manifest{}, err
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, Manifest{}, err
		}
		file := files[name]
		if err := write(name, int64(file.Mode), file.ModTime, file.Data); err != nil {
			return nil, Manifest{}, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, Manifest{}, err
	}
	if err := gz.Close(); err != nil {
		return nil, Manifest{}, err
	}
	if int64(compressed.Len()) > limits.MaxArchiveSize {
		return nil, Manifest{}, errors.New("archive exceeds maximum size")
	}
	return compressed.Bytes(), manifest, nil
}

func decodeArchive(ctx context.Context, data []byte, limits Limits) (Archive, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return Archive{}, fmt.Errorf("open gzip archive: %w", ErrInvalidArchive)
	}
	defer gz.Close()
	bounded := &boundedArchiveReader{ctx: ctx, reader: gz, limit: limits.MaxExpandedSize}
	tr := tar.NewReader(bounded)
	files := make(map[string]File)
	var manifest Manifest
	manifestFound := false
	for {
		if err := ctx.Err(); err != nil {
			return Archive{}, err
		}
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if errors.Is(err, ErrLimitExceeded) {
				return Archive{}, fmt.Errorf("archive expansion exceeds configured limit: %w", ErrLimitExceeded)
			}
			return Archive{}, fmt.Errorf("read tar archive: %w", ErrInvalidArchive)
		}
		name, err := cleanArchivePath(header.Name)
		if err != nil || header.Typeflag != tar.TypeReg {
			return Archive{}, fmt.Errorf("unsafe archive entry %q: %w", header.Name, ErrInvalidArchive)
		}
		if name != manifestName && limits.MaxPathLength > 0 && len(name) > limits.MaxPathLength {
			return Archive{}, fmt.Errorf("%w: archive path exceeds configured length", ErrLimitExceeded)
		}
		if header.Size < 0 || header.Size > limits.MaxFileSize {
			return Archive{}, fmt.Errorf("%w: archive entry %q exceeds file limit", ErrLimitExceeded, name)
		}
		if name == manifestName {
			if manifestFound || header.Size > 1<<20 {
				return Archive{}, fmt.Errorf("invalid manifest entry: %w", ErrInvalidArchive)
			}
			manifestData, err := io.ReadAll(io.LimitReader(tr, header.Size+1))
			if err != nil || int64(len(manifestData)) != header.Size {
				if errors.Is(err, ErrLimitExceeded) {
					return Archive{}, fmt.Errorf("archive expansion exceeds configured limit: %w", ErrLimitExceeded)
				}
				return Archive{}, fmt.Errorf("read manifest: %w", ErrInvalidArchive)
			}
			if err := json.Unmarshal(manifestData, &manifest); err != nil {
				return Archive{}, fmt.Errorf("parse manifest: %w", ErrInvalidArchive)
			}
			manifestFound = true
			continue
		}
		if _, exists := files[name]; exists {
			return Archive{}, fmt.Errorf("duplicate archive entry %q: %w", name, ErrInvalidArchive)
		}
		if len(files) >= limits.MaxFiles {
			return Archive{}, fmt.Errorf("%w: archive contains too many files", ErrLimitExceeded)
		}
		if header.Mode&06000 != 0 {
			return Archive{}, fmt.Errorf("unsafe archive mode for %q", name)
		}
		content, err := io.ReadAll(io.LimitReader(tr, header.Size+1))
		if err != nil || int64(len(content)) != header.Size {
			if errors.Is(err, ErrLimitExceeded) {
				return Archive{}, fmt.Errorf("archive expansion exceeds configured limit: %w", ErrLimitExceeded)
			}
			return Archive{}, fmt.Errorf("read archive entry %q: %w", name, ErrInvalidArchive)
		}
		files[name] = File{Path: name, Data: content, Mode: uint32(header.Mode & 0777), ModTime: header.ModTime}
	}
	if !manifestFound {
		return Archive{}, fmt.Errorf("manifest is missing: %w", ErrInvalidArchive)
	}
	var trailing [32 * 1024]byte
	for {
		if err := ctx.Err(); err != nil {
			return Archive{}, err
		}
		n, readErr := bounded.Read(trailing[:])
		for _, value := range trailing[:n] {
			if value != 0 {
				return Archive{}, fmt.Errorf("nonzero data follows tar archive: %w", ErrInvalidArchive)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return Archive{}, readErr
		}
	}
	compressedSize := int64(len(data))
	if compressedSize > 0 {
		ratio := bounded.total / compressedSize
		if ratio > limits.MaxRatio || ratio == limits.MaxRatio && bounded.total%compressedSize != 0 {
			return Archive{}, errors.New("archive exceeds maximum expansion ratio")
		}
	}
	if err := validateManifest(manifest, files); err != nil {
		return Archive{}, err
	}
	return Archive{Manifest: manifest, Files: files, ExpandedSize: bounded.total}, nil
}

func validateManifest(manifest Manifest, files map[string]File) error {
	if manifest.Version == "" || manifest.CreatedAt == "" || manifest.SnapshotAt == "" || manifest.Type != archiveTypeFull && manifest.Type != archiveTypeIncremental {
		return fmt.Errorf("manifest metadata is incomplete: %w", ErrInvalidArchive)
	}
	if _, err := time.Parse(time.RFC3339, manifest.CreatedAt); err != nil {
		return fmt.Errorf("manifest created_at is invalid: %w", ErrInvalidArchive)
	}
	if _, err := time.Parse(time.RFC3339, manifest.SnapshotAt); err != nil {
		return fmt.Errorf("manifest snapshot_at is invalid: %w", ErrInvalidArchive)
	}
	if manifest.Type == archiveTypeIncremental {
		baseName, err := cleanArchivePath(manifest.BaseBackup)
		if err != nil || baseName != manifest.BaseBackup || path.Base(baseName) != baseName || manifest.BaseSHA256 == "" {
			return fmt.Errorf("incremental base metadata is invalid: %w", ErrInvalidArchive)
		}
	}
	if manifest.Type == archiveTypeFull && (manifest.BaseBackup != "" || len(manifest.Deleted) > 0) {
		return fmt.Errorf("full archive contains incremental metadata: %w", ErrInvalidArchive)
	}
	if manifest.Encrypted && manifest.EncryptionMethod != "AES-256-GCM" || !manifest.Encrypted && manifest.EncryptionMethod != "" {
		return fmt.Errorf("manifest encryption metadata is inconsistent: %w", ErrInvalidArchive)
	}
	if len(manifest.Files) != len(files) {
		return fmt.Errorf("manifest file count does not match archive: %w", ErrInvalidArchive)
	}
	seen := make(map[string]bool, len(manifest.Files))
	contents := append([]string(nil), manifest.Contents...)
	sort.Strings(contents)
	if len(contents) != len(manifest.Files) {
		return fmt.Errorf("manifest contents count does not match files: %w", ErrInvalidArchive)
	}
	for index, name := range contents {
		if _, err := cleanArchivePath(name); err != nil || index > 0 && contents[index-1] == name {
			return fmt.Errorf("manifest contents contains an invalid path: %w", ErrInvalidArchive)
		}
	}
	changed := make(map[string]bool, len(manifest.Files))
	for _, record := range manifest.Files {
		name, err := cleanArchivePath(record.Path)
		if err != nil || seen[name] {
			return fmt.Errorf("invalid manifest path %q: %w", record.Path, ErrInvalidArchive)
		}
		seen[name] = true
		changed[name] = true
		file, ok := files[name]
		if !ok || record.Size != int64(len(file.Data)) || record.SHA256 != checksum(file.Data) || record.MTime != file.ModTime.Unix() || record.Mode != file.Mode {
			return fmt.Errorf("manifest does not match archived file %q: %w", name, ErrInvalidArchive)
		}
	}
	for index, record := range manifest.Files {
		if contents[index] != record.Path {
			return fmt.Errorf("manifest contents do not match files: %w", ErrInvalidArchive)
		}
	}
	deleted := make(map[string]bool, len(manifest.Deleted))
	for _, name := range manifest.Deleted {
		clean, err := cleanArchivePath(name)
		if err != nil || clean != name || deleted[name] || changed[name] {
			return fmt.Errorf("invalid incremental deleted path %q: %w", name, ErrInvalidArchive)
		}
		deleted[name] = true
	}
	if manifest.Checksum != checksumManifest(manifest) {
		return fmt.Errorf("manifest checksum mismatch: %w", ErrInvalidArchive)
	}
	return nil
}

func changedFiles(base []FileRecord, current map[string]File) (map[string]File, []string, error) {
	previous := make(map[string]FileRecord, len(base))
	for _, record := range base {
		previous[record.Path] = record
	}
	changed := make(map[string]File)
	for name, file := range current {
		record, exists := previous[name]
		if !exists || record.Size != int64(len(file.Data)) || record.MTime != file.ModTime.Unix() || record.SHA256 != checksum(file.Data) {
			changed[name] = file
		}
	}
	deleted := make([]string, 0)
	for name := range previous {
		if _, exists := current[name]; !exists {
			deleted = append(deleted, name)
		}
	}
	sort.Strings(deleted)
	return changed, deleted, nil
}

func encryptArchive(ctx context.Context, plain []byte, password, baseName string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	nonce := make([]byte, 12)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	key := argon2.IDKey([]byte(password), salt, defaultTimeCost, defaultMemoryKiB, defaultParallelism, 32)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("key-id"))
	keyID := hex.EncodeToString(mac.Sum(nil)[:4])
	base := []byte(baseName)
	if len(base) > maxHeaderBaseName {
		return nil, errors.New("incremental base filename is too long")
	}
	header := make([]byte, 0, 5+16+4+4+1+12+8+1+2+len(base))
	header = append(header, backupMagic...)
	header = append(header, salt...)
	var number [4]byte
	binary.BigEndian.PutUint32(number[:], defaultMemoryKiB)
	header = append(header, number[:]...)
	binary.BigEndian.PutUint32(number[:], defaultTimeCost)
	header = append(header, number[:]...)
	header = append(header, defaultParallelism)
	header = append(header, nonce...)
	header = append(header, []byte(keyID)...)
	if len(base) > 0 {
		header = append(header, 1)
	} else {
		header = append(header, 0)
	}
	var baseLength [2]byte
	binary.BigEndian.PutUint16(baseLength[:], uint16(len(base)))
	header = append(header, baseLength[:]...)
	header = append(header, base...)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ciphertext := gcm.Seal(nil, nonce, plain, header)
	return append(header, ciphertext...), nil
}

func decryptArchive(ctx context.Context, data []byte, password string) ([]byte, error) {
	header, ciphertext, err := parseHeader(data)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := argon2.IDKey([]byte(password), header.salt, header.timeCost, header.memory, header.threads, 32)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("key-id"))
	if !hmac.Equal([]byte(header.keyID), []byte(hex.EncodeToString(mac.Sum(nil)[:4]))) {
		return nil, ErrWrongPassword
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, header.nonce, ciphertext, header.encoded)
	if err != nil {
		return nil, ErrWrongPassword
	}
	return plain, nil
}

func parseHeader(data []byte) (encryptedHeader, []byte, error) {
	const fixed = 5 + 16 + 4 + 4 + 1 + 12 + 8 + 1 + 2
	if len(data) < fixed || string(data[:5]) != backupMagic {
		return encryptedHeader{}, nil, ErrInvalidArchive
	}
	i := 5
	h := encryptedHeader{encoded: nil, salt: append([]byte(nil), data[i:i+16]...)}
	i += 16
	h.memory = binary.BigEndian.Uint32(data[i : i+4])
	i += 4
	h.timeCost = binary.BigEndian.Uint32(data[i : i+4])
	i += 4
	h.threads = data[i]
	i++
	h.nonce = append([]byte(nil), data[i:i+12]...)
	i += 12
	h.keyID = string(data[i : i+8])
	i += 8
	hasBase := data[i]
	i++
	baseLength := int(binary.BigEndian.Uint16(data[i : i+2]))
	i += 2
	if hasBase > 1 || baseLength > maxHeaderBaseName || i+baseLength > len(data) || (hasBase == 0) != (baseLength == 0) {
		return encryptedHeader{}, nil, ErrInvalidArchive
	}
	h.baseName = string(data[i : i+baseLength])
	i += baseLength
	if h.memory < 8*1024 || h.memory > 256*1024 || h.timeCost < 1 || h.timeCost > 10 || h.threads < 1 || h.threads > 8 || len(h.keyID) != 8 {
		return encryptedHeader{}, nil, ErrInvalidArchive
	}
	if baseLength > 0 {
		name, err := cleanArchivePath(h.baseName)
		if err != nil || name != h.baseName {
			return encryptedHeader{}, nil, ErrInvalidArchive
		}
	}
	h.encoded = append([]byte(nil), data[:i]...)
	if len(data)-i < 16 {
		return encryptedHeader{}, nil, ErrInvalidArchive
	}
	return h, data[i:], nil
}

func sortedFileNames(files map[string]File) []string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func checksum(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func checksumManifest(manifest Manifest) string {
	records := append([]FileRecord(nil), manifest.Files...)
	sort.Slice(records, func(left, right int) bool { return records[left].Path < records[right].Path })
	var canonical strings.Builder
	for _, record := range records {
		canonical.WriteString(record.SHA256)
		canonical.WriteString("  ")
		canonical.WriteString(record.Path)
		canonical.WriteByte('\n')
	}
	return checksum([]byte(canonical.String()))
}
