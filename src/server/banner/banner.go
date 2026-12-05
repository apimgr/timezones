package banner

import (
	"strings"

	common "github.com/apimgr/timezones/src/common/banner"
	"github.com/apimgr/timezones/src/common/i18n"
)

// ServerBannerInfo contains the resolved values displayed by the server banner.
type ServerBannerInfo struct {
	AppName         string
	Version         string
	AppMode         string
	StartupDatetime string
	URLs            []string
	OnionURL        string
	I2PURL          string
	SMTPAddress     string
	AdminToken      string
	Lang            string
	EmojiEnabled    bool
	ColorEnabled    bool
}

func serverBanner(info ServerBannerInfo) common.Banner {
	translate := func(key string) string { return i18n.Translate(info.Lang, key) }
	modeIcon := "🔒"
	if strings.HasPrefix(info.AppMode, "development") {
		modeIcon = "🔧"
	}
	banner := common.Banner{
		Micro: info.AppName, EmojiEnabled: info.EmojiEnabled, ColorEnabled: info.ColorEnabled,
		Groups: [][]common.Line{
			{{Plain: info.AppName + " · " + info.Version, Fancy: "🚀 " + info.AppName + " · 📦 " + info.Version}},
			{{Icon: modeIcon, Plain: translate("cli.running_in_mode_label") + ": " + info.AppMode}},
		},
	}
	var overlays []common.Line
	for _, item := range []struct{ icon, key, value string }{
		{"🧅", "cli.banner_onion_label", info.OnionURL},
		{"🔗", "cli.banner_i2p_label", info.I2PURL},
		{"📧", "cli.banner_smtp_label", info.SMTPAddress},
	} {
		if item.value != "" {
			overlays = append(overlays, common.Line{Icon: item.icon, Plain: translate(item.key) + ": " + item.value})
		}
	}
	if len(overlays) > 0 {
		banner.Groups = append(banner.Groups, overlays)
	}
	var listeners []common.Line
	for _, address := range info.URLs {
		listeners = append(listeners, common.Line{Icon: "📡", Plain: translate("cli.banner_listening_label") + " " + address})
	}
	listeners = append(listeners, common.Line{Icon: "✅", Plain: translate("cli.banner_started_label") + " " + info.StartupDatetime})
	banner.Groups = append(banner.Groups, listeners)
	if len(info.URLs) > 0 {
		banner.Micro += " " + info.URLs[0]
	}
	if info.AdminToken != "" {
		banner.After = append(banner.After, i18n.Translate(info.Lang, "cli.banner_admin_token_label")+": "+info.AdminToken)
	}
	return banner
}

// PrintServerStartupBanner maps server values onto the shared console banner renderer.
func PrintServerStartupBanner(info ServerBannerInfo) { common.Print(serverBanner(info)) }
