package server

import (
	"net/http"
	"strings"

	"github.com/apimgr/timezones/src/common/i18n"
)

func (s *Server) privacyPageData(r *http.Request) map[string]any {
	lang := requestLanguage(r)
	valueMap := func(path ...string) map[string]any {
		if value, ok := configValueAt(s.config.Values, path...).(map[string]any); ok {
			return value
		}
		return map[string]any{}
	}
	valueList := func(path ...string) []any {
		if value, ok := configValueAt(s.config.Values, path...).([]any); ok {
			return value
		}
		return []any{}
	}
	localized := func(value any, fallback string) string {
		switch content := value.(type) {
		case string:
			if strings.TrimSpace(content) != "" {
				return content
			}
		case map[string]any:
			if text, ok := content[lang].(string); ok && strings.TrimSpace(text) != "" {
				return text
			}
			if text, ok := content["default"].(string); ok && strings.TrimSpace(text) != "" {
				return text
			}
		}
		return fallback
	}
	dataConfig := valueMap("server", "privacy", "data")
	sold, _ := dataConfig["sold"].(bool)
	stored, ok := dataConfig["stored_on_server"].(bool)
	if !ok {
		stored = true
	}
	cookieConfig := valueMap("server", "privacy", "cookies")
	cookieDescription := func(category, fallback string) map[string]any {
		entry, _ := cookieConfig[category].(map[string]any)
		return map[string]any{
			"Enabled":     configBoolAt(s.config.Values, "server", "privacy", "cookies", category, "enabled"),
			"Description": localized(entry["description"], fallback),
		}
	}
	trackingType := strings.TrimSpace(configStringAt(s.config.Values, "server", "tracking", "type"))
	analytics := cookieDescription("analytics", i18n.Translate(lang, "privacy.analytics_cookie"))
	if trackingType != "" {
		suffixPath := "description_suffix_not_sold"
		if sold {
			suffixPath = "description_suffix_sold"
		}
		if suffix := configStringAt(s.config.Values, "server", "privacy", "cookies", "analytics", suffixPath); suffix != "" {
			analytics["Description"] = strings.TrimSpace(analytics["Description"].(string) + " " + suffix)
		}
	}
	retention := valueMap("server", "privacy", "retention")
	retentionPeriod := localized(retention["period"], i18n.Translate(lang, "privacy.retention_default"))
	contact := valueMap("server", "contact", "dpo")
	optedOut := false
	if cookie, err := r.Cookie("ccpa_opt_out"); err == nil && cookie.Value == "true" {
		optedOut = true
	}
	dataUsageKey := "privacy.data_usage"
	if sold {
		dataUsageKey = "privacy.data_usage_if_sold"
	}
	consentKey := "privacy.consent_message"
	consentMessage := configStringAt(s.config.Values, "server", "privacy", "consent", "message")
	if sold {
		consentKey = "privacy.consent_message_if_sold"
		consentMessage = configStringAt(s.config.Values, "server", "privacy", "consent", "message_if_sold")
	}
	if consentMessage == "" || strings.HasPrefix(consentMessage, "In accordance with the EU GDPR") {
		consentMessage = i18n.Translate(lang, consentKey)
	}
	return map[string]any{
		"Data": map[string]any{"Sold": sold, "StoredOnServer": stored, "Sharing": valueList("server", "privacy", "data", "sharing")},
		"Cookies": map[string]any{
			"Essential":   cookieDescription("essential", i18n.Translate(lang, "privacy.essential_cookie")),
			"Preferences": cookieDescription("preferences", i18n.Translate(lang, "privacy.preferences_cookie")),
			"Analytics":   analytics,
		},
		"Tracking":       map[string]any{"Enabled": trackingType != "", "Type": trackingType},
		"Retention":      map[string]any{"Period": retentionPeriod, "ExportAvailable": configBoolAt(s.config.Values, "server", "privacy", "retention", "export_available"), "DeletionAvailable": configBoolAt(s.config.Values, "server", "privacy", "retention", "deletion_available")},
		"ThirdParty":     map[string]any{"Services": valueList("server", "privacy", "third_party", "services")},
		"DPO":            map[string]any{"Name": contact["name"], "Email": contact["email"]},
		"CCPAOptedOut":   optedOut,
		"ConsentMessage": consentMessage,
		"DataCollection": i18n.Translate(lang, "privacy.data_body"),
		"DataUsage":      i18n.Translate(lang, dataUsageKey),
		"DataSecurity":   i18n.Translate(lang, "privacy.data_security"),
	}
}
