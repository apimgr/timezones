package blocklist

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/timezones/src/common/datasource"
)

func (manager *Manager) download(ctx context.Context, source Source) ([]byte, error) {
	parsed, err := url.Parse(source.URL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" {
		return nil, errors.New("source URL must use HTTPS")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source.URL, nil)
	if err != nil {
		return nil, err
	}
	response, err := manager.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.Request == nil || response.Request.URL.Scheme != "https" {
		return nil, errors.New("source redirected away from HTTPS")
	}
	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone {
			return nil, &datasource.GoneError{SourceID: source.ID, URL: source.URL, StatusCode: response.StatusCode}
		}
		return nil, fmt.Errorf("unexpected HTTP status %d", response.StatusCode)
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(payload) == 0 {
		return nil, errors.New("source response is empty")
	}
	if len(payload) > MaxBytes {
		return nil, errors.New("source response exceeds the size limit")
	}
	return payload, nil
}

func (manager *Manager) install(source Source, parsed ParseResult) error {
	if parsed.ValidCount == 0 {
		return errors.New("source contains no valid entries")
	}
	stage, err := os.MkdirTemp(manager.dir, ".blocklist-update-*")
	if err != nil {
		return fmt.Errorf("create staging directory: %w", err)
	}
	defer os.RemoveAll(stage)
	if err := os.Chmod(stage, 0700); err != nil {
		return err
	}
	dataPath := filepath.Join(stage, source.ID+".txt")
	if err := writeSynced(dataPath, serialize(parsed), 0600); err != nil {
		return fmt.Errorf("stage source: %w", err)
	}
	updatedPath := filepath.Join(stage, source.ID+".last_updated")
	updatedText := manager.clock().UTC().Format(time.RFC3339) + "\n"
	if err := writeSynced(updatedPath, []byte(updatedText), 0600); err != nil {
		return fmt.Errorf("stage source timestamp: %w", err)
	}

	liveData := filepath.Join(manager.dir, source.ID+".txt")
	liveUpdated := filepath.Join(manager.dir, source.ID+".last_updated")
	backupData := filepath.Join(stage, "previous.txt")
	backupUpdated := filepath.Join(stage, "previous.last_updated")
	dataBackedUp, updatedBackedUp := false, false
	dataInstalled, updatedInstalled := false, false
	rollback := func() {
		if updatedInstalled {
			_ = os.Remove(liveUpdated)
		}
		if dataInstalled {
			_ = os.Remove(liveData)
		}
		if updatedBackedUp {
			_ = os.Rename(backupUpdated, liveUpdated)
		}
		if dataBackedUp {
			_ = os.Rename(backupData, liveData)
		}
	}
	if err := moveExisting(liveData, backupData); err != nil {
		return fmt.Errorf("preserve previous source: %w", err)
	} else {
		dataBackedUp = fileExists(backupData)
	}
	if err := moveExisting(liveUpdated, backupUpdated); err != nil {
		rollback()
		return fmt.Errorf("preserve previous timestamp: %w", err)
	} else {
		updatedBackedUp = fileExists(backupUpdated)
	}
	if err := os.Rename(dataPath, liveData); err != nil {
		rollback()
		return fmt.Errorf("install source: %w", err)
	}
	dataInstalled = true
	if err := os.Rename(updatedPath, liveUpdated); err != nil {
		rollback()
		return fmt.Errorf("install source timestamp: %w", err)
	}
	updatedInstalled = true
	if err := syncDirectory(manager.dir); err != nil {
		rollback()
		return fmt.Errorf("sync blocklist directory: %w", err)
	}
	return nil
}

func moveExisting(source, destination string) error {
	if _, err := os.Lstat(source); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return os.Rename(source, destination)
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func writeSynced(path string, payload []byte, mode os.FileMode) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(payload); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func serialize(parsed ParseResult) []byte {
	var builder strings.Builder
	for _, prefix := range parsed.IPPrefixes {
		builder.WriteString(prefix.String())
		builder.WriteByte('\n')
	}
	for _, domain := range parsed.Domains {
		builder.WriteString(domain)
		builder.WriteByte('\n')
	}
	return []byte(builder.String())
}
