package paths

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

// ResolveOwnedPath resolves an app-owned path through its symlink chain.
// When create is true, it creates the missing target directory or file parent.
func ResolveOwnedPath(path string, directory, create bool) (string, error) {
	absolute, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	resolved, err := resolveOwnedPath(absolute, 0)
	if err != nil {
		return "", fmt.Errorf("resolve app path %s: %w", path, err)
	}
	if create {
		parent := resolved
		if !directory {
			parent = filepath.Dir(resolved)
		}
		if err := os.MkdirAll(parent, 0700); err != nil {
			return "", fmt.Errorf("create app path parent %s: %w", parent, err)
		}
	}
	if resolved != absolute {
		slog.Info("resolved app-owned path", "path", absolute, "target", resolved)
	}
	return resolved, nil
}

func resolveOwnedPath(path string, depth int) (string, error) {
	if depth > 255 {
		return "", errors.New("symlink loop")
	}
	info, err := os.Lstat(path)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		return resolveOwnedPath(filepath.Clean(target), depth+1)
	}
	if err == nil {
		return filepath.EvalSymlinks(path)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path, nil
	}
	resolvedParent, err := resolveOwnedPath(parent, depth+1)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolvedParent, filepath.Base(path)), nil
}

var (
	ErrPathTraversal = errors.New("path traversal attempt detected")
	ErrInvalidPath   = errors.New("invalid path characters")
	ErrPathTooLong   = errors.New("path exceeds maximum length")
	validPathSegment = regexp.MustCompile(`^[a-z0-9_-]+$`)
	validFileSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

func normalizePath(input string) string {
	if input == "" {
		return ""
	}
	return strings.Trim(path.Clean(input), "/")
}

func validatePathSegment(segment string) error {
	if segment == "" {
		return ErrInvalidPath
	}
	if len(segment) > 64 {
		return ErrPathTooLong
	}
	if !validPathSegment.MatchString(segment) {
		return ErrInvalidPath
	}
	if segment == "." || segment == ".." {
		return ErrPathTraversal
	}
	return nil
}

func validatePath(input string) error {
	if len(input) > 2048 {
		return ErrPathTooLong
	}
	if strings.Contains(input, "..") {
		return ErrPathTraversal
	}
	for _, segment := range strings.Split(strings.Trim(input, "/"), "/") {
		if segment == "" {
			continue
		}
		if err := validatePathSegment(segment); err != nil {
			return err
		}
	}
	return nil
}

// SafePath normalizes and validates a configured identifier or URL prefix.
func SafePath(input string) (string, error) {
	if err := validatePath(input); err != nil {
		return "", err
	}
	return normalizePath(input), nil
}

// SafeResourcePath validates a relative resource path without changing case
// or file-name dots.
func SafeResourcePath(input string) (string, error) {
	if len(input) > 2048 || strings.Contains(input, "\\") {
		return "", ErrPathTraversal
	}
	var kept []string
	for _, segment := range strings.Split(strings.Trim(input, "/"), "/") {
		if segment == "" {
			continue
		}
		if len(segment) > 255 || !validFileSegment.MatchString(segment) {
			return "", ErrInvalidPath
		}
		kept = append(kept, segment)
	}
	if len(kept) == 0 {
		return "", ErrInvalidPath
	}
	return strings.Join(kept, "/"), nil
}

// SafeFilePath returns an absolute path contained within baseDir.
func SafeFilePath(baseDir, userPath string) (string, error) {
	safe, err := SafeResourcePath(userPath)
	if err != nil {
		return "", err
	}
	fullPath := filepath.Join(baseDir, safe)
	absPath, err := filepath.Abs(fullPath)
	if err != nil {
		return "", err
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(absPath, absBase+string(filepath.Separator)) && absPath != absBase {
		return "", ErrPathTraversal
	}
	return absPath, nil
}

// SafeDirPath validates a directory override while preserving absolute paths.
func SafeDirPath(input string) (string, error) {
	if input == "" {
		return "", errors.New("empty path")
	}
	for _, value := range input {
		if unicode.IsControl(value) {
			return "", errors.New("path contains control characters")
		}
	}
	for _, segment := range strings.Split(filepath.ToSlash(input), "/") {
		if segment == ".." {
			return "", errors.New("path traversal is not allowed")
		}
	}
	cleaned := filepath.Clean(input)
	if !filepath.IsAbs(cleaned) {
		absolute, err := filepath.Abs(cleaned)
		if err != nil {
			return "", err
		}
		cleaned = absolute
	}
	return cleaned, nil
}
