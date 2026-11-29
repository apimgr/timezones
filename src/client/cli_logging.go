package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type cliLogRotation struct {
	interval string
	maxSize  int64
}

type cliLogRetention struct {
	mode   string
	amount int
	unit   byte
}

type cliRotatedFile struct {
	path    string
	modTime time.Time
}

func appendCLILog(path string, line []byte, rotateValue, keepValue string) error {
	rotation, err := parseCLILogRotation(rotateValue)
	if err != nil {
		return err
	}
	retention, err := parseCLILogRetention(keepValue)
	if err != nil {
		return err
	}
	if err := pruneCLILogs(path, retention, time.Now().UTC()); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("prune CLI logs: %w", err)
	}
	if int64(len(line)) > rotation.maxSize && rotation.maxSize > 0 {
		return fmt.Errorf("CLI log entry exceeds the configured size limit")
	}
	now := time.Now().UTC()
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("CLI log path is not a regular file")
		}
		if cliLogNeedsRotation(info, int64(len(line)), rotation, now) {
			if err := rotateCLILog(path, retention, now); err != nil {
				return fmt.Errorf("rotate CLI log: %w", err)
			}
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect CLI log: %w", err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("open CLI log: %w", err)
	}
	defer file.Close()
	if err := file.Chmod(0600); err != nil {
		return fmt.Errorf("secure CLI log: %w", err)
	}
	if _, err := file.Write(line); err != nil {
		return fmt.Errorf("write CLI log: %w", err)
	}
	return nil
}

func parseCLILogRotation(value string) (cliLogRotation, error) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(value)), ",")
	if len(parts) == 0 || len(parts) > 2 {
		return cliLogRotation{}, fmt.Errorf("logging.rotate must be never, daily, weekly, monthly, yearly, a size, or a time and size pair")
	}
	rotation := cliLogRotation{interval: "never"}
	for _, rawPart := range parts {
		part := strings.TrimSpace(rawPart)
		switch part {
		case "never", "daily", "weekly", "monthly", "yearly":
			if rotation.interval != "never" || (part == "never" && len(parts) > 1) {
				return cliLogRotation{}, fmt.Errorf("logging.rotate may include only one time interval")
			}
			rotation.interval = part
		default:
			if rotation.maxSize != 0 || (!strings.HasSuffix(part, "mb") && !strings.HasSuffix(part, "gb")) {
				return cliLogRotation{}, fmt.Errorf("logging.rotate size must use MB or GB")
			}
			size, err := parseByteSize(part)
			if err != nil || size < 1 {
				return cliLogRotation{}, fmt.Errorf("logging.rotate size must be positive")
			}
			rotation.maxSize = size
		}
	}
	if len(parts) == 2 && (rotation.interval == "never" || rotation.maxSize == 0) {
		return cliLogRotation{}, fmt.Errorf("logging.rotate combined policy requires one time interval and one size")
	}
	return rotation, nil
}

func parseCLILogRetention(value string) (cliLogRetention, error) {
	text := strings.ToLower(strings.TrimSpace(value))
	if text == "none" || text == "forever" {
		return cliLogRetention{mode: text}, nil
	}
	if text == "" {
		return cliLogRetention{}, fmt.Errorf("logging.keep must be none, a positive count, an age, or forever")
	}
	unit := byte(0)
	digits := text
	if last := text[len(text)-1]; last < '0' || last > '9' {
		unit = last
		digits = text[:len(text)-1]
		if unit != 'd' && unit != 'w' && unit != 'm' {
			return cliLogRetention{}, fmt.Errorf("logging.keep age unit must be d, w, or m")
		}
	}
	amount, err := strconv.Atoi(digits)
	if err != nil || amount < 1 {
		return cliLogRetention{}, fmt.Errorf("logging.keep must contain a positive count or age")
	}
	mode := "count"
	if unit != 0 {
		mode = "age"
	}
	return cliLogRetention{mode: mode, amount: amount, unit: unit}, nil
}

func cliLogNeedsRotation(info os.FileInfo, lineSize int64, policy cliLogRotation, now time.Time) bool {
	if policy.maxSize > 0 && info.Size()+lineSize > policy.maxSize {
		return true
	}
	return policy.interval != "never" && cliLogPeriod(info.ModTime(), policy.interval) != cliLogPeriod(now, policy.interval)
}

func cliLogPeriod(value time.Time, interval string) string {
	value = value.UTC()
	switch interval {
	case "daily":
		return value.Format("2006-01-02")
	case "weekly":
		year, week := value.ISOWeek()
		return fmt.Sprintf("%04d-%02d", year, week)
	case "monthly":
		return value.Format("2006-01")
	case "yearly":
		return value.Format("2006")
	default:
		return ""
	}
}

func rotateCLILog(path string, retention cliLogRetention, now time.Time) error {
	if retention.mode == "none" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	destination := path + "." + now.UTC().Format("20060102T150405.000000000Z")
	if err := os.Rename(path, destination); err != nil {
		return err
	}
	if err := os.Chmod(destination, 0600); err != nil {
		return err
	}
	return pruneCLILogs(path, retention, now)
}

func pruneCLILogs(path string, retention cliLogRetention, now time.Time) error {
	if retention.mode == "forever" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return err
	}
	prefix := filepath.Base(path) + "."
	rotated := make([]cliRotatedFile, 0)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) || !entry.Type().IsRegular() {
			continue
		}
		filePath := filepath.Join(filepath.Dir(path), entry.Name())
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rotated = append(rotated, cliRotatedFile{path: filePath, modTime: info.ModTime()})
	}
	sort.Slice(rotated, func(i, j int) bool { return rotated[i].modTime.After(rotated[j].modTime) })
	for index, file := range rotated {
		remove := retention.mode == "none" || retention.mode == "count" && index >= retention.amount
		if retention.mode == "age" && file.modTime.Before(cliLogRetentionCutoff(now, retention)) {
			remove = true
		}
		if remove {
			if err := os.Remove(file.path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

func cliLogRetentionCutoff(now time.Time, retention cliLogRetention) time.Time {
	switch retention.unit {
	case 'd':
		return now.AddDate(0, 0, -retention.amount)
	case 'w':
		return now.AddDate(0, 0, -7*retention.amount)
	case 'm':
		return now.AddDate(0, -retention.amount, 0)
	default:
		return now
	}
}

func cliLogPath(configured string) string {
	if configured != "" {
		return filepath.Clean(configured)
	}
	return filepath.Join(cliLogDir(), "cli.log")
}
