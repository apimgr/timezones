package app

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/timezones/src/common/i18n"
	"github.com/apimgr/timezones/src/config"
)

const daemonChildEnvironment = "_DAEMON_CHILD"

var cliLanguageOverride string

func configureCLIOutput(runtimeConfig Config) error {
	language := strings.TrimSpace(runtimeConfig.Language)
	languageExplicit := language != "" && !strings.EqualFold(language, "auto")
	if !languageExplicit {
		language = strings.TrimSpace(os.Getenv("TIMEZONES_LANG"))
		if language == "" {
			language = strings.TrimSpace(os.Getenv("LANG"))
		}
	}
	language = strings.ToLower(language)
	language = strings.SplitN(language, ".", 2)[0]
	language = strings.SplitN(language, "_", 2)[0]
	if language == "" || language == "c" || language == "posix" {
		language = "en"
	}
	if !i18n.IsSupported(language) && languageExplicit {
		return fmt.Errorf("unsupported output language %q", language)
	}
	if !i18n.IsSupported(language) {
		language = "en"
	}
	if languageExplicit {
		cliLanguageOverride = language
	} else {
		cliLanguageOverride = ""
	}
	if err := os.Setenv("TIMEZONES_LANG", language); err != nil {
		return fmt.Errorf("set output language: %w", err)
	}

	if err := configureOutputColor(runtimeConfig.Color, ""); err != nil {
		return err
	}
	return nil
}

func configureOutputColor(cliColor, configColor string) error {
	return configureOutputColorFor(cliColor, configColor, terminalIsTTY())
}

func configureOutputColorFor(cliColor, configColor string, stdoutIsTTY bool) error {
	color := strings.ToLower(strings.TrimSpace(cliColor))
	if color == "" {
		color = "auto"
	}
	explicitCLI := color != "auto"
	var cliEnabled bool
	if explicitCLI {
		var err error
		cliEnabled, err = config.ParseBool(color, false)
		if err != nil {
			return fmt.Errorf("invalid --color value %q (valid values: auto, on, off, or a boolean value)", cliColor)
		}
	}
	if !stdoutIsTTY || os.Getenv("NO_COLOR") != "" {
		outputColor = false
		return nil
	}
	if explicitCLI {
		outputColor = cliEnabled
		return nil
	}
	if os.Getenv("TERM") == "dumb" {
		outputColor = false
		return nil
	}
	if envColor := strings.TrimSpace(os.Getenv("TIMEZONES_OUTPUT_COLOR")); envColor != "" {
		if strings.EqualFold(envColor, "auto") {
			outputColor = true
			return nil
		}
		if value, err := config.ParseBool(envColor, false); err == nil {
			outputColor = value
			return nil
		}
		slog.Warn("invalid color environment override; using the next layer", "key", "TIMEZONES_OUTPUT_COLOR")
	}
	if configured := strings.TrimSpace(configColor); configured != "" && !strings.EqualFold(configured, "auto") {
		if value, err := config.ParseBool(configured, false); err == nil {
			outputColor = value
			return nil
		}
		slog.Warn("invalid color setting, using automatic detection", "key", "output.color")
	}
	outputColor = true
	return nil
}

func serverCLIText(key string) string {
	return i18n.Translate(serverLanguage(), "server_cli."+key)
}

func serverCLIFormat(key string, values map[string]string) string {
	return i18n.TranslateFormat(serverLanguage(), "server_cli."+key, values)
}

var outputColor bool

func terminalIsTTY() bool {
	info, err := os.Stdout.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func styleCLIError(value string) string {
	if !outputColor {
		return value
	}
	return "\x1b[1;31m" + value + "\x1b[0m"
}

func normalizeCLIBaseURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || value == "/" {
		return "/", nil
	}
	if !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.Contains(value, "//") || strings.ContainsAny(value, "?#\\\x00\r\n") {
		return "", errors.New("base URL must be an absolute path prefix")
	}
	for _, segment := range strings.Split(strings.Trim(value, "/"), "/") {
		if segment == "." || segment == ".." {
			return "", errors.New("base URL must not contain dot segments")
		}
		for _, char := range segment {
			if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || strings.ContainsRune("-._~", char) {
				continue
			}
			return "", fmt.Errorf("base URL contains unsupported character %q", char)
		}
	}
	return "/" + strings.Trim(value, "/"), nil
}

func applyRuntimeBaseURL(cfg *config.Config, value string) error {
	if value == "" {
		return nil
	}
	baseURL, err := normalizeCLIBaseURL(value)
	if err != nil {
		return err
	}
	cfg.Server.BaseURL = baseURL
	setConfigValue(cfg.Values, baseURL, "server", "baseurl")
	return nil
}

func absolutePIDPath(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", errors.New("PID file path is empty")
	}
	cleaned := filepath.Clean(value)
	if !filepath.IsAbs(cleaned) {
		absolute, err := filepath.Abs(cleaned)
		if err != nil {
			return "", fmt.Errorf("resolve PID file path: %w", err)
		}
		cleaned = absolute
	}
	return cleaned, nil
}
