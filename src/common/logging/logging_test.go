package logging

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRedactQuerySensitiveValues(t *testing.T) {
	query := "page=2&access_token=secret&smtp.password=p%40ss&api%5Fkey=hidden&term=zones"
	want := "page=2&access_token=[REDACTED]&smtp.password=[REDACTED]&api%5Fkey=[REDACTED]&term=zones"
	if got := redactQuery(query); got != want {
		t.Fatalf("redactQuery() = %q, want %q", got, want)
	}
}

func TestManagerConfigureFormatsAndLogLevels(t *testing.T) {
	values := testLoggingValues()
	setLoggingValue(values, "level", "", "warn")
	setLoggingValue(values, "server", "format", "json")
	setLoggingValue(values, "error", "format", "json")
	setLoggingValue(values, "security", "format", "json")
	setLoggingValue(values, "debug", "enabled", true)
	setLoggingValue(values, "debug", "format", "json")
	manager := openTestManager(t, values)

	if err := manager.Log("INFO", "filtered info"); err != nil {
		t.Fatalf("Log(INFO): %v", err)
	}
	if err := manager.Log("WARN", "visible warning"); err != nil {
		t.Fatalf("Log(WARN): %v", err)
	}
	if err := manager.Log("ERROR", "visible failure"); err != nil {
		t.Fatalf("Log(ERROR): %v", err)
	}
	if err := manager.Log("DEBUG", "filtered debug"); err != nil {
		t.Fatalf("Log(DEBUG): %v", err)
	}

	serverLines := readLines(t, filepath.Join(manager.dir, "server.log"))
	if len(serverLines) != 2 {
		t.Fatalf("server log entries = %d, want 2: %q", len(serverLines), serverLines)
	}
	var serverEvent Event
	if err := json.Unmarshal([]byte(serverLines[1]), &serverEvent); err != nil {
		t.Fatalf("decode JSON server event: %v", err)
	}
	if serverEvent.Level != "ERROR" || serverEvent.Message != "visible failure" || serverEvent.Error == "" {
		t.Errorf("JSON server event = %#v", serverEvent)
	}
	if lines := readLines(t, filepath.Join(manager.dir, "error.log")); len(lines) != 2 {
		t.Errorf("error log entries = %d, want warning and error", len(lines))
	}
	if lines := readLines(t, filepath.Join(manager.dir, "debug.log")); len(lines) != 0 {
		t.Errorf("debug log contains entries despite warn threshold: %q", lines)
	}

	debugValues := testLoggingValues()
	setLoggingValue(debugValues, "level", "", "debug")
	setLoggingValue(debugValues, "debug", "enabled", true)
	setLoggingValue(debugValues, "debug", "format", "json")
	debugManager := openTestManager(t, debugValues)
	if err := debugManager.Log("DEBUG", "diagnostic"); err != nil {
		t.Fatalf("Log(DEBUG): %v", err)
	}
	debugLines := readLines(t, filepath.Join(debugManager.dir, "debug.log"))
	if len(debugLines) != 1 {
		t.Fatalf("debug log entries = %d, want 1", len(debugLines))
	}
	var debugEvent Event
	if err := json.Unmarshal([]byte(debugLines[0]), &debugEvent); err != nil {
		t.Fatalf("decode JSON debug event: %v", err)
	}
	if debugEvent.Level != "DEBUG" || debugEvent.Message != "diagnostic" {
		t.Errorf("JSON debug event = %#v", debugEvent)
	}
}

func TestAccessFormatsAndHealthSuppression(t *testing.T) {
	for _, format := range []string{"apache", "nginx", "json", "custom"} {
		t.Run(format, func(t *testing.T) {
			values := testLoggingValues()
			setLoggingValue(values, "access", "format", format)
			if format == "custom" {
				setLoggingValue(values, "defaults", "custom", "{remote_ip} {method} {path}?{query} {status} {request_id}")
			}
			manager := openTestManager(t, values)
			for _, path := range []string{"/server/healthz", "/api/v1/server/healthz", "/api/healthz", "/healthz"} {
				if err := manager.Request(Request{Method: "GET", Path: path, Status: 200}); err != nil {
					t.Fatalf("successful health request %s: %v", path, err)
				}
			}
			if got := readLines(t, filepath.Join(manager.dir, "access.log")); len(got) != 0 {
				t.Fatalf("successful health requests were logged: %q", got)
			}

			record := Request{
				RemoteIP: "192.0.2.10", Method: "GET", Path: "/search", Query: "q=zone&access_token=secret&api%5Fkey=hidden",
				UserAgent: "test-agent", RequestID: "request-1", Protocol: "HTTP/1.1", Status: 200, Bytes: 17,
				Started: time.Date(2025, time.January, 15, 10, 30, 0, 0, time.UTC),
			}
			if err := manager.Request(record); err != nil {
				t.Fatalf("normal request: %v", err)
			}
			lines := readLines(t, filepath.Join(manager.dir, "access.log"))
			if len(lines) != 1 {
				t.Fatalf("access log entries = %d, want 1", len(lines))
			}
			if strings.Contains(lines[0], "secret") || strings.Contains(lines[0], "hidden") {
				t.Fatalf("access log leaked query credentials: %q", lines[0])
			}
			if format == "json" {
				var event map[string]any
				if err := json.Unmarshal([]byte(lines[0]), &event); err != nil {
					t.Fatalf("decode JSON access event: %v", err)
				}
				if event["status"] != float64(200) || !strings.Contains(event["path"].(string), "[REDACTED]") {
					t.Errorf("JSON access event = %#v", event)
				}
			} else {
				if !strings.Contains(lines[0], "[REDACTED]") {
					t.Errorf("formatted access entry does not show redaction: %q", lines[0])
				}
				switch format {
				case "apache":
					if !strings.Contains(lines[0], `"GET /search?q=zone&access_token=[REDACTED]&api%5Fkey=[REDACTED] HTTP/1.1"`) || !strings.Contains(lines[0], `"test-agent"`) {
						t.Errorf("Apache combined entry = %q", lines[0])
					}
				case "nginx":
					if !strings.Contains(lines[0], "GET /search?q=zone") || !strings.Contains(lines[0], " 200 17") {
						t.Errorf("Nginx common entry = %q", lines[0])
					}
				case "custom":
					if !strings.Contains(lines[0], "request-1") || !strings.Contains(lines[0], "GET /search") {
						t.Errorf("custom access entry = %q", lines[0])
					}
				}
			}

			if err := manager.Request(Request{Method: "GET", Path: "/server/healthz", Status: 503}); err != nil {
				t.Fatalf("failed health request: %v", err)
			}
			if got := readLines(t, filepath.Join(manager.dir, "access.log")); len(got) != 2 {
				t.Errorf("failed health request entries = %d, want 1 additional entry", len(got))
			}
			if got := readLines(t, filepath.Join(manager.dir, "error.log")); len(got) != 1 {
				t.Errorf("failed health request error entries = %d, want 1", len(got))
			}
		})
	}
}

func TestSecurityStatusEventSerialization(t *testing.T) {
	for _, format := range []string{"fail2ban", "syslog", "cef", "json", "text"} {
		t.Run(format, func(t *testing.T) {
			values := testLoggingValues()
			setLoggingValue(values, "security", "format", format)
			manager := openTestManager(t, values)
			if err := manager.WriteSecurityReportStatus("sec_0123456789abcdef", "received", "triaged"); err != nil {
				t.Fatalf("WriteSecurityReportStatus(): %v", err)
			}
			lines := readLines(t, filepath.Join(manager.dir, "security.log"))
			if len(lines) != 1 || !strings.Contains(lines[0], "security.report_updated") || !strings.Contains(lines[0], "sec_0123456789abcdef") {
				t.Fatalf("security status log = %q", lines)
			}
			if format == "json" {
				var event map[string]string
				if err := json.Unmarshal([]byte(lines[0]), &event); err != nil {
					t.Fatalf("decode security status JSON: %v", err)
				}
				if event["event"] != "security.report_updated" || event["old_status"] != "received" || event["new_status"] != "triaged" {
					t.Errorf("security status event = %#v", event)
				}
			}
		})
	}
}

func TestRotationSizeCompressionRetentionAndUTCPeriods(t *testing.T) {
	t.Run("size compression", func(t *testing.T) {
		values := testLoggingValues()
		setLoggingValue(values, "server", "rotate", "1MB")
		setLoggingValue(values, "server", "keep", "forever")
		setLoggingValue(values, "server", "compress", true)
		manager := openTestManager(t, values)
		if err := manager.append("server", strings.Repeat("x", 1024*1024)); err != nil {
			t.Fatalf("append over size threshold: %v", err)
		}
		archives, err := filepath.Glob(filepath.Join(manager.dir, "server-*.log.gz"))
		if err != nil {
			t.Fatal(err)
		}
		if len(archives) != 1 {
			t.Fatalf("compressed archives = %d, want 1", len(archives))
		}
		archive, err := os.Open(archives[0])
		if err != nil {
			t.Fatal(err)
		}
		reader, err := gzip.NewReader(archive)
		if err != nil {
			t.Fatalf("open gzip archive: %v", err)
		}
		if _, err := io.Copy(io.Discard, reader); err != nil {
			t.Fatalf("read gzip archive: %v", err)
		}
		_ = reader.Close()
		_ = archive.Close()
	})

	t.Run("count retention", func(t *testing.T) {
		values := testLoggingValues()
		setLoggingValue(values, "server", "rotate", "1MB")
		setLoggingValue(values, "server", "keep", "1")
		manager := openTestManager(t, values)
		for index := 0; index < 2; index++ {
			if err := manager.append("server", strings.Repeat("x", 1024*1024)); err != nil {
				t.Fatalf("append %d over size threshold: %v", index, err)
			}
		}
		archives, err := filepath.Glob(filepath.Join(manager.dir, "server-*.log"))
		if err != nil {
			t.Fatal(err)
		}
		if len(archives) != 1 {
			t.Fatalf("retained archives = %d, want 1: %q", len(archives), archives)
		}
	})

	t.Run("UTC daily boundary", func(t *testing.T) {
		values := testLoggingValues()
		setLoggingValue(values, "server", "rotate", "daily")
		setLoggingValue(values, "server", "keep", "forever")
		manager := openTestManager(t, values)
		if _, err := manager.logs["server"].file.WriteString("before boundary\n"); err != nil {
			t.Fatal(err)
		}
		manager.logs["server"].last = time.Date(2025, 1, 14, 23, 59, 59, 0, time.UTC)
		before := time.Date(2025, 1, 14, 23, 59, 59, 0, time.UTC)
		if err := manager.RotateKind("server", before); err != nil {
			t.Fatalf("RotateKind before boundary: %v", err)
		}
		if archives, _ := filepath.Glob(filepath.Join(manager.dir, "server-*.log")); len(archives) != 0 {
			t.Fatalf("rotated before UTC boundary: %q", archives)
		}
		if _, err := manager.logs["server"].file.WriteString("after boundary\n"); err != nil {
			t.Fatal(err)
		}
		if err := manager.RotateKind("server", time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatalf("RotateKind at UTC boundary: %v", err)
		}
		if archives, _ := filepath.Glob(filepath.Join(manager.dir, "server-*.log")); len(archives) != 1 {
			t.Fatalf("rotated archives at UTC boundary = %d, want 1", len(archives))
		}
	})
}

func TestLoggingConfigurationRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name      string
		configure func(map[string]any)
	}{
		{name: "level", configure: func(values map[string]any) { setLoggingValue(values, "level", "", "trace") }},
		{name: "format", configure: func(values map[string]any) { setLoggingValue(values, "server", "format", "apache") }},
		{name: "rotation", configure: func(values map[string]any) { setLoggingValue(values, "server", "rotate", "weekly,daily") }},
		{name: "retention", configure: func(values map[string]any) { setLoggingValue(values, "server", "keep", "-2d") }},
		{name: "missing custom format", configure: func(values map[string]any) { setLoggingValue(values, "access", "format", "custom") }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			values := testLoggingValues()
			test.configure(values)
			if _, err := Open(t.TempDir(), values, false); err == nil {
				t.Fatal("Open() succeeded with invalid logging configuration")
			}
		})
	}
}

func testLoggingValues() map[string]any {
	return map[string]any{"server": map[string]any{"logs": map[string]any{
		"defaults": map[string]any{"rotate": "never", "keep": "forever"},
		"access":   map[string]any{"format": "apache"},
		"server":   map[string]any{"format": "text"},
		"error":    map[string]any{"format": "text"},
		"audit":    map[string]any{"format": "json"},
		"security": map[string]any{"format": "fail2ban"},
		"debug":    map[string]any{"enabled": false, "format": "text"},
	}}}
}

func setLoggingValue(values map[string]any, kind, key string, value any) {
	server := values["server"].(map[string]any)
	logs := server["logs"].(map[string]any)
	if kind == "level" {
		logs[kind] = value
		return
	}
	settings := logs[kind].(map[string]any)
	settings[key] = value
}

func openTestManager(t *testing.T, values map[string]any) *Manager {
	t.Helper()
	manager, err := Open(t.TempDir(), values, false)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("Close(): %v", err)
		}
	})
	return manager
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}
