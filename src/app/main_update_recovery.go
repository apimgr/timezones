package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/timezones/src/paths"
)

const updateAttemptTimeout = 60 * time.Second

var updateVersionFilePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
var updateWatchdogMu sync.Mutex
var updateWatchdog *time.Timer
var activeUpdateAttempt *pendingServerUpdate

type pendingServerUpdate struct {
	PreviousVersion string `json:"previous_version"`
	AttemptedVersion string `json:"attempted_version"`
	InstallPath      string `json:"install_path"`
}

type updateRollbackNotice struct {
	PreviousVersion  string `json:"previous_version"`
	AttemptedVersion string `json:"attempted_version"`
	FailureStage     string `json:"failure_stage"`
	Reason           string `json:"reason"`
}

func updateDataDirectory() (string, error) {
	directory := os.Getenv("DATA_DIR")
	if directory == "" {
		directory = paths.GetDataDir(paths.ProjectName)
	}
	return paths.SafeDirPath(directory)
}

func isUserOwnedExecutable(path string) bool {
	return userMayUpdateExecutable(path)
}

func setUpdateAttemptEnvironment(version string) {
	_ = os.Setenv(updateAttemptEnvironmentName(), version)
}

func serverRestartArguments(arguments []string) []string {
	result := make([]string, 0, len(arguments))
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		switch {
		case argument == "--update":
			if index+1 < len(arguments) && !strings.HasPrefix(arguments[index+1], "-") {
				index++
			}
		case strings.HasPrefix(argument, "--update="):
		case argument == "--maintenance":
			if index+1 < len(arguments) && arguments[index+1] == "update" {
				index++
				if index+1 < len(arguments) && !strings.HasPrefix(arguments[index+1], "-") {
					index++
				}
			} else {
				result = append(result, argument)
			}
		case strings.HasPrefix(argument, "--maintenance=") && strings.TrimPrefix(argument, "--maintenance=") == "update":
		default:
			result = append(result, argument)
		}
	}
	return result
}

func updateAttemptEnvironmentName() string {
	return strings.ToUpper(strings.ReplaceAll(paths.ProjectName, "-", "_")) + "_UPDATE_ATTEMPT"
}

func preparePendingServerUpdate(executable, version, dataDir string) (*pendingServerUpdate, error) {
	if !updateVersionFilePattern.MatchString(version) {
		return nil, errors.New("update version cannot be represented safely")
	}
	current, err := filepath.Abs(executable)
	if err != nil {
		return nil, fmt.Errorf("resolve installed executable: %w", err)
	}
	info, err := os.Lstat(current)
	if err != nil {
		return nil, fmt.Errorf("inspect installed executable: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("installed executable is not a regular file")
	}
	pendingPath := current + ".update-pending.json"
	if _, err := os.Lstat(pendingPath); err == nil {
		return nil, errors.New("a previous update is still pending")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect pending update: %w", err)
	}
	previousPath := current + ".previous"
	if _, err := os.Lstat(previousPath); err == nil {
		return nil, errors.New("a previous update backup already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("inspect previous executable backup: %w", err)
	}
	if err := copyInstalledBinary(current, previousPath); err != nil {
		return nil, fmt.Errorf("preserve previous executable: %w", err)
	}
	pending := &pendingServerUpdate{PreviousVersion: Version, AttemptedVersion: version, InstallPath: current}
	encoded, err := json.Marshal(pending)
	if err != nil {
		_ = os.Remove(previousPath)
		return nil, fmt.Errorf("encode pending update record: %w", err)
	}
	if err := writeUpdateFileAtomic(pendingPath, encoded, 0600); err != nil {
		_ = os.Remove(previousPath)
		return nil, fmt.Errorf("write pending update record: %w", err)
	}
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		_ = os.Remove(pendingPath)
		_ = os.Remove(previousPath)
		return nil, fmt.Errorf("create update marker directory: %w", err)
	}
	if runtimeGOOS() != "windows" {
		if err := os.Chmod(updateDir, 0700); err != nil {
			_ = os.Remove(pendingPath)
			_ = os.Remove(previousPath)
			return nil, fmt.Errorf("secure update marker directory: %w", err)
		}
	}
	for _, suffix := range []string{".ready", ".attempt", ".attempt.consumed", ".rolled_back"} {
		if err := removeUpdateMarker(updateDir, version+suffix); err != nil {
			_ = os.Remove(pendingPath)
			_ = os.Remove(previousPath)
			return nil, fmt.Errorf("clear stale update marker: %w", err)
		}
	}
	if err := writeUpdateFileAtomic(filepath.Join(updateDir, version+".attempt"), []byte(version+"\n"), 0600); err != nil {
		_ = os.Remove(pendingPath)
		_ = os.Remove(previousPath)
		return nil, fmt.Errorf("write one-shot update marker: %w", err)
	}
	return pending, nil
}

func cancelPendingServerUpdate(pending *pendingServerUpdate) error {
	if pending == nil {
		return nil
	}
	var errs []error
	for _, path := range []string{pending.InstallPath + ".update-pending.json", pending.InstallPath + ".previous"} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if directory, err := updateDataDirectory(); err == nil {
		for _, suffix := range []string{".ready", ".attempt", ".attempt.consumed", ".rolled_back"} {
			if err := removeUpdateMarker(filepath.Join(directory, "update"), pending.AttemptedVersion+suffix); err != nil {
				errs = append(errs, err)
			}
		}
	}
	clearActiveUpdateAttempt()
	return errors.Join(errs...)
}

// recoverPendingServerUpdate must run at startup before any staged update is applied.
// It returns an error when a pending update is malformed or cannot be recovered safely.
func recoverPendingServerUpdate(dataDir string) error {
	executable, err := currentServerExecutable()
	if err != nil {
		return err
	}
	return recoverPendingServerUpdateAt(executable, dataDir)
}

func recoverPendingServerUpdateAt(executable, dataDir string) error {
	if err := cleanupUpdateSwapArtifact(executable); err != nil {
		log.Printf("WARN: could not remove an earlier update swap artifact: %v", err)
	}
	pendingPath := executable + ".update-pending.json"
	data, err := os.ReadFile(pendingPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read pending update record: %w", err)
	}
	var pending pendingServerUpdate
	if err := json.Unmarshal(data, &pending); err != nil || !validPendingServerUpdate(pending, executable) {
		return errors.New("pending update record is invalid; recovery requires operator action")
	}
	updateDir := filepath.Join(dataDir, "update")
	readyPath := filepath.Join(updateDir, pending.AttemptedVersion+".ready")
	if ready, readErr := readMatchingUpdateMarker(readyPath, pending.AttemptedVersion); readErr == nil && ready {
		if !canRecoverPendingUpdate(pendingPath) {
			return errors.New("pending update is ready but this process cannot finalize it")
		}
		if err := finalizePendingServerUpdate(&pending, dataDir); err != nil {
			return fmt.Errorf("finalize pending update: %w", err)
		}
		log.Printf("INFO: update.installed previous_version=%s attempted_version=%s", pending.PreviousVersion, pending.AttemptedVersion)
		return nil
	} else if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("read update readiness marker: %w", readErr)
	}
	if updateAttemptMatches(&pending, updateDir) {
		setActiveUpdateAttempt(&pending, dataDir)
		return nil
	}
	if !canRecoverPendingUpdate(pendingPath) {
		return errors.New("pending update has not reached readiness; recovery requires its installing identity")
	}
	log.Printf("WARN: update.rollback_started previous_version=%s attempted_version=%s failure_stage=readiness reason=ready-marker-missing", pending.PreviousVersion, pending.AttemptedVersion)
	if err := restorePreviousServerBinary(pending.InstallPath, pending.InstallPath+".previous"); err != nil {
		return fmt.Errorf("restore previous executable; pending update files were retained: %w", err)
	}
	if err := finalizePendingServerUpdate(&pending, dataDir); err != nil {
		return fmt.Errorf("complete update rollback: %w", err)
	}
	log.Printf("WARN: update.rolled_back previous_version=%s attempted_version=%s failure_stage=readiness reason=ready-marker-missing", pending.PreviousVersion, pending.AttemptedVersion)
	notice := map[string]string{"previous_version": pending.PreviousVersion, "attempted_version": pending.AttemptedVersion, "failure_stage": "readiness", "reason": "ready-marker-missing"}
	if encoded, encodeErr := json.Marshal(notice); encodeErr == nil {
		_ = writeUpdateFileAtomic(filepath.Join(updateDir, pending.AttemptedVersion+".rolled_back"), encoded, 0600)
	}
	return errors.New("update rolled back; restart to run the restored executable")
}

func readPendingServerUpdate(executable string) (*pendingServerUpdate, error) {
	path := executable + ".update-pending.json"
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pending pendingServerUpdate
	if err := json.Unmarshal(data, &pending); err != nil || !validPendingServerUpdate(pending, executable) {
		return nil, errors.New("pending update record is invalid")
	}
	return &pending, nil
}

func readUpdateRollbackNotice(dataDir string) (*updateRollbackNotice, string, error) {
	entries, err := os.ReadDir(filepath.Join(dataDir, "update"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	for _, entry := range entries {
		name := entry.Name()
		version := strings.TrimSuffix(name, ".rolled_back")
		if version == name || !updateVersionFilePattern.MatchString(version) || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dataDir, "update", name)
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.Mode().IsRegular() {
			return nil, "", errors.New("rollback notice is not a regular file")
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, "", readErr
		}
		var notice updateRollbackNotice
		if err := json.Unmarshal(data, &notice); err != nil || !updateVersionFilePattern.MatchString(notice.PreviousVersion) || notice.AttemptedVersion != version || notice.FailureStage == "" || notice.Reason == "" {
			return nil, "", errors.New("rollback notice is invalid")
		}
		return &notice, path, nil
	}
	return nil, "", nil
}

func completeUpdateRollbackNotice(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || filepath.Ext(path) != ".rolled_back" {
		return errors.New("refusing to remove an invalid rollback notice")
	}
	return os.Remove(path)
}

func validPendingServerUpdate(pending pendingServerUpdate, executable string) bool {
	if !updateVersionFilePattern.MatchString(pending.PreviousVersion) || !updateVersionFilePattern.MatchString(pending.AttemptedVersion) {
		return false
	}
	installPath, err := filepath.Abs(pending.InstallPath)
	if err != nil {
		return false
	}
	return filepath.Clean(installPath) == filepath.Clean(executable)
}

func updateAttemptMatches(pending *pendingServerUpdate, updateDir string) bool {
	if os.Getenv(updateAttemptEnvironmentName()) == pending.AttemptedVersion {
		consumeUpdateAttemptMarker(updateDir, pending.AttemptedVersion)
		return true
	}
	return consumeUpdateAttemptMarker(updateDir, pending.AttemptedVersion)
}

func consumeUpdateAttemptMarker(updateDir, version string) bool {
	attempt := filepath.Join(updateDir, version+".attempt")
	consumed := filepath.Join(updateDir, version+".attempt.consumed")
	if matches, err := readMatchingUpdateMarker(attempt, version); err == nil && matches {
		if err := os.Rename(attempt, consumed); err == nil {
			return true
		}
	}
	if matches, err := readMatchingUpdateMarker(consumed, version); err == nil && matches {
		return false
	}
	return false
}

func finalizePendingServerUpdate(pending *pendingServerUpdate, dataDir string) error {
	for _, path := range []string{pending.InstallPath + ".previous", pending.InstallPath + ".update-pending.json"} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	updateDir := filepath.Join(dataDir, "update")
	for _, suffix := range []string{".ready", ".attempt", ".attempt.consumed", ".rolled_back"} {
		if err := removeUpdateMarker(updateDir, pending.AttemptedVersion+suffix); err != nil {
			return err
		}
	}
	clearActiveUpdateAttempt()
	return nil
}

func markPendingServerUpdateReady(dataDir string) error {
	updateWatchdogMu.Lock()
	pending := activeUpdateAttempt
	updateWatchdogMu.Unlock()
	if pending == nil {
		return nil
	}
	path := filepath.Join(dataDir, "update", pending.AttemptedVersion+".ready")
	if err := writeUpdateFileAtomic(path, []byte(pending.AttemptedVersion+"\n"), 0600); err != nil {
		return fmt.Errorf("write update readiness marker: %w", err)
	}
	updateWatchdogMu.Lock()
	if activeUpdateAttempt == pending && updateWatchdog != nil {
		updateWatchdog.Stop()
		updateWatchdog = nil
	}
	updateWatchdogMu.Unlock()
	log.Printf("INFO: update.ready attempted_version=%s", pending.AttemptedVersion)
	go retryUpdateSwapArtifact(pending.InstallPath)
	return nil
}

func retryUpdateSwapArtifact(path string) {
	for attempt := 0; attempt < 30; attempt++ {
		if err := cleanupUpdateSwapArtifact(path); err == nil {
			return
		}
		time.Sleep(time.Second)
	}
}

func setActiveUpdateAttempt(pending *pendingServerUpdate, dataDir string) {
	updateWatchdogMu.Lock()
	defer updateWatchdogMu.Unlock()
	activeUpdateAttempt = pending
	updateWatchdog = time.AfterFunc(updateAttemptTimeout, func() {
		ready, err := readMatchingUpdateMarker(filepath.Join(dataDir, "update", pending.AttemptedVersion+".ready"), pending.AttemptedVersion)
		if err == nil && ready {
			return
		}
		log.Printf("ERROR: update readiness deadline exceeded attempted_version=%s", pending.AttemptedVersion)
		os.Exit(1)
	})
}

func clearActiveUpdateAttempt() {
	updateWatchdogMu.Lock()
	defer updateWatchdogMu.Unlock()
	if updateWatchdog != nil {
		updateWatchdog.Stop()
	}
	updateWatchdog = nil
	activeUpdateAttempt = nil
}

func readMatchingUpdateMarker(path, version string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false, errors.New("update marker is not a regular file")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(contents)) == version, nil
}

func writeUpdateFileAtomic(path string, data []byte, mode os.FileMode) error {
	directory := filepath.Dir(path)
	file, err := os.CreateTemp(directory, ".update-*.tmp")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer func() { _ = os.Remove(temporary) }()
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		return err
	}
	return syncUpdateDirectory(directory)
}

func removeUpdateMarker(directory, name string) error {
	path := filepath.Join(directory, name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to remove non-regular update marker %s", name)
	}
	return os.Remove(path)
}

func runtimeGOOS() string { return runtime.GOOS }
