package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"golang.org/x/term"
)

func ownerTokenCommands(client **apiClient, cfg **viper.Viper, lang *string) *cobra.Command {
	command := &cobra.Command{Use: "token", Short: cliText(cliLanguage(), "command_token")}
	command.AddCommand(&cobra.Command{
		Use: "list", Short: cliText(cliLanguage(), "token_list"), Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTokenRequest(cmd.Context(), *client, http.MethodGet, "/server/preferences/tokens", nil, *cfg, *lang, false, false)
		},
	})
	command.AddCommand(&cobra.Command{
		Use: "issue", Short: cliText(cliLanguage(), "token_issue"), Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTokenRequest(cmd.Context(), *client, http.MethodPost, "/server/preferences/tokens/primary", nil, *cfg, *lang, true, false)
		},
	})
	var name, expires string
	create := &cobra.Command{
		Use: "create", Short: cliText(cliLanguage(), "token_create"), Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(name) == "" {
				return &commandError{2, cliText(*lang, "argument_required")}
			}
			payload := map[string]string{"name": name}
			if expires != "" {
				payload["expires"] = expires
			}
			return runTokenRequest(cmd.Context(), *client, http.MethodPost, "/server/preferences/tokens", payload, *cfg, *lang, false, false)
		},
	}
	create.Flags().StringVar(&name, "name", "", cliText(cliLanguage(), "flag_token_name"))
	create.Flags().StringVar(&expires, "expires", "", cliText(cliLanguage(), "flag_token_expires"))
	command.AddCommand(create)
	command.AddCommand(tokenActionCommand("reveal", cliText(cliLanguage(), "token_reveal"), client, cfg, lang, http.MethodPost))
	command.AddCommand(tokenActionCommand("rotate", cliText(cliLanguage(), "token_rotate"), client, cfg, lang, http.MethodPost))
	command.AddCommand(tokenRenameCommand(client, cfg, lang))
	command.AddCommand(tokenRevokeCommand(client, cfg, lang))
	return command
}

func tokenActionCommand(action, short string, client **apiClient, cfg **viper.Viper, lang *string, method string) *cobra.Command {
	return &cobra.Command{
		Use: action + " [id]", Short: short, Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := "/server/preferences/tokens/primary/" + action
			if len(args) == 1 {
				path = "/server/preferences/tokens/" + url.PathEscape(args[0]) + "/" + action
			}
			return runTokenRequest(cmd.Context(), *client, method, path, nil, *cfg, *lang, false, false)
		},
	}
}

func tokenRenameCommand(client **apiClient, cfg **viper.Viper, lang *string) *cobra.Command {
	return &cobra.Command{
		Use: "rename [id] [name]", Short: cliText(cliLanguage(), "token_rename"), Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := map[string]string{"name": args[1]}
			path := "/server/preferences/tokens/" + url.PathEscape(args[0])
			return runTokenRequest(cmd.Context(), *client, http.MethodPatch, path, payload, *cfg, *lang, false, false)
		},
	}
}

func tokenRevokeCommand(client **apiClient, cfg **viper.Viper, lang *string) *cobra.Command {
	var confirmation string
	command := &cobra.Command{
		Use: "revoke [id|primary]", Short: cliText(cliLanguage(), "token_revoke"), Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] == "primary" {
				if confirmation == "" {
					if !term.IsTerminal(int(os.Stdin.Fd())) {
						return &commandError{2, cliText(*lang, "token_confirm_required")}
					}
					fmt.Fprint(os.Stderr, cliText(*lang, "token_confirm_prompt"))
					line, err := bufio.NewReader(os.Stdin).ReadString('\n')
					if err != nil {
						return &commandError{2, cliText(*lang, "token_confirm_read_error")}
					}
					confirmation = strings.TrimSpace(line)
				}
				payload := map[string]string{"confirm": confirmation}
				return runTokenRequest(cmd.Context(), *client, http.MethodDelete, "/server/preferences/tokens/primary", payload, *cfg, *lang, false, true)
			}
			path := "/server/preferences/tokens/" + url.PathEscape(args[0])
			return runTokenRequest(cmd.Context(), *client, http.MethodDelete, path, nil, *cfg, *lang, false, false)
		},
	}
	command.Flags().StringVar(&confirmation, "confirm", "", cliText(cliLanguage(), "token_confirm_flag"))
	return command
}

func runTokenRequest(ctx context.Context, client *apiClient, method, path string, payload any, cfg *viper.Viper, lang string, savePrimary, clearPrimary bool) error {
	data, code, err := client.request(ctx, method, path, nil, payload)
	if err != nil {
		return &commandError{code, err.Error()}
	}
	if savePrimary {
		var result map[string]string
		if err := json.Unmarshal(data, &result); err == nil && result["owner_token"] != "" {
			cfg.Set("auth.token", result["owner_token"])
			if err := cfg.WriteConfig(); err != nil {
				_, _ = os.Stdout.Write(data)
				return &commandError{78, cliTextFormat(lang, "token_save_error", map[string]string{"error": err.Error()})}
			}
			client.token = result["owner_token"]
		}
	}
	if clearPrimary && client.token != "" && cfg.GetString("auth.token") == client.token {
		cfg.Set("auth.token", "")
		if err := cfg.WriteConfig(); err != nil {
			return &commandError{78, cliTextFormat(lang, "token_clear_error", map[string]string{"error": err.Error()})}
		}
		client.token = ""
	}
	if err := printDataWithPager(data, cfg.GetString("output.format"), colorEnabled(cfg.GetString("output.color"), cliColorExplicit), lang, cfg.GetString("tui.theme"), cfg.GetString("output.pager")); err != nil {
		return &commandError{1, err.Error()}
	}
	return nil
}
