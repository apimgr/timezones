//go:build gui && (linux || darwin || windows)

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	commonbanner "github.com/apimgr/timezones/src/common/banner"
	"github.com/apimgr/timezones/src/common/display"
	"github.com/apimgr/timezones/src/common/i18n"
	"github.com/gogpu/gg"
	_ "github.com/gogpu/gg/gpu"
	"github.com/gogpu/gg/integration/ggcanvas"
	"github.com/gogpu/gogpu"
	"github.com/gogpu/ui/app"
	"github.com/gogpu/ui/core/button"
	"github.com/gogpu/ui/core/checkbox"
	"github.com/gogpu/ui/core/dialog"
	"github.com/gogpu/ui/core/textfield"
	"github.com/gogpu/ui/primitives"
	"github.com/gogpu/ui/render"
	"github.com/gogpu/ui/state"
	"github.com/gogpu/ui/theme/fluent"
	"github.com/gogpu/ui/widget"
	"github.com/spf13/viper"
)

func guiSupported() bool { return true }

func localDesktopSession() bool {
	env := display.DetectDisplayEnv()
	return env.HasDisplay && !env.IsSSH && !env.IsMosh
}

func launchGUI(client *apiClient, cfg *viper.Viper, lang string) error {
	if !localDesktopSession() {
		return fmt.Errorf("%s", cliText(lang, "gui_unavailable"))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	commonbanner.WatchWindowSize(ctx)
	commonbanner.Print(cliStartupBanner(cfg, client))
	application := gogpu.NewApp(gogpu.DefaultConfig().WithTitle("Timezones CLI").WithSize(900, 640))
	uiTheme := fluent.NewTheme()
	if systemThemeMode(cfg.GetString("tui.theme")) == "dark" {
		uiTheme = fluent.NewDarkTheme()
	}
	uiApplication := app.New(
		app.WithWindowProvider(application),
		app.WithPlatformProvider(application),
		app.WithEventSource(application.EventSource()),
	)
	query := state.NewSignal("")
	token := state.NewSignal(cfg.GetString("auth.token"))
	listPage := state.NewSignal("1")
	listOffset := state.NewSignal("")
	listDST := state.NewSignal("")
	listLimit := state.NewSignal("20")
	tokenExpiry := state.NewSignal("")
	saveConfig := state.NewSignal(true)
	setDefault := state.NewSignal(false)
	startLogin := state.NewSignal(startAutomaticallyOnLoginEnabled())
	setupValidation := state.NewSignal("")
	output := state.NewSignal(cliText(lang, "gui_intro"))
	activeCommand := ""
	var renderRoot func()
	makeButton := func(label string, action func()) *button.Widget {
		return button.New(button.TextOpt(label), button.PainterOpt(fluent.ButtonPainter{Theme: uiTheme}), button.OnClick(action))
	}
	makeField := func(placeholder string) *textfield.Widget {
		return textfield.New(textfield.Placeholder(placeholder), textfield.ValueSignal(query), textfield.OnChange(func(value string) {
			query.Set(value)
			if client == nil && strings.TrimSpace(value) != "" && !validServerURL(strings.TrimSpace(value)) {
				setupValidation.Set(cliText(lang, "tui_setup_invalid_url"))
			} else {
				setupValidation.Set("")
			}
		}), textfield.PainterOpt(fluent.TextFieldPainter{Theme: uiTheme}))
	}
	makeTokenField := func() *textfield.Widget {
		return textfield.New(textfield.Placeholder(cliText(lang, "setup_token_prompt")), textfield.InputTypeOpt(textfield.TypePassword), textfield.ValueSignal(token), textfield.OnChange(func(value string) { token.Set(value) }), textfield.PainterOpt(fluent.TextFieldPainter{Theme: uiTheme}))
	}
	showDialog := func(title, message string) {
		modal := dialog.New(
			dialog.Title(title),
			dialog.Content(primitives.Text(message)),
			dialog.Actions(dialog.Action{Label: cliText(lang, "gui_dismiss"), Variant: dialog.VariantFilled, Default: true}),
			dialog.PainterOpt(fluent.DialogPainter{Theme: uiTheme}),
		)
		modal.Show(uiApplication.Window().Context())
	}
	showResults := func(result tuiResult) {
		if result.err != nil {
			showDialog(i18n.Translate(lang, "common.error"), result.err.Error())
			return
		}
		if result.savePrimary {
			var secret map[string]string
			if json.Unmarshal(result.data, &secret) == nil && secret["owner_token"] != "" {
				cfg.Set("auth.token", secret["owner_token"])
				if err := cfg.WriteConfig(); err != nil {
					showDialog(i18n.Translate(lang, "common.error"), cliTextFormat(lang, "tui_token_save_failed", map[string]string{"error": err.Error()}))
					return
				}
				if client != nil {
					client.token = secret["owner_token"]
				}
			}
		}
		if result.clearPrimary && client != nil && client.token != "" && cfg.GetString("auth.token") == client.token {
			cfg.Set("auth.token", "")
			if err := cfg.WriteConfig(); err != nil {
				showDialog(i18n.Translate(lang, "common.error"), cliTextFormat(lang, "tui_token_clear_failed", map[string]string{"error": err.Error()}))
				return
			}
			client.token = ""
		}
		showDialog(cliText(lang, "tui_results"), string(result.data))
	}
	renderRoot = func() {
		if client == nil {
			field := makeField(cliText(lang, "tui_server_prompt"))
			tokenField := makeTokenField()
			saveOption := checkbox.New(checkbox.LabelOpt(cliText(lang, "gui_save_config")), checkbox.CheckedSignal(saveConfig), checkbox.PainterOpt(fluent.CheckboxPainter{Theme: uiTheme}))
			defaultOption := checkbox.New(checkbox.LabelOpt(cliText(lang, "gui_set_default")), checkbox.CheckedSignal(setDefault), checkbox.PainterOpt(fluent.CheckboxPainter{Theme: uiTheme}))
			loginOption := checkbox.New(checkbox.LabelOpt(cliText(lang, "gui_start_login")), checkbox.CheckedSignal(startLogin), checkbox.OnToggle(func(enabled bool) {
				if err := setStartAutomaticallyOnLogin(enabled); err != nil {
					startLogin.Set(false)
					output.Set(cliTextFormat(lang, "gui_autostart_warning", map[string]string{"error": err.Error()}))
				}
			}), checkbox.PainterOpt(fluent.CheckboxPainter{Theme: uiTheme}))
			cancel := makeButton(i18n.Translate(lang, "common.cancel"), func() { application.Quit() })
			connect := makeButton(cliText(lang, "tui_test_connection"), func() {
				server := strings.TrimSpace(query.Get())
				if !validServerURL(server) {
					output.Set(cliText(lang, "tui_setup_invalid_url"))
					return
				}
				go func() {
					result, ok := testTUIServer(server, cfg, lang, strings.TrimSpace(token.Get()))().(tuiConnectResult)
					if !ok {
						output.Set(cliText(lang, "invalid_response"))
						return
					}
					if result.err != nil {
						output.Set(cliTextFormat(lang, "tui_setup_failed", map[string]string{"error": result.err.Error()}))
						return
					}
					if err := persistCLISetup(cfg, result.server, result.token, saveConfig.Get(), setDefault.Get()); err != nil {
						output.Set(cliTextFormat(lang, "tui_save_failed", map[string]string{"error": err.Error()}))
						return
					}
					client = result.client
					query.Set("")
					output.Set(fmt.Sprintf("%s — %s %s", cliText(lang, "tui_connected"), result.serverName, result.version))
					if result.tokenKind != "" {
						output.Set(cliTextFormat(lang, "setup_auth_kind", map[string]string{"kind": result.tokenKind}))
					}
					renderRoot()
				}()
			})
			uiApplication.SetRoot(primitives.Box(primitives.Text(cliText(lang, "tui_title")).FontSize(26).Bold(), primitives.Text(cliText(lang, "tui_setup_status")), field, tokenField, saveOption, defaultOption, loginOption, connect, cancel, primitives.Text("").ContentSignal(setupValidation), primitives.Text("").ContentSignal(output)).Padding(24).Gap(14))
			return
		}
		if activeCommand != "" {
			command := activeCommand
			label := "command_" + command
			for _, entry := range interactiveCommands {
				if entry.name == command {
					label = entry.label
					break
				}
			}
			field := makeField(cliText(lang, "gui_query_placeholder"))
			items := []widget.Widget{primitives.Text(cliText(lang, "tui_title")).FontSize(26).Bold(), primitives.Text(cliText(lang, label)), field}
			if command == "list" {
				items = items[:len(items)-1]
				items = append(items,
					textfield.New(textfield.Placeholder(cliText(lang, "gui_list_page")), textfield.ValueSignal(listPage), textfield.OnChange(func(value string) { listPage.Set(value) }), textfield.PainterOpt(fluent.TextFieldPainter{Theme: uiTheme})),
					textfield.New(textfield.Placeholder(cliText(lang, "gui_list_offset")), textfield.ValueSignal(listOffset), textfield.OnChange(func(value string) { listOffset.Set(value) }), textfield.PainterOpt(fluent.TextFieldPainter{Theme: uiTheme})),
					textfield.New(textfield.Placeholder(cliText(lang, "gui_list_dst")), textfield.ValueSignal(listDST), textfield.OnChange(func(value string) { listDST.Set(value) }), textfield.PainterOpt(fluent.TextFieldPainter{Theme: uiTheme})),
					textfield.New(textfield.Placeholder(cliText(lang, "gui_list_limit")), textfield.ValueSignal(listLimit), textfield.OnChange(func(value string) { listLimit.Set(value) }), textfield.PainterOpt(fluent.TextFieldPainter{Theme: uiTheme})),
				)
			}
			if command == "token create" {
				items = append(items, textfield.New(textfield.Placeholder(cliText(lang, "flag_token_expires")), textfield.ValueSignal(tokenExpiry), textfield.OnChange(func(value string) { tokenExpiry.Set(value) }), textfield.PainterOpt(fluent.TextFieldPainter{Theme: uiTheme})))
			}
			run := makeButton(cliText(lang, "gui_run"), func() {
				argument := strings.TrimSpace(query.Get())
				request := command
				if command == "list" {
					request += " --page " + strings.TrimSpace(listPage.Get()) + " --limit " + strings.TrimSpace(listLimit.Get())
					if offset := strings.TrimSpace(listOffset.Get()); offset != "" {
						request += " --utc-offset " + offset
					}
					if dst := strings.TrimSpace(listDST.Get()); dst != "" {
						request += " --isdst " + dst
					}
				} else if argument != "" {
					request += " " + argument
				}
				if command == "token create" && strings.TrimSpace(tokenExpiry.Get()) != "" {
					request += " expires=" + strings.TrimSpace(tokenExpiry.Get())
				}
				go func() { showResults(runTUIRequest(client, request, lang)().(tuiResult)) }()
			})
			back := makeButton(cliText(lang, "tui_back"), func() { activeCommand = ""; query.Set(""); renderRoot() })
			items = append(items, run, back, primitives.Text("").ContentSignal(output))
			uiApplication.SetRoot(primitives.Box(items...).Padding(24).Gap(14))
			return
		}
		items := []widget.Widget{primitives.Text(cliText(lang, "tui_title")).FontSize(26).Bold(), primitives.Text(cliText(lang, "gui_description")).FontSize(15)}
		for _, entry := range guiScreenInventory() {
			command := entry.name
			items = append(items, makeButton(cliText(lang, entry.label), func() { activeCommand = command; query.Set(""); output.Set(""); renderRoot() }))
		}
		items = append(items, primitives.Text("").ContentSignal(output))
		uiApplication.SetRoot(primitives.Box(items...).Padding(24).Gap(8))
	}
	query.Set("")
	if client == nil {
		query.Set("https://")
	}
	renderRoot()

	var canvas *ggcanvas.Canvas
	application.OnDraw(func(context *gogpu.Context) {
		width, height := context.Width(), context.Height()
		if width <= 0 || height <= 0 {
			return
		}
		if canvas == nil {
			provider := application.GPUContextProvider()
			if provider == nil {
				return
			}
			var err error
			canvas, err = ggcanvas.New(provider, width, height)
			if err != nil {
				output.Set(fmt.Sprintf("%s: %v", cliText(lang, "gui_render_error"), err))
				return
			}
		}
		uiApplication.Frame()
		canvasWidth, canvasHeight := canvas.Size()
		if canvasWidth != width || canvasHeight != height {
			if err := canvas.Resize(width, height); err != nil {
				output.Set(fmt.Sprintf("%s: %v", cliText(lang, "gui_render_error"), err))
				return
			}
			canvasWidth, canvasHeight = width, height
		}
		canvas.Draw(func(graphics *gg.Context) {
			uiApplication.Window().DrawTo(render.NewCanvas(graphics, canvasWidth, canvasHeight))
		})
		if err := canvas.Render(context.RenderTarget()); err != nil {
			output.Set(fmt.Sprintf("%s: %v", cliText(lang, "gui_render_error"), err))
		}
	})
	application.OnClose(func() { gg.CloseAccelerator() })
	return application.Run()
}
