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

// SendUpdateFailedNotice emails the configured administrator a path-free rollback summary.
func SendUpdateFailedNotice(ctx context.Context, cfg *config.Config, previousVersion, attemptedVersion, failureStage, reason string) error {
	if cfg == nil {
		return nil
	}
	if !configBoolAt(cfg.Values, "server", "notifications", "email", "events", "update_failed") {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	instance := &Server{config: cfg}
	request := (&http.Request{Header: make(http.Header), Host: cfg.Server.FQDN}).WithContext(ctx)
	settings, enabled := instance.securitySMTPSettings(request)
	if !enabled {
		return nil
	}
	to := strings.TrimSpace(configStringAt(cfg.Values, "server", "contact", "admin", "email"))
	parsed, err := mail.ParseAddress(to)
	if err != nil || parsed.Address != to {
		return nil
	}
	plain := fmt.Sprintf("The server update from %s to %s was rolled back. Failure stage: %s. Reason: %s.\r\n", previousVersion, attemptedVersion, failureStage, reason)
	htmlBody := "<p>The server update from <strong>" + html.EscapeString(previousVersion) + "</strong> to <strong>" + html.EscapeString(attemptedVersion) + "</strong> was rolled back.</p><p>Failure stage: " + html.EscapeString(failureStage) + "<br>Reason: " + html.EscapeString(reason) + "</p>"
	message, err := securityMailMessage(settings, to, "Server update rolled back", plain, htmlBody, "", nil)
	if err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, securityMailTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sendSecuritySMTP(settings, to, message) }()
	select {
	case <-bounded.Done():
		return bounded.Err()
	case err := <-done:
		return err
	}
}
