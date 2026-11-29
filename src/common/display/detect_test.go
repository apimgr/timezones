package display

import "testing"

func TestAutoDetectDisplayMode(t *testing.T) {
	tests := []struct {
		name string
		env  DisplayEnv
		want DisplayMode
	}{
		{name: "headless", want: DisplayModeHeadless},
		{name: "dumb terminal", env: DisplayEnv{IsTerminal: true, TerminalType: "dumb"}, want: DisplayModeCLI},
		{name: "local display", env: DisplayEnv{HasDisplay: true}, want: DisplayModeGUI},
		{name: "ssh terminal", env: DisplayEnv{HasDisplay: true, IsTerminal: true, IsSSH: true}, want: DisplayModeTUI},
		{name: "mosh terminal", env: DisplayEnv{IsTerminal: true, IsMosh: true}, want: DisplayModeTUI},
		{name: "terminal without display", env: DisplayEnv{IsTerminal: true}, want: DisplayModeTUI},
		{name: "display without terminal remote", env: DisplayEnv{HasDisplay: true, IsSSH: true}, want: DisplayModeCLI},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.env.autoDetectDisplayMode(); got != test.want {
				t.Errorf("autoDetectDisplayMode() = %v, want %v", got, test.want)
			}
		})
	}
}
