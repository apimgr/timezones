package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/apimgr/timezones/src/paths"
)

const (
	appName = "timezones"
	orgName = "apimgr"
)

var (
	// runCommand executes an external command. Overridable in tests to
	// avoid invoking real system service managers (systemctl, sv,
	// launchctl, sc.exe, service) while still exercising the call sites.
	runCommand = func(name string, args ...string) error {
		return exec.Command(name, args...).Run()
	}
	// sysRoot is prefixed onto every absolute system path this package
	// writes to or reads from. Empty by default, which preserves the
	// original hardcoded-path behavior exactly; overridable in tests via
	// t.TempDir() so install/uninstall logic can be exercised without
	// touching the real filesystem.
	sysRoot = ""
	// detectFn resolves the active service manager. Defaults to
	// DetectServiceManager and is overridable in tests so each dispatch
	// branch in Install/Uninstall/Start/Stop/Restart/Reload can be
	// exercised deterministically regardless of the host environment.
	detectFn           = DetectServiceManager
	serviceStat        = os.Stat
	serviceLookPath    = exec.LookPath
	s6ScannerDirectory = findS6ScannerDirectory
)

// withRoot prefixes an absolute path with sysRoot, returned unchanged when
// sysRoot is empty (the default, production behavior).
func withRoot(path string) string {
	if sysRoot == "" {
		return path
	}
	return filepath.Join(sysRoot, path)
}

// titleCase capitalizes the first letter of s, leaving the rest unchanged.
// A minimal replacement for the deprecated strings.Title, sufficient for
// the single ASCII literal (appName) it is used with here.
func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// ServiceType represents the type of service manager
type ServiceType int

const (
	ServiceUnknown ServiceType = iota
	ServiceSystemd
	ServiceOpenRC
	ServiceRunit
	ServiceLaunchd
	ServiceWindows
	ServiceBSDRC
	ServiceS6
	ServiceSysV
)

// DetectServiceManager detects the system's service manager
func DetectServiceManager() ServiceType {
	switch runtime.GOOS {
	case "linux":
		// A running systemd init is preferred over any installed alternate manager.
		if _, err := serviceStat("/run/systemd/system"); err == nil {
			return ServiceSystemd
		}
		if _, err := serviceStat("/run/openrc"); err == nil {
			if _, err := serviceStat("/sbin/openrc-run"); err == nil {
				return ServiceOpenRC
			}
		}
		// Check for runit
		if _, err := serviceStat("/etc/runit"); err == nil {
			return ServiceRunit
		}
		if _, err := serviceLookPath("sv"); err == nil {
			return ServiceRunit
		}
		if _, err := serviceLookPath("s6-svc"); err == nil {
			if _, running := s6ScannerDirectory(); running {
				return ServiceS6
			}
		}
		if _, err := serviceStat("/etc/init.d"); err == nil {
			if _, updateErr := serviceLookPath("update-rc.d"); updateErr == nil {
				return ServiceSysV
			}
			if _, chkErr := serviceLookPath("chkconfig"); chkErr == nil {
				return ServiceSysV
			}
		}
		return ServiceUnknown

	case "darwin":
		return ServiceLaunchd

	case "windows":
		return ServiceWindows

	case "freebsd", "openbsd", "netbsd":
		return ServiceBSDRC

	default:
		return ServiceUnknown
	}
}

func findS6ScannerDirectory() (string, bool) {
	entries, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err == nil {
		for _, entry := range entries {
			data, readErr := os.ReadFile(entry)
			if readErr != nil {
				continue
			}
			args := strings.Split(strings.TrimRight(string(data), "\x00"), "\x00")
			if len(args) == 0 || filepath.Base(args[0]) != "s6-svscan" {
				continue
			}
			for i := len(args) - 1; i > 0; i-- {
				if filepath.IsAbs(args[i]) && !strings.HasPrefix(args[i], "-") {
					return filepath.Clean(args[i]), true
				}
			}
			return "/run/service", true
		}
	}
	return "/run/service", false
}

// Install installs the service for the detected service manager
func Install() error {
	serviceType := detectFn()

	switch serviceType {
	case ServiceSystemd:
		return installSystemd()
	case ServiceOpenRC:
		return installOpenRC()
	case ServiceRunit:
		return installRunit()
	case ServiceLaunchd:
		return installLaunchd()
	case ServiceWindows:
		return installWindows()
	case ServiceBSDRC:
		return installBSDRC()
	case ServiceS6:
		return installS6()
	case ServiceSysV:
		return installSysV()
	default:
		return fmt.Errorf("unsupported service manager")
	}
}

// Uninstall removes the service
func Uninstall() error {
	identity, identityErr := loadServiceIdentityOwnership()
	if identityErr != nil {
		return fmt.Errorf("read service identity ownership: %w", identityErr)
	}
	serviceType := detectFn()

	var err error
	switch serviceType {
	case ServiceSystemd:
		err = uninstallSystemd()
	case ServiceOpenRC:
		err = uninstallOpenRC()
	case ServiceRunit:
		err = uninstallRunit()
	case ServiceLaunchd:
		err = uninstallLaunchd()
	case ServiceWindows:
		err = uninstallWindows()
	case ServiceBSDRC:
		err = uninstallBSDRC()
	case ServiceS6:
		err = uninstallS6()
	case ServiceSysV:
		err = uninstallSysV()
	default:
		return fmt.Errorf("unsupported service manager")
	}
	if err != nil {
		return err
	}
	if err := removeApplicationData(); err != nil {
		return fmt.Errorf("failed to remove application data: %w", err)
	}
	if err := removeServiceIdentity(identity); err != nil {
		return fmt.Errorf("failed to remove service identity: %w", err)
	}
	fmt.Printf("Service uninstalled. Delete binary manually: rm %s\n", GetBinaryPath())
	return nil
}

// removeApplicationData removes the canonical system-service paths. It does
// not honor environment overrides so an uninstall cannot delete an arbitrary
// directory selected by the caller's environment.
func removeApplicationData() error {
	var managedPaths []string
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("PROGRAMDATA")
		if base == "" {
			base = filepath.Join(os.Getenv("SystemDrive"), "ProgramData")
		}
		managedPaths = []string{
			filepath.Join(base, paths.OrgName, appName),
			filepath.Join(base, "Backups", paths.OrgName, appName),
		}
	case "darwin":
		managedPaths = []string{
			"/Library/Application Support/" + paths.OrgName + "/" + appName,
			"/Library/Caches/" + paths.OrgName + "/" + appName,
			"/Library/Logs/" + paths.OrgName + "/" + appName,
			"/Library/Backups/" + paths.OrgName + "/" + appName,
			"/var/run/" + paths.OrgName + "/" + appName,
			"/var/run/" + paths.OrgName + "-" + appName + ".pid",
		}
	case "freebsd", "openbsd", "netbsd":
		managedPaths = []string{
			"/usr/local/etc/" + paths.OrgName + "/" + appName,
			"/var/db/" + paths.OrgName + "/" + appName,
			"/var/cache/" + paths.OrgName + "/" + appName,
			"/var/log/" + paths.OrgName + "/" + appName,
			"/var/backups/" + paths.OrgName + "/" + appName,
			"/var/run/" + paths.OrgName + "/" + appName,
			"/var/run/" + paths.OrgName + "-" + appName + ".pid",
		}
	default:
		managedPaths = []string{
			"/etc/" + paths.OrgName + "/" + appName,
			"/var/lib/" + paths.OrgName + "/" + appName,
			"/var/cache/" + paths.OrgName + "/" + appName,
			"/var/log/" + paths.OrgName + "/" + appName,
			"/mnt/Backups/" + paths.OrgName + "/" + appName,
			"/var/run/" + paths.OrgName + "/" + appName,
			"/var/run/" + paths.OrgName + "-" + appName + ".pid",
			"/var/run/" + appName + ".pid",
		}
	}
	for _, path := range managedPaths {
		if err := os.RemoveAll(withRoot(path)); err != nil {
			return fmt.Errorf("remove %s: %w", path, err)
		}
	}
	return nil
}

// Disable stops the service and removes its boot-time enablement without deleting its definition.
func Disable() error {
	switch detectFn() {
	case ServiceSystemd:
		if err := runCommand("systemctl", "stop", appName); err != nil {
			return fmt.Errorf("failed to stop systemd service: %w", err)
		}
		if err := runCommand("systemctl", "disable", appName); err != nil {
			return fmt.Errorf("failed to disable systemd service: %w", err)
		}
	case ServiceOpenRC:
		if err := runCommand("rc-service", appName, "stop"); err != nil {
			return fmt.Errorf("failed to stop OpenRC service: %w", err)
		}
		if err := runCommand("rc-update", "del", appName, "default"); err != nil {
			return fmt.Errorf("failed to disable OpenRC service: %w", err)
		}
	case ServiceRunit:
		if err := runCommand("sv", "down", appName); err != nil {
			return fmt.Errorf("failed to stop runit service: %w", err)
		}
		linkPath := withRoot(fmt.Sprintf("/var/service/%s", appName))
		if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to disable runit service: %w", err)
		}
	case ServiceLaunchd:
		if err := Stop(); err != nil {
			return fmt.Errorf("failed to stop launchd service: %w", err)
		}
		if err := runCommand("launchctl", "disable", "system/"+launchdLabel()); err != nil {
			return fmt.Errorf("failed to disable launchd service: %w", err)
		}
	case ServiceWindows:
		if err := runCommand("sc.exe", "stop", appName); err != nil {
			return fmt.Errorf("failed to stop Windows service: %w", err)
		}
		if err := runCommand("sc.exe", "config", appName, "start=", "disabled"); err != nil {
			return fmt.Errorf("failed to disable Windows service: %w", err)
		}
	case ServiceBSDRC:
		if err := runCommand("service", appName, "stop"); err != nil {
			return fmt.Errorf("failed to stop BSD service: %w", err)
		}
		if err := runCommand("sysrc", fmt.Sprintf("%s_enable=NO", appName)); err != nil {
			return fmt.Errorf("failed to disable BSD service: %w", err)
		}
	case ServiceS6:
		return disableS6()
	case ServiceSysV:
		if err := stopSysV(); err != nil {
			return err
		}
		return disableSysV()
	default:
		return fmt.Errorf("unsupported service manager")
	}
	return nil
}

// GetBinaryPath returns the path where the binary should be installed
func GetBinaryPath() string {
	switch runtime.GOOS {
	case "windows":
		return withRoot(fmt.Sprintf(`C:\Program Files\%s\%s\%s.exe`, orgName, appName, appName))
	default:
		return withRoot(fmt.Sprintf("/usr/local/bin/%s", appName))
	}
}

// installSystemd creates systemd service file
func installSystemd() error {
	binaryPath := GetBinaryPath()

	serviceContent := fmt.Sprintf(`[Unit]
Description=%s service
Documentation=https://%s.github.io/%s
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s
ExecStartPre=+/usr/bin/install -d -m 0755 /etc/%s/%s /var/lib/%s/%s /var/cache/%s/%s /var/log/%s/%s /var/run/%s/%s
Restart=on-failure
RestartSec=5s
LimitNOFILE=65535
StandardOutput=journal
StandardError=journal

# The binary binds ports before dropping privileges to the dedicated service account.
NoNewPrivileges=true
ProtectSystem=true
ProtectHome=yes
PrivateTmp=yes
ReadWritePaths=-/etc/%s/%s
ReadWritePaths=-/var/lib/%s/%s
ReadWritePaths=-/var/cache/%s/%s
ReadWritePaths=-/var/log/%s/%s
ReadWritePaths=-/var/run/%s/%s
ReadWritePaths=-/mnt/Backups/%s/%s
ReadWritePaths=-/usr/local/bin

[Install]
WantedBy=multi-user.target
`, appName, orgName, appName, binaryPath, orgName, appName, orgName, appName, orgName, appName, orgName, appName, orgName, appName,
		orgName, appName, orgName, appName, orgName, appName, orgName, appName, orgName, appName, orgName, appName)

	servicePath := withRoot(fmt.Sprintf("/etc/systemd/system/%s.service", appName))

	// Create directories
	dirs := []string{
		withRoot(fmt.Sprintf("/var/lib/%s/%s", orgName, appName)),
		withRoot(fmt.Sprintf("/var/cache/%s/%s", orgName, appName)),
		withRoot(fmt.Sprintf("/var/log/%s/%s", orgName, appName)),
		withRoot(fmt.Sprintf("/var/run/%s/%s", orgName, appName)),
		withRoot(fmt.Sprintf("/etc/%s/%s", orgName, appName)),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}

	// Write service file
	if err := os.WriteFile(servicePath, []byte(serviceContent), 0644); err != nil {
		return fmt.Errorf("failed to write service file: %w", err)
	}

	// Copy binary if not already in place
	if exePath, err := os.Executable(); err == nil && exePath != binaryPath {
		if err := copyBinary(exePath, binaryPath); err != nil {
			return fmt.Errorf("failed to copy binary: %w", err)
		}
	}

	// Reload systemd
	if err := runCommand("systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("failed to reload systemd: %w", err)
	}

	// Enable service
	if err := runCommand("systemctl", "enable", appName); err != nil {
		return fmt.Errorf("failed to enable service: %w", err)
	}
	if err := runCommand("systemctl", "start", appName); err != nil {
		return fmt.Errorf("failed to start service: %w", err)
	}

	fmt.Printf("✅ Service installed at: %s\n", servicePath)
	fmt.Printf("✅ Binary installed at: %s\n", binaryPath)
	fmt.Println()
	fmt.Println("The service is enabled and running.")
	fmt.Println()
	fmt.Println("To check status:")
	fmt.Printf("  sudo systemctl status %s\n", appName)

	return nil
}

func installOpenRC() error {
	servicePath := withRoot(fmt.Sprintf("/etc/init.d/%s", appName))
	binaryPath := GetBinaryPath()
	content := fmt.Sprintf(`#!/sbin/openrc-run
name="%s"
description="%s API Server"
command="%s"
command_args=""
pidfile="/var/run/%s-%s.pid"
command_background=true
retry="TERM/15/KILL/5"
output_log="/var/log/%s/%s/server.log"
error_log="/var/log/%s/%s/error.log"

depend() {
    need net
    after firewall
    use dns logger
}

start_pre() {
    checkpath -d -m 0755 /var/run/%s
    checkpath -d -m 0755 /var/log/%s
    checkpath -d -m 0755 -o %s:%s /var/run/%s/%s
    checkpath -d -m 0755 -o %s:%s /var/log/%s/%s
}
`, appName, titleCase(appName), binaryPath, orgName, appName, orgName, appName, orgName, appName,
		orgName, orgName, appName, appName, orgName, appName, appName, appName, orgName, appName)
	if err := os.MkdirAll(filepath.Dir(servicePath), 0755); err != nil {
		return fmt.Errorf("failed to create OpenRC service directory: %w", err)
	}
	for _, path := range []string{
		"/etc/" + orgName + "/" + appName,
		"/var/lib/" + orgName + "/" + appName,
		"/var/cache/" + orgName + "/" + appName,
		"/var/log/" + orgName + "/" + appName,
		"/var/run/" + orgName + "/" + appName,
	} {
		if err := os.MkdirAll(withRoot(path), 0755); err != nil {
			return fmt.Errorf("failed to create service directory %s: %w", path, err)
		}
	}
	if err := os.WriteFile(servicePath, []byte(content), 0755); err != nil {
		return fmt.Errorf("failed to write OpenRC service: %w", err)
	}
	if exePath, err := os.Executable(); err == nil && exePath != binaryPath {
		if err := copyBinary(exePath, binaryPath); err != nil {
			return fmt.Errorf("failed to install service binary: %w", err)
		}
	}
	if err := runCommand("rc-update", "add", appName, "default"); err != nil {
		return fmt.Errorf("failed to enable OpenRC service: %w", err)
	}
	if err := runCommand("rc-service", appName, "start"); err != nil {
		return fmt.Errorf("failed to start OpenRC service: %w", err)
	}
	fmt.Printf("✅ OpenRC service installed, enabled, and started: %s\n", servicePath)
	return nil
}

func uninstallOpenRC() error {
	servicePath := withRoot(fmt.Sprintf("/etc/init.d/%s", appName))
	if _, err := os.Stat(servicePath); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect OpenRC service: %w", err)
	}
	if err := runCommand("rc-service", appName, "stop"); err != nil {
		return fmt.Errorf("failed to stop OpenRC service: %w", err)
	}
	if err := runCommand("rc-update", "del", appName, "default"); err != nil {
		return fmt.Errorf("failed to disable OpenRC service: %w", err)
	}
	if err := os.Remove(servicePath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove OpenRC service: %w", err)
	}
	fmt.Printf("✅ OpenRC service uninstalled: %s\n", servicePath)
	return nil
}

// uninstallSystemd removes systemd service
func uninstallSystemd() error {
	servicePath := withRoot(fmt.Sprintf("/etc/systemd/system/%s.service", appName))
	if _, err := os.Stat(servicePath); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect systemd service: %w", err)
	}

	// Stop service if running
	if err := runCommand("systemctl", "stop", appName); err != nil {
		return fmt.Errorf("failed to stop systemd service: %w", err)
	}

	// Disable service
	if err := runCommand("systemctl", "disable", appName); err != nil {
		return fmt.Errorf("failed to disable systemd service: %w", err)
	}

	// Remove service file
	if err := os.Remove(servicePath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove service file: %w", err)
	}

	// Reload systemd
	if err := runCommand("systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("failed to reload systemd after uninstall: %w", err)
	}

	fmt.Printf("✅ Service uninstalled: %s\n", servicePath)
	return nil
}

// installRunit creates runit service
func installRunit() error {
	svDir := withRoot(fmt.Sprintf("/etc/sv/%s", appName))
	binaryPath := GetBinaryPath()

	// Create service directory
	if err := os.MkdirAll(svDir, 0755); err != nil {
		return fmt.Errorf("failed to create service directory: %w", err)
	}
	if exePath, err := os.Executable(); err == nil && exePath != binaryPath {
		if err := copyBinary(exePath, binaryPath); err != nil {
			return fmt.Errorf("install runit service binary: %w", err)
		}
	}

	runScript := fmt.Sprintf(`#!/bin/sh
exec %s 2>&1
`, binaryPath)

	runPath := filepath.Join(svDir, "run")
	if err := os.WriteFile(runPath, []byte(runScript), 0755); err != nil {
		return fmt.Errorf("failed to write run script: %w", err)
	}

	// Create log directory
	logDir := filepath.Join(svDir, "log")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("failed to create log directory: %w", err)
	}

	logRunScript := fmt.Sprintf("#!/bin/sh\nexec svlogd -tt %s\n", withRoot(filepath.Join("/var/log", orgName, appName)))
	logRunPath := filepath.Join(logDir, "run")
	if err := os.WriteFile(logRunPath, []byte(logRunScript), 0755); err != nil {
		return fmt.Errorf("failed to write log run script: %w", err)
	}

	// Link to service directory
	linkPath := withRoot(fmt.Sprintf("/var/service/%s", appName))
	if target, err := os.Readlink(linkPath); err == nil {
		if target != svDir {
			return fmt.Errorf("runit service link %s points to %s, want %s", linkPath, target, svDir)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect runit service link: %w", err)
	} else if err := os.Symlink(svDir, linkPath); err != nil {
		return fmt.Errorf("failed to link runit service: %w", err)
	}

	fmt.Printf("✅ Runit service installed at: %s\n", svDir)
	return nil
}

// uninstallRunit removes runit service
func uninstallRunit() error {
	svDir := withRoot(fmt.Sprintf("/etc/sv/%s", appName))
	linkPath := withRoot(fmt.Sprintf("/var/service/%s", appName))

	// Stop service
	if _, err := os.Lstat(linkPath); err == nil {
		if err := runCommand("sv", "down", appName); err != nil {
			return fmt.Errorf("failed to stop runit service: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect runit service link: %w", err)
	}

	// Remove link
	if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove runit service link: %w", err)
	}

	// Remove service directory
	if err := os.RemoveAll(svDir); err != nil {
		return fmt.Errorf("failed to remove runit service directory: %w", err)
	}

	fmt.Printf("✅ Runit service uninstalled\n")
	return nil
}

// installLaunchd creates macOS launchd plist
func installLaunchd() error {
	binaryPath := GetBinaryPath()
	label := launchdLabel()
	plistPath := withRoot(filepath.Join("/Library/LaunchDaemons", label+".plist"))

	plistContent := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>%s</string>
    <key>ProgramArguments</key>
    <array>
        <string>%s</string>
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>StandardErrorPath</key>
    <string>/var/log/%s/%s/stderr.log</string>
    <key>StandardOutPath</key>
    <string>/var/log/%s/%s/stdout.log</string>
</dict>
</plist>
`, label, binaryPath, orgName, appName, orgName, appName)

	// Create directories
	dirs := []string{
		withRoot(fmt.Sprintf("/Library/Application Support/%s/%s", orgName, appName)),
		withRoot(fmt.Sprintf("/Library/Logs/%s/%s", orgName, appName)),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}

	// Write plist file
	if err := os.WriteFile(plistPath, []byte(plistContent), 0644); err != nil {
		return fmt.Errorf("failed to write plist file: %w", err)
	}

	// Copy binary
	if exePath, err := os.Executable(); err == nil && exePath != binaryPath {
		if err := copyBinary(exePath, binaryPath); err != nil {
			return fmt.Errorf("failed to copy binary: %w", err)
		}
	}
	if err := runCommand("launchctl", "load", plistPath); err != nil {
		return fmt.Errorf("load launchd service: %w", err)
	}

	fmt.Printf("✅ LaunchDaemon installed at: %s\n", plistPath)
	fmt.Println()
	fmt.Println("To load the service:")
	fmt.Printf("  sudo launchctl load %s\n", plistPath)

	return nil
}

// uninstallLaunchd removes macOS launchd plist
func uninstallLaunchd() error {
	plistPath := withRoot(filepath.Join("/Library/LaunchDaemons", launchdLabel()+".plist"))
	if _, err := os.Stat(plistPath); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect launchd service: %w", err)
	}

	// Unload if running
	if err := runCommand("launchctl", "unload", plistPath); err != nil {
		return fmt.Errorf("failed to unload launchd service: %w", err)
	}

	// Remove plist
	if err := os.Remove(plistPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove plist file: %w", err)
	}

	fmt.Printf("✅ LaunchDaemon uninstalled\n")
	return nil
}

// installWindows creates Windows service
func installWindows() error {
	binaryPath := GetBinaryPath()

	// Copy binary
	binDir := filepath.Dir(binaryPath)
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	if exePath, err := os.Executable(); err == nil && exePath != binaryPath {
		if err := copyBinary(exePath, binaryPath); err != nil {
			return fmt.Errorf("failed to copy binary: %w", err)
		}
	}

	// Create service using sc.exe
	displayName := titleCase(appName) + " API"
	if err := runCommand("sc.exe", "create", appName,
		"binPath=", binaryPath,
		"DisplayName=", displayName,
		"start=", "auto"); err != nil {
		return fmt.Errorf("failed to create Windows service: %w", err)
	}
	if err := runCommand("sc.exe", "config", appName, "obj=", `NT SERVICE\`+appName); err != nil {
		return fmt.Errorf("failed to configure Windows virtual service account: %w", err)
	}
	programData := os.Getenv("PROGRAMDATA")
	if programData == "" {
		programData = filepath.Join(os.Getenv("SystemDrive"), "ProgramData")
	}
	dataDir := withRoot(filepath.Join(programData, orgName, appName))
	if err := os.MkdirAll(filepath.Join(dataDir, "logs"), 0755); err != nil {
		return fmt.Errorf("failed to create Windows service data directory: %w", err)
	}
	if err := runCommand("icacls", dataDir, "/inheritance:r", "/grant:r", `NT SERVICE\`+appName+`:(OI)(CI)F`, `NT AUTHORITY\SYSTEM:(OI)(CI)F`, `BUILTIN\Administrators:(OI)(CI)F`); err != nil {
		return fmt.Errorf("failed to secure Windows service data directory: %w", err)
	}
	if err := runCommand("sc.exe", "start", appName); err != nil {
		return fmt.Errorf("failed to start Windows service: %w", err)
	}

	fmt.Printf("✅ Windows service '%s' installed\n", appName)
	fmt.Println()
	fmt.Println("To start the service:")
	fmt.Printf("  sc.exe start %s\n", appName)

	return nil
}

// uninstallWindows removes Windows service
func uninstallWindows() error {
	// Stop service
	if err := runCommand("sc.exe", "stop", appName); err != nil {
		return fmt.Errorf("failed to stop Windows service: %w", err)
	}

	// Delete service
	if err := runCommand("sc.exe", "delete", appName); err != nil {
		return fmt.Errorf("failed to delete Windows service: %w", err)
	}

	fmt.Printf("✅ Windows service '%s' uninstalled\n", appName)
	return nil
}

// installBSDRC creates BSD rc.d script
func installBSDRC() error {
	binaryPath := GetBinaryPath()
	rcPath := withRoot(fmt.Sprintf("/usr/local/etc/rc.d/%s", appName))

	rcContent := fmt.Sprintf(`#!/bin/sh

# PROVIDE: %s
# REQUIRE: NETWORKING
# KEYWORD: shutdown

. /etc/rc.subr

name="%s"
rcvar="%s_enable"
pidfile="/var/run/%s-%s.pid"
command="/usr/sbin/daemon"
command_args="-P ${pidfile} -r -f %s"
start_precmd="%s_prestart"

%s_prestart()
{
    install -d -m 0755 /var/run/%s/%s /var/log/%s/%s
}

load_rc_config $name
run_rc_command "$1"
`, appName, appName, appName, orgName, appName, binaryPath, appName, appName, orgName, appName, orgName, appName)

	if err := os.WriteFile(rcPath, []byte(rcContent), 0755); err != nil {
		return fmt.Errorf("failed to write rc.d script: %w", err)
	}

	// Copy binary
	if exePath, err := os.Executable(); err == nil && exePath != binaryPath {
		if err := copyBinary(exePath, binaryPath); err != nil {
			return fmt.Errorf("failed to copy binary: %w", err)
		}
	}

	fmt.Printf("✅ BSD rc.d script installed at: %s\n", rcPath)
	fmt.Println()
	if err := runCommand("sysrc", fmt.Sprintf("%s_enable=YES", appName)); err != nil {
		return fmt.Errorf("enable BSD service: %w", err)
	}
	if err := runCommand("service", appName, "start"); err != nil {
		return fmt.Errorf("start BSD service: %w", err)
	}

	return nil
}

func s6Scandir() string {
	path, found := s6ScannerDirectory()
	if !found || path == "" {
		path = "/run/service"
	}
	return withRoot(path)
}

func s6ServicePath() string { return filepath.Join(s6Scandir(), appName) }

func installS6() error {
	svDir := withRoot(filepath.Join("/etc/s6/sv", appName))
	logDir := filepath.Join(svDir, "log")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("create s6 service directory: %w", err)
	}
	if exePath, err := os.Executable(); err == nil && exePath != GetBinaryPath() {
		if err := copyBinary(exePath, GetBinaryPath()); err != nil {
			return fmt.Errorf("install s6 service binary: %w", err)
		}
	}
	runScript := fmt.Sprintf("#!/bin/sh\nexec %s 2>&1\n", GetBinaryPath())
	logScript := fmt.Sprintf("#!/bin/sh\nexec s6-log n10 s1000000 %s\n", withRoot(filepath.Join("/var/log", orgName, appName)))
	if err := os.WriteFile(filepath.Join(svDir, "run"), []byte(runScript), 0755); err != nil {
		return fmt.Errorf("write s6 run script: %w", err)
	}
	if err := os.WriteFile(filepath.Join(logDir, "run"), []byte(logScript), 0755); err != nil {
		return fmt.Errorf("write s6 log script: %w", err)
	}
	scanDir := s6Scandir()
	if err := os.MkdirAll(scanDir, 0755); err != nil {
		return fmt.Errorf("create s6 scan directory: %w", err)
	}
	link := filepath.Join(scanDir, appName)
	if target, err := os.Readlink(link); err == nil {
		if target != svDir {
			return fmt.Errorf("s6 service link %s points to %s, want %s", link, target, svDir)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect s6 service link: %w", err)
	} else if err := os.Symlink(svDir, link); err != nil {
		return fmt.Errorf("enable s6 service: %w", err)
	}
	if err := runCommand("s6-svscanctl", "-a", scanDir); err != nil {
		return fmt.Errorf("reload s6 service scan: %w", err)
	}
	return nil
}

func disableS6() error {
	servicePath := s6ServicePath()
	if _, err := os.Lstat(servicePath); err == nil {
		if err := runCommand("s6-svc", "-d", servicePath); err != nil {
			return fmt.Errorf("stop s6 service: %w", err)
		}
	}
	if err := os.Remove(servicePath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("disable s6 service: %w", err)
	}
	if err := runCommand("s6-svscanctl", "-a", s6Scandir()); err != nil {
		return fmt.Errorf("reload s6 service scan: %w", err)
	}
	return nil
}

func uninstallS6() error {
	if err := disableS6(); err != nil {
		return err
	}
	if err := os.RemoveAll(withRoot(filepath.Join("/etc/s6/sv", appName))); err != nil {
		return fmt.Errorf("remove s6 service definition: %w", err)
	}
	return nil
}

func sysVInitPath() string { return withRoot(filepath.Join("/etc/init.d", appName)) }

func installSysV() error {
	content := fmt.Sprintf(`#!/bin/sh
### BEGIN INIT INFO
# Provides:          %s
# Required-Start:    $network $remote_fs $syslog
# Required-Stop:     $network $remote_fs $syslog
# Default-Start:     2 3 4 5
# Default-Stop:      0 1 6
# Short-Description: %s
# Description:       %s daemon
### END INIT INFO

NAME=%s
DAEMON=%s
DAEMON_USER=%s
PIDFILE=/var/run/%s-%s.pid
LOGFILE=/var/log/%s/%s/server.log

case "$1" in
    start)
        echo "Starting $NAME..."
        mkdir -p "$(dirname "$LOGFILE")"
        chown -R "$DAEMON_USER:$DAEMON_USER" "$(dirname "$LOGFILE")"
        start-stop-daemon --start --quiet --background --make-pidfile \\
            --pidfile "$PIDFILE" --exec "$DAEMON" \\
            --no-close >> "$LOGFILE" 2>&1
        ;;
    stop)
        echo "Stopping $NAME..."
        start-stop-daemon --stop --quiet --pidfile "$PIDFILE" --retry 30
        rm -f "$PIDFILE"
        ;;
    restart)
        "$0" stop
        sleep 1
        "$0" start
        ;;
    status)
        if [ -f "$PIDFILE" ] && kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
            echo "$NAME is running (pid $(cat "$PIDFILE"))"
            exit 0
        fi
        echo "$NAME is stopped"
        exit 3
        ;;
    *) echo "Usage: $0 {start|stop|restart|status}" >&2; exit 2 ;;
esac
exit 0
`, appName, titleCase(appName), titleCase(appName), appName, GetBinaryPath(), appName, orgName, appName, orgName, appName)
	if err := os.WriteFile(sysVInitPath(), []byte(content), 0755); err != nil {
		return fmt.Errorf("write SysV init script: %w", err)
	}
	if exe, err := os.Executable(); err == nil && exe != GetBinaryPath() {
		if err := copyBinary(exe, GetBinaryPath()); err != nil {
			return fmt.Errorf("install service binary: %w", err)
		}
	}
	if err := enableSysV(); err != nil {
		return err
	}
	if err := runCommand("service", appName, "start"); err != nil {
		return fmt.Errorf("start SysV service: %w", err)
	}
	return nil
}

func enableSysV() error {
	if _, err := serviceLookPath("update-rc.d"); err == nil {
		if err := runCommand("update-rc.d", appName, "defaults"); err != nil {
			return fmt.Errorf("enable SysV service: %w", err)
		}
		return nil
	}
	if _, err := serviceLookPath("chkconfig"); err == nil {
		if err := runCommand("chkconfig", "--add", appName); err != nil {
			return fmt.Errorf("register SysV service: %w", err)
		}
		if err := runCommand("chkconfig", appName, "on"); err != nil {
			return fmt.Errorf("enable SysV service: %w", err)
		}
		return nil
	}
	return fmt.Errorf("SysV service requires update-rc.d or chkconfig")
}

func disableSysV() error {
	if _, err := serviceLookPath("update-rc.d"); err == nil {
		if err := runCommand("update-rc.d", "-f", appName, "remove"); err != nil {
			return fmt.Errorf("disable SysV service: %w", err)
		}
		return nil
	}
	if _, err := serviceLookPath("chkconfig"); err == nil {
		if err := runCommand("chkconfig", appName, "off"); err != nil {
			return fmt.Errorf("disable SysV service: %w", err)
		}
		return runCommand("chkconfig", "--del", appName)
	}
	return fmt.Errorf("SysV service requires update-rc.d or chkconfig")
}

func stopSysV() error { return runCommand("service", appName, "stop") }

func uninstallSysV() error {
	if err := stopSysV(); err != nil {
		return fmt.Errorf("stop SysV service before uninstall: %w", err)
	}
	if err := disableSysV(); err != nil {
		return err
	}
	if err := os.Remove(sysVInitPath()); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove SysV init script: %w", err)
	}
	return nil
}

// uninstallBSDRC removes BSD rc.d script
func uninstallBSDRC() error {
	rcPath := withRoot(fmt.Sprintf("/usr/local/etc/rc.d/%s", appName))
	if _, err := os.Stat(rcPath); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect BSD service: %w", err)
	}

	// Stop service
	if err := runCommand("service", appName, "stop"); err != nil {
		return fmt.Errorf("failed to stop BSD service: %w", err)
	}
	if err := runCommand("sysrc", fmt.Sprintf("%s_enable=NO", appName)); err != nil {
		return fmt.Errorf("failed to disable BSD service: %w", err)
	}

	// Remove script
	if err := os.Remove(rcPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove rc.d script: %w", err)
	}

	fmt.Printf("✅ BSD rc.d script uninstalled\n")
	return nil
}

// copyBinary copies the binary to the destination
func copyBinary(src, dst string) error {
	// Create destination directory if needed
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}

	// Read source
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}

	// Write to destination
	if err := os.WriteFile(dst, data, 0755); err != nil {
		return err
	}

	return nil
}

// Start starts the service
func Start() error {
	serviceType := detectFn()

	switch serviceType {
	case ServiceSystemd:
		return runCommand("systemctl", "start", appName)
	case ServiceOpenRC:
		return runCommand("rc-service", appName, "start")
	case ServiceRunit:
		return runCommand("sv", "start", appName)
	case ServiceLaunchd:
		plistPath := withRoot(filepath.Join("/Library/LaunchDaemons", launchdLabel()+".plist"))
		return runCommand("launchctl", "load", plistPath)
	case ServiceWindows:
		return runCommand("sc.exe", "start", appName)
	case ServiceBSDRC:
		return runCommand("service", appName, "start")
	case ServiceS6:
		return runCommand("s6-svc", "-u", s6ServicePath())
	case ServiceSysV:
		return runCommand("service", appName, "start")
	default:
		return fmt.Errorf("unsupported service manager")
	}
}

// Stop stops the service
func Stop() error {
	serviceType := detectFn()

	switch serviceType {
	case ServiceSystemd:
		return runCommand("systemctl", "stop", appName)
	case ServiceOpenRC:
		return runCommand("rc-service", appName, "stop")
	case ServiceRunit:
		return runCommand("sv", "stop", appName)
	case ServiceLaunchd:
		plistPath := withRoot(filepath.Join("/Library/LaunchDaemons", launchdLabel()+".plist"))
		return runCommand("launchctl", "unload", plistPath)
	case ServiceWindows:
		return runCommand("sc.exe", "stop", appName)
	case ServiceBSDRC:
		return runCommand("service", appName, "stop")
	case ServiceS6:
		return runCommand("s6-svc", "-d", s6ServicePath())
	case ServiceSysV:
		return stopSysV()
	default:
		return fmt.Errorf("unsupported service manager")
	}
}

func launchdLabel() string { return fmt.Sprintf("io.github.%s.%s", orgName, appName) }

// Restart restarts the service
func Restart() error {
	serviceType := detectFn()

	switch serviceType {
	case ServiceSystemd:
		return runCommand("systemctl", "restart", appName)
	case ServiceOpenRC:
		return runCommand("rc-service", appName, "restart")
	case ServiceRunit:
		return runCommand("sv", "restart", appName)
	case ServiceLaunchd:
		if err := Stop(); err != nil {
			return fmt.Errorf("failed to stop launchd service before restart: %w", err)
		}
		return Start()
	case ServiceWindows:
		if err := runCommand("sc.exe", "stop", appName); err != nil {
			return fmt.Errorf("failed to stop Windows service before restart: %w", err)
		}
		return runCommand("sc.exe", "start", appName)
	case ServiceBSDRC:
		return runCommand("service", appName, "restart")
	case ServiceS6:
		return runCommand("s6-svc", "-r", s6ServicePath())
	case ServiceSysV:
		return runCommand("service", appName, "restart")
	default:
		return fmt.Errorf("unsupported service manager")
	}
}

// Reload sends reload signal to the service
func Reload() error {
	serviceType := detectFn()

	switch serviceType {
	case ServiceSystemd:
		return runCommand("systemctl", "reload", appName)
	case ServiceOpenRC:
		return runCommand("rc-service", appName, "reload")
	case ServiceRunit:
		return runCommand("sv", "hup", appName)
	case ServiceS6:
		return runCommand("s6-svc", "-h", s6ServicePath())
	case ServiceSysV:
		return Restart()
	default:
		// For others, restart is the fallback
		return Restart()
	}
}
