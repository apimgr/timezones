package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/timezones/src/paths"
	"gopkg.in/yaml.v3"
)

const ReleaseAPISourceURL = "https://api.github.com/repos/apimgr/timezones/releases"

const releaseAPI = ReleaseAPISourceURL

type githubRelease struct {
	TagName     string         `json:"tag_name"`
	Prerelease  bool           `json:"prerelease"`
	PublishedAt time.Time      `json:"published_at"`
	Assets      []releaseAsset `json:"assets"`
}

type releaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

func runUpdateCommand(command string, arguments []string) error {
	if command == "--help" || (len(arguments) == 1 && arguments[0] == "--help") {
		fmt.Println(serverCLIText("update_help"))
		return nil
	}
	if command == "" || command == "true" {
		command = "yes"
	}
	branch, configDir, err := currentUpdateBranch()
	if err != nil {
		return err
	}
	switch command {
	case "branch":
		if len(arguments) != 1 {
			return errors.New(serverCLIText("update_branch_usage"))
		}
		branch = normalizeUpdateBranch(arguments[0])
		if branch == "" {
			return errors.New(serverCLIFormat("update_branch_invalid", map[string]string{"branch": arguments[0]}))
		}
		if err := saveUpdateBranch(configDir, branch); err != nil {
			return err
		}
		fmt.Println(serverCLIFormat("update_branch_set", map[string]string{"branch": branch}))
		return nil
	case "check", "yes":
		if len(arguments) != 0 {
			return errors.New(serverCLIFormat("update_unexpected_args", map[string]string{"arguments": strings.Join(arguments, " ")}))
		}
	default:
		return errors.New(serverCLIFormat("update_unknown_command", map[string]string{"command": command}))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	release, err := findUpdate(ctx, branch)
	if err != nil {
		return err
	}
	if release == nil {
		fmt.Println(serverCLIFormat("update_up_to_date", map[string]string{"version": Version, "branch": branch}))
		return nil
	}
	if command == "check" {
		fmt.Println(serverCLIFormat("update_available", map[string]string{"tag": release.TagName, "version": Version, "branch": branch}))
		return nil
	}
	executable, err := currentServerExecutable()
	if err != nil {
		return err
	}
	if !isStartedElevated() && !isUserOwnedExecutable(executable) {
		return errors.New(serverCLIText("update_root_required"))
	}
	if _, err := installServerRelease(ctx, release); err != nil {
		return err
	}
	setUpdateAttemptEnvironment(release.TagName)
	return restartUpdatedServer()
}

func normalizeUpdateBranch(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "stable":
		return "stable"
	case "beta":
		return "beta"
	case "devel", "daily", "rolling", "dev", "development":
		return "devel"
	default:
		return ""
	}
}

func currentUpdateBranch() (string, string, error) {
	configDir := os.Getenv("CONFIG_DIR")
	if configDir == "" {
		configDir = paths.GetConfigDir(paths.ProjectName)
	}
	configDir, err := paths.SafeDirPath(configDir)
	if err != nil {
		return "", "", fmt.Errorf("invalid config directory: %w", err)
	}
	branch, source, err := readLayeredConfigValue(configDir, "server.update.branch")
	if err != nil {
		return "", "", fmt.Errorf("read update configuration: %w", err)
	}
	if branch == "" {
		branch = "stable"
	}
	branch = normalizeUpdateBranch(branch)
	if branch == "" {
		return "", "", fmt.Errorf("invalid server.update.branch in %s", source)
	}
	return branch, configDir, nil
}

func saveUpdateBranch(configDir, branch string) error {
	path, directory, document, err := editLayeredConfigFile(configDir, "server.update.branch")
	if err != nil {
		return err
	}
	if len(document.Content) == 0 {
		document.Kind = yaml.DocumentNode
		document.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return errors.New("maintenance config root must be a mapping")
	}
	server, err := ensureYAMLMapping(root, "server")
	if err != nil {
		return err
	}
	update, err := ensureYAMLMapping(server, "update")
	if err != nil {
		return err
	}
	branchNode, err := ensureYAMLScalar(update, "branch")
	if err != nil {
		return err
	}
	branchNode.Tag, branchNode.Value = "!!str", branch
	if branchNode.HeadComment == "" {
		branchNode.HeadComment = "Release channel: stable, beta, or devel"
	}
	content, err := yaml.Marshal(&document)
	if err != nil {
		return fmt.Errorf("encode maintenance config: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".maintenance-*.yml")
	if err != nil {
		return fmt.Errorf("create maintenance config: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(content); err != nil {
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
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("save maintenance config: %w", err)
	}
	return nil
}

func readLayeredConfigValue(configDir, key string) (string, string, error) {
	paths, err := layeredConfigFiles(configDir)
	if err != nil {
		return "", "", err
	}
	value, source := "", ""
	for _, path := range paths {
		content, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", "", err
		}
		var document yaml.Node
		if err := yaml.Unmarshal(content, &document); err != nil {
			return "", "", err
		}
		if len(document.Content) == 0 {
			continue
		}
		serverNode := yamlMappingValue(document.Content[0], "server")
		if serverNode != nil && serverNode.Kind != yaml.MappingNode {
			return "", "", errors.New("server configuration must be a mapping")
		}
		if node := yamlNodeAtPath(document.Content[0], key); node != nil {
			if node.Kind == yaml.ScalarNode && node.Tag != "!!null" && node.Value != "" {
				value, source = node.Value, path
			}
		}
	}
	return value, source, nil
}

func editLayeredConfigFile(configDir, key string) (string, string, yaml.Node, error) {
	_, source, err := readLayeredConfigValue(configDir, key)
	if err != nil {
		return "", "", yaml.Node{}, fmt.Errorf("read configuration: %w", err)
	}
	if source == "" {
		source = filepath.Join(configDir, "server.yml")
	}
	content, err := os.ReadFile(source)
	directory := filepath.Dir(source)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", "", yaml.Node{}, err
	}
	var document yaml.Node
	if len(content) > 0 {
		if err := yaml.Unmarshal(content, &document); err != nil {
			return "", "", yaml.Node{}, err
		}
	}
	if len(document.Content) == 0 {
		document.Kind = yaml.DocumentNode
		document.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	if document.Content[0].Kind != yaml.MappingNode {
		return "", "", yaml.Node{}, errors.New("configuration root must be a mapping")
	}
	return source, directory, document, nil
}

func layeredConfigFiles(configDir string) ([]string, error) {
	files := []string{filepath.Join(configDir, "server.yml")}
	dropInDir := filepath.Join(configDir, "server.d")
	if info, statErr := os.Lstat(dropInDir); statErr == nil && (info.Mode()&os.ModeSymlink != 0 || !info.IsDir()) {
		return nil, fmt.Errorf("server.d must be a real directory")
	}
	entries, err := os.ReadDir(dropInDir)
	if errors.Is(err, os.ErrNotExist) {
		legacy := filepath.Join(configDir, "yaml.d")
		entries, err = os.ReadDir(legacy)
		if err == nil {
			dropInDir = legacy
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		info, infoErr := entry.Info()
		if infoErr != nil || !info.Mode().IsRegular() || (filepath.Ext(entry.Name()) != ".yml" && filepath.Ext(entry.Name()) != ".yaml") || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		files = append(files, filepath.Join(dropInDir, entry.Name()))
	}
	sort.Strings(files[1:])
	return files, nil
}

func yamlNodeAtPath(root *yaml.Node, path string) *yaml.Node {
	current := root
	for _, key := range strings.Split(path, ".") {
		current = yamlMappingValue(current, key)
		if current == nil {
			return nil
		}
	}
	return current
}

func ensureYAMLMapping(parent *yaml.Node, key string) (*yaml.Node, error) {
	if child := yamlMappingValue(parent, key); child != nil {
		if child.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("maintenance config %s value must be a mapping", key)
		}
		return child, nil
	}
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	valueNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	parent.Content = append(parent.Content, keyNode, valueNode)
	return valueNode, nil
}

func ensureYAMLScalar(parent *yaml.Node, key string) (*yaml.Node, error) {
	if child := yamlMappingValue(parent, key); child != nil {
		if child.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("maintenance config %s value must be a scalar", key)
		}
		return child, nil
	}
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	valueNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: ""}
	parent.Content = append(parent.Content, keyNode, valueNode)
	return valueNode, nil
}

func yamlMappingValue(parent *yaml.Node, key string) *yaml.Node {
	for index := 0; index+1 < len(parent.Content); index += 2 {
		if parent.Content[index].Value == key {
			return parent.Content[index+1]
		}
	}
	return nil
}

func findUpdate(ctx context.Context, branch string) (*githubRelease, error) {
	return findUpdateWithClient(ctx, branch, &http.Client{Timeout: 30 * time.Second})
}

func findUpdateWithClient(ctx context.Context, branch string, client *http.Client) (*githubRelease, error) {
	endpoint := releaseAPI
	if branch == "stable" {
		endpoint += "/latest"
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", paths.ProjectName+"/"+Version)
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("check GitHub releases: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub releases returned %s", response.Status)
	}
	if branch == "stable" {
		var release githubRelease
		if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&release); err != nil {
			return nil, fmt.Errorf("decode GitHub release: %w", err)
		}
		if release.TagName == "" || release.TagName == Version || !isNewerRelease(release, branch) {
			return nil, nil
		}
		return &release, nil
	}
	var releases []githubRelease
	if err := json.NewDecoder(io.LimitReader(response.Body, 16<<20)).Decode(&releases); err != nil {
		return nil, fmt.Errorf("decode GitHub releases: %w", err)
	}
	for index := range releases {
		if matchesUpdateBranch(releases[index], branch) && isNewerRelease(releases[index], branch) {
			return &releases[index], nil
		}
	}
	return nil, nil
}

func matchesUpdateBranch(release githubRelease, branch string) bool {
	if !release.Prerelease {
		return true
	}
	beta := strings.HasSuffix(release.TagName, "-beta")
	devel := release.TagName == "devel"
	if branch == "beta" {
		return beta
	}
	return branch == "devel" && (beta || devel)
}

func isNewerRelease(release githubRelease, branch string) bool {
	if branch == "devel" && release.TagName == "devel" {
		buildEpoch, err := strconv.ParseInt(BuildEpoch, 10, 64)
		return err == nil && release.PublishedAt.Unix() > buildEpoch
	}
	current, currentOK := comparableReleaseVersion(Version)
	target, targetOK := comparableReleaseVersion(release.TagName)
	if currentOK && targetOK {
		return target > current
	}
	return release.TagName != Version && release.PublishedAt.After(buildTime())
}

func comparableReleaseVersion(value string) (uint64, bool) {
	value = strings.TrimPrefix(strings.TrimSpace(value), "v")
	value, _, _ = strings.Cut(value, "+")
	core, preRelease, hasPreRelease := strings.Cut(value, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return 0, false
	}
	var result uint64
	for _, part := range parts {
		number, err := strconv.ParseUint(part, 10, 20)
		if err != nil {
			return 0, false
		}
		result = result*1_000_000 + number
	}
	result *= 2
	if !hasPreRelease || preRelease == "" {
		result++
	}
	return result, true
}

func buildTime() time.Time {
	epoch, err := strconv.ParseInt(BuildEpoch, 10, 64)
	if err != nil || epoch <= 0 {
		return time.Time{}
	}
	return time.Unix(epoch, 0).UTC()
}

func installServerRelease(ctx context.Context, release *githubRelease) (*pendingServerUpdate, error) {
	if release == nil || strings.TrimSpace(release.TagName) == "" {
		return nil, errors.New("release version is missing")
	}
	dataDir, err := updateDataDirectory()
	if err != nil {
		return nil, err
	}
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		return nil, fmt.Errorf("create update directory: %w", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(updateDir, 0700); err != nil {
			return nil, fmt.Errorf("secure update directory: %w", err)
		}
	}
	assetName := paths.ProjectName + "-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		assetName += ".exe"
	}
	assetURL, checksumURL := "", ""
	for _, asset := range release.Assets {
		switch asset.Name {
		case assetName:
			assetURL = asset.BrowserDownloadURL
		case "sha256.txt":
			checksumURL = asset.BrowserDownloadURL
		}
	}
	if assetURL == "" || checksumURL == "" {
		return nil, fmt.Errorf("release %s does not publish this platform binary and sha256.txt", release.TagName)
	}
	if !strings.HasPrefix(assetURL, "https://github.com/") || !strings.HasPrefix(checksumURL, "https://github.com/") {
		return nil, errors.New("release asset URLs must use GitHub HTTPS")
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	checksumBody, err := downloadReleaseData(ctx, client, checksumURL, 1<<20)
	if err != nil {
		return nil, fmt.Errorf("download release checksums: %w", err)
	}
	expected := ""
	for _, line := range strings.Split(string(checksumBody), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == assetName {
			expected = strings.ToLower(fields[0])
			break
		}
	}
	if len(expected) != 64 {
		return nil, fmt.Errorf("release checksum file has no valid entry for %s", assetName)
	}
	if _, err := hex.DecodeString(expected); err != nil {
		return nil, fmt.Errorf("release checksum for %s is invalid", assetName)
	}
	temporaryDirectory, err := os.MkdirTemp(filepath.Join(os.TempDir(), paths.OrgName), paths.ProjectName+"-")
	if errors.Is(err, os.ErrNotExist) {
		if mkdirErr := os.MkdirAll(filepath.Join(os.TempDir(), paths.OrgName), 0700); mkdirErr != nil {
			return nil, fmt.Errorf("create private update directory: %w", mkdirErr)
		}
		temporaryDirectory, err = os.MkdirTemp(filepath.Join(os.TempDir(), paths.OrgName), paths.ProjectName+"-")
	}
	if err != nil {
		return nil, fmt.Errorf("create update workspace: %w", err)
	}
	defer os.RemoveAll(temporaryDirectory)
	if err := os.Chmod(temporaryDirectory, 0700); err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", paths.ProjectName+"/"+Version)
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("download release binary: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download release binary returned %s", response.Status)
	}
	stagedPath := filepath.Join(temporaryDirectory, assetName)
	stagedFile, err := os.OpenFile(stagedPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, fmt.Errorf("create staged update: %w", err)
	}
	hash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(stagedFile, hash), io.LimitReader(response.Body, 512<<20))
	syncErr := stagedFile.Sync()
	closeErr := stagedFile.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		return nil, fmt.Errorf("save staged update: %w", errors.Join(copyErr, syncErr, closeErr))
	}
	if written == 0 || hex.EncodeToString(hash.Sum(nil)) != expected {
		return nil, errors.New("release binary checksum did not match sha256.txt")
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(stagedPath, 0755); err != nil {
			return nil, fmt.Errorf("set staged binary permissions: %w", err)
		}
	}
	executable, err := currentServerExecutable()
	if err != nil {
		return nil, err
	}
	serviceStopped, err := stopServerServiceForUpdate()
	if err != nil {
		return nil, err
	}
	pending, err := preparePendingServerUpdate(executable, release.TagName, dataDir)
	if err != nil {
		if serviceStopped {
			_ = startServerServiceAfterUpdate()
		}
		return nil, err
	}
	if err := replaceServerBinary(executable, stagedPath); err != nil {
		cleanupErr := cancelPendingServerUpdate(pending)
		if serviceStopped {
			cleanupErr = errors.Join(cleanupErr, startServerServiceAfterUpdate())
		}
		return nil, errors.Join(fmt.Errorf("replace server executable: %w", err), cleanupErr)
	}
	return pending, nil
}

func downloadReleaseData(ctx context.Context, client *http.Client, source string, limit int64) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", paths.ProjectName+"/"+Version)
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("release asset returned %s", response.Status)
	}
	return io.ReadAll(io.LimitReader(response.Body, limit))
}

func restartUpdatedServer() error { return restartServerProcess() }

func currentServerExecutable() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve current executable: %w", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(executable); resolveErr == nil {
		executable = resolved
	} else {
		return "", fmt.Errorf("resolve current executable path: %w", resolveErr)
	}
	return filepath.Abs(executable)
}
