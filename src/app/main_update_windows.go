//go:build windows

package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/apimgr/timezones/src/paths"
	"github.com/apimgr/timezones/src/service"
)

func isStartedElevated() bool {
	procedure := syscall.NewLazyDLL("shell32.dll").NewProc("IsUserAnAdmin")
	result, _, _ := procedure.Call()
	return result != 0
}

func replaceServerBinary(currentPath, stagedPath string) error {
	current, err := os.Stat(currentPath)
	if err != nil {
		return err
	}
	source, err := os.Open(stagedPath)
	if err != nil {
		return err
	}
	defer source.Close()
	temporary, err := os.CreateTemp(filepath.Dir(currentPath), ".timezones-update-")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if _, err := io.Copy(temporary, source); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Chmod(current.Mode().Perm()); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	oldPath := currentPath + ".old"
	if err := os.Remove(oldPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove previous update backup: %w", err)
	}
	if err := os.Rename(currentPath, oldPath); err != nil {
		return fmt.Errorf("rename running executable: %w", err)
	}
	if err := os.Rename(temporaryPath, currentPath); err != nil {
		if rollbackErr := os.Rename(oldPath, currentPath); rollbackErr != nil {
			return fmt.Errorf("install failed (%v) and rollback failed (%w)", err, rollbackErr)
		}
		return fmt.Errorf("install staged executable: %w", err)
	}
	return nil
}

func copyInstalledBinary(sourcePath, destinationPath string) error {
	info, err := os.Lstat(sourcePath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("installed executable is not a regular file")
	}
	input, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer input.Close()
	temporary, err := os.CreateTemp(filepath.Dir(destinationPath), ".update-previous-")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if _, err := io.Copy(temporary, input); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Chmod(info.Mode().Perm()); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, destinationPath)
}

func restorePreviousServerBinary(currentPath, previousPath string) error {
	if _, err := os.Stat(previousPath); err != nil {
		return err
	}
	failedPath := currentPath + ".failed-update"
	if err := os.Remove(failedPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale failed candidate: %w", err)
	}
	if err := os.Rename(currentPath, failedPath); err != nil {
		return fmt.Errorf("rename failed candidate: %w", err)
	}
	if err := os.Rename(previousPath, currentPath); err != nil {
		if rollbackErr := os.Rename(failedPath, currentPath); rollbackErr != nil {
			return fmt.Errorf("restore previous executable failed (%v); preserve failed candidate at %s: %w", err, failedPath, rollbackErr)
		}
		return fmt.Errorf("restore previous executable: %w", err)
	}
	if err := os.Remove(failedPath); err != nil {
		return fmt.Errorf("remove failed candidate: %w", err)
	}
	return nil
}

func userMayUpdateExecutable(path string) bool {
	profile := os.Getenv("USERPROFILE")
	if profile == "" {
		return false
	}
	relative, err := filepath.Rel(profile, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	probe, err := os.CreateTemp(filepath.Dir(path), ".update-access-")
	if err != nil {
		return false
	}
	probePath := probe.Name()
	if closeErr := probe.Close(); closeErr != nil {
		_ = os.Remove(probePath)
		return false
	}
	return os.Remove(probePath) == nil
}

func canRecoverPendingUpdate(path string) bool {
	if isStartedElevated() {
		return true
	}
	probe, err := os.CreateTemp(filepath.Dir(path), ".update-recovery-access-")
	if err != nil {
		return false
	}
	probePath := probe.Name()
	if err := probe.Close(); err != nil {
		_ = os.Remove(probePath)
		return false
	}
	return os.Remove(probePath) == nil
}

func syncUpdateDirectory(string) error { return nil }

func cleanupUpdateSwapArtifact(currentPath string) error {
	path := currentPath + ".old"
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func stopServerServiceForUpdate() (bool, error) {
	installed, running := windowsServiceState()
	if !installed || !running {
		return false, nil
	}
	if err := service.Stop(); err != nil {
		return false, fmt.Errorf("stop Windows service before update: %w", err)
	}
	return true, nil
}

func startServerServiceAfterUpdate() error {
	return service.Start()
}

func hasInstalledWindowsService() bool {
	installed, _ := windowsServiceState()
	return installed
}

func windowsServiceState() (bool, bool) {
	output, err := exec.Command("sc.exe", "query", paths.ProjectName).CombinedOutput()
	if err != nil {
		return false, false
	}
	return true, strings.Contains(strings.ToUpper(string(output)), "RUNNING")
}

func waitForWindowsUpdateReadiness(dataDir string, timeout time.Duration) error {
	executable, err := currentServerExecutable()
	if err != nil {
		return err
	}
	pending, err := readPendingServerUpdate(executable)
	if err != nil {
		return err
	}
	if pending == nil {
		return errors.New("pending update record disappeared while waiting for readiness")
	}
	path := filepath.Join(dataDir, "update", pending.AttemptedVersion+".ready")
	deadline := time.NewTimer(timeout)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer deadline.Stop()
	defer ticker.Stop()
	for {
		if ready, err := readMatchingUpdateMarker(path, pending.AttemptedVersion); err == nil && ready {
			return nil
		} else if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("read update readiness marker: %w", err)
		}
		select {
		case <-deadline.C:
			return errors.New("updated Windows service did not reach readiness within 90 seconds")
		case <-ticker.C:
		}
	}
}

func restartServerProcess() error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if pending, pendingErr := readPendingServerUpdate(executable); pendingErr != nil {
		return pendingErr
	} else if pending != nil {
		executable = pending.InstallPath
	}
	if isStartedElevated() && hasInstalledWindowsService() {
		if err := startServerServiceAfterUpdate(); err != nil {
			return fmt.Errorf("start Windows service after update: %w", err)
		}
		dataDir, err := updateDataDirectory()
		if err != nil {
			return err
		}
		if err := waitForWindowsUpdateReadiness(dataDir, 90*time.Second); err != nil {
			if _, stopErr := stopServerServiceForUpdate(); stopErr != nil {
				return errors.Join(err, fmt.Errorf("stop failed update service: %w", stopErr))
			}
			if recoverErr := rollbackWindowsPendingUpdate(dataDir, executable); recoverErr != nil {
				return errors.Join(err, recoverErr)
			}
			if startErr := service.Start(); startErr != nil {
				return errors.Join(err, fmt.Errorf("restart service after rollback: %w", startErr))
			}
			return err
		}
		pending, err := readPendingServerUpdate(executable)
		if err != nil {
			return err
		}
		if pending != nil {
			if err := finalizePendingServerUpdate(pending, dataDir); err != nil {
				return err
			}
			fmt.Println(serverCLIFormat("update_installed", map[string]string{"tag": pending.AttemptedVersion}))
		}
		os.Exit(0)
	}
	args := serverRestartArguments(os.Args[1:])
	command := exec.Command(executable, args...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	command.Env = os.Environ()
	if err := command.Start(); err != nil {
		return err
	}
	time.Sleep(100 * time.Millisecond)
	os.Exit(0)
	return nil
}

func rollbackWindowsPendingUpdate(dataDir, executable string) error {
	pending, err := readPendingServerUpdate(executable)
	if err != nil {
		return fmt.Errorf("read pending update before rollback: %w", err)
	}
	if pending == nil {
		return errors.New("pending update record disappeared before rollback")
	}
	log.Printf("WARN: update.rollback_started previous_version=%s attempted_version=%s failure_stage=readiness reason=ready-marker-missing", pending.PreviousVersion, pending.AttemptedVersion)
	if err := restorePreviousServerBinary(pending.InstallPath, pending.InstallPath+".previous"); err != nil {
		return fmt.Errorf("restore previous executable; pending update files were retained: %w", err)
	}
	if err := finalizePendingServerUpdate(pending, dataDir); err != nil {
		return fmt.Errorf("finalize Windows update rollback: %w", err)
	}
	notice := map[string]string{"previous_version": pending.PreviousVersion, "attempted_version": pending.AttemptedVersion, "failure_stage": "readiness", "reason": "ready-marker-missing"}
	encoded, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	if err := writeUpdateFileAtomic(filepath.Join(dataDir, "update", pending.AttemptedVersion+".rolled_back"), encoded, 0600); err != nil {
		return fmt.Errorf("write update rollback notification marker: %w", err)
	}
	log.Printf("WARN: update.rollback_completed previous_version=%s attempted_version=%s failure_stage=readiness reason=ready-marker-missing", pending.PreviousVersion, pending.AttemptedVersion)
	return nil
}
