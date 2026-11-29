package server

import (
	"errors"
	"os"
)

const minimumDiskFreeBytes = 64 << 20

func probeDisk(dataDir string) error {
	probe, err := os.CreateTemp(dataDir, ".healthz-")
	if err != nil {
		return err
	}
	name := probe.Name()
	if err := probe.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Remove(name); err != nil {
		return err
	}
	free, err := diskFreeBytes(dataDir)
	if err != nil {
		return err
	}
	if free < minimumDiskFreeBytes {
		return errors.New("insufficient disk space")
	}
	return nil
}
