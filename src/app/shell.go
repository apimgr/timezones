package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/apimgr/timezones/src/common/i18n"
)

var serverCompletionFlags = []string{
	"--help", "--version", "--show-config", "--mode", "--config", "--data", "--cache", "--log", "--backup", "--pid",
	"--address", "--port", "--baseurl", "--status", "--service", "--daemon", "--debug", "--i2p",
	"--maintenance", "--update", "--shell", "--color", "--lang",
}

var safeServerBinaryName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]*$`)

func runServerShell(action string) error {
	binary := filepath.Base(os.Args[0])
	if err := validateServerBinaryName(binary); err != nil {
		return err
	}
	parts := strings.Fields(action)
	if len(parts) == 0 || parts[0] == "true" || parts[0] == "--help" || parts[0] == "help" {
		fmt.Printf("%s\n%s\n%s\n",
			i18n.TranslateFormat(serverLanguage(), "server_cli.shell_help_title", map[string]string{"binary": binary}),
			i18n.Translate(serverLanguage(), "server_cli.shell_help_completions"),
			i18n.Translate(serverLanguage(), "server_cli.shell_help_init"))
		return nil
	}
	shell := detectServerShell()
	if len(parts) > 1 {
		shell = strings.ToLower(parts[1])
	}
	switch parts[0] {
	case "init":
		switch shell {
		case "bash", "zsh":
			fmt.Printf("source <(%s --shell completions %s)\n", binary, shell)
		case "fish":
			fmt.Printf("%s --shell completions fish | source\n", binary)
		case "sh", "dash", "ksh":
			fmt.Println(i18n.TranslateFormat(serverLanguage(), "server_cli.shell_noop_comment", map[string]string{"binary": binary, "shell": shell}))
		case "powershell", "pwsh":
			fmt.Printf("Invoke-Expression (& %s --shell completions powershell)\n", binary)
		default:
			return unsupportedServerShell(shell)
		}
		return nil
	case "completions":
		if shell == "sh" || shell == "dash" || shell == "ksh" {
			return errors.New(i18n.TranslateFormat(serverLanguage(), "server_cli.error_no_completion_shell", map[string]string{"shell": shell}))
		}
		return printServerCompletions(shell, binary)
	default:
		return errors.New(i18n.Translate(serverLanguage(), "server_cli.shell_usage"))
	}
}

func serverLanguage() string {
	language := strings.ToLower(strings.TrimSpace(os.Getenv("TIMEZONES_LANG")))
	if language == "" {
		language = strings.ToLower(strings.TrimSpace(os.Getenv("LANG")))
		language = strings.SplitN(strings.SplitN(language, ".", 2)[0], "_", 2)[0]
	}
	if !i18n.IsSupported(language) {
		return "en"
	}
	return language
}

func detectServerShell() string {
	if runtime.GOOS == "windows" && os.Getenv("PSModulePath") != "" {
		return "powershell"
	}
	shell := filepath.Base(os.Getenv("SHELL"))
	if shell == "." || shell == string(filepath.Separator) || shell == "" {
		return "bash"
	}
	return strings.ToLower(shell)
}

func unsupportedServerShell(shell string) error {
	return errors.New(i18n.TranslateFormat(serverLanguage(), "server_cli.error_unsupported_shell", map[string]string{"shell": shell}))
}

func validateServerBinaryName(binary string) error {
	if !safeServerBinaryName.MatchString(binary) {
		return fmt.Errorf("unsafe executable name %q for shell integration", binary)
	}
	return nil
}

func printServerCompletions(shell, binary string) error {
	if err := validateServerBinaryName(binary); err != nil {
		return err
	}
	flags := strings.Join(serverCompletionFlags, " ")
	switch strings.ToLower(shell) {
	case "bash":
		name := strings.ReplaceAll(binary, "-", "_")
		fmt.Printf("_%s_completion() {\n  local cur\n  COMPREPLY=()\n  cur=\"${COMP_WORDS[COMP_CWORD]}\"\n  COMPREPLY=( $(compgen -W '%s' -- \"$cur\") )\n}\ncomplete -F _%s_completion %s\n", name, flags, name, binary)
	case "zsh":
		name := strings.ReplaceAll(binary, "-", "_")
		fmt.Printf("#compdef %s\n_%s() {\n  _arguments '*: :(%s)'\n}\n_%s \"$@\"\n", binary, name, flags, name)
	case "fish":
		for _, flag := range serverCompletionFlags {
			fmt.Printf("complete -c %s -f -l %s\n", binary, strings.TrimPrefix(flag, "--"))
		}
	case "powershell", "pwsh":
		fmt.Printf("Register-ArgumentCompleter -CommandName '%s' -ScriptBlock { param($wordToComplete) '%s' -split ' ' | Where-Object { $_ -like \"$wordToComplete*\" } }\n", binary, flags)
	default:
		return unsupportedServerShell(shell)
	}
	return nil
}
