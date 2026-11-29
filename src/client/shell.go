package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var clientCompletionCommands = []string{
	"list", "search", "get", "current", "utc", "offset", "abbr", "value",
	"random", "stats", "count", "token",
}

var clientCompletionFlags = []string{
	"--help", "--version", "--config", "--server", "--token", "--token-file",
	"--lang", "--output", "--color", "--limit", "--debug", "--shell", "--update",
	"--page", "--utc-offset", "--isdst",
}

func runShellCommand(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		binary := filepath.Base(os.Args[0])
		fmt.Fprintln(os.Stdout, cliTextFormat(cliLanguage(), "shell_help_title", map[string]string{"binary": binary}))
		fmt.Fprintln(os.Stdout, cliText(cliLanguage(), "shell_help_completions"))
		fmt.Fprintln(os.Stdout, cliText(cliLanguage(), "shell_help_init"))
		return nil
	}
	shell := detectClientShell()
	if len(args) > 1 {
		shell = strings.ToLower(args[1])
	}
	binary := filepath.Base(os.Args[0])
	switch args[0] {
	case "init":
		switch shell {
		case "bash", "zsh":
			fmt.Printf("source <(%s --shell completions %s)\n", binary, shell)
		case "fish":
			fmt.Printf("%s --shell completions fish | source\n", binary)
		case "sh", "dash", "ksh":
			fmt.Println(cliTextFormat(cliLanguage(), "shell_noop_comment", map[string]string{"binary": binary, "shell": shell}))
		case "powershell", "pwsh":
			fmt.Printf("Invoke-Expression (& %s --shell completions powershell)\n", binary)
		default:
			return unsupportedClientShell(shell)
		}
		return nil
	case "completions":
		if shell == "sh" || shell == "dash" || shell == "ksh" {
			return &commandError{code: 2, message: cliTextFormat(cliLanguage(), "error_no_completion_shell", map[string]string{"shell": shell})}
		}
		return printShellCompletions(shell, binary)
	default:
		return &commandError{code: 2, message: cliText(cliLanguage(), "shell_usage")}
	}
}

func detectClientShell() string {
	shell := filepath.Base(os.Getenv("SHELL"))
	if shell == "." || shell == string(filepath.Separator) || shell == "" {
		return "bash"
	}
	return strings.ToLower(shell)
}

func unsupportedClientShell(shell string) error {
	return &commandError{code: 2, message: cliTextFormat(cliLanguage(), "error_unsupported_shell", map[string]string{"shell": shell})}
}

func printShellCompletions(shell, binary string) error {
	switch strings.ToLower(shell) {
	case "bash":
		printBashCompletions(binary)
	case "zsh":
		printZshCompletions(binary)
	case "fish":
		printFishCompletions(binary)
	case "powershell", "pwsh":
		printPowerShellCompletions(binary)
	case "sh", "dash", "ksh":
		return &commandError{code: 2, message: cliTextFormat(cliLanguage(), "error_no_completion_shell", map[string]string{"shell": shell})}
	default:
		return unsupportedClientShell(shell)
	}
	return nil
}

func printBashCompletions(binary string) {
	name := strings.ReplaceAll(binary, "-", "_")
	words := strings.Join(append(append([]string{}, clientCompletionCommands...), clientCompletionFlags...), " ")
	fmt.Printf(`_%s_completion() {
  local cur prev words
  COMPREPLY=()
  cur="${COMP_WORDS[COMP_CWORD]}"
  prev="${COMP_WORDS[COMP_CWORD-1]}"
  if [[ ${COMP_CWORD} -eq 1 ]]; then
    COMPREPLY=( $(compgen -W '%s' -- "$cur") )
  elif [[ "${COMP_WORDS[1]}" == "token" && ${COMP_CWORD} -eq 2 ]]; then
    COMPREPLY=( $(compgen -W 'create issue list rename reveal revoke rotate' -- "$cur") )
  elif [[ "${COMP_WORDS[1]}" == "list" ]]; then
    COMPREPLY=( $(compgen -W '--page --utc-offset --isdst --limit --output --color --help' -- "$cur") )
  fi
}
complete -F _%s_completion %s
`, name, words, name, binary)
}

func printZshCompletions(binary string) {
	name := strings.ReplaceAll(binary, "-", "_")
	commands := strings.Join(clientCompletionCommands, " ")
	flags := strings.Join(clientCompletionFlags, " ")
	fmt.Printf(`#compdef %s
_%s() {
  local -a commands flags token_commands
  commands=(%s)
  flags=(%s)
  token_commands=(create issue list rename reveal revoke rotate)
  if (( CURRENT == 2 )); then
    compadd -- $commands $flags
  elif [[ $words[2] == token && CURRENT == 3 ]]; then
    compadd -- $token_commands
  elif [[ $words[2] == list ]]; then
    compadd -- --page --utc-offset --isdst --limit --output --color
  fi
}
_%s "$@"
`, binary, name, commands, flags, name)
}

func printFishCompletions(binary string) {
	for _, command := range clientCompletionCommands {
		fmt.Printf("complete -c %s -f -a %s\n", binary, command)
	}
	for _, flag := range clientCompletionFlags {
		fmt.Printf("complete -c %s -l %s\n", binary, strings.TrimPrefix(flag, "--"))
	}
	for _, command := range []string{"create", "issue", "list", "rename", "reveal", "revoke", "rotate"} {
		fmt.Printf("complete -c %s -n '__fish_seen_subcommand_from token' -f -a %s\n", binary, command)
	}
	for _, flag := range []string{"page", "utc-offset", "isdst"} {
		fmt.Printf("complete -c %s -n '__fish_seen_subcommand_from list' -l %s -r\n", binary, flag)
	}
}

func printPowerShellCompletions(binary string) {
	commands := strings.Join(clientCompletionCommands, " ")
	flags := strings.Join(clientCompletionFlags, " ")
	values := commands + " " + flags + " create issue rename reveal revoke rotate"
	fmt.Printf("Register-ArgumentCompleter -CommandName '%s' -ScriptBlock { param($wordToComplete) '%s' -split ' ' | Where-Object { $_ -like \"$wordToComplete*\" } }\n", binary, values)
}
