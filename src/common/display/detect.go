package display

import (
	"os"
	"strings"

	"golang.org/x/term"
)

// DisplayMode identifies the interface available to an interactive process.
type DisplayMode int

const (
	// DisplayModeHeadless means no native display or terminal is available.
	DisplayModeHeadless DisplayMode = iota
	// DisplayModeCLI means output is non-interactive or the terminal is dumb.
	DisplayModeCLI
	// DisplayModeTUI means an interactive terminal is available.
	DisplayModeTUI
	// DisplayModeGUI means a local native display is available.
	DisplayModeGUI
)

// DisplayEnv contains the detected terminal and native display environment.
type DisplayEnv struct {
	// Mode is the detected interactive mode.
	Mode DisplayMode
	// HasDisplay reports whether a native display is available.
	HasDisplay bool
	// DisplayType is x11, wayland, windows, macos, or none.
	DisplayType string
	// IsTerminal reports whether standard output is a terminal.
	IsTerminal bool
	// IsSSH reports whether the process runs over SSH.
	IsSSH bool
	// IsMosh reports whether the process runs over Mosh.
	IsMosh bool
	// IsScreen reports whether the process runs in screen or tmux.
	IsScreen bool
	// TerminalType is the value of TERM.
	TerminalType string
	// Cols is the terminal width, or zero when unavailable.
	Cols int
	// Rows is the terminal height, or zero when unavailable.
	Rows int
}

// DetectDisplayEnv detects terminal, remote session, and native display state.
func DetectDisplayEnv() DisplayEnv {
	env := DisplayEnv{IsTerminal: term.IsTerminal(int(os.Stdout.Fd())), TerminalType: os.Getenv("TERM")}
	if env.IsTerminal {
		env.Cols, env.Rows, _ = term.GetSize(int(os.Stdout.Fd()))
	}
	env.IsSSH = os.Getenv("SSH_CLIENT") != "" || os.Getenv("SSH_TTY") != "" || os.Getenv("SSH_CONNECTION") != ""
	env.IsMosh = os.Getenv("MOSH") != "" || strings.Contains(env.TerminalType, "mosh")
	env.IsScreen = os.Getenv("STY") != "" || os.Getenv("TMUX") != ""
	env.detectPlatformDisplay()
	env.Mode = env.autoDetectDisplayMode()
	return env
}

func (e *DisplayEnv) autoDetectDisplayMode() DisplayMode {
	if !e.IsTerminal && !e.HasDisplay {
		return DisplayModeHeadless
	}
	if e.TerminalType == "dumb" {
		return DisplayModeCLI
	}
	if e.HasDisplay && !e.IsSSH && !e.IsMosh {
		return DisplayModeGUI
	}
	if e.IsTerminal {
		return DisplayModeTUI
	}
	return DisplayModeCLI
}

// IsDumbTerminal reports whether terminal capabilities should be avoided.
func (e *DisplayEnv) IsDumbTerminal() bool { return e.TerminalType == "dumb" }

// IsAutoDetectDisplayModeGUI reports native GUI mode.
func (e DisplayEnv) IsAutoDetectDisplayModeGUI() bool { return e.Mode == DisplayModeGUI }

// IsAutoDetectDisplayModeTUI reports interactive terminal mode.
func (e DisplayEnv) IsAutoDetectDisplayModeTUI() bool { return e.Mode == DisplayModeTUI }

// IsAutoDetectDisplayModeCLI reports command-line mode.
func (e DisplayEnv) IsAutoDetectDisplayModeCLI() bool { return e.Mode == DisplayModeCLI }

// IsAutoDetectDisplayModeHeadless reports the absence of display and terminal.
func (e DisplayEnv) IsAutoDetectDisplayModeHeadless() bool { return e.Mode == DisplayModeHeadless }
