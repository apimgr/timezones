package main

import (
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/apimgr/timezones/src/config"
	"github.com/spf13/viper"
)

func configureCLI(path string) (*viper.Viper, error) {
	if err := ensureCLIDirectories(); err != nil {
		return nil, fmt.Errorf("initialize user directories: %w", err)
	}
	cfg := viper.New()
	cfg.SetConfigType("yaml")
	if path == "" {
		path = filepath.Join(cliConfigDir(), "cli.yml")
	} else {
		path, err := resolveCLIConfigPath(path)
		if err != nil {
			return nil, err
		}
		cfg.SetConfigFile(path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("create config profile directory: %w", err)
	}
	cfg.SetConfigName(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	cfg.AddConfigPath(filepath.Dir(path))
	setCLIDefaults(cfg)
	if err := cfg.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); !ok && !os.IsNotExist(err) {
			return nil, fmt.Errorf("read CLI configuration: %w", err)
		}
		if err := cfg.WriteConfigAs(path); err != nil {
			return nil, fmt.Errorf("create CLI configuration: %w", err)
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0600); err != nil {
			return nil, fmt.Errorf("secure CLI configuration: %w", err)
		}
	}
	return cfg, nil
}

func setCLIDefaults(cfg *viper.Viper) {
	cfg.SetDefault("server.api_version", "v1")
	cfg.SetDefault("server.timeout", "30s")
	cfg.SetDefault("server.retry", 3)
	cfg.SetDefault("server.retry_delay", "1s")
	cfg.SetDefault("auth.token", "")
	cfg.SetDefault("auth.token_file", "")
	cfg.SetDefault("output.format", "table")
	cfg.SetDefault("output.color", "auto")
	cfg.SetDefault("output.emoji", true)
	cfg.SetDefault("output.pager", "auto")
	cfg.SetDefault("output.quiet", false)
	cfg.SetDefault("output.verbose", false)
	cfg.SetDefault("tui.enabled", true)
	cfg.SetDefault("tui.theme", "dark")
	cfg.SetDefault("tui.mouse", true)
	cfg.SetDefault("tui.unicode", true)
	cfg.SetDefault("display.mode", "auto")
	cfg.SetDefault("logging.level", "warn")
	cfg.SetDefault("logging.file", "")
	cfg.SetDefault("logging.rotate", "weekly,50MB")
	cfg.SetDefault("logging.keep", "none")
	cfg.SetDefault("cache.enabled", true)
	cfg.SetDefault("cache.ttl", "5m")
	cfg.SetDefault("cache.max_size", "100MB")
	cfg.SetDefault("debug", false)
	cfg.SetDefault("update.auto", false)
	cfg.SetDefault("update.check_interval", "per_invocation")
	cfg.SetDefault("defaults.lang", "auto")
	cfg.SetDefault("defaults.limit", 20)
}

func resolveCLIConfigPath(value string) (string, error) {
	if strings.HasPrefix(value, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		value = filepath.Join(home, value[2:])
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(cliConfigDir(), value)
	}
	ext := filepath.Ext(value)
	if ext == ".yml" || ext == ".yaml" || ext != "" {
		return value, nil
	}
	if _, err := os.Stat(value + ".yml"); err == nil {
		return value + ".yml", nil
	}
	if _, err := os.Stat(value + ".yaml"); err == nil {
		return value + ".yaml", nil
	}
	return value + ".yml", nil
}

func validServerURL(value string) bool {
	parsed, err := url.ParseRequestURI(value)
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Hostname() != "" && parsed.User == nil
}

func recordCLIStart(cfg *viper.Viper) error {
	path := cliLogPath(cfg.GetString("logging.file"))
	level := strings.ToLower(strings.TrimSpace(cfg.GetString("logging.level")))
	if level != "debug" && level != "info" && level != "warn" && level != "error" {
		return fmt.Errorf("logging.level must be debug, info, warn, or error")
	}
	if _, err := parseCLILogRotation(cfg.GetString("logging.rotate")); err != nil {
		return err
	}
	if _, err := parseCLILogRetention(cfg.GetString("logging.keep")); err != nil {
		return err
	}
	if logLevelRank(level) > logLevelRank("info") {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("create CLI log directory: %w", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
			return fmt.Errorf("secure CLI log directory: %w", err)
		}
	}
	line := fmt.Sprintf("%s level=info event=cli.command_started version=%q\n", time.Now().UTC().Format(time.RFC3339), Version)
	return appendCLILog(path, []byte(line), cfg.GetString("logging.rotate"), cfg.GetString("logging.keep"))
}

func validateCLIUpdateSettings(cfg *viper.Viper) error {
	if cfg.GetString("update.check_interval") != "per_invocation" {
		return fmt.Errorf("update.check_interval must be per_invocation")
	}
	return nil
}

func validateCLIOutputSettings(cfg *viper.Viper) error {
	format := cfg.GetString("output.format")
	if format != "table" && format != "json" && format != "plain" {
		return fmt.Errorf("output.format must be table, json, or plain")
	}
	pager := cfg.GetString("output.pager")
	if pager != "auto" && pager != "always" && pager != "never" {
		return fmt.Errorf("output.pager must be auto, always, or never")
	}
	color := strings.TrimSpace(cfg.GetString("output.color"))
	if color != "" && !strings.EqualFold(color, "auto") {
		if _, err := config.ParseBool(color, false); err != nil {
			profileOutput, _ := cfg.GetStringMap("output")["color"]
			profileColor := strings.TrimSpace(fmt.Sprint(profileOutput))
			if profileColor != "" && !strings.EqualFold(profileColor, "auto") {
				if _, profileErr := config.ParseBool(profileColor, false); profileErr == nil {
					slog.Warn("invalid color environment override; using profile setting", "key", "TIMEZONES_OUTPUT_COLOR")
					cfg.Set("output.color", profileOutput)
					return nil
				}
			}
			slog.Warn("invalid color setting, using automatic detection", "key", "output.color")
			cfg.Set("output.color", "auto")
		}
	}
	return nil
}

func logLevelRank(level string) int {
	switch level {
	case "debug":
		return 0
	case "info":
		return 1
	case "warn":
		return 2
	default:
		return 3
	}
}
