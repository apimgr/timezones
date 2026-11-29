package app

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/apimgr/timezones/src/config"
)

func TestNormalizeCLIBaseURL(t *testing.T) {
	tests := []struct {
		input string
		want  string
		bad   bool
	}{
		{input: "", want: "/"},
		{input: "/", want: "/"},
		{input: "/myproject/", want: "/myproject"},
		{input: "/api/v2", want: "/api/v2"},
		{input: "/bad path", bad: true},
		{input: "//example", bad: true},
		{input: "/../private", bad: true},
		{input: "/search?q=x", bad: true},
	}
	for _, test := range tests {
		got, err := normalizeCLIBaseURL(test.input)
		if test.bad {
			if err == nil {
				t.Errorf("normalizeCLIBaseURL(%q) = %q, nil; want error", test.input, got)
			}
			continue
		}
		if err != nil || got != test.want {
			t.Errorf("normalizeCLIBaseURL(%q) = %q, %v; want %q", test.input, got, err, test.want)
		}
	}
}

func TestApplyRuntimeBaseURL(t *testing.T) {
	cfg := config.DefaultConfig()
	if err := applyRuntimeBaseURL(cfg, "/project"); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.BaseURL != "/project" || nestedConfigString(cfg.Values, "server", "baseurl") != "/project" {
		t.Fatalf("base URL was not applied to the merged config: server=%q values=%q", cfg.Server.BaseURL, nestedConfigString(cfg.Values, "server", "baseurl"))
	}
	if err := applyRuntimeBaseURL(cfg, "/../unsafe"); err == nil {
		t.Fatal("unsafe base URL was accepted")
	}
}

func TestConfigureCLIOutputLanguageAndColor(t *testing.T) {
	t.Setenv("TIMEZONES_LANG", "")
	t.Setenv("LANG", "fr_FR.UTF-8")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("NO_COLOR", "1")
	if err := configureCLIOutput(Config{Language: "auto", Color: "auto"}); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("TIMEZONES_LANG"); got != "fr" {
		t.Fatalf("resolved output language = %q, want fr", got)
	}
	if outputColor {
		t.Fatal("automatic color remained enabled with NO_COLOR")
	}
	if err := configureCLIOutput(Config{Language: "fr", Color: "yes"}); err != nil {
		t.Fatal(err)
	}
	if !outputColor {
		t.Fatal("explicit color yes did not override NO_COLOR")
	}
	t.Setenv("TERM", "dumb")
	if err := configureCLIOutput(Config{Language: "en", Color: "yes"}); err != nil {
		t.Fatal(err)
	}
	if !outputColor {
		t.Fatal("explicit color yes did not override TERM=dumb")
	}
}

func TestConfigureOutputColorPrecedence(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("TERM", "dumb")
	t.Setenv("TIMEZONES_OUTPUT_COLOR", "no")
	if err := configureOutputColor("auto", "yes"); err != nil {
		t.Fatal(err)
	}
	if outputColor {
		t.Fatal("project color environment did not override config")
	}
	t.Setenv("TIMEZONES_OUTPUT_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	if err := configureOutputColor("auto", "yes"); err != nil {
		t.Fatal(err)
	}
	if !outputColor {
		t.Fatal("config color yes did not override NO_COLOR")
	}
	t.Setenv("TERM", "dumb")
	if err := configureOutputColor("auto", "yes"); err != nil {
		t.Fatal(err)
	}
	if outputColor {
		t.Fatal("config color yes overrode TERM=dumb")
	}
	if err := configureOutputColor("no", "yes"); err != nil {
		t.Fatal(err)
	}
	if outputColor {
		t.Fatal("CLI color no did not override config")
	}
}

func TestRunServerShellCompletionsAndInit(t *testing.T) {
	previousArgs, previousStdout := os.Args, os.Stdout
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Args = []string{"timezones"}
	os.Stdout = writeEnd
	if err := runServerShell("completions bash"); err != nil {
		t.Fatal(err)
	}
	_ = writeEnd.Close()
	os.Stdout = previousStdout
	os.Args = previousArgs
	output, err := io.ReadAll(readEnd)
	_ = readEnd.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(output, []byte("complete -F")) || !bytes.Contains(output, []byte("--baseurl")) {
		t.Fatalf("bash completion output is incomplete: %s", output)
	}
	readEnd, writeEnd, err = os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Args = []string{"timezones"}
	os.Stdout = writeEnd
	if err := runServerShell("init fish"); err != nil {
		t.Fatal(err)
	}
	_ = writeEnd.Close()
	os.Stdout = previousStdout
	os.Args = previousArgs
	output, err = io.ReadAll(readEnd)
	_ = readEnd.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), "timezones --shell completions fish | source") {
		t.Fatalf("fish init output = %q", output)
	}
}

func TestServerShellRejectsUnsafeExecutableNames(t *testing.T) {
	for _, binary := range []string{"timezones", "renamed-server", "timezones-cli.1"} {
		if err := validateServerBinaryName(binary); err != nil {
			t.Errorf("validateServerBinaryName(%q): %v", binary, err)
		}
	}
	for _, binary := range []string{"bad name", "bad;name", "bad'quote", "$(touch-owned-file)", "`command`"} {
		if err := validateServerBinaryName(binary); err == nil {
			t.Errorf("validateServerBinaryName(%q) accepted shell metacharacters", binary)
		}
	}
}
