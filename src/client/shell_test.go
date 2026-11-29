package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestShellCommands(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
		bad  bool
	}{
		{name: "empty help", args: nil, want: "Shell integration"},
		{name: "explicit help", args: []string{"--help"}, want: "completions"},
		{name: "bash init", args: []string{"init", "bash"}, want: "source <("},
		{name: "fish init", args: []string{"init", "fish"}, want: "| source"},
		{name: "unsupported init", args: []string{"init", "unknown"}, bad: true},
		{name: "bash completions", args: []string{"completions", "bash"}, want: "complete -F"},
		{name: "zsh completions", args: []string{"completions", "zsh"}, want: "#compdef"},
		{name: "fish completions", args: []string{"completions", "fish"}, want: "complete -c"},
		{name: "POSIX completions", args: []string{"completions", "sh"}, bad: true},
		{name: "PowerShell completions", args: []string{"completions", "powershell"}, want: "Register-ArgumentCompleter"},
		{name: "unknown action", args: []string{"unknown"}, bad: true},
		{name: "unsupported completions", args: []string{"completions", "unknown"}, bad: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			output, err := captureShellOutput(t, func() error { return runShellCommand(test.args) })
			if (err != nil) != test.bad {
				t.Fatalf("runShellCommand(%v) error = %v, want error %t", test.args, err, test.bad)
			}
			if test.want != "" && !strings.Contains(output, test.want) {
				t.Fatalf("runShellCommand(%v) output %q does not contain %q", test.args, output, test.want)
			}
		})
	}
}

func TestShellFlagUsesDocumentedActionSyntax(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{name: "completion action", args: []string{"--shell", "completions", "bash"}, want: "complete -F"},
		{name: "init action", args: []string{"--shell", "init", "sh"}, want: "# "},
		{name: "shell help", args: []string{"--shell", "--help"}, want: "--shell completions [SHELL]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := newRootCommand()
			root.SetArgs(test.args)
			output, err := captureShellOutput(t, root.Execute)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if !strings.Contains(output, test.want) {
				t.Fatalf("Execute() output %q does not contain %q", output, test.want)
			}
		})
	}
}

func captureShellOutput(t *testing.T, run func() error) (string, error) {
	t.Helper()
	previous := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	result := run()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = previous
	output, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(output), result
}
