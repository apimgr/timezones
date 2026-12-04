package main

import (
	"reflect"
	"testing"
)

func TestParseConfigMapsFlagsAndBuildMetadata(t *testing.T) {
	cfg, err := parseConfig([]string{
		"--port=8088", "--address=127.0.0.1", "--config=/config", "--data=/data",
		"--cache=/cache", "--log=/logs", "--backup=/backup", "--pid=/run/timezones.pid",
		"--baseurl=/tz", "--version", "--status", "--show-config", "--help", "--i2p",
		"--shell=completions", "--color=on", "--lang=fr", "--daemon",
		"--service=restart", "--maintenance=backup", "--mode=production", "--debug",
		"--update", "--", "backup.tar.gz",
	})
	if err != nil {
		t.Fatalf("parseConfig returned error: %v", err)
	}
	if cfg.Build.Version != Version || cfg.Build.CommitID != CommitID || cfg.Build.BuildDate != BuildDate || cfg.Build.BuildEpoch != BuildEpoch || cfg.Build.OfficialSite != OfficialSite {
		t.Fatalf("build metadata = %#v", cfg.Build)
	}
	if cfg.Port != "8088" || cfg.Address != "127.0.0.1" || cfg.ConfigDir != "/config" || cfg.DataDir != "/data" || cfg.CacheDir != "/cache" || cfg.LogsDir != "/logs" || cfg.BackupDir != "/backup" || cfg.PIDFile != "/run/timezones.pid" || cfg.BaseURL != "/tz" {
		t.Fatalf("directory and listener options = %#v", cfg)
	}
	if !cfg.ShowVersion || !cfg.ShowStatus || !cfg.ShowConfig || !cfg.ShowHelp || cfg.I2P != "true" || cfg.Service != "restart" || cfg.Maintenance != "backup" || cfg.Mode != "production" || !cfg.Debug || !cfg.DebugSet || cfg.UpdateCommand != "true" || !cfg.Daemon || cfg.Color != "on" || cfg.Language != "fr" || cfg.Shell != "completions" {
		t.Fatalf("command options = %#v", cfg)
	}
	if !reflect.DeepEqual(cfg.Args, []string{"backup.tar.gz"}) {
		t.Fatalf("positional arguments = %#v", cfg.Args)
	}
}

func TestParseConfigPreservesConfigDirectoryAndParsesShowConfig(t *testing.T) {
	cfg, err := parseConfig([]string{"--config", "/etc/timezones", "--show-config"})
	if err != nil {
		t.Fatalf("parseConfig returned error: %v", err)
	}
	if cfg.ConfigDir != "/etc/timezones" || !cfg.ShowConfig {
		t.Fatalf("config options = dir %q show-config %t", cfg.ConfigDir, cfg.ShowConfig)
	}
}

func TestBareConfigFlagPrintsMergedConfiguration(t *testing.T) {
	for _, args := range [][]string{{"--config"}, {"--config", "--debug"}} {
		cfg, err := parseConfig(args)
		if err != nil {
			t.Fatalf("parseConfig(%q) error = %v", args, err)
		}
		if !cfg.ShowConfig {
			t.Errorf("parseConfig(%q) ShowConfig = false", args)
		}
	}
}

func TestParseConfigSupportsOnlyHelpAndVersionShortFlags(t *testing.T) {
	cfg, err := parseConfig([]string{"-h", "-v"})
	if err != nil {
		t.Fatalf("parseConfig returned error: %v", err)
	}
	if !cfg.ShowHelp || !cfg.ShowVersion {
		t.Fatalf("short help/version flags = help %v version %v", cfg.ShowHelp, cfg.ShowVersion)
	}
	for _, arg := range []string{"-p", "-m", "-d", "-port", "-version"} {
		if _, err := parseConfig([]string{arg}); err == nil {
			t.Errorf("parseConfig unexpectedly accepted noncanonical short flag %q", arg)
		}
	}
}

func TestParseConfigAcceptsNegativeFlagValue(t *testing.T) {
	if _, err := parseConfig([]string{"--port", "-1"}); err != nil {
		t.Fatalf("parseConfig should accept a value for --port before runtime validation: %v", err)
	}
}

func TestParseConfigTracksExplicitDebugFalse(t *testing.T) {
	cfg, err := parseConfig([]string{"--debug=false"})
	if err != nil {
		t.Fatalf("parseConfig returned error: %v", err)
	}
	if cfg.Debug || !cfg.DebugSet {
		t.Fatalf("debug flag = value %v, set %v; want false, true", cfg.Debug, cfg.DebugSet)
	}
}

func TestParseConfigTracksExplicitDaemonFalse(t *testing.T) {
	cfg, err := parseConfig([]string{"--daemon=false"})
	if err != nil {
		t.Fatalf("parseConfig returned error: %v", err)
	}
	if cfg.Daemon || !cfg.DaemonSet {
		t.Fatalf("daemon flag = value %v, set %v; want false, true", cfg.Daemon, cfg.DaemonSet)
	}
}

func TestParseConfigAcceptsServiceValuesBeginningWithDashes(t *testing.T) {
	for _, value := range []string{"--install", "--uninstall", "--disable", "--help"} {
		cfg, err := parseConfig([]string{"--service", value})
		if err != nil {
			t.Errorf("parseConfig(--service %s) returned error: %v", value, err)
			continue
		}
		if cfg.Service != value {
			t.Errorf("parseConfig(--service %s) returned service=%q", value, cfg.Service)
		}
	}
}

func TestParseConfigRejectsUnknownFlags(t *testing.T) {
	if _, err := parseConfig([]string{"--unknown"}); err == nil {
		t.Fatal("parseConfig accepted an unknown flag")
	}
}
