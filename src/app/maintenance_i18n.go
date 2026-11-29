package app

import (
	"os"
	"strings"

	"github.com/apimgr/timezones/src/common/i18n"
	"github.com/apimgr/timezones/src/config"
)

func maintenanceText(cfg *config.Config, key string) string {
	language := cliLanguageOverride
	if i18n.IsSupported(language) {
		return i18n.Translate(language, "maintenance."+key)
	}
	if cfg != nil {
		language = nestedConfigString(cfg.Values, "server", "i18n", "default_language")
	}
	if language == "" {
		language = os.Getenv("TIMEZONES_LANG")
	}
	if language == "" {
		language = strings.SplitN(os.Getenv("LANG"), "_", 2)[0]
		language = strings.SplitN(language, ".", 2)[0]
	}
	language = strings.ToLower(language)
	if !i18n.IsSupported(language) {
		language = "en"
	}
	return i18n.Translate(language, "maintenance."+key)
}

func maintenanceFormat(cfg *config.Config, key string, values map[string]string) string {
	language := cliLanguageOverride
	if !i18n.IsSupported(language) && cfg != nil {
		language = nestedConfigString(cfg.Values, "server", "i18n", "default_language")
	}
	if !i18n.IsSupported(language) {
		language = serverLanguage()
	}
	return i18n.TranslateFormat(language, "maintenance."+key, values)
}
