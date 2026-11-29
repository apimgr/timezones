package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
	"golang.org/x/term"
)

var cliVersionPattern = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)
var cliHashPattern = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)

type cliUpdateRelease struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

type cliUpdateData struct {
	CLIVersions   map[string]cliUpdateRelease `json:"cli_versions"`
	CLIMinVersion string                      `json:"cli_min_version"`
}

type cliUpdateEnvelope struct {
	OK   bool            `json:"ok"`
	Data cliUpdateData   `json:"data"`
	Err  json.RawMessage `json:"error"`
}

func checkCLIUpdate(ctx context.Context, client *apiClient, cfg *viper.Viper, mode string, args []string) error {
	if Version == "" || Version == "devel" {
		return nil
	}
	release, minimum, err := discoverCLIUpdate(ctx, client)
	if err != nil {
		return nil
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	available, exists := release.CLIVersions[platform]
	newer := false
	if exists {
		comparison, ok := compareCLIVersions(Version, available.Version)
		newer = ok && comparison < 0 && cliHashPattern.MatchString(available.SHA256)
	}
	forced := false
	if minimum != "" {
		comparison, ok := compareCLIVersions(Version, minimum)
		forced = ok && comparison < 0
	}
	if mode == "check" {
		if newer {
			fmt.Fprintf(os.Stderr, "CLI update available: %s (current %s)\n", available.Version, Version)
		} else {
			fmt.Fprintln(os.Stderr, "No CLI update available.")
		}
		return nil
	}
	interactive := term.IsTerminal(int(os.Stdin.Fd()))
	install := shouldInstallCLIUpdate(mode, cfg.GetBool("update.auto"), interactive)
	if newer && mode != "check" && !install && interactive {
		fmt.Fprintf(os.Stderr, "CLI update %s is available. Install now? [y/N] ", available.Version)
		answer, readErr := bufio.NewReader(os.Stdin).ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return &commandError{74, "unable to read update confirmation"}
		}
		install = strings.EqualFold(strings.TrimSpace(answer), "y") || strings.EqualFold(strings.TrimSpace(answer), "yes")
	}
	if newer && install {
		if err := installCLIUpdate(ctx, client, available, cfg); err != nil {
			return &commandError{1, err.Error()}
		}
		if err := recordCLIUpdateEvent(cfg, "cli.update_completed", map[string]string{"old_version": Version, "new_version": available.Version, "platform": platform}); err != nil {
			return &commandError{74, "updated CLI could not record the update event: " + err.Error()}
		}
		if err := reexecCLI(args); err != nil {
			return &commandError{1, "updated CLI could not restart: " + err.Error()}
		}
		return nil
	}
	if forced {
		if newer {
			return &commandError{69, fmt.Sprintf("this CLI is too old; the server requires %s — run '%s --update yes' to upgrade", minimum, filepath.Base(os.Args[0]))}
		}
		if err := recordCLIUpdateEvent(cfg, "cli.update_forced", map[string]string{"current_version": Version, "minimum": minimum, "platform": platform}); err != nil {
			return &commandError{74, "outdated CLI could not record its required update: " + err.Error()}
		}
		return &commandError{69, fmt.Sprintf("this CLI is too old; the server requires %s — run '%s --update yes' to upgrade", minimum, filepath.Base(os.Args[0]))}
	}
	return nil
}

func shouldInstallCLIUpdate(mode string, automatic, interactive bool) bool {
	if mode == "check" {
		return false
	}
	if mode == "yes" {
		return true
	}
	return automatic && !interactive
}

func discoverCLIUpdate(ctx context.Context, client *apiClient) (cliUpdateData, string, error) {
	var data cliUpdateData
	base, err := url.Parse(client.baseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return data, "", fmt.Errorf("invalid server URL")
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/api/autodiscover"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
	if err != nil {
		return data, "", err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", fmt.Sprintf("timezones-cli/%s", Version))
	if client.token != "" {
		request.Header.Set("Authorization", "Bearer "+client.token)
	}
	response, err := client.client.Do(request)
	if err != nil {
		return data, "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return data, "", fmt.Errorf("autodiscover returned %s", response.Status)
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 1<<20))
	var envelope cliUpdateEnvelope
	if err := decoder.Decode(&envelope); err != nil || !envelope.OK {
		return data, "", fmt.Errorf("invalid autodiscover response")
	}
	return envelope.Data, envelope.Data.CLIMinVersion, nil
}

func compareCLIVersions(current, target string) (int, bool) {
	left := cliVersionPattern.FindStringSubmatch(strings.TrimSpace(current))
	right := cliVersionPattern.FindStringSubmatch(strings.TrimSpace(target))
	if left == nil || right == nil {
		return 0, false
	}
	for index := 1; index <= 3; index++ {
		a, errA := strconv.ParseUint(left[index], 10, 64)
		b, errB := strconv.ParseUint(right[index], 10, 64)
		if errA != nil || errB != nil {
			return 0, false
		}
		if a < b {
			return -1, true
		}
		if a > b {
			return 1, true
		}
	}
	if left[4] == right[4] {
		return 0, true
	}
	if left[4] == "" {
		return 1, true
	}
	if right[4] == "" {
		return -1, true
	}
	return compareCLIPreRelease(left[4], right[4]), true
}

func compareCLIPreRelease(current, target string) int {
	currentParts, targetParts := strings.Split(current, "."), strings.Split(target, ".")
	for index := 0; index < len(currentParts) && index < len(targetParts); index++ {
		left, leftErr := strconv.ParseUint(currentParts[index], 10, 64)
		right, rightErr := strconv.ParseUint(targetParts[index], 10, 64)
		switch {
		case leftErr == nil && rightErr == nil:
			if left < right {
				return -1
			}
			if left > right {
				return 1
			}
		case leftErr == nil:
			return -1
		case rightErr == nil:
			return 1
		case currentParts[index] < targetParts[index]:
			return -1
		case currentParts[index] > targetParts[index]:
			return 1
		}
	}
	if len(currentParts) < len(targetParts) {
		return -1
	}
	return 1
}

func installCLIUpdate(ctx context.Context, client *apiClient, release cliUpdateRelease, cfg *viper.Viper) error {
	if !cliHashPattern.MatchString(release.SHA256) {
		return fmt.Errorf("server published an invalid CLI checksum")
	}
	base, err := url.Parse(client.baseURL)
	if err != nil || base.Scheme != "https" || base.Host == "" {
		return fmt.Errorf("CLI updates require an HTTPS server URL")
	}
	filename := "timezones-cli-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		filename += ".exe"
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/cli/binaries/" + filename
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", fmt.Sprintf("timezones-cli/%s", Version))
	if client.token != "" {
		request.Header.Set("Authorization", "Bearer "+client.token)
	}
	response, err := client.client.Do(request)
	if err != nil {
		return fmt.Errorf("download CLI update: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download CLI update: server returned %s", response.Status)
	}
	parent := filepath.Join(os.TempDir(), projectOrg)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return fmt.Errorf("create private update directory: %w", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(parent, 0700); err != nil {
			return fmt.Errorf("secure update directory: %w", err)
		}
	}
	directory, err := os.MkdirTemp(parent, projectName+"-")
	if err != nil {
		return fmt.Errorf("create private update workspace: %w", err)
	}
	defer os.RemoveAll(directory)
	temporary := filepath.Join(directory, "cli.update.tmp")
	output, err := os.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create update file: %w", err)
	}
	hash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(output, hash), io.LimitReader(response.Body, 512<<20))
	syncErr := output.Sync()
	closeErr := output.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		return fmt.Errorf("save CLI update: %w", errors.Join(copyErr, syncErr, closeErr))
	}
	if written == 0 || hex.EncodeToString(hash.Sum(nil)) != strings.ToLower(release.SHA256) {
		_ = recordCLIUpdateEvent(cfg, "cli.update_checksum_invalid", map[string]string{"version": release.Version, "platform": runtime.GOOS + "-" + runtime.GOARCH})
		return fmt.Errorf("CLI update checksum did not match; the temporary file was discarded")
	}
	if err := os.Chmod(temporary, 0755); err != nil {
		return fmt.Errorf("set CLI update permissions: %w", err)
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve current CLI path: %w", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(executable); resolveErr == nil {
		executable = resolved
	}
	if err := replaceCLIExecutable(temporary, executable); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("you do not have permission to update %s; ask your admin or move the binary to a writable path", executable)
		}
		return fmt.Errorf("replace CLI binary at %s: %w", executable, err)
	}
	return nil
}

func recordCLIUpdateEvent(cfg *viper.Viper, event string, fields map[string]string) error {
	path := cliLogPath(cfg.GetString("logging.file"))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
			return err
		}
	}
	if _, err := parseCLILogRotation(cfg.GetString("logging.rotate")); err != nil {
		return err
	}
	if _, err := parseCLILogRetention(cfg.GetString("logging.keep")); err != nil {
		return err
	}
	var line strings.Builder
	fmt.Fprintf(&line, "%s event=%s", time.Now().UTC().Format(time.RFC3339), event)
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(&line, " %s=%s", key, strconv.QuoteToASCII(fields[key]))
	}
	line.WriteByte('\n')
	err := appendCLILog(path, []byte(line.String()), cfg.GetString("logging.rotate"), cfg.GetString("logging.keep"))
	fmt.Fprintf(os.Stderr, "CLI update event: %s\n", event)
	return err
}
