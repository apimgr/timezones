package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/timezones/src/common/display"
	"github.com/apimgr/timezones/src/common/i18n"
	"github.com/apimgr/timezones/src/config"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"golang.org/x/term"
)

var (
	Version          = "devel"
	CommitID         = "N/A"
	BuildDate        = "N/A"
	BuildEpoch       = "0"
	OfficialSite     = ""
	cliColorExplicit bool
)

func init() {
	epoch, err := strconv.ParseInt(BuildEpoch, 10, 64)
	if err == nil && epoch > 0 {
		BuildDate = time.Unix(epoch, 0).UTC().Format(time.RFC3339)
	}
}

func main() {
	if err := newRootCommand().Execute(); err != nil {
		var exitErr *commandError
		if ok := asCommandError(err, &exitErr); ok {
			fmt.Fprintln(os.Stderr, cliTextFormat(cliLanguage(), "error_prefix", map[string]string{})+":", exitErr.message)
			os.Exit(exitErr.code)
		}
		fmt.Fprintln(os.Stderr, cliTextFormat(cliLanguage(), "error_prefix", map[string]string{})+":", err)
		os.Exit(1)
	}
}

type commandError struct {
	code    int
	message string
}

func (e *commandError) Error() string { return e.message }

func asCommandError(err error, target **commandError) bool {
	for err != nil {
		if value, ok := err.(*commandError); ok {
			*target = value
			return true
		}
		unwrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			break
		}
		err = unwrapper.Unwrap()
	}
	return false
}

func newRootCommand() *cobra.Command {
	helpLang := cliLanguage()
	cfgPath := ""
	serverFlag := ""
	tokenFlag := ""
	tokenFileFlag := ""
	langFlag := ""
	formatFlag := ""
	limitFlag := 0
	debugFlag := false
	colorFlag := "auto"
	shellFlag := ""
	updateFlag := ""
	var cfg *viper.Viper
	var client *apiClient
	var lang string

	root := &cobra.Command{
		Use:           filepath.Base(os.Args[0]) + " [query]",
		Short:         cliText(helpLang, "summary"),
		Long:          cliText(helpLang, "summary"),
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ArbitraryArgs,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if shellFlag != "" {
				return nil
			}
			var err error
			cfg, err = configureCLI(cfgPath)
			if err != nil {
				return &commandError{78, cliText(cliLanguage(), "invalid_config") + ": " + err.Error()}
			}
			cfg.SetEnvPrefix("TIMEZONES")
			cfg.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
			cfg.AutomaticEnv()
			if err := validateCLIUpdateSettings(cfg); err != nil {
				return &commandError{78, cliText(cliLanguage(), "invalid_config") + ": " + err.Error()}
			}
			if err := recordCLIStart(cfg); err != nil {
				return &commandError{73, cliTextFormat(cliLanguage(), "config_save_error", map[string]string{"error": err.Error()})}
			}
			themeMode := strings.ToLower(cfg.GetString("tui.theme"))
			if themeMode != "system" && themeMode != "dark" && themeMode != "light" {
				return &commandError{78, cliText(lang, "invalid_config") + ": tui.theme"}
			}
			if langFlag != "" {
				lang = langFlag
			} else if envLang := os.Getenv("TIMEZONES_LANG"); envLang != "" {
				lang = envLang
			} else {
				lang = cfg.GetString("defaults.lang")
			}
			if lang == "auto" || lang == "" {
				lang = strings.Split(os.Getenv("LANG"), ".")[0]
				lang = strings.Split(lang, "_")[0]
			}
			lang = strings.ToLower(lang)
			if !i18n.IsSupported(lang) {
				lang = "en"
			}
			if formatFlag != "" {
				cfg.Set("output.format", formatFlag)
			} else if envFormat := os.Getenv("TIMEZONES_FORMAT"); envFormat != "" {
				cfg.Set("output.format", envFormat)
			}
			if err := validateCLIOutputSettings(cfg); err != nil {
				return &commandError{78, cliText(cliLanguage(), "invalid_config") + ": " + err.Error()}
			}
			if debugFlag {
				cfg.Set("debug", true)
			}
			if colorFlag != "auto" {
				colorValue, colorErr := config.ParseBool(colorFlag, false)
				if colorErr != nil {
					return &commandError{2, cliText(lang, "color_usage")}
				}
				cfg.Set("output.color", colorValue)
			}
			cliColorExplicit = colorFlag != "auto"
			server := serverFlag
			if server == "" {
				server = os.Getenv("TIMEZONES_SERVER_PRIMARY")
			}
			if server == "" {
				server = cfg.GetString("server.primary")
			}
			if server != "" && !validServerURL(server) {
				return &commandError{78, cliText(lang, "invalid_server")}
			}
			configuredServer := cfg.GetString("server.primary")
			if serverFlag != "" && (configuredServer == "" || !validServerURL(configuredServer)) {
				cfg.Set("server.primary", serverFlag)
				if err := cfg.WriteConfig(); err != nil {
					return &commandError{78, cliTextFormat(lang, "config_save_error", map[string]string{"error": err.Error()})}
				}
			}
			token := tokenFlag
			if token == "" && tokenFileFlag != "" {
				data, readErr := os.ReadFile(tokenFileFlag)
				if readErr != nil {
					return &commandError{78, cliTextFormat(lang, "token_file_error", map[string]string{"error": readErr.Error()})}
				}
				token = strings.TrimSpace(string(data))
			}
			if token == "" {
				token = os.Getenv("TIMEZONES_TOKEN")
			}
			if token == "" {
				token = os.Getenv("TIMEZONES_AUTH_TOKEN")
			}
			if token == "" {
				tokenFileFlag = cfg.GetString("auth.token_file")
				if tokenFileFlag != "" {
					data, readErr := os.ReadFile(tokenFileFlag)
					if readErr != nil {
						return &commandError{78, cliTextFormat(lang, "token_file_error", map[string]string{"error": readErr.Error()})}
					}
					token = strings.TrimSpace(string(data))
				}
			}
			if token == "" {
				token = cfg.GetString("auth.token")
			}
			if tokenFlag != "" && cfg.GetString("auth.token") == "" {
				cfg.Set("auth.token", tokenFlag)
				if err := cfg.WriteConfig(); err != nil {
					return &commandError{78, cliTextFormat(lang, "config_save_error", map[string]string{"error": err.Error()})}
				}
			}
			if server == "" {
				if cmd.Parent() == nil && len(args) == 0 {
					client = nil
					return nil
				}
				return &commandError{78, cliText(lang, "no_server") + "\n\n" + cliTextFormat(lang, "setup_server", map[string]string{"binary": filepath.Base(os.Args[0]), "config_file": filepath.Join(cliConfigDir(), "cli.yml")})}
			}
			timeout, err := time.ParseDuration(cfg.GetString("server.timeout"))
			if err != nil || timeout <= 0 {
				return &commandError{78, cliText(lang, "invalid_config") + ": server.timeout"}
			}
			version := cfg.GetString("server.api_version")
			if version == "" {
				version = "v1"
			}
			retries := cfg.GetInt("server.retry")
			delay, delayErr := time.ParseDuration(cfg.GetString("server.retry_delay"))
			if delayErr != nil || delay < 0 {
				return &commandError{78, cliText(lang, "invalid_config") + ": server.retry_delay"}
			}
			client = newAPIClient(server, version, token, timeout, retries, delay)
			client.language = lang
			if err := client.configureCache(cfg); err != nil {
				return &commandError{78, cliText(lang, "cache_config_error")}
			}
			if updateFlag != "" && updateFlag != "check" && updateFlag != "yes" {
				return &commandError{2, cliText(lang, "update_usage")}
			}
			if server != "" {
				if err := checkCLIUpdate(cmd.Context(), client, cfg, updateFlag, os.Args[1:]); err != nil {
					return err
				}
			}
			if limitFlag == 0 {
				limitFlag = cfg.GetInt("defaults.limit")
			}
			if limitFlag <= 0 {
				limitFlag = 20
			}
			_ = cmd
			_ = args
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if shellFlag != "" {
				return runShellCommand(append([]string{shellFlag}, args...))
			}
			if len(args) == 0 {
				if client == nil {
					if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
						return &commandError{2, cliText(lang, "headless_config_required")}
					}
					env := display.DetectDisplayEnv()
					if env.IsDumbTerminal() || (env.Cols > 0 && env.Cols < 40) {
						return runInlineSetup(cfg, lang)
					}
				}
				useGUI, displayErr := interactiveMode(cfg.GetString("display.mode"), lang)
				if displayErr != nil {
					return displayErr
				}
				if client == nil {
					if useGUI {
						if err := launchGUI(client, cfg, lang); err != nil {
							return &commandError{1, err.Error()}
						}
						return nil
					}
					if !cfg.GetBool("tui.enabled") {
						return &commandError{1, cliText(lang, "invalid_config") + ": tui.enabled is false"}
					}
					return startCLIWithTUI(client, cfg, lang)
				}
				if useGUI {
					if err := launchGUI(client, cfg, lang); err != nil {
						return &commandError{1, err.Error()}
					}
					return nil
				}
				if !cfg.GetBool("tui.enabled") {
					return &commandError{1, cliText(lang, "invalid_config") + ": tui.enabled is false"}
				}
				return startCLIWithTUI(client, cfg, lang)
			}
			query := strings.TrimSpace(strings.Join(args, " "))
			if query == "" || len(query) > 128 {
				return &commandError{2, cliText(lang, "query_length")}
			}
			return runRequest(cmd.Context(), client, "/timezones/search", url.Values{"q": {query}, "limit": {strconv.Itoa(limitFlag)}}, cfg, lang)
		},
	}
	root.PersistentFlags().StringVar(&cfgPath, "config", "", cliText(helpLang, "flag_config"))
	root.PersistentFlags().StringVar(&serverFlag, "server", "", cliText(helpLang, "flag_server"))
	root.PersistentFlags().StringVar(&tokenFlag, "token", "", cliText(helpLang, "flag_token"))
	root.PersistentFlags().StringVar(&tokenFileFlag, "token-file", "", cliText(helpLang, "flag_token_file"))
	root.PersistentFlags().StringVar(&langFlag, "lang", "", cliText(helpLang, "flag_lang"))
	root.PersistentFlags().StringVar(&formatFlag, "output", "", cliText(helpLang, "flag_output"))
	root.PersistentFlags().StringVar(&colorFlag, "color", "auto", cliText(helpLang, "flag_color"))
	root.PersistentFlags().IntVar(&limitFlag, "limit", 0, cliText(helpLang, "flag_limit"))
	root.PersistentFlags().BoolVar(&debugFlag, "debug", false, cliText(helpLang, "flag_debug"))
	root.PersistentFlags().StringVar(&shellFlag, "shell", "", cliText(helpLang, "flag_shell"))
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if shellFlag == "help" {
			_ = runShellCommand([]string{"--help"})
			return
		}
		description := cmd.Long
		if description == "" {
			description = cmd.Short
		}
		if description != "" {
			fmt.Fprintln(cmd.OutOrStdout(), strings.TrimSpace(description))
			fmt.Fprintln(cmd.OutOrStdout())
		}
		fmt.Fprint(cmd.OutOrStdout(), cmd.UsageString())
	})
	root.PersistentFlags().StringVar(&updateFlag, "update", "", cliText(helpLang, "flag_update"))
	root.SetVersionTemplate("{{.Name}} " + Version + " (" + CommitID + ")\nBuilt: " + BuildDate + "\nGo: " + runtime.Version() + "\nOS/Arch: " + runtime.GOOS + "/" + runtime.GOARCH + "\n")
	root.Version = Version
	pageFlag := 1
	utcOffsetFlag := ""
	dstFilterFlag := ""
	listCommand := apiCommand("list", "List timezone records", func(ctx context.Context, c *apiClient, limit int) (string, url.Values) {
		query := url.Values{"limit": {strconv.Itoa(limit)}, "page": {strconv.Itoa(pageFlag)}}
		if utcOffsetFlag != "" {
			query.Set("offset", utcOffsetFlag)
		}
		if dstFilterFlag != "" {
			query.Set("isdst", dstFilterFlag)
		}
		return "/timezones", query
	}, &client, &cfg, &lang, &limitFlag)
	listCommand.Flags().IntVar(&pageFlag, "page", 1, cliText(helpLang, "flag_page"))
	listCommand.Flags().StringVar(&utcOffsetFlag, "utc-offset", "", cliText(helpLang, "flag_utc_offset"))
	listCommand.Flags().StringVar(&dstFilterFlag, "isdst", "", cliText(helpLang, "flag_isdst"))
	root.AddCommand(listCommand)
	root.AddCommand(apiCommand("search [query]", "Search timezone names and identifiers", func(ctx context.Context, c *apiClient, limit int) (string, url.Values) {
		return "/timezones/search", url.Values{"q": {strings.TrimSpace(strings.Join(cobraArgs(ctx), " "))}, "limit": {strconv.Itoa(limit)}}
	}, &client, &cfg, &lang, &limitFlag))
	root.AddCommand(apiCommand("get [identifier]", "Get one timezone by IANA identifier", func(ctx context.Context, c *apiClient, limit int) (string, url.Values) {
		return "/timezones/utc/" + url.PathEscape(strings.Join(cobraArgs(ctx), " ")), nil
	}, &client, &cfg, &lang, &limitFlag))
	root.AddCommand(apiCommand("current [identifier]", "Get the current local time in a timezone", func(ctx context.Context, c *apiClient, limit int) (string, url.Values) {
		return "/timezones/current/" + url.PathEscape(strings.Join(cobraArgs(ctx), " ")), nil
	}, &client, &cfg, &lang, &limitFlag))
	root.AddCommand(apiCommand("utc [identifier]", "Get a timezone by IANA identifier", func(ctx context.Context, c *apiClient, limit int) (string, url.Values) {
		return "/timezones/utc/" + url.PathEscape(strings.Join(cobraArgs(ctx), " ")), nil
	}, &client, &cfg, &lang, &limitFlag))
	root.AddCommand(apiCommand("offset [hours]", "List timezones at a UTC offset", func(ctx context.Context, c *apiClient, limit int) (string, url.Values) {
		return "/timezones/offset/" + url.PathEscape(strings.Join(cobraArgs(ctx), " ")), nil
	}, &client, &cfg, &lang, &limitFlag))
	root.AddCommand(apiCommand("abbr [abbreviation]", "List timezones matching an abbreviation", func(ctx context.Context, c *apiClient, limit int) (string, url.Values) {
		return "/timezones/abbr/" + url.PathEscape(strings.Join(cobraArgs(ctx), " ")), nil
	}, &client, &cfg, &lang, &limitFlag))
	root.AddCommand(apiCommand("value [name]", "Get a timezone by display name", func(ctx context.Context, c *apiClient, limit int) (string, url.Values) {
		return "/timezones/value/" + url.PathEscape(strings.Join(cobraArgs(ctx), " ")), nil
	}, &client, &cfg, &lang, &limitFlag))
	root.AddCommand(apiCommand("random", "Get a random timezone", func(ctx context.Context, c *apiClient, limit int) (string, url.Values) {
		return "/timezones/random", nil
	}, &client, &cfg, &lang, &limitFlag))
	root.AddCommand(apiCommand("stats", "Show timezone dataset statistics", func(ctx context.Context, c *apiClient, limit int) (string, url.Values) {
		return "/stats", nil
	}, &client, &cfg, &lang, &limitFlag))
	root.AddCommand(apiCommand("count", "Show the number of timezone records", func(ctx context.Context, c *apiClient, limit int) (string, url.Values) {
		return "/count", nil
	}, &client, &cfg, &lang, &limitFlag))
	root.AddCommand(ownerTokenCommands(&client, &cfg, &lang))
	root.SetUsageTemplate(localizedUsageTemplate(helpLang))
	localizeHelpFlags(root, helpLang)
	return root
}

func localizeHelpFlags(command *cobra.Command, lang string) {
	command.InitDefaultHelpCmd()
	command.InitDefaultHelpFlag()
	if flag := command.Flags().Lookup("help"); flag != nil {
		flag.Usage = cliText(lang, "flag_help")
	}
	command.InitDefaultVersionFlag()
	if flag := command.Flags().Lookup("version"); flag != nil {
		flag.Usage = cliText(lang, "flag_version")
	}
	for _, child := range command.Commands() {
		if child.Name() == "help" {
			child.Short = cliText(lang, "help_command_short")
			child.Long = cliText(lang, "help_command_long")
		}
		localizeHelpFlags(child, lang)
	}
}

func localizedUsageTemplate(lang string) string {
	template := `Usage:{{if .Runnable}}
  {{.UseLine}}{{end}}{{if .HasAvailableSubCommands}}
  {{.CommandPath}} [command]{{end}}{{if gt (len .Aliases) 0}}

Aliases:
  {{.NameAndAliases}}{{end}}{{if .HasExample}}

Examples:
{{.Example}}{{end}}{{if .HasAvailableSubCommands}}{{$cmds := .Commands}}{{if eq (len .Groups) 0}}

Available Commands:{{range $cmds}}{{if (or .IsAvailableCommand (eq .Name "help"))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{else}}{{range $group := .Groups}}

{{.Title}}{{range $cmds}}{{if (and (eq .GroupID $group.ID) (or .IsAvailableCommand (eq .Name "help")))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{if not .AllChildCommandsHaveGroup}}

Additional Commands:{{range $cmds}}{{if (and (eq .GroupID "") (or .IsAvailableCommand (eq .Name "help")))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}

Flags:
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableInheritedFlags}}

Global Flags:
{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasHelpSubCommands}}

Additional help topics:{{range .Commands}}{{if .IsAdditionalHelpTopicCommand}}
  {{rpad .CommandPath .CommandPathPadding}} {{.Short}}{{end}}{{end}}{{end}}{{if .HasAvailableSubCommands}}

Use "{{.CommandPath}} [command] --help" for more information about a command.{{end}}
`
	replacements := []string{
		"Usage:", cliText(lang, "help_usage") + ":",
		"Aliases:", cliText(lang, "help_aliases") + ":",
		"Examples:", cliText(lang, "help_examples") + ":",
		"Available Commands:", cliText(lang, "help_available_commands") + ":",
		"Additional Commands:", cliText(lang, "help_additional_commands") + ":",
		"Flags:", cliText(lang, "help_flags") + ":",
		"Global Flags:", cliText(lang, "help_global_flags") + ":",
		"Additional help topics:", cliText(lang, "help_topics") + ":",
		"Use \"{{.CommandPath}} [command] --help\" for more information about a command.",
		cliTextFormat(lang, "help_command_hint", map[string]string{"command": "{{.CommandPath}} [command] --help"}),
	}
	return strings.NewReplacer(replacements...).Replace(template)
}

func interactiveMode(configured, lang string) (bool, error) {
	return selectInteractiveMode(configured, display.DetectDisplayEnv(), guiSupported(), lang)
}

func selectInteractiveMode(configured string, env display.DisplayEnv, guiAvailable bool, lang string) (bool, error) {
	if configured != "auto" && configured != "tui" && configured != "gui" {
		return false, &commandError{78, cliText(lang, "invalid_config") + ": display.mode"}
	}
	if env.IsDumbTerminal() {
		return false, &commandError{1, cliText(lang, "terminal_required")}
	}
	switch configured {
	case "gui":
		if !guiAvailable || !env.HasDisplay || env.IsSSH || env.IsMosh {
			return false, &commandError{1, cliText(lang, "gui_unavailable")}
		}
		return true, nil
	case "tui":
		return false, nil
	default:
		if env.IsAutoDetectDisplayModeGUI() && guiAvailable && !env.IsSSH && !env.IsMosh {
			return true, nil
		}
		if env.IsAutoDetectDisplayModeTUI() || env.IsAutoDetectDisplayModeGUI() {
			return false, nil
		}
		return false, &commandError{1, cliText(lang, "terminal_required")}
	}
}

func apiCommand(use, short string, endpoint func(context.Context, *apiClient, int) (string, url.Values), client **apiClient, cfg **viper.Viper, lang *string, limit *int) *cobra.Command {
	return &cobra.Command{
		Use: use, Short: cliText(cliLanguage(), "command_"+strings.Fields(use)[0]), Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			command := strings.Fields(use)[0]
			requiresArgument := map[string]bool{"search": true, "get": true, "current": true, "utc": true, "offset": true, "abbr": true, "value": true}
			if requiresArgument[command] && len(args) == 0 {
				return &commandError{2, cliText(*lang, "argument_required")}
			}
			if len(args) > 0 && len(strings.Join(args, " ")) > 128 {
				return &commandError{2, cliText(*lang, "argument_too_long")}
			}
			ctx := context.WithValue(cmd.Context(), cliArgsKey{}, args)
			path, query := endpoint(ctx, *client, *limit)
			return runRequest(ctx, *client, path, query, *cfg, *lang)
		},
	}
}

type cliArgsKey struct{}

func cobraArgs(ctx context.Context) []string {
	args, _ := ctx.Value(cliArgsKey{}).([]string)
	return args
}

func runRequest(ctx context.Context, client *apiClient, path string, query url.Values, cfg *viper.Viper, lang string) error {
	data, code, err := client.get(ctx, path, query)
	if err != nil {
		return &commandError{code, err.Error()}
	}
	if cfg.GetBool("output.verbose") && !cfg.GetBool("output.quiet") {
		writeRequestDetails(os.Stderr, client.lastRequest)
	}
	format := cfg.GetString("output.format")
	if format == "" {
		format = "table"
	}
	if err := printDataWithPager(data, format, colorEnabled(cfg.GetString("output.color"), cliColorExplicit), lang, cfg.GetString("tui.theme"), cfg.GetString("output.pager")); err != nil {
		return &commandError{1, err.Error()}
	}
	_ = lang
	return nil
}
