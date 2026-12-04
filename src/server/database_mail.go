package server

import (
	"context"
	"fmt"
	"html"
	"net/mail"
	"net/http"
	"strings"

	"github.com/apimgr/timezones/src/config"
)

// SendDatabaseErrorNotice emails the administrator a credential-free outage summary.
func SendDatabaseErrorNotice(ctx context.Context, cfg *config.Config, since, cause string) error {
	if cfg == nil || !configBoolAt(cfg.Values, "server", "notifications", "database_error", "enabled") {
		return nil
	}
	body := fmt.Sprintf("The database connection failed at %s. Cause: %s. The server is using its local SQLite mirror when available.\r\n", since, cause)
	return sendDatabaseNotice(ctx, cfg, "Database Connection Problem", body)
}

// SendDatabaseRecoveredNotice emails the administrator after the mirror finishes replay and resync.
func SendDatabaseRecoveredNotice(ctx context.Context, cfg *config.Config, since, duration string, conflicts int) error {
	if cfg == nil || !configBoolAt(cfg.Values, "server", "notifications", "database_error", "enabled") {
		return nil
	}
	body := fmt.Sprintf("The remote database recovered after %s in local mirror mode. The mirror replay and full synchronization completed with %d conflicts; remote values were kept for conflicting rows.\r\n", duration, conflicts)
	return sendDatabaseNotice(ctx, cfg, "Database Recovered", body)
}

func sendDatabaseNotice(ctx context.Context, cfg *config.Config, subject, body string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	to := strings.TrimSpace(configStringAt(cfg.Values, "server", "contact", "admin", "email"))
	parsed, err := mail.ParseAddress(to)
	if err != nil || parsed.Address != to {
		return nil
	}
	request := (&http.Request{Header: make(http.Header), Host: cfg.Server.FQDN}).WithContext(ctx)
	instance := &Server{config: cfg}
	settings, enabled := instance.securitySMTPSettings(request)
	if !enabled {
		return nil
	}
	message, err := securityMailMessage(settings, to, subject, body, "<p>"+html.EscapeString(strings.TrimSpace(body))+"</p>", "", nil)
	if err != nil {
		return err
	}
	return sendSecuritySMTP(settings, to, message)
}
