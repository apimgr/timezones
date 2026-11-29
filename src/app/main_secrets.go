package app

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/apimgr/timezones/src/paths"
	"github.com/apimgr/timezones/src/server"
)

func runSecretMaintenance(configDir, dataDir, logsDir string, arguments []string) error {
	command, args := takeMaintenanceCommand(arguments)
	if command != "rotate" || len(args) != 1 || (args[0] != "encryption_key" && args[0] != "installation_secret") {
		return errors.New(maintenanceText(nil, "secret_rotation_usage"))
	}
	name := args[0]
	configDir = effectiveMaintenanceConfigDir(configDir)
	var err error
	configDir, err = paths.SafeDirPath(configDir)
	if err != nil {
		return fmt.Errorf("invalid config directory: %w", err)
	}
	application, store, closeStore, err := openSecurityMaintenance(configDir, dataDir)
	if err != nil {
		return err
	}
	defer closeStore()
	if err := authorizeMaintenanceOperator(application); err != nil {
		return err
	}
	if logsDir == "" {
		logsDir = effectiveMaintenanceLogsDir()
	} else if safe, err := paths.SafeDirPath(logsDir); err == nil {
		logsDir = safe
	} else {
		return fmt.Errorf("invalid log directory: %w", err)
	}
	if name == "encryption_key" {
		if err := server.RecoverEncryptionKeyRotation(context.Background(), configDir, logsDir, application, store); err != nil {
			return fmt.Errorf("%s: %w", maintenanceText(application, "secret_rotation_recovery_failed"), err)
		}
	} else {
		rotationServer := server.New(nil, application, "", "", "", "", "")
		rotationServer.SetDatabase(store)
		rotationServer.SetConfigDir(configDir)
		if err := server.RecoverInstallationSecretRotation(context.Background(), rotationServer, logsDir); err != nil {
			return fmt.Errorf("%s: %w", maintenanceText(application, "installation_rotation_recovery_failed"), err)
		}
	}
	confirmation, reasonPrompt, completed, failed := "secret_rotation_confirm", "secret_rotation_reason", "secret_rotation_complete", "secret_rotation_failed"
	confirmationText := "ROTATE ENCRYPTION KEY"
	if name == "installation_secret" {
		confirmation, reasonPrompt, completed, failed = "installation_rotation_confirm", "installation_rotation_reason", "installation_rotation_complete", "installation_rotation_failed"
		confirmationText = "ROTATE INSTALLATION SECRET"
	}
	if err := requireTypedConfirmation(maintenanceText(application, confirmation), confirmationText); err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		if err := authorizeMaintenanceOperator(application); err != nil {
			return fmt.Errorf("%s: %w", maintenanceText(application, "secret_rotation_auth_repeat"), err)
		}
	}
	reason, err := readMaintenanceReason(maintenanceText(application, reasonPrompt))
	if err != nil {
		return err
	}
	if name == "encryption_key" {
		err = server.RotateEncryptionKey(context.Background(), configDir, logsDir, application, store, maintenanceActorIP(), reason)
	} else {
		err = server.RotateInstallationSecret(context.Background(), configDir, logsDir, application, store, maintenanceActorIP(), reason)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", maintenanceText(application, failed), err)
	}
	fmt.Println(maintenanceText(application, completed))
	return nil
}

func effectiveMaintenanceLogsDir() string {
	if directory := os.Getenv("LOG_DIR"); directory != "" {
		if safe, err := paths.SafeDirPath(directory); err == nil {
			return safe
		}
	}
	return paths.GetLogsDir("timezones")
}
