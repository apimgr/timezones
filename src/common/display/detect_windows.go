//go:build windows

package display

import (
	"os"

	"golang.org/x/sys/windows"
)

func (e *DisplayEnv) detectPlatformDisplay() {
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	getConsoleWindow := kernel32.NewProc("GetConsoleWindow")
	hwnd, _, _ := getConsoleWindow.Call()
	var sessionID uint32
	if windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sessionID) != nil || sessionID == 0 {
		e.HasDisplay, e.DisplayType = false, "none"
		return
	}
	if os.Getenv("SESSIONNAME") != "" {
		e.HasDisplay, e.DisplayType = true, "windows-rdp"
		return
	}
	e.HasDisplay = hwnd != 0
	if e.HasDisplay {
		e.DisplayType = "windows"
	} else {
		e.DisplayType = "none"
	}
}
