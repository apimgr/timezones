package banner

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

func testBanner() Banner {
	return Banner{
		Groups: [][]Line{
			{{Plain: "Timezones API · 1.2.3", Fancy: "🚀 Timezones API · 📦 1.2.3"}, {Icon: "🔒", Plain: "Running in mode: production"}},
			{{Icon: "🧅", Plain: "Tor: http://example.onion"}, {Icon: "🔗", Plain: "I2P: http://example.b32.i2p"}},
			{{Icon: "📡", Plain: "Listening on https://timezones.example.org"}, {Icon: "✅", Plain: "Server started on December 04, 2026 at 18:19:15 EST"}},
		},
		Micro: "Timezones API https://timezones.example.org", After: []string{"Admin token (shown once): adm_token-value"},
		EmojiEnabled: true,
	}
}

func TestRenderLayoutsAndLineOrder(t *testing.T) {
	tests := []struct {
		name  string
		width int
		plain bool
		box   bool
		icons bool
	}{
		{name: "plain", width: 120, plain: true},
		{name: "boxed", width: 120, box: true, icons: true},
		{name: "large", width: 70, icons: true},
		{name: "medium", width: 50},
		{name: "small", width: 30},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := renderAtWidth(testBanner(), test.width, test.plain, false)
			if strings.Contains(got, "╭") != test.box || strings.Contains(got, "🚀") != test.icons {
				t.Fatalf("layout decoration does not match %s: %q", test.name, got)
			}
			if !strings.HasSuffix(got, "Admin token (shown once): adm_token-value\n") {
				t.Fatalf("post-banner line is missing or not last: %q", got)
			}
			if test.name == "small" {
				if strings.Count(got, "\n") != 2 || !strings.HasPrefix(got, testBanner().Micro+"\n") {
					t.Fatalf("small layout should print Micro then After: %q", got)
				}
				return
			}
			header := "Timezones API · 1.2.3"
			if test.icons {
				header = "🚀 Timezones API · 📦 1.2.3"
			}
			ordered := []string{header, "Running in mode: production", "Tor:", "I2P:", "Listening on", "Server started on"}
			last := -1
			for _, line := range ordered {
				position := strings.Index(got, line)
				if position <= last {
					t.Fatalf("line %q is missing or out of order: %q", line, got)
				}
				last = position
			}
			if test.plain && strings.ContainsAny(got, "🚀🔒🧅🔗📡✅╭╮│─\x1b") {
				t.Fatalf("plain layout contains decoration: %q", got)
			}
			if test.box {
				for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
					if strings.HasPrefix(line, "╭") || strings.HasPrefix(line, "├") || strings.HasPrefix(line, "╰") {
						if lipgloss.Width(line) > test.width {
							t.Fatalf("box border width %d exceeds terminal width %d", lipgloss.Width(line), test.width)
						}
					}
				}
			}
		})
	}
}

func TestRenderFallsBackWhenBoxDoesNotFit(t *testing.T) {
	banner := testBanner()
	banner.Groups[2][0].Plain = "Listening on https://a-very-long-hostname-that-will-not-fit-in-an-eighty-column-terminal.example.org"
	got := renderAtWidth(banner, 80, false, false)
	if strings.Contains(got, "╭") || !strings.Contains(got, "📡 "+banner.Groups[2][0].Plain) {
		t.Fatalf("long URL should use the unboxed icon layout: %q", got)
	}
}

func TestColorChangesOnlyANSIIncludingPlainLayout(t *testing.T) {
	banner := testBanner()
	plain := renderAtWidth(banner, 70, false, false)
	colored := renderAtWidth(banner, 70, false, true)
	if !strings.Contains(colored, "\x1b[36m") {
		t.Fatalf("color-enabled layout has no ANSI color: %q", colored)
	}
	stripped := strings.ReplaceAll(strings.ReplaceAll(colored, "\x1b[36m", ""), "\x1b[0m", "")
	if stripped != plain {
		t.Fatalf("color changed layout or content: got %q, want %q", stripped, plain)
	}
	plainText := renderAtWidth(banner, 70, true, true)
	if !strings.Contains(plainText, "\x1b[36m") || strings.Contains(plainText, "🚀") {
		t.Fatalf("explicit color did not preserve the plain layout: %q", plainText)
	}
}

func TestEmojiDisabledUsesPlainLines(t *testing.T) {
	banner := testBanner()
	banner.EmojiEnabled = false
	got := renderAtWidth(banner, 120, true, false)
	if strings.Contains(got, "🚀") || strings.Contains(got, "╭") || !strings.Contains(got, "Timezones API · 1.2.3") {
		t.Fatalf("emoji-disabled output must be plain and keep full lines: %q", got)
	}
}
