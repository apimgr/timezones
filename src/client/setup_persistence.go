package main

import (
	"path/filepath"

	"github.com/spf13/viper"
)

func persistCLISetup(profile *viper.Viper, server, token string, save, setDefault bool) error {
	defaultPath := filepath.Join(cliConfigDir(), "cli.yml")
	profilePath := profile.ConfigFileUsed()
	if profilePath == "" {
		profilePath = defaultPath
	}
	profileIsDefault := filepath.Clean(profilePath) == filepath.Clean(defaultPath)
	if save {
		setSetupValues(profile, server, token)
		if err := profile.WriteConfig(); err != nil {
			return err
		}
	}
	if !setDefault || (save && profileIsDefault) {
		return nil
	}
	defaultProfile := profile
	if !profileIsDefault {
		var err error
		defaultProfile, err = configureCLI("")
		if err != nil {
			return err
		}
	}
	setSetupValues(defaultProfile, server, token)
	return defaultProfile.WriteConfig()
}

func setSetupValues(profile *viper.Viper, server, token string) {
	profile.Set("server.primary", server)
	if token != "" {
		profile.Set("auth.token", token)
	}
}
