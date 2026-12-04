package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/apimgr/timezones/src/app"
)

func main() {
	cfg, err := parseConfig(os.Args[1:])
	if err != nil {
		log.Printf("Invalid command line: %v", err)
		os.Exit(2)
	}
	if err := app.Run(context.Background(), cfg); err != nil {
		log.Printf("Application failed: %v", err)
		os.Exit(1)
	}
}

func parseConfig(args []string) (app.Config, error) {
	args = normalizeConfigOutputFlag(args)
	if err := validateFlagPrefixes(args); err != nil {
		return app.Config{}, err
	}
	flags := flag.NewFlagSet("timezones", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	port := flags.String("port", "", "Port to listen on")
	address := flags.String("address", "", "Address to bind to")
	configDir := flags.String("config", "", "Configuration directory")
	dataDir := flags.String("data", "", "Data directory")
	cacheDir := flags.String("cache", "", "Cache directory")
	logsDir := flags.String("log", "", "Log directory")
	backupDir := flags.String("backup", "", "Backup directory")
	pidFile := flags.String("pid", "", "PID file path")
	baseURL := flags.String("baseurl", "", "URL path prefix")
	showVersion := flags.Bool("version", false, "Show version information")
	flags.BoolVar(showVersion, "v", false, "Show version information")
	showStatus := flags.Bool("status", false, "Show server status (for health checks)")
	showConfig := flags.Bool("show-config", false, "Print merged configuration with source labels (secrets masked)")
	showHelp := flags.Bool("help", false, "Show help message")
	flags.BoolVar(showHelp, "h", false, "Show help message")
	var i2p optionalStringFlag
	flags.Var(&i2p, "i2p", "Enable or disable the I2P eepsite")
	var shell optionalStringFlag
	flags.Var(&shell, "shell", "Print shell completions or initialization")
	serviceCommand := flags.String("service", "", "Service command (install, uninstall, start, stop, restart, status)")
	maintenanceMode := flags.String("maintenance", "", "Maintenance command")
	mode := flags.String("mode", "", "Application mode (production, development, debug)")
	debug := flags.Bool("debug", false, "Enable debug diagnostics")
	baseDaemon := flags.Bool("daemon", false, "Detach from terminal")
	color := flags.String("color", "auto", "Color output (auto, on, off)")
	language := flags.String("lang", "auto", "Language for output")
	var updateCommand optionalStringFlag
	flags.Var(&updateCommand, "update", "Check or install updates (check, yes, branch <stable|beta|devel>)")
	if err := flags.Parse(args); err != nil {
		return app.Config{}, err
	}
	debugSet, daemonSet := false, false
	flags.Visit(func(parsed *flag.Flag) {
		switch parsed.Name {
		case "debug":
			debugSet = true
		case "daemon":
			daemonSet = true
		}
	})

	cfg := app.Config{
		Build: app.BuildInfo{
			Version: Version, CommitID: CommitID, BuildDate: BuildDate,
			BuildEpoch: BuildEpoch, OfficialSite: OfficialSite,
		},
		TimezoneData:  timezonesJSON,
		Port:          *port,
		Address:       *address,
		ConfigDir:     *configDir,
		DataDir:       *dataDir,
		CacheDir:      *cacheDir,
		LogsDir:       *logsDir,
		BackupDir:     *backupDir,
		PIDFile:       *pidFile,
		BaseURL:       *baseURL,
		Mode:          *mode,
		Debug:         *debug,
		DebugSet:      debugSet,
		Daemon:        *baseDaemon,
		DaemonSet:     daemonSet,
		Color:         *color,
		Language:      *language,
		Shell:         string(shell),
		UpdateCommand: string(updateCommand),
		Service:       *serviceCommand,
		Maintenance:   *maintenanceMode,
		Args:          flags.Args(),
		ShowHelp:      *showHelp,
		ShowVersion:   *showVersion,
		ShowStatus:    *showStatus,
		ShowConfig:    *showConfig,
		I2P:           string(i2p),
	}
	return cfg, nil
}

func normalizeConfigOutputFlag(args []string) []string {
	result := make([]string, 0, len(args))
	for index, argument := range args {
		if argument == "--config" && (index+1 == len(args) || strings.HasPrefix(args[index+1], "-")) {
			result = append(result, "--show-config")
			continue
		}
		result = append(result, argument)
	}
	return result
}

func validateFlagPrefixes(args []string) error {
	valueFlags := map[string]bool{
		"--port": true, "--address": true, "--config": true, "--data": true,
		"--cache": true, "--log": true, "--backup": true, "--pid": true,
		"--baseurl": true, "--mode": true, "--color": true, "--lang": true,
		"--service": true, "--maintenance": true,
	}
	previousTakesValue := false
	for _, arg := range args {
		if arg == "--" {
			return nil
		}
		if previousTakesValue {
			previousTakesValue = false
			continue
		}
		if strings.HasPrefix(arg, "--") {
			previousTakesValue = valueFlags[arg]
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-h" && arg != "-v" {
			return fmt.Errorf("only -h and -v short flags are supported; use --%s", strings.TrimLeft(arg, "-"))
		}
	}
	return nil
}
