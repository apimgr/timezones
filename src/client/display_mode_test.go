package main

import (
	"testing"

	"github.com/apimgr/timezones/src/common/display"
)

func TestDumbTerminalNeverSelectsInteractiveDisplay(t *testing.T) {
	for _, test := range []struct {
		name       string
		configured string
		hasDisplay bool
	}{
		{name: "auto without display", configured: "auto"},
		{name: "auto with local display", configured: "auto", hasDisplay: true},
		{name: "forced TUI", configured: "tui"},
		{name: "forced GUI", configured: "gui", hasDisplay: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := display.DisplayEnv{IsTerminal: true, TerminalType: "dumb", HasDisplay: test.hasDisplay}
			useGUI, err := selectInteractiveMode(test.configured, env, true, "en")
			if err == nil || useGUI {
				t.Fatalf("selectInteractiveMode(%q) = (%t, %v), want an error without GUI", test.configured, useGUI, err)
			}
		})
	}
}
