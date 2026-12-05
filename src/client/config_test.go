package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func TestResolveCLIConfigPath(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"profile", filepath.Join(cliConfigDir(), "profile.yml")},
		{"nested/profile.yaml", filepath.Join(cliConfigDir(), "nested", "profile.yaml")},
	}
	for _, test := range cases {
		got, err := resolveCLIConfigPath(test.input)
		if err != nil {
			t.Fatalf("resolveCLIConfigPath(%q): %v", test.input, err)
		}
		if got != test.want {
			t.Errorf("resolveCLIConfigPath(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}

func TestValidServerURL(t *testing.T) {
	for _, value := range []string{"https://example.com", "http://localhost:8080/api"} {
		if !validServerURL(value) {
			t.Errorf("validServerURL(%q) = false", value)
		}
	}
	for _, value := range []string{"", "example.com", "file:///tmp/test", "https://user:secret@example.com", "https://"} {
		if validServerURL(value) {
			t.Errorf("validServerURL(%q) = true", value)
		}
	}
}

func TestCLIConfigDefaultsMatchSpecification(t *testing.T) {
	cfg := viper.New()
	setCLIDefaults(cfg)
	want := map[string]any{
		"output.format":         "table",
		"output.emoji":          true,
		"output.verbose":        false,
		"output.pager":          "auto",
		"tui.enabled":           true,
		"tui.theme":             "dark",
		"tui.mouse":             true,
		"tui.unicode":           true,
		"logging.level":         "warn",
		"logging.file":          "",
		"logging.rotate":        "weekly,50MB",
		"logging.keep":          "none",
		"update.auto":           false,
		"update.check_interval": "per_invocation",
	}
	for key, expected := range want {
		if got := cfg.Get(key); got != expected {
			t.Errorf("default %s = %#v, want %#v", key, got, expected)
		}
	}
}

func TestCLIOutputVerboseCanBeConfiguredFromEnvironment(t *testing.T) {
	t.Setenv("TIMEZONES_OUTPUT_VERBOSE", "true")
	cfg := viper.New()
	setCLIDefaults(cfg)
	cfg.SetEnvPrefix("TIMEZONES")
	cfg.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	cfg.AutomaticEnv()
	if !cfg.GetBool("output.verbose") {
		t.Fatal("TIMEZONES_OUTPUT_VERBOSE did not enable verbose request details")
	}
}

func TestValidateCLIUpdateSettings(t *testing.T) {
	cfg := viper.New()
	setCLIDefaults(cfg)
	if err := validateCLIUpdateSettings(cfg); err != nil {
		t.Fatalf("default update settings rejected: %v", err)
	}
	for key, value := range map[string]string{"update.check_interval": "daily"} {
		cfg.Set(key, value)
		if err := validateCLIUpdateSettings(cfg); err == nil {
			t.Errorf("invalid setting %s=%q was accepted", key, value)
		}
		cfg.Set(key, "per_invocation")
	}
	cfg.Set("update.channel", "beta")
	if err := validateCLIUpdateSettings(cfg); err != nil {
		t.Fatalf("server-selected update channel should be ignored by CLI settings: %v", err)
	}
}

func TestValidateCLIOutputSettings(t *testing.T) {
	cfg := viper.New()
	setCLIDefaults(cfg)
	if err := validateCLIOutputSettings(cfg); err != nil {
		t.Fatalf("default output settings rejected: %v", err)
	}
	cfg.Set("output.format", "yaml")
	if err := validateCLIOutputSettings(cfg); err == nil {
		t.Fatal("unsupported output format was accepted")
	}
	cfg.Set("output.format", "json")
	cfg.Set("output.pager", "sometimes")
	if err := validateCLIOutputSettings(cfg); err == nil {
		t.Fatal("unsupported pager mode was accepted")
	}
	cfg.Set("output.pager", "auto")
	cfg.Set("output.color", "invalid")
	if err := validateCLIOutputSettings(cfg); err != nil || cfg.GetString("output.color") != "auto" {
		t.Fatalf("invalid color did not fall back to auto: color=%q err=%v", cfg.GetString("output.color"), err)
	}
}

func TestInvalidColorEnvironmentFallsThroughToProfile(t *testing.T) {
	cfg := viper.New()
	setCLIDefaults(cfg)
	cfg.Set("output.color", "on")
	cfg.SetEnvPrefix("TIMEZONES")
	cfg.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	cfg.AutomaticEnv()
	t.Setenv("TIMEZONES_OUTPUT_COLOR", "invalid")
	if err := validateCLIOutputSettings(cfg); err != nil {
		t.Fatal(err)
	}
	if got := cfg.GetString("output.color"); got != "on" {
		t.Fatalf("invalid environment override replaced profile color: %q", got)
	}
}
