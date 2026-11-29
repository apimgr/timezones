package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestPersistCLISetupRespectsSaveAndDefaultOptions(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	defaultPath := filepath.Join(cliConfigDir(), "cli.yml")
	profilePath := filepath.Join(t.TempDir(), "named.yml")
	profile := viper.New()
	profile.SetConfigFile(profilePath)
	profile.SetConfigType("yaml")
	profile.Set("server.primary", "https://existing.example")
	if err := profile.WriteConfigAs(profilePath); err != nil {
		t.Fatal(err)
	}

	if err := persistCLISetup(profile, "https://new.example", "owner-token", false, false); err != nil {
		t.Fatal(err)
	}
	if got := profile.GetString("server.primary"); got != "https://existing.example" {
		t.Fatalf("unsaved server = %q", got)
	}
	if _, err := os.Stat(defaultPath); !os.IsNotExist(err) {
		t.Fatalf("default profile created without the default option: %v", err)
	}

	if err := persistCLISetup(profile, "https://new.example", "owner-token", true, true); err != nil {
		t.Fatal(err)
	}
	if got := profile.GetString("server.primary"); got != "https://new.example" {
		t.Fatalf("saved profile server = %q", got)
	}
	defaultProfile, err := configureCLI("")
	if err != nil {
		t.Fatal(err)
	}
	if got := defaultProfile.GetString("server.primary"); got != "https://new.example" || defaultProfile.GetString("auth.token") != "owner-token" {
		t.Fatalf("default profile values = %q / %q", got, defaultProfile.GetString("auth.token"))
	}
}

func TestSetupYesNoAcceptsLocalizedResponses(t *testing.T) {
	for _, test := range []struct{ lang, input, want string }{
		{"en", "Y", "yes"}, {"es", "sí", "yes"}, {"fr", "oui", "yes"},
		{"de", "ja", "yes"}, {"it", "sì", "yes"}, {"ar", "نعم", "yes"},
		{"en", "N", "no"}, {"es", "no", "no"}, {"fr", "non", "no"}, {"de", "nein", "no"}, {"ar", "لا", "no"},
		{"en", "", ""}, {"en", "maybe", "invalid"},
	} {
		if got := setupYesNo(test.lang, test.input); got != test.want {
			t.Errorf("setupYesNo(%q, %q) = %q, want %q", test.lang, test.input, got, test.want)
		}
	}
}
