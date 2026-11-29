package server

import (
	"bufio"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/apimgr/timezones/src/database"
	"github.com/apimgr/timezones/src/paths"
)

var clientReleaseVersionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
var clientBinaryHashPattern = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)
var onionAddressPattern = regexp.MustCompile(`^[a-z2-7]{56}\.onion$`)
var i2pAddressPattern = regexp.MustCompile(`^[a-z2-7]{52}\.b32\.i2p$`)

type cliRelease struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

type autodiscoverAPI struct {
	CurrentVersion string `json:"current_version"`
}

type autodiscoverData struct {
	Name          string                `json:"name"`
	Version       string                `json:"version"`
	API           autodiscoverAPI       `json:"api"`
	URLs          []string              `json:"urls"`
	Onion         string                `json:"onion,omitempty"`
	I2P           string                `json:"i2p,omitempty"`
	CLIVersions   map[string]cliRelease `json:"cli_versions"`
	CLIMinVersion string                `json:"cli_min_version,omitempty"`
}

func (s *Server) handleAutoDiscover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		respondError(w, http.StatusMethodNotAllowed, "Only GET is supported")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	addVary(w.Header(), "Host", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port")
	apiVersion := strings.Trim(strings.TrimSpace(s.config.Server.APIVersion), "/")
	if apiVersion == "" {
		apiVersion = "v1"
	}
	data := autodiscoverData{
		Name:          paths.ProjectName,
		Version:       s.version,
		API:           autodiscoverAPI{CurrentVersion: apiVersion},
		URLs:          s.autodiscoverURLs(r),
		CLIVersions:   s.availableCLIReleases(),
		CLIMinVersion: configStringAt(s.config.Values, "server", "update", "cli_min_version"),
	}
	if configBoolAt(s.config.Values, "server", "tor", "expose") && s.torStatus != nil {
		if status, ok := s.torStatus().(map[string]any); ok {
			if enabled, _ := status["enabled"].(bool); enabled {
				data.Onion, _ = status["hostname"].(string)
			}
		}
	}
	if configBoolAt(s.config.Values, "server", "i2p", "enabled") && configBoolAt(s.config.Values, "server", "i2p", "expose") && s.i2pStatus != nil {
		if status, ok := s.i2pStatus().(map[string]any); ok {
			if running, _ := status["running"].(bool); running {
				data.I2P, _ = status["hostname"].(string)
			}
		}
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: data})
}

func (s *Server) handleCLIBinaryDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		respondError(w, http.StatusMethodNotAllowed, "Only GET is supported")
		return
	}
	if configBoolAt(s.config.Values, "cli", "binary_download", "require_auth") {
		valid, err := hasValidAPICredential(r, s)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "Unable to validate credentials")
			return
		}
		if !valid {
			w.Header().Set("WWW-Authenticate", "Bearer")
			respondError(w, http.StatusUnauthorized, "A valid Bearer token is required")
			return
		}
	}
	rawName := strings.TrimPrefix(r.URL.Path, "/cli/binaries/")
	name := filepath.Base(rawName)
	if rawName != name || strings.ContainsAny(rawName, "\\\x00") {
		respondError(w, http.StatusNotFound, "CLI binary not found")
		return
	}
	platform, expectedName, ok := parseCLIArtifactName(name)
	if !ok {
		respondError(w, http.StatusNotFound, "CLI binary not found")
		return
	}
	directory := s.cliBinaryDirectory()
	version, err := readCLIReleaseVersion(directory)
	if err != nil {
		respondError(w, http.StatusNotFound, "CLI binary not found")
		return
	}
	checksums, err := readCLIReleaseChecksums(directory)
	if err != nil {
		respondError(w, http.StatusNotFound, "CLI binary not found")
		return
	}
	expectedHash, ok := checksums[expectedName]
	if !ok {
		respondError(w, http.StatusNotFound, "CLI binary not found")
		return
	}
	file, info, actualHash, err := openVerifiedCLIBinary(directory, expectedName, expectedHash)
	if err != nil {
		if err == errCLIHashMismatch {
			log.Printf("WARN: CLI binary checksum mismatch for %s", expectedName)
		}
		respondError(w, http.StatusNotFound, "CLI binary not found")
		return
	}
	defer file.Close()
	if err := recordCLIUpdateStarted(r, s, platform, version); err != nil {
		log.Printf("WARN: unable to record CLI binary download event")
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+expectedName+`"`)
	w.Header().Set("Content-Length", fmt.Sprint(info.Size()))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("ETag", `"sha256-`+actualHash+`"`)
	w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, file); err != nil {
		log.Printf("WARN: CLI binary transfer failed for %s", platform)
	}
}

func (s *Server) cliBinaryDirectory() string {
	dataDirectory := s.dataDirectory()
	configured := configStringAt(s.config.Values, "cli", "binary_download", "dir")
	if configured == "" {
		return filepath.Join(dataDirectory, "cli")
	}
	configured = strings.ReplaceAll(configured, "{data_dir}", dataDirectory)
	if !filepath.IsAbs(configured) {
		configured = filepath.Join(dataDirectory, configured)
	}
	return filepath.Clean(configured)
}

func (s *Server) dataDirectory() string {
	if strings.TrimSpace(s.dataDir) != "" {
		return filepath.Clean(s.dataDir)
	}
	return paths.GetDataDir(paths.ProjectName)
}

func (s *Server) availableCLIReleases() map[string]cliRelease {
	result := make(map[string]cliRelease)
	directory := s.cliBinaryDirectory()
	version, err := readCLIReleaseVersion(directory)
	if err != nil {
		return result
	}
	checksums, err := readCLIReleaseChecksums(directory)
	if err != nil {
		return result
	}
	for _, platform := range supportedCLIPlatforms {
		filename := cliArtifactFilename(platform)
		expectedHash, ok := checksums[filename]
		if !ok {
			continue
		}
		file, _, actualHash, err := openVerifiedCLIBinary(directory, filename, expectedHash)
		if err != nil {
			if err == errCLIHashMismatch {
				log.Printf("WARN: CLI binary checksum mismatch for %s", filename)
			}
			continue
		}
		_ = file.Close()
		result[platform] = cliRelease{Version: version, SHA256: actualHash}
	}
	return result
}

var supportedCLIPlatforms = []string{
	"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64",
	"windows-amd64", "windows-arm64", "freebsd-amd64", "freebsd-arm64",
}

func parseCLIArtifactName(name string) (string, string, bool) {
	for _, platform := range supportedCLIPlatforms {
		filename := cliArtifactFilename(platform)
		if name == filename {
			return platform, filename, true
		}
	}
	return "", "", false
}

func cliArtifactFilename(platform string) string {
	name := paths.ProjectName + "-cli-" + platform
	if strings.HasPrefix(platform, "windows-") {
		name += ".exe"
	}
	return name
}

func readCLIReleaseVersion(directory string) (string, error) {
	content, err := readRegularCLIFile(directory, "version.txt", 128)
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(string(content))
	if !clientReleaseVersionPattern.MatchString(version) {
		return "", fmt.Errorf("invalid CLI release version")
	}
	return version, nil
}

func readCLIReleaseChecksums(directory string) (map[string]string, error) {
	content, err := readRegularCLIFile(directory, "sha256.txt", 1<<20)
	if err != nil {
		return nil, err
	}
	checksums := make(map[string]string)
	scanner := bufio.NewScanner(strings.NewReader(string(content)))
	scanner.Buffer(make([]byte, 4096), 64<<10)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 || !clientBinaryHashPattern.MatchString(fields[0]) {
			continue
		}
		filename := strings.TrimPrefix(fields[len(fields)-1], "*")
		if filepath.Base(filename) != filename {
			continue
		}
		if _, exists := checksums[filename]; exists {
			return nil, fmt.Errorf("duplicate CLI checksum entry")
		}
		checksums[filename] = strings.ToLower(fields[0])
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return checksums, nil
}

var errCLIHashMismatch = fmt.Errorf("CLI binary checksum mismatch")

func openVerifiedCLIBinary(directory, filename, expectedHash string) (*os.File, os.FileInfo, string, error) {
	if filepath.Base(filename) != filename || !clientBinaryHashPattern.MatchString(expectedHash) {
		return nil, nil, "", fmt.Errorf("invalid CLI artifact metadata")
	}
	path := filepath.Join(directory, filename)
	linkInfo, err := os.Lstat(path)
	if err != nil || !linkInfo.Mode().IsRegular() {
		return nil, nil, "", fmt.Errorf("CLI binary is unavailable")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, "", err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linkInfo, info) {
		_ = file.Close()
		return nil, nil, "", fmt.Errorf("CLI binary is not a regular file")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		_ = file.Close()
		return nil, nil, "", err
	}
	actualHash := hex.EncodeToString(hash.Sum(nil))
	if actualHash != strings.ToLower(expectedHash) {
		_ = file.Close()
		return nil, nil, "", errCLIHashMismatch
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		_ = file.Close()
		return nil, nil, "", err
	}
	return file, info, actualHash, nil
}

func readRegularCLIFile(directory, filename string, maxBytes int64) ([]byte, error) {
	path := filepath.Join(directory, filename)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, fmt.Errorf("CLI release metadata is unavailable")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, fmt.Errorf("CLI release metadata is unsafe")
	}
	content, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || int64(len(content)) > maxBytes {
		return nil, fmt.Errorf("CLI release metadata exceeds its size limit")
	}
	return content, nil
}

func (s *Server) autodiscoverURLs(r *http.Request) []string {
	current, err := url.Parse(s.buildURL(r, ""))
	if err != nil || current.Scheme == "" || current.Host == "" {
		return []string{}
	}
	current.Path, current.RawPath, current.RawQuery, current.Fragment = "", "", "", ""
	origins := make([]string, 0)
	seen := make(map[string]struct{})
	if !isHiddenServiceHost(current.Hostname()) {
		origin := current.String()
		origins = append(origins, origin)
		seen[origin] = struct{}{}
	}
	domains := strings.Split(os.Getenv("DOMAIN"), ",")
	for _, raw := range domains {
		raw = strings.TrimSpace(raw)
		if raw == "" || strings.HasPrefix(raw, "*.") {
			continue
		}
		host, hostPort, ok := splitURLHost(raw)
		if !ok || isHiddenServiceHost(host) {
			continue
		}
		if hostPort == "" {
			hostPort = current.Port()
		}
		if hostPort != "" {
			host = net.JoinHostPort(host, hostPort)
		} else if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		origin := (&url.URL{Scheme: current.Scheme, Host: host}).String()
		if _, exists := seen[origin]; exists {
			continue
		}
		seen[origin] = struct{}{}
		origins = append(origins, origin)
	}
	return origins
}

func isHiddenServiceHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return strings.HasSuffix(host, ".onion") || strings.HasSuffix(host, ".i2p")
}

func (s *Server) localOnionAddress() string {
	content, err := readRegularCLIFile(filepath.Join(s.dataDirectory(), "tor", "site"), "hostname", 256)
	if err != nil {
		return ""
	}
	address := strings.TrimSpace(string(content))
	if !onionAddressPattern.MatchString(address) {
		return ""
	}
	return address
}

func (s *Server) localI2PAddress() string {
	content, err := readRegularCLIFile(filepath.Join(s.dataDirectory(), "i2p", "site"), "site-keys.dat", 1<<20)
	if err != nil {
		return ""
	}
	priv := strings.TrimSpace(string(content))
	priv = strings.NewReplacer("-", "+", "~", "/").Replace(priv)
	decoded, err := decodeI2PBase64(priv)
	if err != nil || len(decoded) < 387 {
		return ""
	}
	certificateLength := int(binary.BigEndian.Uint16(decoded[385:387]))
	destinationLength := 387 + certificateLength
	if destinationLength > len(decoded) || destinationLength < 387 {
		return ""
	}
	destinationHash := sha256.Sum256(decoded[:destinationLength])
	address := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(destinationHash[:])) + ".b32.i2p"
	if !i2pAddressPattern.MatchString(address) {
		return ""
	}
	return address
}

func decodeI2PBase64(value string) ([]byte, error) {
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err == nil {
		return decoded, nil
	}
	return base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
}

func recordCLIUpdateStarted(r *http.Request, s *Server, platform, version string) error {
	if s.db == nil {
		return nil
	}
	details, err := json.Marshal(map[string]string{"os_arch": platform, "version": version})
	if err != nil {
		return err
	}
	driver, _ := s.config.Server.Database["driver"].(string)
	actorIP := ""
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		actorIP = host
	} else if net.ParseIP(r.RemoteAddr) != nil {
		actorIP = r.RemoteAddr
	}
	return s.db.Write(r.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(r.Context(), "INSERT INTO "+database.TableName(driver, "audit_log")+"(level,category,action,actor_ip,details,success) VALUES('info','cli','cli.update_started',?,?,1)", actorIP, string(details))
		return err
	})
}
