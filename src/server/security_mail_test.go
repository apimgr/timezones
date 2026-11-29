package server

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
)

func TestSecurityReportStatusNoticeSendsOnlyTriageMetadata(t *testing.T) {
	ctx := context.Background()
	root := clientUpdateTempDir(t)
	store, err := database.Open(ctx, database.Options{Driver: "sqlite", Path: root + "/server.db"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	key := []byte("0123456789abcdef0123456789abcdef")
	contact, err := encryptSecurityValue(key, []byte(`{"email":"researcher@example.test","researcher_gpg":""}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InsertSecurityReport(ctx, "sec_0123456789abcdef", 12, "high", "API", []byte("private-vulnerability-details"), "aes-256-gcm", contact, "no", nil, false, "status-hash"); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	message := make(chan string, 1)
	serverDone := make(chan error, 1)
	go serveSecurityTestSMTP(listener, message, serverDone)
	cfg := config.DefaultConfig()
	rootValues := cfg.Values["server"].(map[string]any)
	security := rootValues["security"].(map[string]any)
	security["encryption_key"] = base64.StdEncoding.EncodeToString(key)
	notifications := rootValues["notifications"].(map[string]any)
	email := notifications["email"].(map[string]any)
	smtpSettings := email["smtp"].(map[string]any)
	port := listener.Addr().(*net.TCPAddr).Port
	smtpSettings["host"], smtpSettings["port"], smtpSettings["tls"] = "127.0.0.1", port, "none"
	from := email["from"].(map[string]any)
	from["email"], from["name"] = "no-reply@example.test", "Timezones"
	if err := SendSecurityReportStatusNotice(ctx, cfg, store, root, "sec_0123456789abcdef", "received", "triaged"); err != nil {
		t.Fatalf("SendSecurityReportStatusNotice() error = %v", err)
	}
	if err := <-serverDone; err != nil {
		t.Fatalf("SMTP test server: %v", err)
	}
	sent := <-message
	for _, expected := range []string{"sec_0123456789abcdef", "received", "triaged", "researcher@example.test"} {
		if !strings.Contains(sent, expected) {
			t.Errorf("status notice missing %q", expected)
		}
	}
	if strings.Contains(sent, "private-vulnerability-details") || strings.Contains(sent, "status-hash") {
		t.Fatal("status notice disclosed report content or status token hash")
	}
}

func TestSecurityReportStatusNoticeSkipsWithoutSMTP(t *testing.T) {
	ctx := context.Background()
	root := clientUpdateTempDir(t)
	store, err := database.Open(ctx, database.Options{Driver: "sqlite", Path: root + "/server.db"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := SendSecurityReportStatusNotice(ctx, config.DefaultConfig(), store, root, "sec_0123456789abcdef", "received", "triaged"); err != nil {
		t.Fatalf("SendSecurityReportStatusNotice() without SMTP = %v, want skipped", err)
	}
}

func serveSecurityTestSMTP(listener net.Listener, message chan<- string, result chan<- error) {
	connection, err := listener.Accept()
	if err != nil {
		result <- err
		return
	}
	defer connection.Close()
	reader := bufio.NewReader(connection)
	if _, err := fmt.Fprint(connection, "220 test SMTP\r\n"); err != nil {
		result <- err
		return
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			result <- err
			return
		}
		command := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(command, "EHLO ") || strings.HasPrefix(command, "HELO "):
			_, err = fmt.Fprint(connection, "250-test.local\r\n250 OK\r\n")
		case strings.HasPrefix(command, "MAIL FROM:") || strings.HasPrefix(command, "RCPT TO:"):
			_, err = fmt.Fprint(connection, "250 OK\r\n")
		case command == "DATA":
			_, err = fmt.Fprint(connection, "354 end with dot\r\n")
			if err == nil {
				var body strings.Builder
				for {
					dataLine, readErr := reader.ReadString('\n')
					if readErr != nil {
						err = readErr
						break
					}
					if dataLine == ".\r\n" {
						message <- body.String()
						_, err = fmt.Fprint(connection, "250 queued\r\n")
						break
					}
					body.WriteString(dataLine)
				}
			}
		case command == "QUIT":
			_, err = fmt.Fprint(connection, "221 bye\r\n")
			result <- err
			return
		default:
			_, err = fmt.Fprint(connection, "250 OK\r\n")
		}
		if err != nil {
			result <- err
			return
		}
	}
}
