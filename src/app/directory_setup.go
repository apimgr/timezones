package app

import (
	"os"
	"path/filepath"
)

func ensureDirectory(path string, mode, parentMode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), parentMode); err != nil {
		return err
	}
	if err := os.MkdirAll(path, mode); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}
