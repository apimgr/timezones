package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"sync"

	"golang.org/x/text/feature/plural"
	"golang.org/x/text/language"
)

//go:embed locales/*.json
var localeFiles embed.FS

type Locale struct {
	Code             string
	Name             string
	NativeName       string
	Direction        string
	PluralCategories []string
}

var registry = []Locale{
	{Code: "en", Name: "English", NativeName: "English", Direction: "ltr", PluralCategories: []string{"one", "other"}},
	{Code: "es", Name: "Spanish", NativeName: "Español", Direction: "ltr", PluralCategories: []string{"one", "other"}},
	{Code: "fr", Name: "French", NativeName: "Français", Direction: "ltr", PluralCategories: []string{"one", "other"}},
	{Code: "ar", Name: "Arabic", NativeName: "العربية", Direction: "rtl", PluralCategories: []string{"zero", "one", "two", "few", "many", "other"}},
	{Code: "de", Name: "German", NativeName: "Deutsch", Direction: "ltr", PluralCategories: []string{"one", "other"}},
	{Code: "it", Name: "Italian", NativeName: "Italiano", Direction: "ltr", PluralCategories: []string{"one", "many", "other"}},
}

var (
	loadOnce sync.Once
	locales  map[string]map[string]any
	loadErr  error
)

// Languages returns a copy of the sole supported-language registry.
func Languages() []Locale {
	result := make([]Locale, len(registry))
	for i, locale := range registry {
		result[i] = locale
		result[i].PluralCategories = append([]string(nil), locale.PluralCategories...)
	}
	return result
}

// LocaleJSON returns the embedded JSON catalog for a supported language.
func LocaleJSON(code string) ([]byte, bool) {
	if !IsSupported(code) {
		return nil, false
	}
	data, err := fs.ReadFile(localeFiles, "locales/"+code+".json")
	return data, err == nil
}

// IsSupported reports whether code is registered as a complete embedded locale.
func IsSupported(code string) bool {
	for _, locale := range registry {
		if locale.Code == code {
			return true
		}
	}
	return false
}

// Language returns the registered language metadata for code.
func Language(code string) (Locale, bool) {
	for _, locale := range registry {
		if locale.Code == code {
			locale.PluralCategories = append([]string(nil), locale.PluralCategories...)
			return locale, true
		}
	}
	return Locale{}, false
}

// Translate returns the localized message, falling back to English and then key.
func Translate(lang, key string) string {
	load()
	if loadErr != nil {
		return missingTranslation()
	}
	if !IsSupported(lang) {
		lang = "en"
	}
	if value, ok := lookup(locales[lang], key); ok {
		if message, ok := value.(string); ok {
			return message
		}
	}
	if value, ok := lookup(locales["en"], key); ok {
		if message, ok := value.(string); ok {
			return message
		}
	}
	return missingTranslation()
}

// TranslateFormat replaces named placeholders literally, never as a format string.
func TranslateFormat(lang, key string, values map[string]string) string {
	message := Translate(lang, key)
	for name, value := range values {
		message = strings.ReplaceAll(message, "{"+name+"}", value)
	}
	return message
}

// TranslatePlural selects a CLDR cardinal category and falls back to other.
func TranslatePlural(lang, key string, count int) string {
	load()
	if loadErr != nil {
		return missingTranslation()
	}
	if !IsSupported(lang) {
		lang = "en"
	}
	value, ok := lookup(locales[lang], key)
	if !ok {
		value, _ = lookup(locales["en"], key)
	}
	forms, ok := value.(map[string]any)
	if !ok {
		return missingTranslation()
	}
	category := categoryName(plural.Cardinal.MatchPlural(language.MustParse(lang), count, 0, 0, 0, 0))
	if text, ok := forms[category].(string); ok {
		return text
	}
	if text, ok := forms["other"].(string); ok {
		return text
	}
	return missingTranslation()
}

func missingTranslation() string {
	if value, ok := lookup(locales["en"], "common.error"); ok {
		if message, ok := value.(string); ok {
			return message
		}
	}
	return ""
}

func categoryName(form plural.Form) string {
	switch form {
	case plural.Zero:
		return "zero"
	case plural.One:
		return "one"
	case plural.Two:
		return "two"
	case plural.Few:
		return "few"
	case plural.Many:
		return "many"
	default:
		return "other"
	}
}

func load() {
	loadOnce.Do(func() {
		locales = make(map[string]map[string]any, len(registry))
		for _, locale := range registry {
			data, err := fs.ReadFile(localeFiles, "locales/"+locale.Code+".json")
			if err != nil {
				loadErr = fmt.Errorf("read locale %s: %w", locale.Code, err)
				return
			}
			var content map[string]any
			if err := json.Unmarshal(data, &content); err != nil {
				loadErr = fmt.Errorf("decode locale %s: %w", locale.Code, err)
				return
			}
			locales[locale.Code] = content
		}
	})
}

func lookup(content map[string]any, key string) (any, bool) {
	var value any = content
	for _, part := range strings.Split(key, ".") {
		object, ok := value.(map[string]any)
		if !ok {
			return nil, false
		}
		value, ok = object[part]
		if !ok {
			return nil, false
		}
	}
	return value, true
}
