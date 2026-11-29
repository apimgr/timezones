package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/viper"
	"golang.org/x/term"
)

func runInlineSetup(cfg *viper.Viper, lang string) error {
	reader := bufio.NewReader(os.Stdin)
	fmt.Fprintln(os.Stdout, cliText(lang, "setup_inline_header"))
	server, err := readSetupLine(reader, cliText(lang, "setup_inline_server"))
	if err != nil {
		return &commandError{2, err.Error()}
	}
	server = strings.TrimSpace(server)
	if !validServerURL(server) {
		return &commandError{2, cliText(lang, "tui_setup_invalid_url")}
	}
	fmt.Fprint(os.Stdout, cliText(lang, "setup_inline_token"))
	tokenBytes, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stdout)
	if err != nil {
		return &commandError{2, cliText(lang, "token_confirm_read_error")}
	}
	token := strings.TrimSpace(string(tokenBytes))
	save, err := readSetupChoice(reader, lang, cliText(lang, "setup_inline_save"), true)
	if err != nil {
		return &commandError{2, err.Error()}
	}
	setDefault, err := readSetupChoice(reader, lang, cliText(lang, "setup_inline_default"), false)
	if err != nil {
		return &commandError{2, err.Error()}
	}
	result, ok := testTUIServer(server, cfg, lang, token)().(tuiConnectResult)
	if !ok {
		return &commandError{1, cliText(lang, "invalid_response")}
	}
	if result.err != nil {
		return &commandError{69, cliTextFormat(lang, "tui_setup_failed", map[string]string{"error": result.err.Error()})}
	}
	if err := persistCLISetup(cfg, result.server, result.token, save, setDefault); err != nil {
		return &commandError{73, cliTextFormat(lang, "tui_save_failed", map[string]string{"error": err.Error()})}
	}
	fmt.Fprintln(os.Stdout, cliTextFormat(lang, "setup_inline_connected", map[string]string{"server": result.server, "name": result.serverName, "version": result.version}))
	return nil
}

func readSetupLine(reader *bufio.Reader, prompt string) (string, error) {
	fmt.Fprint(os.Stdout, prompt)
	line, err := reader.ReadString('\n')
	if err != nil && len(line) == 0 {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func readSetupChoice(reader *bufio.Reader, lang, prompt string, defaultValue bool) (bool, error) {
	for {
		answer, err := readSetupLine(reader, prompt)
		if err != nil {
			return false, err
		}
		switch setupYesNo(lang, answer) {
		case "":
			return defaultValue, nil
		case "yes":
			return true, nil
		case "no":
			return false, nil
		default:
			fmt.Fprintln(os.Stdout, cliText(lang, "setup_inline_invalid_answer"))
		}
	}
}

func setupYesNo(lang, answer string) string {
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes", "s", "si", "sí", "o", "oui", "j", "ja", "sì", "نعم":
		return "yes"
	case "n", "no", "non", "nein", "لا":
		return "no"
	default:
		if strings.TrimSpace(answer) == "" {
			return ""
		}
		return "invalid"
	}
}
