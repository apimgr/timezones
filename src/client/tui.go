package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	commonbanner "github.com/apimgr/timezones/src/common/banner"
	"github.com/apimgr/timezones/src/common/theme"
	"github.com/apimgr/timezones/src/timezones"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/spf13/viper"
	"golang.org/x/term"
)

type tuiModel struct {
	cfg          *viper.Viper
	client       *apiClient
	input        textinput.Model
	tokenInput   textinput.Model
	viewport     viewport.Model
	width        int
	height       int
	status       string
	help         bool
	loading      bool
	needsURL     bool
	lang         string
	menu         bool
	selected     int
	command      string
	tokenFocused bool
	saveConfig   bool
	setDefault   bool
}

type interactiveCommand struct {
	name  string
	label string
}

// interactiveCommands follows the server-backed command order shown by CLI help.
var interactiveCommands = []interactiveCommand{
	{name: "abbr", label: "command_abbr"},
	{name: "count", label: "command_count"},
	{name: "current", label: "command_current"},
	{name: "get", label: "command_get"},
	{name: "list", label: "command_list"},
	{name: "offset", label: "command_offset"},
	{name: "random", label: "command_random"},
	{name: "search", label: "command_search"},
	{name: "stats", label: "command_stats"},
	{name: "token create", label: "token_create"},
	{name: "token issue", label: "token_issue"},
	{name: "token list", label: "token_list"},
	{name: "token rename", label: "token_rename"},
	{name: "token reveal", label: "token_reveal"},
	{name: "token revoke", label: "token_revoke"},
	{name: "token rotate", label: "token_rotate"},
	{name: "utc", label: "command_utc"},
	{name: "value", label: "command_value"},
}

func tuiViewInventory() []interactiveCommand { return interactiveCommands }

func guiScreenInventory() []interactiveCommand { return interactiveCommands }

type tuiResult struct {
	data         json.RawMessage
	err          error
	savePrimary  bool
	clearPrimary bool
}

type tuiConnectResult struct {
	server     string
	serverName string
	version    string
	token      string
	tokenKind  string
	client     *apiClient
	err        error
}

func runTUI(client *apiClient, cfg *viper.Viper, lang string) error {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return &commandError{1, "interactive mode requires a terminal; run a command or configure --server"}
	}
	if client == nil {
		model := newTUIModel(nil, cfg, lang)
		model.needsURL = true
		program := tea.NewProgram(model, tuiProgramOptions(cfg)...)
		result, err := program.Run()
		if err != nil {
			return &commandError{1, err.Error()}
		}
		final := result.(tuiModel)
		if final.client == nil {
			return nil
		}
		return runTUI(final.client, cfg, lang)
	}
	model := newTUIModel(client, cfg, lang)
	model.menu = true
	program := tea.NewProgram(model, tuiProgramOptions(cfg)...)
	_, err := program.Run()
	if err != nil {
		return &commandError{1, err.Error()}
	}
	return nil
}

func tuiProgramOptions(cfg *viper.Viper) []tea.ProgramOption {
	options := []tea.ProgramOption{tea.WithAltScreen()}
	if cfg.GetBool("tui.mouse") {
		options = append(options, tea.WithMouseCellMotion())
	}
	return options
}

func newTUIModel(client *apiClient, cfg *viper.Viper, lang string) tuiModel {
	input := textinput.New()
	input.Placeholder = cliText(lang, "tui_query_example")
	input.Prompt = "> "
	input.CharLimit = 128
	input.Width = 50
	input.Focus()
	tokenInput := textinput.New()
	tokenInput.Placeholder = cliText(lang, "setup_token_prompt")
	tokenInput.Prompt = "> "
	tokenInput.CharLimit = 4096
	tokenInput.Width = 50
	tokenInput.EchoMode = textinput.EchoPassword
	tokenInput.SetValue(cfg.GetString("auth.token"))
	tokenInput.Blur()
	if client == nil {
		input.SetValue("https://")
	}
	return tuiModel{
		cfg: cfg, client: client, input: input, tokenInput: tokenInput,
		viewport: viewport.New(80, 20),
		status:   initialTUIStatus(client, lang),
		lang:     lang, saveConfig: true,
	}
}

func (m tuiModel) Init() tea.Cmd { return textinput.Blink }

func (m tuiModel) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if m.width < 20 {
			m.width = 20
		}
		if m.height < 5 {
			m.height = 5
		}
		m.viewport.Width = m.width - 4
		m.viewport.Height = m.height - 7
		if m.viewport.Height < 1 {
			m.viewport.Height = 1
		}
		return m, nil
	case tuiResult:
		m.loading = false
		if msg.err != nil {
			m.status = msg.err.Error()
			return m, nil
		}
		m.status = cliText(m.lang, "tui_results")
		if msg.savePrimary {
			var secret map[string]string
			if json.Unmarshal(msg.data, &secret) == nil && secret["owner_token"] != "" {
				m.cfg.Set("auth.token", secret["owner_token"])
				if err := m.cfg.WriteConfig(); err != nil {
					m.status = cliTextFormat(m.lang, "tui_token_save_failed", map[string]string{"error": err.Error()})
				} else if m.client != nil {
					m.client.token = secret["owner_token"]
				}
			}
		}
		if msg.clearPrimary && m.client != nil && m.cfg.GetString("auth.token") == m.client.token {
			m.cfg.Set("auth.token", "")
			if err := m.cfg.WriteConfig(); err != nil {
				m.status = cliTextFormat(m.lang, "tui_token_clear_failed", map[string]string{"error": err.Error()})
			} else {
				m.client.token = ""
			}
		}
		m.viewport.SetContent(formatTUIResults(msg.data, m.width, m.lang, m.cfg.GetBool("tui.unicode")))
		return m, nil
	case tuiConnectResult:
		m.loading = false
		if msg.err != nil {
			m.status = cliTextFormat(m.lang, "tui_setup_failed", map[string]string{"error": msg.err.Error()})
			return m, nil
		}
		if err := persistCLISetup(m.cfg, msg.server, msg.token, m.saveConfig, m.setDefault); err != nil {
			m.status = cliTextFormat(m.lang, "tui_save_failed", map[string]string{"error": err.Error()})
			return m, nil
		}
		m.client = msg.client
		m.needsURL = false
		m.menu = true
		m.input.SetValue("")
		m.status = fmt.Sprintf("%s — %s %s", cliText(m.lang, "tui_connected"), msg.serverName, msg.version)
		if msg.tokenKind != "" {
			m.status = cliTextFormat(m.lang, "setup_auth_kind", map[string]string{"kind": msg.tokenKind})
		}
		return m, nil
	case tea.KeyMsg:
		if m.needsURL && msg.String() == "ctrl+s" {
			m.saveConfig = !m.saveConfig
			return m, nil
		}
		if m.needsURL && msg.String() == "ctrl+d" {
			m.setDefault = !m.setDefault
			return m, nil
		}
		if m.needsURL && msg.String() == "tab" {
			m.tokenFocused = !m.tokenFocused
			if m.tokenFocused {
				m.input.Blur()
				m.tokenInput.Focus()
			} else {
				m.tokenInput.Blur()
				m.input.Focus()
			}
			return m, nil
		}
		if m.menu && !m.needsURL {
			switch msg.String() {
			case "ctrl+c", "q":
				return m, tea.Quit
			case "up", "k":
				m.selected = (m.selected + len(tuiViewInventory()) - 1) % len(tuiViewInventory())
				return m, nil
			case "down", "j":
				m.selected = (m.selected + 1) % len(tuiViewInventory())
				return m, nil
			case "enter":
				m.command = tuiViewInventory()[m.selected].name
				m.menu = false
				m.input.SetValue("")
				m.input.Placeholder = cliText(m.lang, "tui_query_example")
				if m.command == "list" {
					m.input.Placeholder = cliText(m.lang, "tui_list_options")
				}
				return m, nil
			}
		}
		switch msg.String() {
		case "ctrl+c", "q":
			if (!m.input.Focused() && !m.tokenInput.Focused()) || (m.input.Value() == "" && m.tokenInput.Value() == "") {
				return m, tea.Quit
			}
		case "?":
			m.help = !m.help
			return m, nil
		case "esc":
			if m.command != "" && !m.needsURL {
				m.command = ""
				m.menu = true
				m.input.SetValue("")
				m.input.Placeholder = cliText(m.lang, "tui_query_example")
				return m, nil
			}
		case "enter":
			if m.needsURL {
				server := strings.TrimSpace(m.input.Value())
				if !validServerURL(server) {
					m.status = cliText(m.lang, "tui_setup_invalid_url")
					return m, nil
				}
				m.loading = true
				m.status = cliText(m.lang, "tui_test_connection")
				return m, testTUIServer(server, m.cfg, m.lang, strings.TrimSpace(m.tokenInput.Value()))
			}
			query := strings.TrimSpace(m.command + " " + m.input.Value())
			if m.command == "" {
				m.status = cliText(m.lang, "tui_menu_required")
				m.menu = true
				return m, nil
			}
			if query == "" || m.client == nil {
				return m, nil
			}
			m.loading = true
			m.status = cliText(m.lang, "tui_searching")
			return m, runTUIRequest(m.client, query, m.lang)
		case "up", "k":
			m.viewport.ScrollUp(1)
			return m, nil
		case "down", "j":
			m.viewport.ScrollDown(1)
			return m, nil
		}
	}
	var cmd tea.Cmd
	if m.needsURL && m.tokenFocused {
		m.tokenInput, cmd = m.tokenInput.Update(message)
	} else {
		m.input, cmd = m.input.Update(message)
	}
	m.viewport, _ = m.viewport.Update(message)
	return m, cmd
}

func (m tuiModel) View() string {
	palette := theme.GetTerminalPalette(m.cfg.GetString("tui.theme"))
	styles := stylesFromTerminalPalette(palette)
	title := strings.TrimSuffix(commonbanner.Render(cliStartupBanner(m.cfg, m.client)), "\n")
	if m.menu && !m.needsURL {
		lines := []string{title, "", cliText(m.lang, "tui_menu_title")}
		visible := m.height - 7
		if visible < 3 {
			visible = 3
		}
		start := 0
		if m.selected >= visible {
			start = m.selected - visible + 1
		}
		end := start + visible
		if end > len(tuiViewInventory()) {
			end = len(tuiViewInventory())
		}
		for i := start; i < end; i++ {
			command := tuiViewInventory()[i]
			prefix := "  "
			if i == m.selected {
				prefix = tuiSelectionMarker(m.cfg.GetBool("tui.unicode"))
			}
			lines = append(lines, prefix+cliText(m.lang, command.label))
		}
		lines = append(lines, "", styles.status.Render(m.status))
		if m.help {
			lines = append(lines, cliText(m.lang, "tui_menu_help"))
		}
		lines = append(lines, "", cliText(m.lang, "tui_footer"))
		return strings.Join(lines, "\n")
	}
	inputLabel := "Search timezone"
	if m.needsURL {
		inputLabel = cliText(m.lang, "tui_server_prompt")
	} else {
		inputLabel = cliTextFormat(m.lang, "tui_command_prompt", map[string]string{"command": m.command})
	}
	status := m.status
	if m.loading {
		status = cliText(m.lang, "tui_searching")
	}
	inputView := m.input.View()
	if m.needsURL {
		inputView += "\n" + cliText(m.lang, "setup_token_prompt") + "\n" + m.tokenInput.View() + "\n" + cliText(m.lang, "setup_token_tab_help")
		saveMark, defaultMark := "[ ]", "[ ]"
		if m.saveConfig {
			saveMark = "[x]"
		}
		if m.setDefault {
			defaultMark = "[x]"
		}
		inputView += fmt.Sprintf("\n%s %s (Ctrl+S)\n%s %s (Ctrl+D)", saveMark, cliText(m.lang, "gui_save_config"), defaultMark, cliText(m.lang, "gui_set_default"))
	}
	body := fmt.Sprintf("%s\n\n%s\n%s\n\n%s\n\n%s", title, inputLabel, inputView, m.viewport.View(), styles.status.Render(status))
	if m.help {
		body += "\n\n" + cliText(m.lang, "tui_help_search") + " " + cliText(m.lang, "tui_help_tokens") + " " + cliText(m.lang, "tui_help_suffix")
	} else {
		body += "\n\n" + cliText(m.lang, "tui_footer")
	}
	return body
}

func initialTUIStatus(client *apiClient, lang string) string {
	if client == nil {
		return cliText(lang, "tui_setup_status")
	}
	return cliText(lang, "tui_search_status")
}

func runTUIRequest(client *apiClient, input, lang string) tea.Cmd {
	return func() tea.Msg {
		query := strings.TrimSpace(input)
		fields := strings.Fields(query)
		command := "search"
		argument := query
		if len(fields) > 0 {
			switch fields[0] {
			case "list", "random", "stats", "count", "get", "current", "utc", "offset", "abbr", "value", "search", "token":
				command = fields[0]
				argument = strings.TrimSpace(strings.TrimPrefix(query, fields[0]))
			}
		}
		path := "/timezones/search"
		params := url.Values{"q": {argument}, "limit": {"20"}}
		method := "GET"
		var payload any
		savePrimary := false
		clearPrimary := false
		switch command {
		case "list":
			var err error
			params, err = tuiListQuery(fields[1:], lang)
			if err != nil {
				return tuiResult{err: err}
			}
			path = "/timezones"
		case "random":
			path, params = "/timezones/random", nil
		case "stats":
			path, params = "/stats", nil
		case "count":
			path, params = "/count", nil
		case "get", "utc":
			path, params = "/timezones/utc/"+url.PathEscape(argument), nil
		case "current":
			path, params = "/timezones/current/"+url.PathEscape(argument), nil
		case "offset":
			path, params = "/timezones/offset/"+url.PathEscape(argument), nil
		case "abbr":
			path, params = "/timezones/abbr/"+url.PathEscape(argument), nil
		case "value":
			path, params = "/timezones/value/"+url.PathEscape(argument), nil
		case "token":
			path, params, method, payload, savePrimary, clearPrimary = tuiTokenRequest(fields)
			if path == "" {
				return tuiResult{err: fmt.Errorf("%s", cliText(lang, "token_syntax"))}
			}
		}
		if argument == "" && (command == "search" || command == "get" || command == "utc" || command == "current" || command == "offset" || command == "abbr" || command == "value") {
			return tuiResult{err: fmt.Errorf("%s", cliTextFormat(lang, "tui_query_required", map[string]string{"command": command}))}
		}
		data, _, err := client.request(context.Background(), method, path, params, payload)
		return tuiResult{data: data, err: err, savePrimary: savePrimary, clearPrimary: clearPrimary}
	}
}

func tuiListQuery(fields []string, lang string) (url.Values, error) {
	params := url.Values{"limit": {"20"}, "page": {"1"}}
	for index := 0; index < len(fields); index++ {
		flag := fields[index]
		if !strings.HasPrefix(flag, "--") {
			return nil, fmt.Errorf("%s", cliText(lang, "tui_list_invalid"))
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(flag, "--"), "=")
		if !hasValue {
			if index+1 >= len(fields) {
				return nil, fmt.Errorf("%s", cliText(lang, "tui_list_invalid"))
			}
			index++
			value = fields[index]
		}
		switch name {
		case "page", "limit":
			number, err := strconv.Atoi(value)
			if err != nil || number < 1 {
				return nil, fmt.Errorf("%s", cliText(lang, "tui_list_invalid"))
			}
			params.Set(name, strconv.Itoa(number))
		case "utc-offset":
			if _, err := strconv.ParseFloat(value, 64); err != nil {
				return nil, fmt.Errorf("%s", cliText(lang, "tui_list_invalid"))
			}
			params.Set("offset", value)
		case "isdst":
			if value != "true" && value != "false" {
				return nil, fmt.Errorf("%s", cliText(lang, "tui_list_invalid"))
			}
			params.Set(name, value)
		default:
			return nil, fmt.Errorf("%s", cliText(lang, "tui_list_invalid"))
		}
	}
	return params, nil
}

func tuiTokenRequest(fields []string) (string, url.Values, string, any, bool, bool) {
	if len(fields) < 2 {
		return "", nil, "", nil, false, false
	}
	action := fields[1]
	argument := strings.Join(fields[2:], " ")
	switch action {
	case "list":
		return "/server/preferences/tokens", nil, "GET", nil, false, false
	case "issue":
		return "/server/preferences/tokens/primary", nil, "POST", nil, true, false
	case "create":
		if len(fields) < 3 {
			return "", nil, "", nil, false, false
		}
		payload := map[string]string{"name": fields[2]}
		for index := 3; index < len(fields); index++ {
			if strings.HasPrefix(fields[index], "expires=") && len(fields[index]) > len("expires=") {
				payload["expires"] = strings.TrimPrefix(fields[index], "expires=")
			} else {
				return "", nil, "", nil, false, false
			}
		}
		return "/server/preferences/tokens", nil, "POST", payload, false, false
	case "reveal", "rotate":
		if len(fields) > 3 {
			return "", nil, "", nil, false, false
		}
		if argument == "" {
			return "/server/preferences/tokens/primary/" + action, nil, "POST", nil, action == "rotate", false
		}
		return "/server/preferences/tokens/" + url.PathEscape(fields[2]) + "/" + action, nil, "POST", nil, false, false
	case "rename":
		if len(fields) < 4 {
			return "", nil, "", nil, false, false
		}
		return "/server/preferences/tokens/" + url.PathEscape(fields[2]), nil, "PATCH", map[string]string{"name": strings.Join(fields[3:], " ")}, false, false
	case "revoke":
		if argument == "primary" || strings.HasPrefix(argument, "primary ") {
			parts := strings.Fields(argument)
			if len(parts) != 2 {
				return "", nil, "", nil, false, false
			}
			return "/server/preferences/tokens/primary", nil, "DELETE", map[string]string{"confirm": parts[1]}, false, true
		}
		if argument == "" {
			return "", nil, "", nil, false, false
		}
		return "/server/preferences/tokens/" + url.PathEscape(fields[2]), nil, "DELETE", nil, false, false
	default:
		return "", nil, "", nil, false, false
	}
}

func testTUIServer(server string, cfg *viper.Viper, lang string, suppliedToken ...string) tea.Cmd {
	return func() tea.Msg {
		timeout, err := time.ParseDuration(cfg.GetString("server.timeout"))
		if err != nil || timeout <= 0 {
			timeout = 30 * time.Second
		}
		delay, err := time.ParseDuration(cfg.GetString("server.retry_delay"))
		if err != nil || delay < 0 {
			delay = time.Second
		}
		token := cfg.GetString("auth.token")
		providedToken := ""
		if len(suppliedToken) > 0 {
			providedToken = strings.TrimSpace(suppliedToken[0])
			if providedToken != "" {
				token = providedToken
			}
		}
		client := newAPIClient(server, cfg.GetString("server.api_version"), "", timeout, cfg.GetInt("server.retry"), delay)
		client.language = lang
		if err := client.configureCache(cfg); err != nil {
			return tuiConnectResult{server: server, err: err}
		}
		if _, _, err = client.get(context.Background(), "/timezones/random", url.Values{}); err != nil {
			return tuiConnectResult{server: server, err: err}
		}
		rootData, _, err := client.get(context.Background(), "/", url.Values{})
		if err != nil {
			return tuiConnectResult{server: server, err: err}
		}
		var serverInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		}
		if err := json.Unmarshal(rootData, &serverInfo); err != nil || serverInfo.Name == "" || serverInfo.Version == "" {
			return tuiConnectResult{server: server, err: fmt.Errorf("%s", cliText(lang, "invalid_response"))}
		}
		tokenKind := ""
		if token != "" {
			authClient := newAPIClient(server, cfg.GetString("server.api_version"), token, timeout, cfg.GetInt("server.retry"), delay)
			authClient.language = lang
			if err := authClient.configureCache(cfg); err != nil {
				return tuiConnectResult{server: server, err: err}
			}
			data, code, err := authClient.get(context.Background(), "/server/auth/check", url.Values{})
			if err != nil {
				if code == 77 {
					err = fmt.Errorf("%s", cliText(lang, "setup_invalid_token"))
				}
				return tuiConnectResult{server: server, err: err}
			}
			var result map[string]string
			if json.Unmarshal(data, &result) == nil {
				tokenKind = result["kind"]
			}
			client = authClient
		}
		return tuiConnectResult{server: server, serverName: serverInfo.Name, version: serverInfo.Version, token: providedToken, tokenKind: tokenKind, client: client}
	}
}

func formatTUIResults(raw json.RawMessage, width int, lang string, unicodeEnabled ...bool) string {
	var zones []timezones.Timezone
	if err := json.Unmarshal(raw, &zones); err != nil {
		return string(raw)
	}
	if len(zones) == 0 {
		return cliText(lang, "tui_no_results")
	}
	maxName := width - 24
	if maxName < 12 {
		maxName = 12
	}
	lines := make([]string, 0, len(zones))
	marker := "..."
	if len(unicodeEnabled) > 0 && unicodeEnabled[0] {
		marker = "…"
	}
	for _, zone := range zones {
		name := zone.Value
		nameRunes := []rune(name)
		if len(nameRunes) > maxName {
			name = string(nameRunes[:maxName-len([]rune(marker))]) + marker
		}
		lines = append(lines, fmt.Sprintf("%-*s  %-5s  UTC%+.2f  %s", maxName, name, zone.Abbr, zone.Offset, strings.Join(zone.UTC, ", ")))
	}
	return strings.Join(lines, "\n")
}

func tuiSelectionMarker(unicodeEnabled bool) string {
	if unicodeEnabled {
		return "› "
	}
	return "> "
}
