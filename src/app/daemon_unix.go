//go:build !windows

package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func maybeDaemonize(requested, listenerInjected bool) (bool, error) {
	if !requested || listenerInjected || os.Getenv(daemonChildEnvironment) == "1" || runtimeContainer() || managedServiceInvocation() {
		return false, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return false, fmt.Errorf("resolve executable for daemonization: %w", err)
	}
	args := make([]string, 0, len(os.Args)-1)
	for _, arg := range os.Args[1:] {
		if arg == "--daemon" || arg == "--daemon=true" {
			continue
		}
		args = append(args, arg)
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return false, fmt.Errorf("open null device for daemonization: %w", err)
	}
	command := exec.Command(executable, args...)
	command.Env = append(os.Environ(), daemonChildEnvironment+"=1")
	command.Stdin, command.Stdout, command.Stderr = devNull, devNull, devNull
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		_ = devNull.Close()
		return false, fmt.Errorf("start detached server: %w", err)
	}
	if err := devNull.Close(); err != nil {
		_ = command.Process.Release()
		return false, fmt.Errorf("close null device after daemonization: %w", err)
	}
	if err := command.Process.Release(); err != nil {
		return false, fmt.Errorf("release detached server process: %w", err)
	}
	fmt.Printf("Server started in background (PID %d)\n", command.Process.Pid)
	return true, nil
}

func runtimeContainer() bool {
	if systemContainerHost() {
		return false
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return true
	}
	if _, err := os.Stat("/dev/lxc"); err == nil {
		return true
	}
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	if container := strings.ToLower(strings.TrimSpace(os.Getenv("container"))); container != "" {
		return true
	}
	if data, err := os.ReadFile("/proc/1/cgroup"); err == nil {
		lower := strings.ToLower(string(data))
		for _, marker := range []string{"docker", "kubepods", "lxc"} {
			if strings.Contains(lower, marker) {
				return true
			}
		}
	}
	parent, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", os.Getppid()))
	if err == nil {
		switch strings.TrimSpace(string(parent)) {
		case "tini", "dumb-init", "s6-svscan", "runsv", "runsvdir", "catatonit", "timezones":
			return true
		}
	}
	return false
}

func systemContainerHost() bool {
	if os.Getenv("INVOCATION_ID") != "" || os.Getenv("RC_SVCNAME") != "" {
		return true
	}
	if _, err := os.Stat("/run/systemd/system"); err == nil {
		return true
	}
	if _, err := os.Stat("/run/openrc"); err == nil {
		return true
	}
	return false
}

func managedServiceInvocation() bool {
	if os.Getenv("INVOCATION_ID") != "" || os.Getenv("RC_SVCNAME") != "" {
		return true
	}
	parent, err := os.ReadFile(filepath.Clean(fmt.Sprintf("/proc/%d/comm", os.Getppid())))
	if err != nil {
		return false
	}
	switch strings.TrimSpace(string(parent)) {
	case "systemd", "openrc-init", "runit", "runsv", "s6-svscan", "launchd", "init":
		return true
	default:
		return false
	}
}
