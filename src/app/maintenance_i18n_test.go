package app

import (
	"os"
	"testing"

	"github.com/apimgr/timezones/src/common/i18n"
	"github.com/apimgr/timezones/src/config"
)

func TestSecretRotationMaintenanceMessagesExistForEveryLocale(t *testing.T) {
	maintenanceKeys := []string{
		"first_start_token_disclosure", "token_usage", "token_header", "token_confirm",
		"token_revoked_owner", "token_revoked_linked", "scheduler_usage", "scheduler_header",
		"scheduler_unknown_task", "scheduler_show", "scheduler_history_header", "scheduler_task_required",
		"scheduler_task_already", "scheduler_task_changed", "scheduler_run_complete", "scheduler_unknown_command",
		"scheduler_run_failed", "scheduler_task_unavailable", "input_too_long",
		"token_status_active", "token_status_revoked", "token_status_expired",
		"scheduler_status_pending", "scheduler_status_success", "scheduler_status_failed",
		"secret_rotation_usage", "secret_rotation_confirm", "secret_rotation_reason",
		"secret_rotation_reason_invalid", "secret_rotation_reason_input_failed", "secret_rotation_auth_repeat",
		"secret_rotation_recovery_failed", "secret_rotation_failed", "secret_rotation_complete",
		"installation_rotation_confirm", "installation_rotation_reason", "installation_rotation_recovery_failed",
		"installation_rotation_failed", "installation_rotation_complete",
		"operator_token_prompt", "operator_token_unavailable", "operator_token_input_failed",
		"operator_token_rejected", "confirmation_input_failed", "confirmation_mismatch",
	}
	for _, locale := range i18n.Languages() {
		for _, key := range maintenanceKeys {
			message := i18n.Translate(locale.Code, "maintenance."+key)
			if message == "maintenance."+key {
				t.Errorf("locale %s is missing maintenance.%s", locale.Code, key)
			}
		}
	}
}

func TestServerCLITranslationsExistForEveryLocale(t *testing.T) {
	keys := []string{
		"update_help", "update_branch_usage", "update_branch_invalid", "update_branch_set", "update_up_to_date",
		"update_available", "update_root_required", "update_installed", "update_unexpected_args", "update_unknown_command",
		"status_port_missing", "status_unhealthy", "status_config_invalid", "service_uninstall_prompt",
		"service_uninstall_cancelled", "service_confirm_read_failed", "service_unknown", "service_failed", "service_prepare_identity_failed",
		"update_failed", "maintenance_on", "maintenance_on_note", "maintenance_off", "maintenance_invalid",
	}
	for _, locale := range i18n.Languages() {
		for _, key := range keys {
			if got := i18n.Translate(locale.Code, "server_cli."+key); got == "server_cli."+key {
				t.Errorf("locale %s is missing server_cli.%s", locale.Code, key)
			}
		}
	}
}

func TestExplicitLanguageFlagOverridesEnvironmentAndMaintenanceConfig(t *testing.T) {
	t.Setenv("TIMEZONES_LANG", "de")
	t.Setenv("LANG", "en_US.UTF-8")
	previousOverride := cliLanguageOverride
	t.Cleanup(func() { cliLanguageOverride = previousOverride })
	cfg := config.DefaultConfig()
	if err := configureCLIOutput(Config{Language: "fr", Color: "no"}); err != nil {
		t.Fatal(err)
	}
	if got := serverCLIText("usage"); got != "Utilisation" {
		t.Fatalf("server CLI language = %q, want French despite TIMEZONES_LANG and LANG", got)
	}
	want := i18n.Translate("fr", "maintenance.secret_rotation_usage")
	if got := maintenanceText(cfg, "secret_rotation_usage"); got != want {
		t.Fatalf("maintenance language = %q, want explicit French override %q", got, want)
	}
}

func TestSensitiveMaintenanceCanRePromptNonRootOperatorToken(t *testing.T) {
	cfg := config.DefaultConfig()
	serverValues := cfg.Values["server"].(map[string]any)
	serverValues["token"] = "adm_test_operator_token"
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	os.Stdin = reader
	t.Cleanup(func() {
		os.Stdin = oldStdin
		_ = reader.Close()
		_ = writer.Close()
	})
	if _, err := writer.WriteString("adm_test_operator_token\nadm_test_operator_token\n"); err != nil {
		t.Fatal(err)
	}
	if err := authorizeMaintenanceOperatorForUser(cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := authorizeMaintenanceOperatorForUser(cfg, false); err != nil {
		t.Fatalf("second sensitive-operation authorization failed: %v", err)
	}
}

func TestSecretRotationMaintenanceRejectsInvalidCommandWithLocalizedUsage(t *testing.T) {
	err := runSecretMaintenance("", "", "", nil)
	if err == nil || err.Error() != maintenanceText(nil, "secret_rotation_usage") {
		t.Fatalf("invalid maintenance command error = %v", err)
	}
}

func TestMaintenanceActorIPUsesLocalForCLI(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "")
	if got := maintenanceActorIP(); got != "local" {
		t.Fatalf("local maintenance actor IP = %q", got)
	}
	t.Setenv("SSH_CONNECTION", "192.0.2.8 51234 192.0.2.1 22")
	if got := maintenanceActorIP(); got != "192.0.2.8" {
		t.Fatalf("remote maintenance actor IP = %q", got)
	}
}

func TestSecretRotationTypedConfirmationRejectsMismatch(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	os.Stdin = reader
	t.Cleanup(func() {
		os.Stdin = oldStdin
		_ = reader.Close()
		_ = writer.Close()
	})
	if _, err := writer.WriteString("ROTATE TOKEN\n"); err != nil {
		t.Fatal(err)
	}
	if err := requireTypedConfirmation(maintenanceText(nil, "secret_rotation_confirm"), "ROTATE ENCRYPTION KEY"); err == nil {
		t.Fatalf("confirmation mismatch error = %v", err)
	}
}
