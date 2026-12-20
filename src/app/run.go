package app

import (
	"bufio"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/timezones/src/blocklist"
	"github.com/apimgr/timezones/src/cache"
	commonbanner "github.com/apimgr/timezones/src/common/banner"
	"github.com/apimgr/timezones/src/common/logging"
	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
	"github.com/apimgr/timezones/src/geoip"
	"github.com/apimgr/timezones/src/mode"
	"github.com/apimgr/timezones/src/overlay"
	"github.com/apimgr/timezones/src/paths"
	"github.com/apimgr/timezones/src/scheduler"
	"github.com/apimgr/timezones/src/server"
	"github.com/apimgr/timezones/src/server/banner"
	"github.com/apimgr/timezones/src/service"
	"github.com/apimgr/timezones/src/ssl"
	"github.com/apimgr/timezones/src/timezones"
	"gopkg.in/yaml.v3"
)

func run(ctx context.Context, runtimeConfig Config) (runErr error) {
	previousLanguage, languageWasSet := os.LookupEnv("TIMEZONES_LANG")
	previousLanguageOverride := cliLanguageOverride
	defer func() {
		cliLanguageOverride = previousLanguageOverride
		var restoreErr error
		if languageWasSet {
			restoreErr = os.Setenv("TIMEZONES_LANG", previousLanguage)
		} else {
			restoreErr = os.Unsetenv("TIMEZONES_LANG")
		}
		if restoreErr != nil && runErr == nil {
			runErr = fmt.Errorf("restore output language environment: %w", restoreErr)
		}
	}()
	if err := configureCLIOutput(runtimeConfig); err != nil {
		return err
	}
	if runtimeConfig.Shell != "" {
		action := runtimeConfig.Shell
		if action == "true" {
			action = strings.Join(runtimeConfig.Args, " ")
		} else if len(runtimeConfig.Args) > 0 {
			action += " " + strings.Join(runtimeConfig.Args, " ")
		}
		return runServerShell(action)
	}
	Version = runtimeConfig.Build.Version
	CommitID = runtimeConfig.Build.CommitID
	BuildDate = runtimeConfig.Build.BuildDate
	BuildEpoch = runtimeConfig.Build.BuildEpoch
	OfficialSite = runtimeConfig.Build.OfficialSite
	timezonesJSON = runtimeConfig.TimezoneData
	port := &runtimeConfig.Port
	address := &runtimeConfig.Address
	configDir := &runtimeConfig.ConfigDir
	dataDir := &runtimeConfig.DataDir
	cacheDir := &runtimeConfig.CacheDir
	logsDir := &runtimeConfig.LogsDir
	backupDir := &runtimeConfig.BackupDir
	showVersion := &runtimeConfig.ShowVersion
	showStatus := &runtimeConfig.ShowStatus
	showHelp := &runtimeConfig.ShowHelp
	serviceCmd := &runtimeConfig.Service
	maintenanceMode := &runtimeConfig.Maintenance
	modeFlag := &runtimeConfig.Mode
	updateFlag := optionalStringFlag(runtimeConfig.UpdateCommand)
	arguments := append([]string(nil), runtimeConfig.Args...)

	// Show help
	if *showHelp {
		if updateFlag == "true" {
			return runUpdateCommand("--help", nil)
		}
		printHelp()
		return nil
	}

	// Handle update command
	if updateFlag != "" {
		command := string(updateFlag)
		if command == "true" {
			command = "yes"
			if len(arguments) > 0 && !strings.HasPrefix(arguments[0], "-") {
				command, arguments = arguments[0], arguments[1:]
			}
		}
		if err := runUpdateCommand(command, arguments); err != nil {
			return errors.New(serverCLIFormat("update_failed", map[string]string{"error": err.Error()}))
		}
		return nil
	}

	// Show version
	if *showVersion {
		printVersion()
		return nil
	}

	// Status check probes the configured HTTP health endpoint.
	if *showStatus {
		statusConfigDir := *configDir
		if statusConfigDir == "" {
			statusConfigDir = os.Getenv("CONFIG_DIR")
		}
		if statusConfigDir == "" {
			statusConfigDir = paths.GetConfigDir("timezones")
		}
		var pathErr error
		statusConfigDir, pathErr = paths.SafeDirPath(statusConfigDir)
		if pathErr != nil {
			return errors.New(serverCLIFormat("status_config_invalid", map[string]string{"error": pathErr.Error()}))
		}
		configuredPort, configuredAddress := readServerListenerConfig(statusConfigDir)
		statusAddress := *address
		if statusAddress == "" {
			statusAddress = os.Getenv("LISTEN")
		}
		if statusAddress == "" {
			statusAddress = configuredAddress
		}
		if statusAddress == "" || statusAddress == "0.0.0.0" || statusAddress == "::" || statusAddress == "[::]" {
			statusAddress = "127.0.0.1"
		}
		statusPort := *port
		if statusPort == "" {
			statusPort = os.Getenv("PORT")
		}
		if statusPort == "" {
			statusPort = configuredPort
		}
		if statusPort == "" && isApplicationContainer() {
			statusPort = "80"
		}
		if statusPort == "" {
			return errors.New(serverCLIText("status_port_missing"))
		}
		if checkStatus(statusAddress, statusPort) != 0 {
			return errors.New(styleCLIError(serverCLIFormat("status_unhealthy", map[string]string{"address": statusAddress, "port": statusPort})))
		}
		return nil
	}

	// Handle service commands
	if *serviceCmd != "" {
		if err := handleServiceCommand(*serviceCmd, runtimeConfig); err != nil {
			return errors.New(serverCLIFormat("service_failed", map[string]string{"error": err.Error()}))
		}
		return nil
	}

	// Handle maintenance mode
	if *maintenanceMode != "" {
		if *maintenanceMode == "update" {
			command := "yes"
			if len(arguments) > 0 {
				command, arguments = arguments[0], arguments[1:]
			}
			if err := runUpdateCommand(command, arguments); err != nil {
				return errors.New(serverCLIFormat("update_failed", map[string]string{"error": err.Error()}))
			}
			return nil
		}
		if *maintenanceMode == "token" {
			return runTokenMaintenance(*configDir, *dataDir, arguments)
		}
		if *maintenanceMode == "secret" {
			return runSecretMaintenance(*configDir, *dataDir, *logsDir, arguments)
		}
		if *maintenanceMode == "scheduler" {
			return runSchedulerMaintenance(*configDir, *dataDir, arguments)
		}
		if *maintenanceMode == "backup" || *maintenanceMode == "restore" {
			return runBackupMaintenance(*maintenanceMode, *configDir, *dataDir, *backupDir, arguments)
		}
		if *maintenanceMode == "security" || *maintenanceMode == "pgp" {
			return runSecurityMaintenance(*maintenanceMode, *configDir, *dataDir, *logsDir, arguments)
		}
		handleMaintenanceMode(*maintenanceMode)
		return nil
	}

	log.Printf("Starting Timezones API v%s", Version)

	// Determine directories
	appName := "timezones"
	if *configDir == "" {
		*configDir = os.Getenv("CONFIG_DIR")
		if *configDir == "" {
			*configDir = paths.GetConfigDir(appName)
		}
	}
	if *dataDir == "" {
		*dataDir = os.Getenv("DATA_DIR")
		if *dataDir == "" {
			*dataDir = paths.GetDataDir(appName)
		}
	}
	if *cacheDir == "" {
		*cacheDir = paths.GetCacheDir(appName)
	}
	if *logsDir == "" {
		*logsDir = paths.GetLogsDir(appName)
	}
	if *backupDir == "" {
		*backupDir = paths.GetBackupDir(appName, *dataDir)
	}
	for _, directory := range []*string{configDir, dataDir, cacheDir, logsDir, backupDir} {
		safe, err := paths.SafeDirPath(*directory)
		if err != nil {
			return fmt.Errorf("invalid application directory: %w", err)
		}
		resolved, err := paths.ResolveOwnedPath(safe, true, true)
		if err != nil {
			return fmt.Errorf("resolve application directory %s: %w", safe, err)
		}
		*directory = resolved
	}
	databaseDir, err := resolveDatabaseDir(*dataDir, os.Getenv("DATABASE_DIR"))
	if err != nil {
		return fmt.Errorf("invalid database directory: %w", err)
	}
	databaseDir, err = paths.ResolveOwnedPath(databaseDir, true, true)
	if err != nil {
		return fmt.Errorf("resolve database directory: %w", err)
	}

	// Create project directories before opening configuration or data files.
	directoryMode := os.FileMode(0755)
	if os.Geteuid() != 0 {
		directoryMode = 0700
	}
	for _, directory := range []string{*configDir, *dataDir, *cacheDir, *logsDir} {
		if err := os.MkdirAll(directory, directoryMode); err != nil {
			return fmt.Errorf("create application directory: %w", err)
		}
		if err := os.Chmod(directory, directoryMode); err != nil {
			return fmt.Errorf("set application directory permissions: %w", err)
		}
	}
	privateDirectories := []string{
		filepath.Join(*configDir, "server.d"),
		filepath.Join(*configDir, "ssl"),
		filepath.Join(*configDir, "tor"),
		filepath.Join(*configDir, "i2p"),
		filepath.Join(*dataDir, "assets"),
		filepath.Join(*dataDir, "db"),
		filepath.Join(*dataDir, "security"),
		filepath.Join(*dataDir, "tor"),
		filepath.Join(*dataDir, "tor", "site"),
		databaseDir,
	}
	for _, directory := range privateDirectories {
		resolved, resolveErr := paths.ResolveOwnedPath(directory, true, true)
		if resolveErr != nil {
			log.Printf("WARN: app-owned directory unavailable %s: %v", directory, resolveErr)
			continue
		}
		if chmodErr := os.Chmod(resolved, 0700); chmodErr != nil {
			log.Printf("WARN: cannot secure app-owned directory %s: %v", directory, chmodErr)
		}
	}
	backupDirReady := true
	if err := os.MkdirAll(*backupDir, directoryMode); err != nil {
		backupDirReady = false
		log.Printf("ERROR: %v", backupDirectoryError(*backupDir, err))
	} else if err := os.Chmod(*backupDir, directoryMode); err != nil {
		backupDirReady = false
		log.Printf("ERROR: %v", backupDirectoryError(*backupDir, err))
	} else if err := backupWriteProbe(*backupDir); err != nil {
		backupDirReady = false
		log.Printf("ERROR: %v", backupDirectoryError(*backupDir, err))
	}
	configPath := filepath.Join(*configDir, "server.yml")
	earlySettings := config.ReadStartupSettings(configPath)
	daemonize := earlySettings.Daemonize
	if runtimeConfig.DaemonSet {
		daemonize = runtimeConfig.Daemon
	} else if runtimeConfig.Daemon {
		daemonize = true
	}
	if detached, detachErr := maybeDaemonize(daemonize, runtimeConfig.Listener != nil); detachErr != nil {
		return detachErr
	} else if detached {
		return nil
	}
	if err := recoverPendingServerUpdate(*dataDir); err != nil {
		return fmt.Errorf("recover pending server update: %w", err)
	}
	loggingManager, err := logging.Open(*logsDir, nil, runtimeConfig.DebugEnabled)
	if err != nil {
		return fmt.Errorf("initialize logging: %w", err)
	}
	defer func() {
		if err := loggingManager.Close(); err != nil {
			log.Printf("Log shutdown failed: %v", err)
		}
	}()
	previousLogWriter := log.Writer()
	previousLogFlags := log.Flags()
	defer log.SetOutput(previousLogWriter)
	defer log.SetFlags(previousLogFlags)
	log.SetFlags(0)
	log.SetOutput(loggingManager.ConsoleWriter())
	schedulerLogger := log.New(loggingManager, "", 0)
	pidPath, cleanupPID, err := preparePIDFile(runtimeConfig, earlySettings.PIDFile, *dataDir)
	if err != nil {
		return err
	}
	if cleanupPID != nil {
		defer cleanupPID()
		log.Printf("PID file: %s", pidPath)
	}

	log.Printf("Config directory: %s", *configDir)

	// Queue config migration events until the persistent database is available.
	var eventMu sync.Mutex
	var secretEvents []string
	var legacySecrets = map[string]string{}
	config.SetAuditSecretGeneratedWriter(func(event, key string) {
		eventMu.Lock()
		defer eventMu.Unlock()
		secretEvents = append(secretEvents, event+"\x00"+key)
	})
	var generatedAdminToken string
	config.SetFirstStartDisclosure(func(token string) { generatedAdminToken = token })
	config.SetLegacySecretImporter(func(name string, value any) error {
		eventMu.Lock()
		defer eventMu.Unlock()
		legacySecrets[name] = fmt.Sprint(value)
		return nil
	})
	defer config.SetAuditSecretGeneratedWriter(nil)
	defer config.SetFirstStartDisclosure(nil)
	defer config.SetLegacySecretImporter(nil)

	// Load configuration from the canonical file-only configuration tree.
	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	if value := strings.TrimSpace(os.Getenv("TIMEZONES_OUTPUT_EMOJI")); value != "" {
		enabled, parseErr := config.ParseBool(value, false)
		if parseErr != nil {
			log.Printf("WARN: invalid TIMEZONES_OUTPUT_EMOJI value; keeping configured default")
		} else {
			cfg = config.ApplyRuntimeOverride(cfg, "output.emoji", enabled, config.ValueSource{Layer: "environment", Name: "TIMEZONES_OUTPUT_EMOJI"})
		}
	}
	if runtimeConfig.ShowConfig {
		if runtimeConfig.Port != "" {
			cfg = config.ApplyRuntimeOverride(cfg, "server.port", runtimeConfig.Port, config.ValueSource{Layer: "flag", Name: "--port"})
		} else if value := strings.TrimSpace(os.Getenv("PORT")); value != "" {
			cfg = config.ApplyRuntimeOverride(cfg, "server.port", value, config.ValueSource{Layer: "environment", Name: "PORT"})
		}
		if runtimeConfig.Address != "" {
			cfg = config.ApplyRuntimeOverride(cfg, "server.address", runtimeConfig.Address, config.ValueSource{Layer: "flag", Name: "--address"})
		} else if value := strings.TrimSpace(os.Getenv("LISTEN")); value != "" {
			cfg = config.ApplyRuntimeOverride(cfg, "server.address", value, config.ValueSource{Layer: "environment", Name: "LISTEN"})
		}
		if runtimeConfig.Mode != "" {
			cfg = config.ApplyRuntimeOverride(cfg, "server.mode", runtimeConfig.Mode, config.ValueSource{Layer: "flag", Name: "--mode"})
		}
		if runtimeConfig.BaseURL != "" {
			cfg = config.ApplyRuntimeOverride(cfg, "server.baseurl", runtimeConfig.BaseURL, config.ValueSource{Layer: "flag", Name: "--baseurl"})
		}
		if runtimeConfig.I2P != "" {
			cfg = config.ApplyRuntimeOverride(cfg, "server.i2p.enabled", runtimeConfig.I2P == "true", config.ValueSource{Layer: "flag", Name: "--i2p"})
		}
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(cfg.DiagnosticSettings())
	}
	windowContext, stopWindowWatch := context.WithCancel(ctx)
	defer stopWindowWatch()
	commonbanner.WatchWindowSize(windowContext)
	if err := configureOutputColor(runtimeConfig.Color, nestedConfigString(cfg.Values, "output", "color")); err != nil {
		return err
	}
	if err := applyRuntimeBaseURL(cfg, runtimeConfig.BaseURL); err != nil {
		return fmt.Errorf("invalid --baseurl: %w", err)
	}
	selectedMode := strings.TrimSpace(*modeFlag)
	if selectedMode == "" {
		selectedMode = strings.TrimSpace(os.Getenv("MODE"))
	}
	if selectedMode == "" {
		selectedMode = strings.TrimSpace(cfg.Server.Mode)
	}
	if selectedMode == "" {
		selectedMode = "production"
	}
	runtimeConfig.DebugEnabled = resolveDebugEnabled(runtimeConfig.Debug, runtimeConfig.DebugSet, os.Getenv("DEBUG"), selectedMode)
	if err := mode.Initialize(selectedMode); err != nil {
		return fmt.Errorf("invalid application mode: %w", err)
	}
	mode.SetDebugEnabled(runtimeConfig.DebugEnabled)
	if err := loggingManager.Configure(cfg.Values, runtimeConfig.DebugEnabled); err != nil {
		return fmt.Errorf("configure logging: %w", err)
	}
	auditPolicy, _ := loggingManager.RotationPolicy("audit")
	loggingManager.SetRotationHandler("audit", func(now time.Time) error {
		return server.RotateAuditLog(*logsDir, cfg, auditPolicy.Rotate, auditPolicy.Keep, auditPolicy.Compress, now)
	})
	loggingManager.SetRotationHandler("security", func(now time.Time) error {
		return loggingManager.RotateKind("security", now)
	})
	if runtimeConfig.DebugEnabled {
		log.Printf("Running in mode: %s [debugging]", mode.Get())
	} else {
		log.Printf("Running in mode: %s", mode.Get())
	}
	var configSnapshot atomic.Pointer[config.Config]
	configSnapshot.Store(cfg)
	i2pExplicit := false
	if configured := strings.TrimSpace(os.Getenv("I2P_ENABLED")); configured != "" {
		if enabled, parseErr := config.ParseBool(configured, false); parseErr == nil {
			setConfigValue(cfg.Values, enabled, "server", "i2p", "enabled")
			i2pExplicit = true
		} else {
			log.Printf("WARN: invalid I2P_ENABLED value; keeping configured default")
		}
	}
	if runtimeConfig.I2P != "" {
		enabled, parseErr := config.ParseBool(runtimeConfig.I2P, false)
		if parseErr != nil {
			return fmt.Errorf("invalid --i2p value %q: expected a boolean value", runtimeConfig.I2P)
		}
		setConfigValue(cfg.Values, enabled, "server", "i2p", "enabled")
		i2pExplicit = true
	}
	if !i2pExplicit && !configHasExplicitI2P(cfg) && isApplicationContainer() {
		setConfigValue(cfg.Values, true, "server", "i2p", "enabled")
	}

	dbStore, err := openDatabaseAt(cfg, *dataDir, databaseDir, legacySecrets)
	if err != nil {
		var schemaError *database.SchemaMigrationError
		if errors.As(err, &schemaError) {
			log.Printf("ERROR: %v; entering database maintenance mode", schemaError)
		} else {
			log.Printf("ERROR: database initialization failed; entering database maintenance mode")
		}
		retry := func() (*database.Store, error) {
			return openDatabaseAt(cfg, *dataDir, databaseDir, legacySecrets)
		}
		return waitForDatabaseRecovery(ctx, runtimeConfig, cfg, nil, retry)
	}
	if dbStore.MirrorStatus() == database.MirrorMaintenance {
		return waitForDatabaseRecovery(ctx, runtimeConfig, cfg, dbStore, func() (*database.Store, error) {
			return openDatabaseAt(cfg, *dataDir, databaseDir, legacySecrets)
		})
	}
	processUpdateRollbackNotice(ctx, *dataDir, cfg, dbStore)
	defer func() {
		if err := dbStore.Close(); err != nil {
			log.Printf("Database shutdown failed: %v", err)
		}
	}()
	if err := persistLegacySecrets(dbStore, cfg, legacySecrets); err != nil {
		return fmt.Errorf("migrate legacy secrets: %w", err)
	}
	if err := server.RecoverEncryptionKeyRotation(ctx, *configDir, *logsDir, cfg, dbStore); err != nil {
		return fmt.Errorf("recover encryption key rotation: %w", err)
	}
	installationRotationServer := server.New(nil, cfg, "", "", "", "", "")
	installationRotationServer.SetDatabase(dbStore)
	installationRotationServer.SetConfigDir(*configDir)
	if err := server.RecoverInstallationSecretRotation(ctx, installationRotationServer, *logsDir); err != nil {
		return fmt.Errorf("recover installation secret rotation: %w", err)
	}
	for _, event := range secretEvents {
		parts := strings.SplitN(event, "\x00", 2)
		if len(parts) == 2 {
			if err := writeSecretAuditEvent(dbStore, cfg, parts[0], parts[1]); err != nil {
				log.Printf("Failed to record generated secret audit event: %v", err)
			}
		}
	}
	secretEvents = nil
	if backupDirReady {
		if err := cleanupScheduledBackups(ctx, cfg, *dataDir, *backupDir, nestedConfigString(cfg.Values, "server", "backup", "encryption_password")); err != nil {
			log.Printf("WARN: startup backup retention cleanup failed: %v", err)
		}
	}

	// Initialize timezones service with embedded JSON data
	tzService, err := timezones.NewService(runtimeConfig.TimezoneData)
	if err != nil {
		return fmt.Errorf("initialize timezones service: %w", err)
	}

	log.Printf("Loaded %d timezones", tzService.Count())

	// Determine server configuration
	portFlagProvided := *port != ""
	if *port == "" {
		*port = os.Getenv("PORT")
	}
	if *port == "" {
		*port = earlySettings.Port
	}
	if *port == "" {
		if isApplicationContainer() {
			*port = "80"
		} else {
			*port, err = randomUnusedPort()
			if err != nil {
				return fmt.Errorf("select an unused port: %w", err)
			}
		}
	}
	if (portFlagProvided || cfg.Server.Port == "") && runtimeConfig.Listener == nil {
		cfg.Server.Port = *port
		if err := config.Save(); err != nil {
			return fmt.Errorf("save selected server port: %w", err)
		}
	}
	if *address == "" {
		*address = os.Getenv("LISTEN")
		if *address == "" {
			*address = earlySettings.Address
		}
		if *address == "" {
			*address = "[::]"
		}
	}

	listenerPorts, err := parseListenerPorts(*port)
	if err != nil {
		return fmt.Errorf("invalid server port configuration: %w", err)
	}
	if runtimeConfig.Listener != nil {
		listenerAddress, ok := runtimeConfig.Listener.Addr().(*net.TCPAddr)
		if !ok {
			return errors.New("injected listener must use TCP")
		}
		listenerPorts = []string{strconv.Itoa(listenerAddress.Port)}
	}
	boundListeners := make([]net.Listener, len(listenerPorts))
	if runtimeConfig.Listener != nil {
		boundListeners[0] = runtimeConfig.Listener
	} else {
		ipv4FallbackLogged := false
		for index, listenerPort := range listenerPorts {
			listenAddress := normalizeListenAddress(*address)
			listener, listenErr := net.Listen("tcp", net.JoinHostPort(listenAddress, listenerPort))
			if listenErr != nil && (listenAddress == "::" || listenAddress == "") && ipv6Unavailable(listenErr) {
				listener, listenErr = net.Listen("tcp", net.JoinHostPort("0.0.0.0", listenerPort))
				if listenErr == nil && !ipv4FallbackLogged {
					log.Printf("WARN: IPv6 is unavailable; listening on 0.0.0.0")
					ipv4FallbackLogged = true
					*address = "0.0.0.0"
				}
			}
			if listenErr != nil {
				for _, bound := range boundListeners {
					if bound != nil {
						_ = bound.Close()
					}
				}
				return fmt.Errorf("listen on %s:%s: %w", *address, listenerPort, listenErr)
			}
			boundListeners[index] = listener
		}
		defer func() {
			for _, bound := range boundListeners {
				if bound != nil {
					_ = bound.Close()
				}
			}
		}()
		if err := dropToServiceIdentity([]string{*configDir, *dataDir, *cacheDir, *logsDir}, *backupDir, *dataDir, nestedConfigString(cfg.Values, "server", "logs", "audit", "group")); err != nil {
			return fmt.Errorf("prepare service identity: %w", err)
		}
		if backupDirReady {
			if err := backupWriteProbe(*backupDir); err != nil {
				backupDirReady = false
				log.Printf("ERROR: %v", backupDirectoryError(*backupDir, err))
			}
		}
	}
	primaryPort := listenerPorts[0]
	if len(listenerPorts) == 2 {
		primaryPort = listenerPorts[0]
	}
	// Create the application router after resolving the listener configuration.
	srv := server.New(tzService, cfg, *address, primaryPort, Version, BuildDate, CommitID)
	srv.SetAccessLogger(loggingManager)
	srv.SetDatabase(dbStore)
	srv.SetDataDir(*dataDir)
	srv.SetConfigDir(*configDir)
	srv.SetLogsDir(*logsDir)
	cacheStore, err := cache.NewFromConfig(cfg.Values, *configDir)
	if err != nil {
		return fmt.Errorf("configure cache: %w", err)
	}
	srv.SetCacheProbe(cacheStore)
	defer cacheStore.Close()
	geoIPDatabase, err := geoip.New(filepath.Join(*dataDir, geoip.DatabaseDir))
	if err != nil {
		return fmt.Errorf("initialize GeoIP database: %w", err)
	}
	geoIPDatabase.SetLogger(log.Printf)
	if runtimeConfig.GeoIPUpdater != nil {
		if err := geoIPDatabase.SetUpdater(runtimeConfig.GeoIPUpdater); err != nil {
			return fmt.Errorf("configure GeoIP updater: %w", err)
		}
	}
	srv.SetGeoIP(geoIPDatabase)
	defer geoIPDatabase.Close()
	blConfig := blocklistConfigFromValues(cfg.Values)
	if runtimeConfig.BlocklistConfig != nil {
		blConfig = *runtimeConfig.BlocklistConfig
	}
	if err := blocklist.ValidateConfig(blConfig); err != nil {
		return fmt.Errorf("invalid blocklist configuration: %w", err)
	}
	blocklistOptions := []blocklist.Option{blocklist.WithLogger(log.Printf)}
	blocklistOptions = append(blocklistOptions, blocklist.WithTrustedNetworks(trustedProxyNetworks(cfg.Values)))
	if runtimeConfig.BlocklistClient != nil {
		blocklistOptions = append(blocklistOptions, blocklist.WithHTTPClient(runtimeConfig.BlocklistClient))
	}
	blocklistManager, err := blocklist.New(filepath.Join(*dataDir, "security", "blocklists"), blConfig, blocklistOptions...)
	if err != nil {
		return fmt.Errorf("initialize blocklists: %w", err)
	}
	srv.SetBlocklists(blocklistManager)
	defer blocklistManager.Close()
	if blConfig.Enabled && blConfig.AutoUpdate && len(blocklistManager.Health(time.Now())) > 0 {
		go func() {
			if err := blocklistManager.Update(ctx); err != nil {
				log.Printf("WARN blocklist initial update failed: %v", err)
			}
		}()
	}
	if err := srv.RecoverSecurityPGPRotation(context.Background()); err != nil {
		return fmt.Errorf("recover security PGP rotation: %w", err)
	}
	sslSettings := sslConfigFromValues(cfg.Values, *configDir)
	var tlsManager *ssl.Manager
	schedulerTasks := scheduler.BuiltinSchedulerTasks(cfg.Server.Scheduler, map[string]func(context.Context) error{
		"ssl_renewal": func(ctx context.Context) error {
			if tlsManager == nil {
				return nil
			}
			return tlsManager.RenewCertificates(ctx, configuredDomains(sslSettings.FQDN))
		},
		"geoip_update": func(ctx context.Context) error {
			if err := geoIPDatabase.Update(ctx); err != nil {
				return err
			}
			srv.RefreshHealthChecks()
			return nil
		},
		"blocklist_update": func(ctx context.Context) error {
			if settings := blocklistManager.Settings(); !settings.Enabled || !settings.AutoUpdate {
				return nil
			}
			if err := blocklistManager.Update(ctx); err != nil {
				return err
			}
			srv.RefreshHealthChecks()
			return nil
		},
		"log_rotation": func(context.Context) error { return rotateConfiguredLogs(loggingManager) },
		"security_cleanup": func(ctx context.Context) error {
			geoIPDatabase.WarnGoneSources(time.Now().UTC())
			blocklistManager.WarnGoneSources(time.Now().UTC())
			currentConfig, err := loadCurrentConfigSnapshot(&configSnapshot)
			if err != nil {
				return err
			}
			now := time.Now().UTC()
			if _, err := dbStore.RotateAutomaticSecret(ctx, "cookie_signing_key", 90*24*time.Hour, 7*24*time.Hour, false, now); err != nil {
				return fmt.Errorf("rotate cookie signing key: %w", err)
			}
			if _, err := dbStore.RotateAutomaticSecret(ctx, "csrf_token_secret", 180*24*time.Hour, 0, false, now); err != nil {
				return fmt.Errorf("rotate CSRF token secret: %w", err)
			}
			if err := dbStore.CleanupAutomaticSecretGrace(ctx, now); err != nil {
				return fmt.Errorf("clean up automatic secret grace: %w", err)
			}
			if err := server.RecoverEncryptionKeyRotation(ctx, *configDir, *logsDir, currentConfig, dbStore); err != nil {
				return err
			}
			installationRotationServer := server.New(nil, currentConfig, "", "", "", "", "")
			installationRotationServer.SetDatabase(dbStore)
			installationRotationServer.SetConfigDir(*configDir)
			if err := server.RecoverInstallationSecretRotation(ctx, installationRotationServer, *logsDir); err != nil {
				return err
			}
			if _, err := dbStore.CleanupExpiredIPBlocks(ctx, time.Now()); err != nil {
				return err
			}
			retention := configInt(nestedConfigValue(currentConfig.Values, "server", "security", "reports", "retention_days"))
			if retention <= 0 {
				retention = 365
			}
			if _, err := dbStore.CleanupSecurityReports(ctx, retention, time.Now()); err != nil {
				return err
			}
			if _, err := dbStore.CleanupCaptchaChallenges(ctx, time.Now().Unix()); err != nil {
				return err
			}
			unlock := srv.LockSecurityPGPKeypair()
			defer unlock()
			metadata, err := dbStore.GetSecurityPGPMetadata(ctx)
			if err == database.ErrSecurityPGPMetadataUnavailable {
				return nil
			}
			if err != nil {
				return err
			}
			if metadata.LastRotatedAt == nil {
				return nil
			}
			rotated, err := time.Parse(time.RFC3339, *metadata.LastRotatedAt)
			if err != nil {
				return fmt.Errorf("parse PGP key rotation timestamp: %w", err)
			}
			if time.Since(rotated) < 30*24*time.Hour {
				return nil
			}
			oldKey := filepath.Join(*configDir, "security", "pgp.priv.old.asc.enc")
			if err := os.Remove(oldKey); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove retired PGP private key: %w", err)
			}
			return nil
		},
		"keyserver_retry": func(ctx context.Context) error { return srv.RetrySecurityPGPKeyservers(ctx) },
		"backup_daily": func(ctx context.Context) error {
			return createScheduledBackup(ctx, configSnapshot.Load(), *configDir, *dataDir, *backupDir, "daily", legacySecrets, secretEvents)
		},
		"backup_hourly": func(ctx context.Context) error {
			return createScheduledBackup(ctx, configSnapshot.Load(), *configDir, *dataDir, *backupDir, "hourly", legacySecrets, secretEvents)
		},
		"token_cleanup": func(ctx context.Context) error {
			if _, err := dbStore.CleanupCaptchaChallenges(ctx, time.Now().Unix()); err != nil {
				return err
			}
			if err := dbStore.FlushTokenUsage(ctx); err != nil {
				return err
			}
			_, err := dbStore.PurgeIdleOwners(ctx, configInt(nestedConfigValue(cfg.Values, "server", "tokens", "idle_purge_days")))
			return err
		},
		"disk_check": func(context.Context) error { return srv.RefreshDiskHealth() },
		"database_check": func(ctx context.Context) error {
			databaseErr := srv.RefreshDatabaseHealth(ctx)
			cacheErr := srv.RefreshCacheHealth(ctx)
			srv.RefreshHealthChecks()
			return errors.Join(databaseErr, cacheErr)
		},
		"healthcheck_self": func(ctx context.Context) error {
			cacheErr := srv.RefreshCacheHealth(ctx)
			srv.RefreshHealthChecks()
			return cacheErr
		},
		"metrics_refresh": func(ctx context.Context) error { return dbStore.RefreshRequestMetrics(ctx) },
	})
	timezone, _ := cfg.Server.Scheduler["timezone"].(string)
	if timezone == "" {
		timezone = "America/New_York"
	}
	catchUpWindow := time.Hour
	if configured, ok := cfg.Server.Scheduler["catch_up_window"].(string); ok {
		if parsed, parseErr := time.ParseDuration(configured); parseErr == nil && parsed > 0 {
			catchUpWindow = parsed
		}
	}
	scheduledTasks, err := scheduler.NewScheduler(ctx, dbStore, timezone, schedulerTasks, catchUpWindow, schedulerLogger)
	if err != nil {
		return fmt.Errorf("initialize scheduler: %w", err)
	}
	srv.SetSchedulerStatus(scheduledTasks.IsRunning)
	baseHandler := srv.Router()
	serveOverlay := func(listener net.Listener) {
		overlayServer := &http.Server{Handler: baseHandler, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
		go func() {
			if serveErr := overlayServer.Serve(listener); serveErr != nil && serveErr != http.ErrServerClosed {
				log.Printf("Overlay listener failed: %v", serveErr)
			}
		}()
	}
	serveI2POverlay := func(listener net.Listener) {
		overlayServer := &http.Server{Handler: i2pOverlayHandler(baseHandler), ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
		go func() {
			if serveErr := overlayServer.Serve(listener); serveErr != nil && serveErr != http.ErrServerClosed {
				log.Printf("I2P listener failed: %v", serveErr)
			}
		}()
	}
	torManager := overlay.NewTorManager(ctx, overlayConfig(cfg.Values, "tor"), overlay.Paths{Config: *configDir, Data: *dataDir, Logs: *logsDir}, serveOverlay)
	i2pManager := overlay.NewI2PManager(ctx, configI2P(cfg.Values), overlay.Paths{Config: *configDir, Data: *dataDir, Logs: *logsDir}, serveI2POverlay)
	srv.SetOverlayStatus(func() any { return torHealth(torManager.Status()) }, func() any { return i2pHealth(i2pManager.Status()) })
	defer torManager.Close()
	defer i2pManager.Close()
	usesTLS := len(listenerPorts) == 2 || listenerPorts[0] == "443" || sslSettings.Enabled || sslSettings.LetsEncrypt.Enabled
	var tlsConfig *tls.Config
	if usesTLS {
		sslSettings.Enabled = true
		tlsManager = ssl.NewManager(sslSettings)
		tlsConfig, err = tlsManager.GetTLSConfig(configuredDomains(sslSettings.FQDN))
		if err != nil {
			return fmt.Errorf("configure TLS: %w", err)
		}
		if tlsConfig == nil {
			return errors.New("TLS is required for the configured listener but is disabled")
		}
	}
	type runningListener struct {
		server   *http.Server
		listener net.Listener
	}
	listeners := make([]runningListener, 0, len(listenerPorts))
	for index, listenerPort := range listenerPorts {
		isTLS := (len(listenerPorts) == 2 && index == 1) || (len(listenerPorts) == 1 && (listenerPort == "443" || sslSettings.Enabled))
		listener := boundListeners[index]
		if listener == nil {
			for _, active := range listeners {
				_ = active.listener.Close()
			}
			return fmt.Errorf("listener for %s:%s was not prepared", *address, listenerPort)
		}
		var handler http.Handler = baseHandler
		if tlsManager != nil && !isTLS {
			handler = tlsManager.GetHTTPHandler(handler)
		}
		httpServer := &http.Server{Addr: listener.Addr().String(), Handler: handler, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second}
		if isTLS {
			httpServer.TLSConfig = tlsConfig.Clone()
			listener = tls.NewListener(listener, httpServer.TLSConfig)
		}
		listeners = append(listeners, runningListener{server: httpServer, listener: listener})
	}
	serveErrors := make(chan error, len(listeners))
	for _, active := range listeners {
		active := active
		log.Printf("Listening on %s", active.listener.Addr())
		go func() {
			if serveErr := active.server.Serve(active.listener); serveErr != nil && serveErr != http.ErrServerClosed {
				serveErrors <- serveErr
			}
		}()
	}
	scheduledTasks.Start()
	go func() {
		if watchErr := config.Watch(ctx, time.Second, func(reloaded *config.Config) {
			if reloaded == nil {
				return
			}
			if baseErr := applyRuntimeBaseURL(reloaded, runtimeConfig.BaseURL); baseErr != nil {
				log.Printf("WARN: configured base URL reload rejected: %v", baseErr)
				return
			}
			configSnapshot.Store(reloaded)
			srv.SetConfig(reloaded)
			reloadedBlocklists := blocklistConfigFromValues(reloaded.Values)
			if validationErr := blocklist.ValidateConfig(reloadedBlocklists); validationErr != nil {
				log.Printf("WARN: blocklist config reload rejected; keeping last good sources: %v", validationErr)
				return
			}
			if reloadErr := blocklistManager.Reload(reloadedBlocklists); reloadErr != nil {
				log.Printf("WARN: blocklist config reload retained last good source data: %v", reloadErr)
			}
			log.Printf("INFO: configuration reloaded")
			if reloadedBlocklists.Enabled && reloadedBlocklists.AutoUpdate {
				for _, health := range blocklistManager.Health(time.Now()) {
					if health.Status != "ok" {
						go func() {
							if updateErr := blocklistManager.Update(ctx); updateErr != nil && ctx.Err() == nil {
								log.Printf("WARN blocklist update after config reload failed: %v", updateErr)
							}
						}()
						break
					}
				}
			}
		}); watchErr != nil && !errors.Is(watchErr, context.Canceled) {
			log.Printf("WARN: configuration watcher stopped: %v", watchErr)
		}
	}()
	geoIPChecks := geoIPDatabase.Health(time.Now())
	for _, state := range geoIPChecks {
		if state != "ok" {
			go func() {
				if err := geoIPDatabase.Update(ctx); err != nil && ctx.Err() == nil {
					log.Printf("WARN GeoIP initial update failed: %v", err)
				}
			}()
			break
		}
	}
	if err := torManager.Start(); err != nil {
		log.Printf("WARN: Tor manager did not start: %v", err)
	}
	if err := i2pManager.Start(); err != nil {
		log.Printf("WARN: I2P manager did not start: %v", err)
	}
	updateWatchdogMu.Lock()
	updateCandidate := activeUpdateAttempt != nil
	updateWatchdogMu.Unlock()
	if updateCandidate {
		listenerAddress, _, splitErr := net.SplitHostPort(listeners[0].listener.Addr().String())
		if splitErr != nil {
			return fmt.Errorf("resolve local update readiness address: %w", splitErr)
		}
		if listenerAddress == "" || listenerAddress == "0.0.0.0" || listenerAddress == "::" || listenerAddress == "[::]" {
			listenerAddress = "127.0.0.1"
		}
		deadline := time.Now().Add(updateAttemptTimeout)
		for checkStatus(listenerAddress, *port) != 0 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !time.Now().Before(deadline) {
				return errors.New("updated server failed its local readiness check")
			}
			time.Sleep(500 * time.Millisecond)
		}
		if err := markPendingServerUpdateReady(*dataDir); err != nil {
			return err
		}
	}
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, shutdownSignals()...)
	ignoreReloadSignal()
	defer signal.Stop(quit)
	ports := make([]string, 0, len(listeners))
	tlsPorts := make([]bool, 0, len(listeners))
	for index, active := range listeners {
		_, listenerPort, splitErr := net.SplitHostPort(active.listener.Addr().String())
		if splitErr != nil {
			return fmt.Errorf("resolve listening port for startup banner: %w", splitErr)
		}
		ports = append(ports, listenerPort)
		isTLS := (len(listenerPorts) == 2 && index == 1) || (len(listenerPorts) == 1 && (listenerPorts[index] == "443" || sslSettings.Enabled))
		tlsPorts = append(tlsPorts, isTLS)
	}
	startupURLs := server.ResolveStartupURLs(ports, tlsPorts, cfg.Server.BaseURL)
	if len(startupURLs) == 0 {
		log.Printf("WARN: public hostname could not be resolved; startup banner has no listening URL")
	}
	startupZone := strings.TrimSpace(os.Getenv("TZ"))
	if startupZone == "" {
		startupZone = "America/New_York"
	}
	startupTime := time.Now()
	if location, locationErr := time.LoadLocation(startupZone); locationErr == nil {
		startupTime = startupTime.In(location)
	}
	bannerAppName := strings.TrimSpace(nestedConfigString(cfg.Values, "server", "branding", "title"))
	if bannerAppName == "" || bannerAppName == "{project_name}" {
		bannerAppName = "Timezones API"
	}
	modeLabel := "production"
	if mode.IsDevelopment() {
		modeLabel = "development"
	}
	if runtimeConfig.DebugEnabled {
		modeLabel += " [debugging]"
	}
	torStatus := torManager.Status()
	i2pStatus := i2pManager.Status()
	bannerToken := generatedAdminToken
	if runtimeConfig.TokenDisclosure != nil {
		bannerToken = ""
	}
	banner.PrintServerStartupBanner(banner.ServerBannerInfo{
		AppName: bannerAppName, Version: runtimeConfig.Build.Version, AppMode: modeLabel,
		StartupDatetime: startupTime.Format("January 02, 2006 at 15:04:05 MST"), URLs: startupURLs,
		OnionURL: func() string {
			if torStatus.Running && torStatus.OnionAddress != "" {
				return "http://" + torStatus.OnionAddress
			}
			return ""
		}(),
		I2PURL: func() string {
			if i2pStatus.Running && i2pStatus.Address != "" {
				return "http://" + i2pStatus.Address
			}
			return ""
		}(),
		AdminToken: bannerToken, Lang: os.Getenv("TIMEZONES_LANG"), EmojiEnabled: configBoolValue(cfg.Values, "output", "emoji"), ColorEnabled: outputColor,
	})
	if generatedAdminToken != "" && runtimeConfig.TokenDisclosure != nil {
		runtimeConfig.TokenDisclosure(generatedAdminToken)
	}
	if runtimeConfig.Ready != nil {
		close(runtimeConfig.Ready)
	}

	// Wait for either an operating-system shutdown request or listener failure.
	var serverErr error
wait:
	for {
		select {
		case <-ctx.Done():
			break wait
		case sig := <-quit:
			switch signalAction(sig) {
			case "reopen":
				log.Printf("Received %s; log output is attached to the process stream", sig)
				continue
			case "status":
				log.Printf("Status: pid=%d listeners=%d", os.Getpid(), len(listeners))
				continue
			}
			log.Printf("Received %s; shutting down server", sig)
			break wait
		case serveErr := <-serveErrors:
			log.Printf("Server failed: %v", serveErr)
			serverErr = fmt.Errorf("server failed: %w", serveErr)
			break wait
		}
	}

	// Graceful shutdown with timeout
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := scheduledTasks.Shutdown(shutdownCtx); err != nil {
		log.Printf("Scheduler shutdown failed: %v", err)
	}

	for _, active := range listeners {
		if err := active.server.Shutdown(shutdownCtx); err != nil {
			log.Printf("Server forced to shutdown: %v", err)
			_ = active.server.Close()
		}
	}

	log.Println("Server stopped")
	return serverErr
}

func resolveDebugEnabled(flagValue, flagSet bool, debugEnvironment, selectedMode string) bool {
	if flagSet {
		return flagValue
	}
	if strings.TrimSpace(debugEnvironment) != "" {
		switch strings.ToLower(strings.TrimSpace(debugEnvironment)) {
		case "1", "true", "yes", "on":
			return true
		default:
			return false
		}
	}
	return strings.EqualFold(strings.TrimSpace(selectedMode), "debug")
}

func nestedConfigValue(values map[string]any, path ...string) any {
	var current any = values
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = object[key]
	}
	return current
}

func blocklistConfigFromValues(values map[string]any) blocklist.Config {
	result := blocklist.Config{Enabled: true, AutoUpdate: true, Action: "reject", LogBlocked: true}
	mapping, _ := nestedConfigValue(values, "server", "security", "blocklists").(map[string]any)
	if enabled, ok := mapping["enabled"].(bool); ok {
		result.Enabled = enabled
	}
	result.AutoUpdate = true
	if autoUpdate, ok := mapping["auto_update"].(bool); ok {
		result.AutoUpdate = autoUpdate
	}
	result.Action, _ = mapping["action"].(string)
	result.RejectMessage, _ = mapping["reject_message"].(string)
	result.LogBlocked = true
	if logBlocked, ok := mapping["log_blocked"].(bool); ok {
		result.LogBlocked = logBlocked
	}
	sources, _ := mapping["extra_sources"].([]any)
	for _, value := range sources {
		fields, ok := value.(map[string]any)
		if !ok {
			result.ExtraSources = append(result.ExtraSources, blocklist.Source{ID: "INVALID"})
			continue
		}
		source := blocklist.Source{}
		source.ID, _ = fields["id"].(string)
		typeName, _ := fields["type"].(string)
		source.Type = blocklist.Type(typeName)
		source.URL, _ = fields["url"].(string)
		source.Enabled = true
		if enabled, ok := fields["enabled"].(bool); ok {
			source.Enabled = enabled
		}
		result.ExtraSources = append(result.ExtraSources, source)
	}
	return result
}

func trustedProxyNetworks(values map[string]any) []netip.Prefix {
	entries, _ := nestedConfigValue(values, "server", "trusted_proxies", "additional").([]any)
	result := make([]netip.Prefix, 0, len(entries))
	for index, entry := range entries {
		text, ok := entry.(string)
		if !ok {
			log.Printf("WARN: server.trusted_proxies.additional entry %d is invalid", index)
			continue
		}
		text = strings.TrimSpace(text)
		prefix, err := netip.ParsePrefix(text)
		if err != nil {
			address, addressErr := netip.ParseAddr(text)
			if addressErr != nil {
				log.Printf("WARN: server.trusted_proxies.additional entry %d is invalid", index)
				continue
			}
			address = address.WithZone("").Unmap()
			prefix = netip.PrefixFrom(address, address.BitLen())
		} else {
			address := prefix.Addr().WithZone("")
			bits := prefix.Bits()
			if address.Is4In6() {
				if bits < 96 {
					log.Printf("WARN: server.trusted_proxies.additional entry %d has an invalid mapped IPv4 prefix", index)
					continue
				}
				address, bits = address.Unmap(), bits-96
			}
			prefix = netip.PrefixFrom(address, bits).Masked()
		}
		result = append(result, prefix)
	}
	return result
}

func setConfigValue(values map[string]any, value any, path ...string) {
	current := values
	for _, key := range path[:len(path)-1] {
		next, ok := current[key].(map[string]any)
		if !ok {
			next = make(map[string]any)
			current[key] = next
		}
		current = next
	}
	current[path[len(path)-1]] = value
}

func configHasExplicitI2P(cfg *config.Config) bool {
	for _, source := range cfg.Sources {
		content, err := os.ReadFile(source)
		if err != nil {
			continue
		}
		var values map[string]any
		if yaml.Unmarshal(content, &values) != nil {
			continue
		}
		serverValues, _ := values["server"].(map[string]any)
		i2pValues, _ := serverValues["i2p"].(map[string]any)
		if _, exists := i2pValues["enabled"]; exists {
			return true
		}
	}
	return false
}

func overlayConfig(values map[string]any, name string) overlay.TorConfig {
	if name == "i2p" {
		return overlay.TorConfig{}
	}
	return overlay.TorConfig{
		Binary: configStringValue(values, "server", name, "binary"), Expose: configBoolValue(values, "server", name, "expose"),
		ContactEmail: configStringValue(values, "server", name, "contact_email"), UseNetwork: configBoolValue(values, "server", name, "use_network"),
		MaxCircuits: configInt(nestedConfigValue(values, "server", name, "max_circuits")), StartupTimeout: configInt(nestedConfigValue(values, "server", name, "startup_timeout")),
		CircuitTimeout: configInt(nestedConfigValue(values, "server", name, "circuit_timeout")), BootstrapTimeout: configInt(nestedConfigValue(values, "server", name, "bootstrap_timeout")),
		SafeLogging: configBoolValue(values, "server", name, "safe_logging"), MaxStreamsPerCircuit: configInt(nestedConfigValue(values, "server", name, "max_streams_per_circuit")),
		CloseCircuitOnStreamLimit: configBoolValue(values, "server", name, "close_circuit_on_stream_limit"), BandwidthRate: configStringValue(values, "server", name, "bandwidth_rate"),
		BandwidthBurst: configStringValue(values, "server", name, "bandwidth_burst"), MaxMonthlyBandwidth: configStringValue(values, "server", name, "max_monthly_bandwidth"),
		NumIntroPoints: configInt(nestedConfigValue(values, "server", name, "num_intro_points")), VirtualPort: configInt(nestedConfigValue(values, "server", name, "virtual_port")),
	}
}

func configI2P(values map[string]any) overlay.I2PConfig {
	return overlay.I2PConfig{Enabled: configBoolValue(values, "server", "i2p", "enabled"), Expose: configBoolValue(values, "server", "i2p", "expose"),
		Binary: configStringValue(values, "server", "i2p", "binary"), SAMAddress: configStringValue(values, "server", "i2p", "sam_address"),
		VirtualPort: configInt(nestedConfigValue(values, "server", "i2p", "virtual_port")), InboundLength: configInt(nestedConfigValue(values, "server", "i2p", "inbound_length")),
		OutboundLength: configInt(nestedConfigValue(values, "server", "i2p", "outbound_length")), InboundQuantity: configInt(nestedConfigValue(values, "server", "i2p", "inbound_quantity")),
		OutboundQuantity: configInt(nestedConfigValue(values, "server", "i2p", "outbound_quantity")), SignatureType: configInt(nestedConfigValue(values, "server", "i2p", "signature_type")),
		BootstrapTimeout: configInt(nestedConfigValue(values, "server", "i2p", "bootstrap_timeout"))}
}

func configStringValue(values map[string]any, path ...string) string {
	value, _ := nestedConfigValue(values, path...).(string)
	return value
}
func configBoolValue(values map[string]any, path ...string) bool {
	value, _ := nestedConfigValue(values, path...).(bool)
	return value
}
func torHealth(status overlay.TorStatus) map[string]any {
	normalized := "disabled"
	switch status.State {
	case overlay.StateStarting, overlay.StateBuilding:
		normalized = "starting"
	case overlay.StateRunning:
		normalized = "healthy"
	case overlay.StateError, overlay.StateNoProvider:
		normalized = "unavailable"
	}
	return map[string]any{"enabled": status.Enabled, "running": status.Running, "state": status.State, "status": normalized, "hostname": status.OnionAddress}
}
func i2pHealth(status overlay.I2PStatus) map[string]any {
	return map[string]any{"enabled": status.Enabled, "running": status.Running, "state": status.State, "status": map[bool]string{true: "healthy", false: status.Status}[status.Running], "hostname": status.Address, "provider": status.Provider}
}

func openDatabase(cfg *config.Config, dataDir string, legacySecrets map[string]string) (*database.Store, error) {
	if message, _ := cfg.Server.Database["init_error"].(string); message != "" {
		return nil, errors.New(message)
	}
	databaseDir, err := resolveDatabaseDir(dataDir, os.Getenv("DATABASE_DIR"))
	if err != nil {
		return nil, fmt.Errorf("invalid database directory: %w", err)
	}
	databaseDir, err = paths.ResolveOwnedPath(databaseDir, true, true)
	if err != nil {
		return nil, fmt.Errorf("resolve database directory: %w", err)
	}
	return openDatabaseAt(cfg, dataDir, databaseDir, legacySecrets)
}

func openDatabaseAt(cfg *config.Config, dataDir, databaseDir string, legacySecrets map[string]string) (*database.Store, error) {
	settings := cfg.Server.Database
	if message, _ := settings["init_error"].(string); message != "" {
		return nil, errors.New(message)
	}
	driver, _ := settings["driver"].(string)
	if driver == "" {
		driver = "sqlite"
	}
	connection, _ := settings["url"].(string)
	token, _ := settings["token"].(string)
	poolSettings, _ := settings["pool"].(map[string]any)
	pool := database.Pool{
		MaxOpen:     configInt(poolSettings["max_open"]),
		MaxIdle:     configInt(poolSettings["max_idle"]),
		MaxLifetime: configDuration(poolSettings["max_lifetime"]),
		MaxIdleTime: configDuration(poolSettings["max_idle_time"]),
	}
	initialSecrets := make([]database.Secret, 0, len(legacySecrets))
	secretNames := make([]string, 0, len(legacySecrets))
	for name := range legacySecrets {
		secretNames = append(secretNames, name)
	}
	sort.Strings(secretNames)
	for _, name := range secretNames {
		initialSecrets = append(initialSecrets, database.Secret{Name: name, Value: legacySecrets[name]})
	}
	options := database.Options{Driver: driver, URL: connection, Token: token, Pool: pool, InitialSecrets: initialSecrets, DBDir: databaseDir}
	var mirrorEvents *databaseMirrorEvents
	if strings.EqualFold(driver, "libsql") || strings.EqualFold(driver, "turso") {
		mirrorEvents = newDatabaseMirrorEvents(cfg)
		options.MirrorOnDegraded = mirrorEvents.degraded
		options.MirrorOnRecovered = mirrorEvents.recovered
		options.MirrorOnConflict = mirrorEvents.conflict
		mirrorSettings, _ := settings["cache"].(map[string]any)
		options.MirrorPath, _ = mirrorSettings["path"].(string)
		if options.MirrorPath == "" {
			options.MirrorPath = filepath.Join(databaseDir, "cache.db")
		}
		options.MirrorSyncInterval = configDuration(mirrorSettings["sync_interval"])
		options.MirrorMaxAge = configDuration(mirrorSettings["max_age"])
		encodedKey := strings.TrimPrefix(nestedConfigString(cfg.Values, "server", "security", "encryption_key"), "enc:")
		key, decodeErr := base64.RawStdEncoding.DecodeString(encodedKey)
		if decodeErr != nil {
			key, decodeErr = base64.StdEncoding.DecodeString(encodedKey)
		}
		if decodeErr != nil || len(key) != 32 {
			return nil, errors.New("invalid server.security.encryption_key for database mirror")
		}
		options.MirrorKey = key
	}
	if driver == "" || driver == "sqlite" || driver == "sqlite2" || driver == "sqlite3" {
		path := connection
		if path == "" {
			path = filepath.Join(databaseDir, "server.db")
		}
		options.Path = path
	}
	store, openErr := database.Open(context.Background(), options)
	if mirrorEvents != nil && store != nil {
		mirrorEvents.attach(store)
		if store.MirrorStatus() == database.MirrorDegraded {
			mirrorEvents.mu.Lock()
			initialEventMissing := mirrorEvents.degradedSince.IsZero()
			mirrorEvents.mu.Unlock()
			if initialEventMissing {
				mirrorEvents.degraded(errors.New("remote database unavailable at startup"))
			}
		}
	}
	return store, openErr
}

func resolveDatabaseDir(dataDir, configuredDir string) (string, error) {
	directory := configuredDir
	if directory == "" {
		directory = filepath.Join(dataDir, "db")
	}
	return paths.SafeDirPath(directory)
}

func configInt(value any) int {
	switch number := value.(type) {
	case int:
		return number
	case int64:
		return int(number)
	case float64:
		return int(number)
	case string:
		var parsed int
		_, _ = fmt.Sscan(number, &parsed)
		return parsed
	default:
		return 0
	}
}

func configDuration(value any) time.Duration {
	text, _ := value.(string)
	duration, _ := time.ParseDuration(text)
	return duration
}

func persistLegacySecrets(store *database.Store, cfg *config.Config, secrets map[string]string) error {
	if len(secrets) == 0 {
		return nil
	}
	driver, _ := cfg.Server.Database["driver"].(string)
	return store.Write(context.Background(), func(tx *sql.Tx) error {
		for name, value := range secrets {
			result, err := tx.Exec("INSERT INTO "+database.TableName(driver, "app_secrets")+"(name,value,updated_at) VALUES(?,?,CURRENT_TIMESTAMP) ON CONFLICT(name) DO NOTHING", name, value)
			if err != nil {
				return fmt.Errorf("import legacy secret %q: %w", name, err)
			}
			inserted, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if inserted > 0 {
				details, _ := json.Marshal(map[string]string{"key": name})
				if _, err := tx.Exec("INSERT INTO "+database.TableName(driver, "audit_log")+"(level,category,action,details,success) VALUES(?,?,?,?,1)", "security", "configuration", "secret.legacy_imported", string(details)); err != nil {
					return fmt.Errorf("audit legacy secret import: %w", err)
				}
			}
		}
		return nil
	})
}

func writeSecretAuditEvent(store *database.Store, cfg *config.Config, event, key string) error {
	driver, _ := cfg.Server.Database["driver"].(string)
	details, err := json.Marshal(map[string]string{"key": key})
	if err != nil {
		return err
	}
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO "+database.TableName(driver, "audit_log")+"(level,category,action,details,success) VALUES(?,?,?,?,1)", "info", "configuration", event, string(details))
		return err
	}); err != nil {
		return err
	}
	if event == "config.secret_generated" && key == "server.token" {
		if _, err := store.RotateAutomaticSecret(context.Background(), "csrf_token_secret", 180*24*time.Hour, 0, true, time.Now().UTC()); err != nil {
			return fmt.Errorf("rotate CSRF secret after operator token generation: %w", err)
		}
	}
	return nil
}

func checkStatus(address, port string) int {
	ports, err := parseListenerPorts(port)
	if err != nil {
		return 1
	}
	for index, candidate := range ports {
		scheme := "http"
		if len(ports) == 2 && index == 1 || len(ports) == 1 && candidate == "443" {
			scheme = "https"
		}
		client := &http.Client{Timeout: 2 * time.Second}
		response, requestErr := client.Get(scheme + "://" + net.JoinHostPort(normalizeListenAddress(address), candidate) + "/server/healthz")
		if requestErr != nil {
			continue
		}
		if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
			var payload struct {
				Data map[string]any `json:"data"`
			}
			if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&payload); err == nil {
				if features, ok := payload.Data["features"].(map[string]any); ok {
					for _, name := range []string{"tor", "i2p"} {
						if feature, ok := features[name].(map[string]any); ok {
							fmt.Printf("%s: state=%v status=%v", name, feature["state"], feature["status"])
							if host, ok := feature["hostname"].(string); ok && host != "" {
								fmt.Printf(" hostname=%s", host)
							}
							if provider, ok := feature["provider"].(string); ok {
								fmt.Printf(" provider=%s", provider)
							}
							fmt.Println()
						}
					}
				}
			}
			_ = response.Body.Close()
			return 0
		}
		_ = response.Body.Close()
	}
	return 1
}

// handleServiceCommand handles service management commands
func handleServiceCommand(cmd string, runtimeConfig Config) error {
	switch cmd {
	case "--install":
		if err := prepareServiceInstall(runtimeConfig); err != nil {
			return errors.New(serverCLIFormat("service_prepare_identity_failed", map[string]string{"error": err.Error()}))
		}
		return service.Install()
	case "--uninstall":
		fmt.Print(serverCLIText("service_uninstall_prompt"))
		answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return errors.New(serverCLIFormat("service_confirm_read_failed", map[string]string{"error": err.Error()}))
		}
		if !strings.EqualFold(strings.TrimSpace(answer), "y") {
			fmt.Println(serverCLIText("service_uninstall_cancelled"))
			return nil
		}
		return service.Uninstall()
	case "--disable":
		return service.Disable()
	case "--help":
		fmt.Println(serverCLIText("service_help_title"))
		fmt.Printf("  --service start       %s\n", serverCLIText("service_start"))
		fmt.Printf("  --service stop        %s\n", serverCLIText("service_stop"))
		fmt.Printf("  --service restart     %s\n", serverCLIText("service_restart"))
		fmt.Printf("  --service reload      %s\n", serverCLIText("service_reload"))
		fmt.Printf("  --service --install   %s\n", serverCLIText("service_install"))
		fmt.Printf("  --service --disable   %s\n", serverCLIText("service_disable"))
		fmt.Printf("  --service --uninstall %s\n", serverCLIText("service_uninstall"))
		return nil
	case "start":
		return service.Start()
	case "stop":
		return service.Stop()
	case "restart":
		return service.Restart()
	case "reload":
		return service.Reload()
	default:
		return errors.New(serverCLIFormat("service_unknown", map[string]string{"command": cmd}))
	}
}

// handleMaintenanceMode handles maintenance mode toggle
func handleMaintenanceMode(m string) {
	switch m {
	case "on":
		fmt.Println(serverCLIText("maintenance_on"))
		fmt.Println(serverCLIText("maintenance_on_note"))
	case "off":
		fmt.Println(serverCLIText("maintenance_off"))
	default:
		fmt.Println(serverCLIFormat("maintenance_invalid", map[string]string{"mode": m}))
	}
}

func printHelp() {
	binaryName := filepath.Base(os.Args[0])
	text := func(key string) string { return serverCLIText(key) }
	var help strings.Builder
	fmt.Fprintf(&help, "%s %s - %s\n\n", binaryName, Version, text("description"))
	fmt.Fprintf(&help, "%s:\n  %s [flags]\n\n", text("usage"), binaryName)
	fmt.Fprintf(&help, "%s:\n", text("information"))
	fmt.Fprintf(&help, "-h, --help                             - %s\n", text("show_help"))
	fmt.Fprintf(&help, "-v, --version                          - %s\n", text("show_version"))
	fmt.Fprintf(&help, "--status                               - %s\n\n", text("show_status"))
	fmt.Fprintf(&help, "--show-config                          - %s\n\n", "Print merged configuration with source labels (secrets masked)")
	fmt.Fprintf(&help, "%s:\n", text("shell_heading"))
	fmt.Fprintf(&help, "--shell completions [SHELL]            - %s\n", text("shell_completions"))
	fmt.Fprintf(&help, "--shell init [SHELL]                   - %s\n", text("shell_init"))
	fmt.Fprintf(&help, "--shell --help                         - %s\n\n", text("shell_help"))
	fmt.Fprintf(&help, "%s:\n", text("configuration_heading"))
	fmt.Fprintf(&help, "--mode {production|development|debug}  - %s\n", text("mode"))
	fmt.Fprintf(&help, "--config DIR                           - %s\n", text("config"))
	fmt.Fprintf(&help, "--data DIR                             - %s\n", text("data"))
	fmt.Fprintf(&help, "--cache DIR                            - %s\n", text("cache"))
	fmt.Fprintf(&help, "--log DIR                              - %s\n", text("log"))
	fmt.Fprintf(&help, "--backup DIR                           - %s\n", text("backup"))
	fmt.Fprintf(&help, "--pid FILE                             - %s\n", text("pid"))
	fmt.Fprintf(&help, "--address ADDR                         - %s\n", text("address"))
	fmt.Fprintf(&help, "--port PORT                            - %s\n", text("port"))
	fmt.Fprintf(&help, "--baseurl PATH                         - %s\n", text("baseurl"))
	fmt.Fprintf(&help, "--daemon                               - %s\n", text("daemon"))
	fmt.Fprintf(&help, "--debug                                - %s\n", text("debug"))
	fmt.Fprintf(&help, "--i2p                                  - %s\n", text("i2p"))
	fmt.Fprintf(&help, "--color {auto|on|off}                  - %s\n", text("color"))
	fmt.Fprintf(&help, "--lang CODE                            - %s\n\n", text("lang"))
	fmt.Fprintf(&help, "%s:\n", text("service_heading"))
	fmt.Fprintf(&help, "--service CMD                          - %s\n", text("service"))
	fmt.Fprintf(&help, "--maintenance CMD                      - %s\n", text("maintenance"))
	fmt.Fprintf(&help, "--update [CMD]                         - %s\n\n", text("update"))
	fmt.Fprintf(&help, "%s\n\n", serverCLIFormat("detailed_help", map[string]string{"binary": binaryName}))
	fmt.Fprintf(&help, "%s\n  %s --port 3000\n  %s --mode development --port 3000\n  %s --update check\n",
		text("examples"), binaryName, binaryName, binaryName)
	fmt.Print(help.String())
}

func printVersion() {
	fmt.Printf("%s %s (%s)\n%s: %s\n", filepath.Base(os.Args[0]), Version, CommitID, serverCLIText("build_date"), BuildDate)
}

type optionalStringFlag string

func (value *optionalStringFlag) String() string { return string(*value) }

func (value *optionalStringFlag) Set(next string) error {
	*value = optionalStringFlag(next)
	return nil
}

func (*optionalStringFlag) IsBoolFlag() bool { return true }
