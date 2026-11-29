package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/apimgr/timezones/src/common/logging"
	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
	"github.com/apimgr/timezones/src/paths"
	"github.com/apimgr/timezones/src/server"
	"github.com/apimgr/timezones/src/timezones"
)

func runSecurityMaintenance(namespace, configDir, dataDir, logsDir string, arguments []string) error {
	command, args := takeMaintenanceCommand(arguments)
	if logsDir == "" {
		logsDir = effectiveMaintenanceLogsDir()
	} else {
		safe, err := paths.SafeDirPath(logsDir)
		if err != nil {
			return fmt.Errorf("invalid log directory: %w", err)
		}
		logsDir = safe
	}
	if namespace == "security" {
		return runSecurityReportCommand(command, args, configDir, dataDir, logsDir)
	}
	if namespace == "pgp" {
		return runPGPMaintenanceCommand(command, args, configDir, dataDir, logsDir)
	}
	return errors.New("usage: --maintenance security <list|show|export|update> | --maintenance pgp <generate|rotate|publish|export|import|delete>")
}

func runSecurityReportCommand(command string, arguments []string, configDir, dataDir, logsDir string) error {
	options, err := parseSecurityMaintenanceOptions(command, arguments)
	if err != nil {
		return err
	}
	application, store, closeStore, err := openSecurityMaintenance(configDir, dataDir)
	if err != nil {
		return err
	}
	defer closeStore()
	ctx := context.Background()
	if err := authorizeMaintenanceOperator(application); err != nil {
		return err
	}
	switch command {
	case "list":
		entries, err := store.ListSecurityReports(ctx, options.status)
		if err != nil {
			return fmt.Errorf("list security reports: %w", err)
		}
		writer := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(writer, "TRACKING ID\tSTATUS\tSEVERITY\tCOMPONENT\tCREATED\tUPDATED")
		for _, entry := range entries {
			fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%s\n", entry.TrackingID, entry.Status, entry.Severity, entry.Component, entry.CreatedAt, entry.UpdatedAt)
		}
		return writer.Flush()
	case "show":
		entry, err := store.GetSecurityReportSummary(ctx, options.trackingID)
		if err != nil {
			return fmt.Errorf("show security report: %w", err)
		}
		fmt.Printf("Tracking ID: %s\nStatus: %s\nSeverity: %s\nComponent: %s\nCreated: %s\nUpdated: %s\nResearcher comment: %s\n", entry.TrackingID, entry.Status, entry.Severity, entry.Component, entry.CreatedAt, entry.UpdatedAt, entry.ResearcherComment)
		if entry.DisclosureDate != nil {
			fmt.Printf("Disclosure date: %s\n", *entry.DisclosureDate)
		}
		return nil
	case "export":
		key, err := config.EncryptionKey(application.Values)
		if err != nil {
			return fmt.Errorf("load encryption key: %w", err)
		}
		ciphertext, err := server.ExportSecurityReportCiphertext(ctx, store, options.trackingID, key)
		clear(key)
		if err != nil {
			return fmt.Errorf("export security report: %w", err)
		}
		if options.output == "-" {
			if _, err := os.Stdout.Write(ciphertext.Body); err != nil {
				return err
			}
		} else {
			output := options.output
			if output == "" {
				output = options.trackingID + ".asc"
			}
			if err := writeMaintenanceFile(output, ciphertext.Body, 0600); err != nil {
				return fmt.Errorf("write encrypted security report: %w", err)
			}
		}
		if err := store.RecordSecurityAuditEvent(ctx, "security.report_exported", "security_report", options.trackingID, maintenanceActorIP(), map[string]string{"algorithm": ciphertext.Algorithm}); err != nil {
			return fmt.Errorf("audit security report export: %w", err)
		}
		return nil
	case "update":
		oldStatus, newStatus, err := store.UpdateSecurityReport(ctx, options.trackingID, options.newStatus, options.comment, options.disclosureDate, options.severity)
		if err != nil {
			return fmt.Errorf("update security report: %w", err)
		}
		if err := store.RecordSecurityAuditEvent(ctx, "security.report_updated", "security_report", options.trackingID, maintenanceActorIP(), map[string]string{"old_status": oldStatus, "new_status": newStatus}); err != nil {
			return fmt.Errorf("audit security report update: %w", err)
		}
		securityLogger, err := logging.Open(logsDir, application.Values, false)
		if err != nil {
			return fmt.Errorf("initialize security log: %w", err)
		}
		if err := server.AppendSecurityReportStatusLog(logsDir, application, options.trackingID, oldStatus, newStatus, securityLogger); err != nil {
			_ = securityLogger.Close()
			return fmt.Errorf("write security report status log: %w", err)
		}
		if err := securityLogger.Close(); err != nil {
			return fmt.Errorf("close security log: %w", err)
		}
		fmt.Printf("Updated report %s: %s → %s\n", options.trackingID, oldStatus, newStatus)
		if options.newStatus != nil && oldStatus != newStatus {
			if err := server.SendSecurityReportStatusNotice(ctx, application, store, dataDir, options.trackingID, oldStatus, newStatus); err != nil {
				log.Printf("security.report_status_notice_failed tracking_id=%s", options.trackingID)
			}
		}
		return nil
	default:
		return errors.New("usage: --maintenance security list [--status STATUS] | show TRACKING_ID | export TRACKING_ID [--output FILE] | update TRACKING_ID [--status STATUS] [--comment TEXT] [--disclosure-date YYYY-MM-DD] [--severity LEVEL]")
	}
}

func runPGPMaintenanceCommand(command string, arguments []string, configDir, dataDir, logsDir string) error {
	configDir = effectiveMaintenanceConfigDir(configDir)
	var err error
	configDir, err = paths.SafeDirPath(configDir)
	if err != nil {
		return fmt.Errorf("invalid config directory: %w", err)
	}
	if dataDir == "" {
		dataDir = os.Getenv("DATA_DIR")
	}
	if dataDir == "" {
		dataDir = paths.GetDataDir("timezones")
	}
	dataDir, err = paths.SafeDirPath(dataDir)
	if err != nil {
		return fmt.Errorf("invalid data directory: %w", err)
	}
	application, store, closeStore, err := openSecurityMaintenance(configDir, dataDir)
	if err != nil {
		return err
	}
	defer closeStore()
	if err := authorizeMaintenanceOperator(application); err != nil {
		return err
	}
	service, err := timezones.NewService(timezonesJSON)
	if err != nil {
		return fmt.Errorf("load timezone data: %w", err)
	}
	app := server.New(service, application, "127.0.0.1", "0", Version, BuildDate, CommitID)
	app.SetDatabase(store)
	app.SetDataDir(dataDir)
	app.SetConfigDir(configDir)
	ctx := context.Background()

	switch command {
	case "generate":
		if len(arguments) != 0 {
			return errors.New("usage: --maintenance pgp generate")
		}
		if err := app.GenerateSecurityPGPKeypair(); err != nil {
			return err
		}
		if err := persistActivePGPMetadata(ctx, store, app, nil, false); err != nil {
			_ = app.DeleteSecurityPGPKeypair()
			return fmt.Errorf("persist PGP key metadata: %w", err)
		}
		if err := app.PublishSecurityPGPKey(ctx, false); err != nil {
			return fmt.Errorf("publish generated PGP key: %w", err)
		}
		if err := store.RecordSecurityAuditEvent(ctx, "security.pgp_generated", "pgp_key", "security", maintenanceActorIP(), nil); err != nil {
			return fmt.Errorf("audit PGP key generation: %w", err)
		}
		fmt.Println("Security PGP keypair generated.")
		return nil
	case "export":
		if len(arguments) < 1 || (arguments[0] != "public" && arguments[0] != "private") || len(arguments) > 3 {
			return errors.New("usage: --maintenance pgp export public [path] | export private <path>")
		}
		kind := arguments[0]
		if kind == "public" {
			if len(arguments) == 1 {
				contents, err := app.ExportSecurityPGPPublicKey()
				if err != nil {
					return err
				}
				_, err = os.Stdout.Write(contents)
				return err
			}
			if len(arguments) != 2 {
				return errors.New("usage: --maintenance pgp export public [path]")
			}
			contents, err := app.ExportSecurityPGPPublicKey()
			if err != nil {
				return err
			}
			return writeMaintenanceFile(arguments[1], contents, 0644)
		}
		if len(arguments) != 2 {
			return errors.New("usage: --maintenance pgp export private <path>")
		}
		if err := authorizeMaintenanceOperator(application); err != nil {
			return err
		}
		reason, err := readMaintenanceReason("Reason for private-key export: ")
		if err != nil {
			return err
		}
		if err := requireTypedConfirmation("Export the decrypted private key to the requested path. Type EXPORT to confirm:", "EXPORT"); err != nil {
			return err
		}
		operatorID := fmt.Sprintf("uid:%d", os.Geteuid())
		if err := store.ReserveSecurityOperation(ctx, operatorID, "pgp_private_export", time.Now().UTC(), time.Hour); err != nil {
			return err
		}
		contents, err := app.ExportSecurityPGPPrivateKey()
		if err != nil {
			return err
		}
		defer clear(contents)
		operator, err := user.Current()
		if err != nil {
			return fmt.Errorf("identify operator for private-key audit: %w", err)
		}
		if err := writeMaintenanceFile(arguments[1], contents, 0600); err != nil {
			return fmt.Errorf("write private PGP key: %w", err)
		}
		if err := server.RecordSecurityAuditFileEvent(ctx, store, logsDir, application, "security.private_key_exported", operator.Username, "local", "pgp_key", "security", map[string]string{"reason": reason}); err != nil {
			_ = os.Remove(arguments[1])
			return err
		}
		return nil
	case "import":
		if len(arguments) != 1 {
			return errors.New("usage: --maintenance pgp import <file>")
		}
		if err := authorizeMaintenanceOperator(application); err != nil {
			return err
		}
		if err := requireTypedConfirmation("Import a security PGP private key. Type IMPORT to confirm:", "IMPORT"); err != nil {
			return err
		}
		contents, err := readMaintenanceKeyFile(arguments[0])
		if err != nil {
			return err
		}
		if err := app.ImportSecurityPGPPrivateKey(contents, false); err != nil {
			if !strings.Contains(err.Error(), "identity does not match") {
				return err
			}
			if err := requireTypedConfirmation("The key identity differs from the configured contact. Type IMPORT MISMATCH to override:", "IMPORT MISMATCH"); err != nil {
				return err
			}
			if err := app.ImportSecurityPGPPrivateKey(contents, true); err != nil {
				return err
			}
		}
		if err := persistActivePGPMetadata(ctx, store, app, nil, false); err != nil {
			return fmt.Errorf("persist imported PGP metadata: %w", err)
		}
		return store.RecordSecurityAuditEvent(ctx, "security.pgp_imported", "pgp_key", "security", maintenanceActorIP(), nil)
	case "delete":
		if len(arguments) != 0 {
			return errors.New("usage: --maintenance pgp delete")
		}
		if err := authorizeMaintenanceOperator(application); err != nil {
			return err
		}
		if err := requireTypedConfirmation("Deleting the key makes PGP-encrypted reports unreadable. Type DELETE PGP KEY to confirm:", "DELETE PGP KEY"); err != nil {
			return err
		}
		if err := persistActivePGPMetadata(ctx, store, app, nil, false); err != nil {
			if !errors.Is(err, database.ErrSecurityPGPMetadataUnavailable) {
				return err
			}
		}
		if err := app.DeleteSecurityPGPKeypair(); err != nil {
			return err
		}
		if err := store.MarkSecurityPGPRevoked(ctx); err != nil && !errors.Is(err, database.ErrSecurityPGPMetadataUnavailable) {
			return err
		}
		return store.RecordSecurityAuditEvent(ctx, "security.pgp_deleted", "pgp_key", "security", maintenanceActorIP(), nil)
	case "rotate":
		if len(arguments) != 0 {
			return errors.New("usage: --maintenance pgp rotate")
		}
		if err := authorizeMaintenanceOperator(application); err != nil {
			return err
		}
		if err := app.RotateSecurityPGPKeypair(ctx); err != nil {
			return err
		}
		if err := app.PublishSecurityPGPKey(ctx, false); err != nil {
			return fmt.Errorf("publish rotated PGP key: %w", err)
		}
		if err := store.RecordSecurityAuditEvent(ctx, "security.pgp_rotated", "pgp_key", "security", maintenanceActorIP(), nil); err != nil {
			return err
		}
		return nil
	case "publish":
		if len(arguments) != 0 {
			return errors.New("usage: --maintenance pgp publish")
		}
		if err := app.PublishSecurityPGPKey(ctx, true); err != nil {
			return err
		}
		return store.RecordSecurityAuditEvent(ctx, "security.pgp_published", "pgp_key", "security", maintenanceActorIP(), nil)
	default:
		return errors.New("usage: --maintenance pgp generate | rotate | publish | export public [path] | export private <path> | import <file> | delete")
	}
}

type securityMaintenanceOptions struct {
	trackingID     string
	status         string
	newStatus      *string
	comment        *string
	disclosureDate *string
	severity       *string
	output         string
}

func parseSecurityMaintenanceOptions(command string, arguments []string) (securityMaintenanceOptions, error) {
	var options securityMaintenanceOptions
	if command == "list" {
		for index := 0; index < len(arguments); index++ {
			if arguments[index] != "--status" || index+1 >= len(arguments) || options.status != "" {
				return options, errors.New("usage: --maintenance security list [--status STATUS]")
			}
			options.status = arguments[index+1]
			index++
		}
		if options.status != "" && !validMaintenanceSecurityStatus(options.status) {
			return options, errors.New("invalid security report status")
		}
		return options, nil
	}
	if command != "show" && command != "export" && command != "update" || len(arguments) == 0 {
		return options, errors.New("usage: --maintenance security list [--status STATUS] | show TRACKING_ID | export TRACKING_ID [--output FILE] | update TRACKING_ID [options]")
	}
	options.trackingID = arguments[0]
	if !validSecurityTrackingID(options.trackingID) {
		return options, errors.New("invalid security tracking ID")
	}
	if command == "show" && len(arguments) != 1 {
		return options, errors.New("usage: --maintenance security show TRACKING_ID")
	}
	if command == "show" {
		return options, nil
	}
	if command == "export" {
		if len(arguments) == 1 {
			return options, nil
		}
		if len(arguments) != 3 || arguments[1] != "--output" || arguments[2] == "" {
			return options, errors.New("usage: --maintenance security export TRACKING_ID [--output FILE]")
		}
		options.output = arguments[2]
		return options, nil
	}
	for index := 1; index < len(arguments); index++ {
		if index+1 >= len(arguments) {
			return options, errors.New("security update option requires a value")
		}
		value := arguments[index+1]
		switch arguments[index] {
		case "--status":
			if options.newStatus != nil || !validMaintenanceSecurityStatus(value) {
				return options, errors.New("invalid security report status")
			}
			options.newStatus = &value
		case "--comment":
			if options.comment != nil {
				return options, errors.New("duplicate --comment")
			}
			options.comment = &value
		case "--disclosure-date":
			if options.disclosureDate != nil {
				return options, errors.New("duplicate --disclosure-date")
			}
			if _, err := time.Parse("2006-01-02", value); err != nil {
				return options, errors.New("disclosure date must use YYYY-MM-DD")
			}
			options.disclosureDate = &value
		case "--severity":
			if options.severity != nil || !validMaintenanceSeverity(value) {
				return options, errors.New("invalid security report severity")
			}
			options.severity = &value
		default:
			return options, errors.New("unknown security update option")
		}
		index++
	}
	if options.newStatus == nil && options.comment == nil && options.disclosureDate == nil && options.severity == nil {
		return options, errors.New("security update requires at least one field")
	}
	return options, nil
}

func openSecurityMaintenance(configDir, dataDir string) (*config.Config, *database.Store, func(), error) {
	configDir = effectiveMaintenanceConfigDir(configDir)
	if dataDir == "" {
		dataDir = os.Getenv("DATA_DIR")
	}
	if dataDir == "" {
		dataDir = paths.GetDataDir("timezones")
	}
	configDir, err := paths.SafeDirPath(configDir)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("invalid config directory: %w", err)
	}
	dataDir, err = paths.SafeDirPath(dataDir)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("invalid data directory: %w", err)
	}
	if err := paths.EnsureDir(configDir); err != nil {
		return nil, nil, nil, err
	}
	legacySecrets := map[string]string{}
	secretEvents := make([]string, 0)
	config.SetFirstStartDisclosure(func(token string) { fmt.Printf("Operator token (copy it now): %s\n", token) })
	config.SetLegacySecretImporter(func(name string, value any) error { legacySecrets[name] = fmt.Sprint(value); return nil })
	config.SetAuditSecretGeneratedWriter(func(event, key string) { secretEvents = append(secretEvents, event+"\x00"+key) })
	defer func() {
		config.SetFirstStartDisclosure(nil)
		config.SetLegacySecretImporter(nil)
		config.SetAuditSecretGeneratedWriter(nil)
	}()
	application, err := config.Load(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load configuration: %w", err)
	}
	store, err := openDatabase(application, dataDir, legacySecrets)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("initialize database: %w", err)
	}
	if err := persistLegacySecrets(store, application, legacySecrets); err != nil {
		_ = store.Close()
		return nil, nil, nil, fmt.Errorf("migrate legacy secrets: %w", err)
	}
	for _, event := range secretEvents {
		parts := strings.SplitN(event, "\x00", 2)
		if len(parts) == 2 {
			if err := writeSecretAuditEvent(store, application, parts[0], parts[1]); err != nil {
				_ = store.Close()
				return nil, nil, nil, fmt.Errorf("audit generated secret: %w", err)
			}
		}
	}
	return application, store, func() { _ = store.Close() }, nil
}

func effectiveMaintenanceConfigDir(configDir string) string {
	if configDir == "" {
		configDir = os.Getenv("CONFIG_DIR")
	}
	if configDir == "" {
		configDir = paths.GetConfigDir("timezones")
	}
	return configDir
}

func persistActivePGPMetadata(ctx context.Context, store *database.Store, app *server.Server, rotatedAt *string, revoked bool) error {
	fingerprint, createdAt, expiresAt, err := app.SecurityPGPKeyInfo()
	if err != nil {
		return err
	}
	keyservers, _ := json.Marshal([]string{})
	return store.SetSecurityPGPMetadata(ctx, database.SecurityPGPMetadata{Fingerprint: fingerprint, CreatedAt: createdAt, ExpiresAt: expiresAt, LastRotatedAt: rotatedAt, KeyserversPublished: string(keyservers), Revoked: revoked})
}

func takeMaintenanceCommand(arguments []string) (string, []string) {
	if len(arguments) == 0 {
		return "", nil
	}
	return arguments[0], arguments[1:]
}

func validMaintenanceSecurityStatus(value string) bool {
	switch value {
	case "received", "triaged", "confirmed", "patching", "disclosed", "wont_fix":
		return true
	default:
		return false
	}
}

func validMaintenanceSeverity(value string) bool {
	switch value {
	case "critical", "high", "medium", "low", "informational":
		return true
	default:
		return false
	}
}

func validSecurityTrackingID(value string) bool {
	if len(value) != 20 || !strings.HasPrefix(value, "sec_") {
		return false
	}
	for _, current := range value[4:] {
		if !strings.ContainsRune("0123456789abcdef", current) {
			return false
		}
	}
	return true
}

func writeMaintenanceFile(path string, contents []byte, mode os.FileMode) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if info, err := os.Lstat(abs); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return errors.New("refusing to replace a non-regular output path")
		}
		return errors.New("output file already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		_ = os.Remove(abs)
		return err
	}
	if _, err := file.Write(contents); err != nil {
		_ = file.Close()
		_ = os.Remove(abs)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(abs)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(abs)
		return err
	}
	return nil
}

func readMaintenanceKeyFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() < 1 || info.Size() > 1<<20 {
		return nil, errors.New("invalid PGP key input file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, (1<<20)+1))
}

func readMaintenanceReason(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	line, err := readMaintenanceLine()
	if err != nil {
		return "", errors.New(maintenanceText(nil, "secret_rotation_reason_input_failed"))
	}
	reason := strings.TrimSpace(line)
	if reason == "" || len([]rune(reason)) > 500 || strings.ContainsAny(reason, "\r\n\x00") {
		return "", errors.New(maintenanceText(nil, "secret_rotation_reason_invalid"))
	}
	return reason, nil
}

func maintenanceActorIP() string {
	fields := strings.Fields(os.Getenv("SSH_CONNECTION"))
	if len(fields) > 0 {
		return fields[0]
	}
	return "local"
}
