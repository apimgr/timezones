package main

import (
	"context"
	"os"
	"path/filepath"

	commonbanner "github.com/apimgr/timezones/src/common/banner"
	"github.com/spf13/viper"
)

func cliStartupBanner(cfg *viper.Viper, client *apiClient) commonbanner.Banner {
	binaryName := filepath.Base(os.Args[0])
	if binaryName == "" || binaryName == "." {
		binaryName = "timezones-cli"
	}
	banner := commonbanner.Banner{
		Groups: [][]commonbanner.Line{{{
			Plain: binaryName + " · " + Version,
			Fancy: "🚀 " + binaryName + " · 📦 " + Version,
		}}},
		EmojiEnabled: cfg != nil && cfg.GetBool("output.emoji"),
	}
	serverURL := ""
	if client != nil {
		serverURL = client.baseURL
	} else if cfg != nil {
		serverURL = cfg.GetString("server.primary")
	}
	if serverURL != "" {
		banner.Groups[0] = append(banner.Groups[0], commonbanner.Line{Icon: "📡", Plain: "Server: " + serverURL})
		banner.Micro = binaryName + " " + serverURL
	} else {
		banner.Micro = binaryName
	}
	if cfg != nil {
		banner.EmojiEnabled = cfg.GetBool("output.emoji")
		banner.ColorEnabled = colorEnabled(cfg.GetString("output.color"), cliColorExplicit)
	}
	return banner
}

func startCLIWithTUI(client *apiClient, cfg *viper.Viper, lang string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	commonbanner.WatchWindowSize(ctx)
	commonbanner.Print(cliStartupBanner(cfg, client))
	return runTUI(client, cfg, lang)
}
