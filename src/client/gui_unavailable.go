//go:build !gui || (!linux && !darwin && !windows)

package main

import (
	"fmt"

	"github.com/spf13/viper"
)

func guiSupported() bool { return false }

func launchGUI(_ *apiClient, _ *viper.Viper, lang string) error {
	return fmt.Errorf("%s", cliText(lang, "gui_unavailable"))
}
