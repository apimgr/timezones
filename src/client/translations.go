package main

import (
	"os"
	"strings"

	"github.com/apimgr/timezones/src/common/i18n"
)

func cliLanguage() string {
	lang := os.Getenv("TIMEZONES_LANG")
	if lang == "" {
		lang = strings.Split(os.Getenv("LANG"), ".")[0]
		lang = strings.Split(lang, "_")[0]
	}
	lang = strings.ToLower(lang)
	if !i18n.IsSupported(lang) {
		return "en"
	}
	return lang
}

func cliText(lang, key string) string {
	return i18n.Translate(lang, "client."+key)
}

func cliTextFormat(lang, key string, values map[string]string) string {
	return i18n.TranslateFormat(lang, "client."+key, values)
}
