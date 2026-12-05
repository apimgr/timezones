package logging

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

type Request struct {
	RemoteIP, Method, Path, Query, UserAgent, Referer, RequestID, Host, Protocol, TLSVersion, Country, ASN string
	Status, Bytes                                                                                          int
	Started                                                                                                time.Time
}

type Event struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Message string    `json:"msg"`
	Error   string    `json:"error,omitempty"`
}

type RotationPolicy struct {
	Rotate   string
	Keep     string
	Compress bool
}

type fileLog struct {
	file     *os.File
	rotate   string
	keep     string
	compress bool
	format   string
	custom   string
	last     time.Time
}

type Manager struct {
	mu               sync.Mutex
	dir              string
	logs             map[string]*fileLog
	policies         map[string]RotationPolicy
	rotationHandlers map[string]func(time.Time) error
	level            string
	debug            bool
}

var controlCharacters = regexp.MustCompile(`[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]`)
var sizePattern = regexp.MustCompile(`^(\d+)(MB|GB)$`)

// ConsoleMu coordinates decorated console output with ordinary log lines.
var ConsoleMu sync.Mutex

func Open(dir string, values map[string]any, debug bool) (*Manager, error) {
	m := &Manager{dir: dir, debug: debug}
	if err := m.Configure(values, debug); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *Manager) Configure(values map[string]any, debug bool) error {
	if m == nil {
		return errors.New("logging manager is unavailable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.debug = debug
	level := strings.ToLower(value(values, "server", "logs", "level"))
	if level == "" {
		if debug {
			level = "debug"
		} else {
			level = "info"
		}
	}
	if level != "debug" && level != "info" && level != "warn" && level != "error" {
		return fmt.Errorf("invalid log level %q", level)
	}
	m.level = level
	defaultRotate := value(values, "server", "logs", "defaults", "rotate")
	if defaultRotate == "" {
		defaultRotate = "weekly,50MB"
	}
	defaultKeep := value(values, "server", "logs", "defaults", "keep")
	if defaultKeep == "" {
		defaultKeep = "none"
	}
	defaults := map[string]string{"access": "apache", "server": "text", "error": "text", "audit": "json", "security": "fail2ban", "debug": "text"}
	m.policies = make(map[string]RotationPolicy, len(defaults))
	for kind, format := range defaults {
		if m.logs == nil {
			m.logs = make(map[string]*fileLog)
		}
		old := m.logs[kind]
		if old != nil {
			_ = old.file.Close()
		}
		delete(m.logs, kind)
		if kind == "access" || kind == "security" {
			configured := value(values, "server", "logs", kind, "format")
			if configured != "" {
				format = strings.ToLower(configured)
			}
		}
		if kind == "server" || kind == "error" || kind == "audit" || kind == "debug" {
			configured := value(values, "server", "logs", kind, "format")
			if configured != "" {
				format = strings.ToLower(configured)
			}
		}
		rotate, keep := defaultRotate, defaultKeep
		if kind == "access" {
			rotate = "monthly"
		}
		if kind == "audit" {
			rotate = "daily"
		}
		if configured := value(values, "server", "logs", kind, "rotate"); configured != "" {
			rotate = configured
		}
		if configured := value(values, "server", "logs", kind, "keep"); configured != "" {
			keep = configured
		}
		if err := validateRotation(rotate); err != nil {
			return fmt.Errorf("server.logs.%s.rotate: %w", kind, err)
		}
		if err := validateRetention(keep); err != nil {
			return fmt.Errorf("server.logs.%s.keep: %w", kind, err)
		}
		if err := validateFormat(kind, format); err != nil {
			return fmt.Errorf("server.logs.%s.format: %w", kind, err)
		}
		m.policies[kind] = RotationPolicy{Rotate: rotate, Keep: keep, Compress: boolValue(values, "server", "logs", kind, "compress")}
		customFormat := value(values, "server", "logs", "defaults", "custom")
		if kind == "access" && format == "custom" && customFormat == "" {
			return errors.New("server.logs.defaults.custom is required when access.format is custom")
		}
		if kind == "debug" && !boolValue(values, "server", "logs", "debug", "enabled") {
			continue
		}
		if kind == "audit" {
			continue
		}
		path := filepath.Join(m.dir, kind+".log")
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return fmt.Errorf("open %s log: %w", kind, err)
		}
		if err := file.Chmod(0600); err != nil {
			_ = file.Close()
			return fmt.Errorf("secure %s log: %w", kind, err)
		}
		info, statErr := file.Stat()
		if statErr != nil {
			_ = file.Close()
			return fmt.Errorf("inspect %s log: %w", kind, statErr)
		}
		last, stateErr := readRotationState(m.dir, kind)
		if stateErr != nil {
			_ = file.Close()
			return stateErr
		}
		if last.IsZero() {
			last = info.ModTime().UTC()
		}
		m.logs[kind] = &fileLog{file: file, rotate: rotate, keep: keep, compress: boolValue(values, "server", "logs", kind, "compress"), format: format, custom: customFormat, last: last}
	}
	return nil
}

func (m *Manager) RotationPolicy(kind string) (RotationPolicy, bool) {
	if m == nil {
		return RotationPolicy{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	policy, ok := m.policies[kind]
	return policy, ok
}

func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var errs []error
	for _, item := range m.logs {
		if item != nil && item.file != nil {
			errs = append(errs, item.file.Close())
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) Write(payload []byte) (int, error) {
	text := strings.TrimSuffix(string(payload), "\n")
	level, message := "INFO", text
	for _, candidate := range []string{"DEBUG", "INFO", "WARN", "ERROR"} {
		prefixes := []string{candidate + ": ", candidate + " ", "[" + candidate + "] "}
		for _, prefix := range prefixes {
			if strings.HasPrefix(message, prefix) {
				level = candidate
				message = strings.TrimPrefix(message, prefix)
				break
			}
		}
	}
	if err := m.Log(level, message); err != nil {
		return 0, err
	}
	return len(payload), nil
}

func (m *Manager) Log(level, message string) error {
	if m == nil {
		return errors.New("logging manager is unavailable")
	}
	level = strings.ToUpper(level)
	if levelRank(level) < levelRank(strings.ToUpper(m.level)) {
		return nil
	}
	message = clean(message)
	now := time.Now().UTC()
	line := formatEvent(m.logs["server"].format, Event{Time: now, Level: level, Message: message})
	if err := m.append("server", line); err != nil {
		return err
	}
	if level == "ERROR" || level == "WARN" {
		if err := m.append("error", formatEvent(m.logs["error"].format, Event{Time: now, Level: level, Message: message})); err != nil {
			return err
		}
	}
	if level == "DEBUG" {
		if debugLog := m.logs["debug"]; debugLog != nil {
			if err := m.append("debug", formatEvent(debugLog.format, Event{Time: now, Level: level, Message: message})); err != nil {
				return err
			}
		}
	}
	ConsoleMu.Lock()
	defer ConsoleMu.Unlock()
	_, err := fmt.Fprintf(os.Stderr, "%s\n", message)
	return err
}

func (m *Manager) Debug(message string) error { return m.Log("DEBUG", message) }

func (m *Manager) Request(r Request) error {
	if m == nil {
		return nil
	}
	if r.Started.IsZero() {
		r.Started = time.Now()
	}
	r.Query = redactQuery(r.Query)
	if r.Status >= 200 && r.Status < 300 && isHealthRequest(r.Method, r.Path) {
		return nil
	}
	line := formatAccess(m.logs["access"], r)
	if err := m.append("access", line); err != nil {
		return err
	}
	if r.Status >= 400 && isHealthRequest(r.Method, r.Path) {
		return m.Log("ERROR", fmt.Sprintf("%s %s returned HTTP %d", r.Method, r.Path, r.Status))
	}
	if !isHealthRequest(r.Method, r.Path) {
		ConsoleMu.Lock()
		if _, err := fmt.Fprintln(os.Stderr, clean(line)); err != nil {
			ConsoleMu.Unlock()
			return err
		}
		ConsoleMu.Unlock()
	}
	if r.Status >= 400 {
		return m.Log("ERROR", fmt.Sprintf("%s %s returned HTTP %d", r.Method, r.Path, r.Status))
	}
	return nil
}

func (m *Manager) append(kind, line string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	item := m.logs[kind]
	if item == nil || item.file == nil {
		return nil
	}
	if limit, hasSize := rotationSize(item.rotate); hasSize {
		info, err := item.file.Stat()
		if err != nil {
			return err
		}
		if info.Size() >= limit {
			if err := m.rotateLocked(kind, item, time.Now().UTC()); err != nil {
				return err
			}
		}
	}
	if _, err := io.WriteString(item.file, clean(line)+"\n"); err != nil {
		return err
	}
	if limit, hasSize := rotationSize(item.rotate); hasSize {
		info, err := item.file.Stat()
		if err != nil {
			return err
		}
		if info.Size() >= limit {
			return m.rotateLocked(kind, item, time.Now().UTC())
		}
	}
	return nil
}

func (m *Manager) RotateAll(now time.Time) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	var errs []error
	for kind, item := range m.logs {
		if kind == "security" || kind == "audit" {
			continue
		}
		if item != nil && item.file != nil {
			if err := m.rotateLocked(kind, item, now); err != nil {
				errs = append(errs, fmt.Errorf("rotate %s log: %w", kind, err))
			}
		}
	}
	handlers := make(map[string]func(time.Time) error, len(m.rotationHandlers))
	for kind, handler := range m.rotationHandlers {
		handlers[kind] = handler
	}
	m.mu.Unlock()
	for _, kind := range []string{"audit", "security"} {
		if handler := handlers[kind]; handler != nil {
			if err := handler(now); err != nil {
				errs = append(errs, fmt.Errorf("rotate %s log: %w", kind, err))
			}
		}
	}
	return errors.Join(errs...)
}

// SetRotationHandler delegates logs with independent append locks or integrity
// metadata to the subsystem that owns their safe rotation protocol.
func (m *Manager) SetRotationHandler(kind string, handler func(time.Time) error) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rotationHandlers == nil {
		m.rotationHandlers = make(map[string]func(time.Time) error)
	}
	if handler == nil {
		delete(m.rotationHandlers, kind)
		return
	}
	m.rotationHandlers[kind] = handler
}

func (m *Manager) rotateLocked(kind string, item *fileLog, now time.Time) error {
	info, err := item.file.Stat()
	if err != nil {
		return err
	}
	rotateSize, hasSize := rotationSize(item.rotate)
	due := hasSize && info.Size() >= rotateSize
	for _, policy := range strings.Split(item.rotate, ",") {
		policy = strings.TrimSpace(policy)
		if policy == "daily" || policy == "weekly" || policy == "monthly" || policy == "yearly" {
			due = due || crossedBoundary(item.last, now, policy)
		}
	}
	if !due || info.Size() == 0 {
		return nil
	}
	if err := item.file.Sync(); err != nil {
		return err
	}
	if err := item.file.Close(); err != nil {
		return err
	}
	path := filepath.Join(m.dir, kind+".log")
	archive := filepath.Join(m.dir, fmt.Sprintf("%s-%s.log", kind, now.UTC().Format("20060102T150405.000000000Z")))
	if err := os.Rename(path, archive); err != nil {
		item.file, _ = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		_ = os.Rename(archive, path)
		item.file, _ = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		return err
	}
	if err = file.Chmod(0600); err != nil {
		_ = file.Close()
		item.file, _ = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		return err
	}
	item.file = file
	item.last = now
	if err := writeRotationState(m.dir, kind, now); err != nil {
		return err
	}
	if item.compress && item.keep != "none" {
		if err := compressFile(archive); err != nil {
			return err
		}
	}
	return prune(m.dir, kind, item.keep, now)
}

func (m *Manager) LogEvent(kind, level, message string) error {
	if kind == "security" {
		return m.SecurityEvent(message)
	}
	if kind == "audit" {
		return errors.New("audit events require the chain-aware audit writer")
	}
	return fmt.Errorf("unsupported event log %q", kind)
}

func (m *Manager) SecurityEvent(message string) error {
	if m == nil {
		return errors.New("logging manager is unavailable")
	}
	item := m.logs["security"]
	if item == nil {
		return nil
	}
	message = clean(message)
	stamp := time.Now().UTC().Format(time.RFC3339)
	switch item.format {
	case "json":
		b, _ := json.Marshal(map[string]string{"time": stamp, "level": "security", "msg": message})
		return m.append("security", string(b))
	case "syslog":
		return m.append("security", fmt.Sprintf("<134>1 %s timezones - - - %s", stamp, message))
	case "cef":
		return m.append("security", fmt.Sprintf("CEF:0|timezones|timezones|1|security|Security event|5|msg=%s", message))
	case "text":
		return m.append("security", stamp+" [SECURITY] "+message)
	default:
		return m.append("security", stamp+" [security] "+message)
	}
}

func (m *Manager) WriteSecurityReportStatus(trackingID, oldStatus, newStatus string) error {
	if m == nil {
		return errors.New("logging manager is unavailable")
	}
	item := m.logs["security"]
	if item == nil {
		return nil
	}
	stamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	var line string
	switch item.format {
	case "fail2ban":
		line = fmt.Sprintf("%s [security] security.report_updated tracking_id=%s old_status=%s new_status=%s", stamp, trackingID, oldStatus, newStatus)
	case "syslog":
		line = fmt.Sprintf("<134>1 %s - timezones - SECURITY [security event=\"security.report_updated\" tracking_id=\"%s\" old_status=\"%s\" new_status=\"%s\"]", stamp, trackingID, oldStatus, newStatus)
	case "cef":
		line = fmt.Sprintf("CEF:0|apimgr|timezones|1|security.report_updated|Security report status updated|5|tracking_id=%s old_status=%s new_status=%s", trackingID, oldStatus, newStatus)
	case "json":
		payload, err := json.Marshal(struct {
			Time       string `json:"time"`
			Level      string `json:"level"`
			Event      string `json:"event"`
			TrackingID string `json:"tracking_id"`
			OldStatus  string `json:"old_status"`
			NewStatus  string `json:"new_status"`
		}{stamp, "INFO", "security.report_updated", trackingID, oldStatus, newStatus})
		if err != nil {
			return err
		}
		line = string(payload)
	case "text":
		line = fmt.Sprintf("%s [SECURITY] security.report_updated tracking_id=%s old_status=%s new_status=%s", stamp, trackingID, oldStatus, newStatus)
	default:
		return fmt.Errorf("unsupported security log format %q", item.format)
	}
	return m.append("security", line)
}

// RotateKind applies the configured rotation policy to one manager-owned log.
func (m *Manager) RotateKind(kind string, now time.Time) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	item := m.logs[kind]
	if item == nil || item.file == nil {
		return nil
	}
	return m.rotateLocked(kind, item, now.UTC())
}

func (m *Manager) ConsoleWriter() io.Writer { return m }

func formatEvent(format string, event Event) string {
	if format == "json" {
		if event.Level == "ERROR" && event.Error == "" {
			event.Error = event.Message
		}
		data, _ := json.Marshal(event)
		return string(data)
	}
	return event.Time.Local().Format(time.RFC3339) + " [" + event.Level + "] " + event.Message
}

func formatAccess(item *fileLog, r Request) string {
	if item == nil {
		return ""
	}
	stamp := r.Started.Local()
	path := r.Path
	if r.Query != "" {
		path += "?" + r.Query
	}
	switch item.format {
	case "json":
		b, _ := json.Marshal(map[string]any{"ip": r.RemoteIP, "time": r.Started.UTC().Format(time.RFC3339), "method": r.Method, "path": path, "status": r.Status, "size": r.Bytes, "ua": r.UserAgent})
		return string(b)
	case "nginx":
		return fmt.Sprintf("%s - - [%s] %q %d %d", r.RemoteIP, stamp.Format("02/Jan/2006:15:04:05 -0700"), r.Method+" "+path+" "+r.Protocol, r.Status, r.Bytes)
	case "custom":
		values := map[string]string{"time": stamp.Format("15:04:05"), "date": stamp.Format("2006-01-02"), "datetime": stamp.Format(time.RFC3339), "remote_ip": r.RemoteIP, "method": r.Method, "path": r.Path, "query": r.Query, "status": strconv.Itoa(r.Status), "bytes": strconv.Itoa(r.Bytes), "latency": time.Since(r.Started).String(), "latency_ms": strconv.FormatInt(time.Since(r.Started).Milliseconds(), 10), "user_agent": r.UserAgent, "referer": r.Referer, "request_id": r.RequestID, "fqdn": r.Host, "protocol": r.Protocol, "tls_version": r.TLSVersion, "country": r.Country, "asn": r.ASN}
		line := item.custom
		for key, value := range values {
			line = strings.ReplaceAll(line, "{"+key+"}", clean(value))
		}
		return line
	default:
		return fmt.Sprintf("%s - - [%s] %q %d %d %q %q", r.RemoteIP, stamp.Format("02/Jan/2006:15:04:05 -0700"), r.Method+" "+path+" "+r.Protocol, r.Status, r.Bytes, r.Referer, r.UserAgent)
	}
}

func isHealthRequest(method, path string) bool {
	if method != http.MethodGet {
		return false
	}
	return path == "/server/healthz" || path == "/healthz" || path == "/api/healthz" || strings.HasSuffix(path, "/server/healthz")
}

func clean(value string) string {
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	value = controlCharacters.ReplaceAllString(value, "")
	var output strings.Builder
	for _, character := range value {
		if character <= 0x7f {
			output.WriteRune(character)
			continue
		}
		if character <= 0xffff {
			output.WriteString(fmt.Sprintf("\\u%04x", character))
			continue
		}
		first, second := utf16.EncodeRune(character)
		output.WriteString(fmt.Sprintf("\\u%04x\\u%04x", first, second))
	}
	return output.String()
}

func redactQuery(query string) string {
	if query == "" {
		return ""
	}
	parts := strings.Split(query, "&")
	for i, part := range parts {
		key, _, hasValue := strings.Cut(part, "=")
		decoded, err := url.QueryUnescape(key)
		if err != nil {
			decoded = key
		}
		lower := strings.ToLower(decoded)
		if hasValue && sensitiveQueryKey(lower) {
			parts[i] = key + "=[REDACTED]"
		}
	}
	return strings.Join(parts, "&")
}

func sensitiveQueryKey(key string) bool {
	for _, part := range []string{"token", "password", "passwd", "secret", "credential", "key", "apikey", "auth", "signature"} {
		if key == part || strings.HasSuffix(key, "_"+part) || strings.HasSuffix(key, "."+part) {
			return true
		}
	}
	return false
}
func levelRank(v string) int {
	switch strings.ToLower(v) {
	case "debug":
		return 0
	case "info":
		return 1
	case "warn":
		return 2
	case "error":
		return 3
	}
	return 1
}
func crossedBoundary(last, now time.Time, period string) bool {
	if last.IsZero() || !now.After(last) {
		return false
	}
	boundary := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	switch period {
	case "daily":
	case "weekly":
		days := (int(boundary.Weekday()) + 6) % 7
		boundary = boundary.AddDate(0, 0, -days)
	case "monthly":
		boundary = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	case "yearly":
		boundary = time.Date(now.Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
	}
	return last.Before(boundary) && !now.Before(boundary)
}

func validateFormat(kind, format string) error {
	allowed := map[string]string{"access": "apache nginx json custom", "server": "text json", "error": "text json", "audit": "json", "security": "fail2ban syslog cef json text", "debug": "text json"}
	if !strings.Contains(" "+allowed[kind]+" ", " "+format+" ") {
		return fmt.Errorf("unsupported format %q", format)
	}
	return nil
}
func validateRotation(value string) error {
	parts := strings.Split(value, ",")
	if len(parts) > 2 {
		return fmt.Errorf("invalid policy %q", value)
	}
	timePolicy, sizePolicy := false, false
	for _, part := range parts {
		part = strings.TrimSpace(part)
		switch part {
		case "never":
			if len(parts) != 1 {
				return fmt.Errorf("invalid policy %q", value)
			}
			timePolicy = true
		case "daily", "weekly", "monthly", "yearly":
			if timePolicy {
				return fmt.Errorf("invalid policy %q", value)
			}
			timePolicy = true
		default:
			if sizePattern.MatchString(part) {
				if sizePolicy {
					return fmt.Errorf("invalid policy %q", value)
				}
				sizePolicy = true
			} else {
				return fmt.Errorf("invalid policy %q", part)
			}
		}
	}
	return nil
}
func validateRetention(value string) error {
	if value == "none" || value == "forever" {
		return nil
	}
	if count, err := strconv.Atoi(value); err == nil && count >= 0 {
		return nil
	}
	if len(value) > 1 {
		if count, err := strconv.Atoi(value[:len(value)-1]); err == nil && count >= 0 && strings.Contains(" d w m ", " "+value[len(value)-1:]+" ") {
			return nil
		}
	}
	return fmt.Errorf("invalid policy %q", value)
}
func rotationSize(value string) (int64, bool) {
	for _, part := range strings.Split(value, ",") {
		if match := sizePattern.FindStringSubmatch(strings.TrimSpace(part)); len(match) == 3 {
			n, _ := strconv.ParseInt(match[1], 10, 64)
			multiplier := int64(1024 * 1024)
			if match[2] == "GB" {
				multiplier *= 1024
			}
			return n * multiplier, true
		}
	}
	return 0, false
}
func compressFile(path string) error {
	input, err := os.Open(path)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(path+".gz", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	writer := gzip.NewWriter(output)
	_, copyErr := io.Copy(writer, input)
	closeWriterErr := writer.Close()
	closeFileErr := output.Close()
	if err = errors.Join(copyErr, closeWriterErr, closeFileErr); err != nil {
		_ = os.Remove(path + ".gz")
		return err
	}
	return os.Remove(path)
}
func prune(dir, kind, keep string, now time.Time) error {
	if keep == "forever" {
		return nil
	}
	files, err := filepath.Glob(filepath.Join(dir, kind+"-*.log*"))
	if err != nil {
		return err
	}
	if keep == "none" {
		var errs []error
		for _, path := range files {
			errs = append(errs, os.Remove(path))
		}
		return errors.Join(errs...)
	}
	count, err := strconv.Atoi(keep)
	if err == nil {
		for len(files) > count {
			if removeErr := os.Remove(files[0]); removeErr != nil {
				return removeErr
			}
			files = files[1:]
		}
		return nil
	}
	unit := keep[len(keep)-1]
	n, _ := strconv.Atoi(keep[:len(keep)-1])
	cutoff := now
	switch unit {
	case 'd':
		cutoff = now.AddDate(0, 0, -n)
	case 'w':
		cutoff = now.AddDate(0, 0, -7*n)
	case 'm':
		cutoff = now.AddDate(0, -n, 0)
	}
	var errs []error
	for _, path := range files {
		info, statErr := os.Stat(path)
		if statErr != nil {
			errs = append(errs, statErr)
			continue
		}
		if info.ModTime().Before(cutoff) {
			errs = append(errs, os.Remove(path))
		}
	}
	return errors.Join(errs...)
}

func readRotationState(dir, kind string) (time.Time, error) {
	path := filepath.Join(dir, "."+kind+".log.rotated_at")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	seconds, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse %s rotation state: %w", kind, err)
	}
	return time.Unix(seconds, 0).UTC(), nil
}

func writeRotationState(dir, kind string, at time.Time) error {
	path := filepath.Join(dir, "."+kind+".log.rotated_at")
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, []byte(strconv.FormatInt(at.Unix(), 10)+"\n"), 0600); err != nil {
		return err
	}
	if err := os.Chmod(temporary, 0600); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

func value(values map[string]any, path ...string) string {
	var current any = values
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return ""
		}
		current = object[key]
	}
	text, _ := current.(string)
	return strings.TrimSpace(text)
}
func boolValue(values map[string]any, path ...string) bool {
	var current any = values
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return false
		}
		current = object[key]
	}
	value, ok := current.(bool)
	return ok && value
}

func ClientIP(address string) string {
	host, _, err := net.SplitHostPort(address)
	if err == nil {
		return host
	}
	return address
}
