package app

import "testing"

func TestResolveDebugEnabled(t *testing.T) {
	tests := []struct {
		name         string
		flagValue    bool
		flagSet      bool
		debugEnv     string
		selectedMode string
		want         bool
	}{
		{name: "flag enables diagnostics", flagValue: true, flagSet: true, debugEnv: "false", selectedMode: "production", want: true},
		{name: "flag disables diagnostics", flagSet: true, debugEnv: "true", selectedMode: "debug", want: false},
		{name: "truthy environment enables diagnostics", debugEnv: "yes", selectedMode: "production", want: true},
		{name: "false environment overrides debug mode", debugEnv: "false", selectedMode: "debug", want: false},
		{name: "debug mode defaults diagnostics on", selectedMode: "debug", want: true},
		{name: "production defaults diagnostics off", selectedMode: "production", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := resolveDebugEnabled(test.flagValue, test.flagSet, test.debugEnv, test.selectedMode); got != test.want {
				t.Fatalf("resolveDebugEnabled() = %v, want %v", got, test.want)
			}
		})
	}
}
