package i18n

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var placeholderPattern = regexp.MustCompile(`\{([a-z][a-z0-9_]*)\}`)
var goTranslationPattern = regexp.MustCompile(`i18n\.(?:Translate|TranslateFormat|TranslatePlural)\s*\([^,]+,\s*"([^"]+)"`)
var cliTranslationPattern = regexp.MustCompile(`cliText(?:Format)?\s*\([^,]+,\s*"([^"]+)"`)
var templateTranslationPattern = regexp.MustCompile(`{{\s*t\s+"([^"]+)"`)
var jsTranslationPattern = regexp.MustCompile(`timezonesTranslate\s*\(\s*['"]([^'"]+)['"]`)
var localTranslationPattern = regexp.MustCompile(`\btranslate\s*\(\s*"([^"]+)"`)
var registryTranslationPattern = regexp.MustCompile(`(?:TitleKey|DescKey)\s*:\s*"([^"]+)"`)

func TestKeyConsistency(t *testing.T) {
	load()
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	englishKeys := messageKeys(locales["en"], "")
	for _, locale := range registry {
		t.Run(locale.Code, func(t *testing.T) {
			keys := messageKeys(locales[locale.Code], "")
			if strings.Join(keys, "\n") != strings.Join(englishKeys, "\n") {
				missing, extra := difference(englishKeys, keys), difference(keys, englishKeys)
				t.Errorf("message key set differs from English; missing: %v; extra: %v", missing, extra)
			}
			if err := validateValues(locales[locale.Code], locale.Code, ""); err != nil {
				t.Error(err)
			}
			if err := validatePluralForms(locales[locale.Code], locale); err != nil {
				t.Error(err)
			}
			if err := comparePlaceholders(locales["en"], locales[locale.Code], ""); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestLocalesFS(t *testing.T) {
	entries, err := fs.ReadDir(localeFiles, "locales")
	if err != nil {
		t.Fatal(err)
	}
	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		files = append(files, strings.TrimSuffix(entry.Name(), ".json"))
	}
	registered := make([]string, 0, len(registry))
	for _, locale := range registry {
		registered = append(registered, locale.Code)
		data, err := fs.ReadFile(localeFiles, "locales/"+locale.Code+".json")
		if err != nil {
			t.Errorf("registered locale %q has no embedded file: %v", locale.Code, err)
			continue
		}
		var content map[string]any
		if err := json.Unmarshal(data, &content); err != nil {
			t.Errorf("decode %s.json: %v", locale.Code, err)
			continue
		}
		meta, ok := content["meta"].(map[string]any)
		if !ok {
			t.Errorf("%s.json has no metadata object", locale.Code)
			continue
		}
		if meta["language"] != locale.Code || meta["name"] != locale.Name || meta["native_name"] != locale.NativeName || meta["direction"] != locale.Direction || meta["version"] != "1.0.0" {
			t.Errorf("%s.json metadata does not match the language registry: %#v", locale.Code, meta)
		}
	}
	sort.Strings(files)
	sort.Strings(registered)
	if strings.Join(files, ",") != strings.Join(registered, ",") {
		t.Fatalf("locale files %v do not match registry %v", files, registered)
	}
	if len(registry) < 6 {
		t.Fatalf("the required minimum is six languages; registry has %d", len(registry))
	}
}

func TestReferencedKeysExistInEnglish(t *testing.T) {
	projectRoot, err := filepath.Abs("../../../")
	if err != nil {
		t.Fatal(err)
	}
	english := localesForTest(t, "en")
	var missing []string
	err = filepath.WalkDir(filepath.Join(projectRoot, "src"), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		extension := filepath.Ext(path)
		if extension != ".go" && extension != ".html" && extension != ".js" {
			return nil
		}
		if extension == ".go" && strings.HasSuffix(path, "_test.go") {
			return nil
		}
		contents, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		text := string(contents)
		check := func(pattern *regexp.Regexp, prefix string) {
			for _, match := range pattern.FindAllStringSubmatch(text, -1) {
				key := prefix + match[1]
				if strings.Contains(key, "%") || strings.HasSuffix(key, ".") || strings.HasSuffix(key, "_") {
					continue
				}
				if _, ok := lookup(english, key); !ok {
					missing = append(missing, filepath.ToSlash(strings.TrimPrefix(path, projectRoot+string(filepath.Separator)))+":"+key)
				}
			}
		}
		check(goTranslationPattern, "")
		check(cliTranslationPattern, "client.")
		check(templateTranslationPattern, "")
		check(jsTranslationPattern, "")
		check(localTranslationPattern, "")
		check(registryTranslationPattern, "")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("translation references missing from en.json:\n%s", strings.Join(missing, "\n"))
	}
}

func localesForTest(t *testing.T, code string) map[string]any {
	t.Helper()
	load()
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	return locales[code]
}

func TestTranslationFallbackAndFormatting(t *testing.T) {
	if got := Translate("unsupported", "home.title"); got != Translate("en", "home.title") {
		t.Fatalf("unsupported-language fallback = %q", got)
	}
	if got := Translate("es", "missing.key"); got != Translate("en", "common.error") {
		t.Fatalf("missing English key fallback = %q", got)
	}
	if got := TranslateFormat("en", "current_time.title", map[string]string{"timezone": "Europe/Rome"}); got != "Current time in Europe/Rome" {
		t.Fatalf("literal placeholder substitution = %q", got)
	}
}

func TestPluralCategories(t *testing.T) {
	cases := []struct {
		lang  string
		count int
		want  string
	}{
		{"en", 1, "1 timezone record"},
		{"en", 3, "3 timezone records"},
		{"fr", 0, "0 entrée de fuseau horaire"},
		{"ar", 0, "لا توجد سجلات مناطق زمنية"},
		{"ar", 2, "سجلا منطقتين زمنيتين"},
		{"it", 1_000_000, "1000000 record dei fusi orari"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s_%d", tc.lang, tc.count), func(t *testing.T) {
			got := translatePluralForTest(tc.lang, tc.count)
			if got != tc.want {
				t.Fatalf("TranslatePlural() = %q, want %q", got, tc.want)
			}
		})
	}
}

func translatePluralForTest(lang string, count int) string {
	return strings.ReplaceAll(TranslatePlural(lang, "plurals.records", count), "{count}", fmt.Sprint(count))
}

func messageKeys(value any, prefix string) []string {
	var keys []string
	object, ok := value.(map[string]any)
	if !ok {
		return keys
	}
	for key, child := range object {
		if prefix == "" && key == "meta" {
			continue
		}
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		if prefix == "plurals" {
			keys = append(keys, path)
			continue
		}
		if _, isPlural := child.(map[string]any); isPlural && path == "plurals" {
			keys = append(keys, messageKeys(child, path)...)
			continue
		}
		if nested, isObject := child.(map[string]any); isObject {
			keys = append(keys, messageKeys(nested, path)...)
		} else {
			keys = append(keys, path)
		}
	}
	sort.Strings(keys)
	return keys
}

func validateValues(value any, lang, path string) error {
	switch item := value.(type) {
	case string:
		if strings.TrimSpace(item) == "" {
			return fmt.Errorf("%s: empty message in %s", lang, path)
		}
	case map[string]any:
		for key, child := range item {
			if path == "" && key == "meta" {
				continue
			}
			childPath := key
			if path != "" {
				childPath = path + "." + key
			}
			if err := validateValues(child, lang, childPath); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("%s: unsupported message value at %s (%T)", lang, path, value)
	}
	return nil
}

func validatePluralForms(content map[string]any, locale Locale) error {
	value, ok := content["plurals"].(map[string]any)
	if !ok {
		return fmt.Errorf("%s: plural messages are missing", locale.Code)
	}
	allowed := make(map[string]bool, len(locale.PluralCategories)+1)
	for _, category := range locale.PluralCategories {
		allowed[category] = true
	}
	allowed["zero"] = true
	for key, raw := range value {
		forms, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: plural message %q is not an object", locale.Code, key)
		}
		for _, category := range locale.PluralCategories {
			if _, exists := forms[category]; !exists {
				return fmt.Errorf("%s: plural message %q is missing %q", locale.Code, key, category)
			}
		}
		for category := range forms {
			if !allowed[category] {
				return fmt.Errorf("%s: plural message %q has unexpected category %q", locale.Code, key, category)
			}
		}
	}
	return nil
}

func comparePlaceholders(english, localized map[string]any, path string) error {
	for key, englishValue := range english {
		if path == "" && key == "meta" {
			continue
		}
		localizedValue, ok := localized[key]
		if !ok {
			continue
		}
		childPath := key
		if path != "" {
			childPath = path + "." + key
		}
		switch en := englishValue.(type) {
		case string:
			translated, ok := localizedValue.(string)
			if !ok || !samePlaceholders(en, translated) {
				return fmt.Errorf("placeholder mismatch at %s: English %q; translation %q", childPath, en, localizedValue)
			}
		case map[string]any:
			translated, ok := localizedValue.(map[string]any)
			if !ok {
				continue
			}
			if childPath == "plurals" {
				for pluralKey, englishForms := range en {
					translatedForms, ok := translated[pluralKey].(map[string]any)
					if !ok {
						continue
					}
					englishMap := englishForms.(map[string]any)
					for category, rawEnglish := range englishMap {
						englishText, ok := rawEnglish.(string)
						if !ok {
							continue
						}
						translatedText, ok := translatedForms[category].(string)
						if !ok || !samePluralPlaceholders(englishText, translatedText) {
							return fmt.Errorf("placeholder mismatch at plurals.%s.%s", pluralKey, category)
						}
					}
				}
				continue
			}
			if err := comparePlaceholders(en, translated, childPath); err != nil {
				return err
			}
		}
	}
	return nil
}

func samePlaceholders(left, right string) bool {
	return strings.Join(placeholders(left), ",") == strings.Join(placeholders(right), ",")
}

func samePluralPlaceholders(left, right string) bool {
	leftNames, rightNames := placeholders(left), placeholders(right)
	filter := func(names []string) []string {
		result := names[:0]
		for _, name := range names {
			if name != "count" {
				result = append(result, name)
			}
		}
		return result
	}
	return strings.Join(filter(leftNames), ",") == strings.Join(filter(rightNames), ",")
}

func placeholders(message string) []string {
	matches := placeholderPattern.FindAllStringSubmatch(message, -1)
	result := make([]string, 0, len(matches))
	for _, match := range matches {
		result = append(result, match[1])
	}
	sort.Strings(result)
	return result
}

func difference(expected, actual []string) []string {
	set := make(map[string]bool, len(actual))
	for _, value := range actual {
		set[value] = true
	}
	var missing []string
	for _, value := range expected {
		if !set[value] {
			missing = append(missing, value)
		}
	}
	return missing
}
