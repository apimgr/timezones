package server

import (
	"crypto/sha256"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/timezones/src/config"
)

const maxOperatorBodyBytes = 256 * 1024

var invalidOperatorContentWarnings sync.Map

func (s *Server) operatorHTML(r *http.Request, name string) template.HTML {
	body, format, ok := s.operatorContentSource(r, name)
	if !ok || strings.TrimSpace(body) == "" {
		return ""
	}
	var source string
	switch format {
	case "md":
		source = renderMarkdownSource(body)
	case "txt":
		paragraphs := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n\n")
		var rendered strings.Builder
		for _, paragraph := range paragraphs {
			paragraph = strings.TrimSpace(paragraph)
			if paragraph != "" {
				rendered.WriteString("<p>")
				rendered.WriteString(template.HTMLEscapeString(paragraph))
				rendered.WriteString("</p>")
			}
		}
		source = rendered.String()
	default:
		source = body
	}
	return sanitizeContentHTML(source, true, true, name != "header" && name != "footer")
}

func (s *Server) operatorContentSource(r *http.Request, name string) (string, string, bool) {
	if !validOperatorContentName(name) {
		return "", "", false
	}
	if s == nil || s.currentConfig() == nil {
		return "", "", false
	}
	entry, ok := configValueAt(s.currentConfig().Values, "server", "branding", "content", name).(map[string]any)
	if !ok {
		return "", "", false
	}
	format, ok := entry["format"].(string)
	if !ok || strings.TrimSpace(format) == "" {
		format = "md"
	}
	if name == "header" || name == "footer" {
		if format != "html" {
			warnInvalidOperatorContent(name, "invalid format", entry["format"])
			return "", "", false
		}
	} else if format != "md" && format != "html" && format != "txt" {
		warnInvalidOperatorContent(name, "invalid format", entry["format"])
		return "", "", false
	}
	body, ok := operatorBody(entry["body"], requestLanguage(r))
	if !ok {
		warnInvalidOperatorContent(name, "invalid body", entry["body"])
		return "", "", false
	}
	if len(body) > maxOperatorBodyBytes {
		warnInvalidOperatorContent(name, "body exceeds size limit", body)
		return "", "", false
	}
	return substituteOperatorVariables(s, r, body), format, true
}

func warnInvalidOperatorContent(name, reason string, value any) {
	key := fmt.Sprintf("%s:%x", name, sha256.Sum256([]byte(fmt.Sprintf("%s\x00%v", reason, value))))
	if _, loaded := invalidOperatorContentWarnings.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	slog.Warn("invalid operator content; using built-in content", "key", "server.branding.content."+name, "reason", reason)
}

func (s *Server) logOperatorFooterPreview(cfg *config.Config) {
	if s == nil || cfg == nil {
		return
	}
	entry, ok := configValueAt(cfg.Values, "server", "branding", "content", "footer").(map[string]any)
	if !ok {
		return
	}
	raw := fmt.Sprint(entry["body"])
	slog.Info("configured footer branding input", "raw", raw)
	rendered := string(s.operatorHTML(&http.Request{}, "footer"))
	slog.Info("sanitized footer branding output", "html", rendered)
	body, ok := operatorBody(entry["body"], "en")
	if ok && strings.TrimSpace(body) != "" && contentHTMLPolicy(false).Sanitize(body) != body {
		slog.Warn("footer branding content was modified by the sanitizer", "key", "server.branding.content.footer")
	}
}

func validOperatorContentName(name string) bool {
	switch name {
	case "header", "about", "privacy", "terms", "footer":
		return true
	default:
		return false
	}
}

func operatorBody(value any, language string) (string, bool) {
	switch body := value.(type) {
	case string:
		return body, true
	case map[string]any:
		if localized, ok := body[language].(string); ok {
			return localized, true
		}
		fallback, ok := body["default"].(string)
		return fallback, ok
	default:
		return "", false
	}
}

func substituteOperatorVariables(s *Server, r *http.Request, body string) string {
	buildDate := formatOperatorBuildDate(s.buildDate)
	variables := map[string]string{
		"{current_year}":    fmt.Sprint(time.Now().Year()),
		"{project_name}":    "timezones",
		"{project_org}":     "apimgr",
		"{project_version}": s.version,
		"{build_datetime}":  buildDate,
	}
	if s.torStatus != nil {
		if status, ok := s.torStatus().(map[string]any); ok {
			variables["{onion_address}"] = exposedOverlayAddress(s, "tor", status)
		}
	}
	if s.i2pStatus != nil {
		if status, ok := s.i2pStatus().(map[string]any); ok {
			variables["{i2p_address}"] = exposedOverlayAddress(s, "i2p", status)
		}
	}
	for placeholder, value := range variables {
		body = strings.ReplaceAll(body, placeholder, value)
	}
	return body
}

func exposedOverlayAddress(s *Server, network string, status map[string]any) string {
	if s == nil || s.currentConfig() == nil || !configBoolAt(s.currentConfig().Values, "server", network, "expose") {
		return ""
	}
	if status["enabled"] != true || status["running"] != true {
		return ""
	}
	address, _ := status["hostname"].(string)
	return address
}

func formatOperatorBuildDate(value string) string {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, time.RFC1123, "2006-01-02"} {
		if built, err := time.Parse(layout, value); err == nil {
			return built.Format("January 02, 2006 at 15:04:05 MST")
		}
	}
	return value
}
