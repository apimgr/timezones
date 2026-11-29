package theme

import "testing"

func TestGetThemePalette(t *testing.T) {
	t.Parallel()
	if got := GetThemePalette("dark"); got.Background != "#282a36" || got.Primary != "#bd93f9" {
		t.Fatalf("dark palette = %+v", got)
	}
	if got := GetThemePalette("light"); got.Background != "#ffffff" || got.Primary != "#0969da" {
		t.Fatalf("light palette = %+v", got)
	}
}

func TestTerminalPrefersLight(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		value string
		light bool
	}{{"15;0", false}, {"0;15", true}, {"0;7", false}, {"", false}} {
		if got := terminalPrefersLight(test.value); got != test.light {
			t.Errorf("terminalPrefersLight(%q) = %t, want %t", test.value, got, test.light)
		}
	}
}
