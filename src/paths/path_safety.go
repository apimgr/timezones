package paths

import (
	"errors"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

var (
	ErrPathTraversal = errors.New("path traversal attempt detected")
	ErrInvalidPath   = errors.New("invalid path characters")
	ErrPathTooLong   = errors.New("path exceeds maximum length")
	validPathSegment = regexp.MustCompile(`^[a-z0-9_-]+$`)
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
