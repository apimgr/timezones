package banner

import (
	"strings"
	"testing"
)

func TestServerBannerMapsOrderedLinesAndFirstStartToken(t *testing.T) {
	info := ServerBannerInfo{
		AppName: "Timezones API", Version: "1.2.3", AppMode: "development [debugging]",
		StartupDatetime: "December 04, 2026 at 18:19:15 EST",
		URLs:            []string{"https://timezones.example.org"},
		OnionURL:        "http://example.onion", I2PURL: "http://example.b32.i2p",
		SMTPAddress: "127.0.0.1:2525", AdminToken: "adm_token-value", Lang: "en",
	}
	banner := serverBanner(info)
	if len(banner.Groups) != 4 || len(banner.After) != 1 {
		t.Fatalf("banner grouping/post-lines = %d/%d, want 4/1", len(banner.Groups), len(banner.After))
	}
	ordered := []string{
		banner.Groups[0][0].Plain,
		banner.Groups[1][0].Plain,
		banner.Groups[2][0].Plain,
		banner.Groups[2][1].Plain,
		banner.Groups[2][2].Plain,
		banner.Groups[3][0].Plain,
		banner.Groups[3][1].Plain,
	}
	want := []string{
		"Timezones API · 1.2.3", "Running in mode: development [debugging]", "Tor: http://example.onion",
		"I2P: http://example.b32.i2p", "SMTP: 127.0.0.1:2525", "Listening on https://timezones.example.org",
		"Server started on December 04, 2026 at 18:19:15 EST",
	}
	for index := range want {
		if ordered[index] != want[index] {
			t.Fatalf("banner line %d = %q, want %q", index+1, ordered[index], want[index])
		}
	}
	if banner.Groups[1][0].Icon != "🔧" || banner.After[0] != "Admin token (shown once): adm_token-value" {
		t.Fatalf("debug icon or post-banner token line is wrong: %#v / %#v", banner.Groups[1][0], banner.After)
	}
	if !strings.Contains(banner.Micro, info.URLs[0]) {
		t.Fatalf("micro layout omits first URL: %q", banner.Micro)
	}
}
