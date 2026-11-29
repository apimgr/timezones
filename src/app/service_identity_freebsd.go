//go:build freebsd

package app

import (
	"os/user"
)

const platformIsDarwin = false

func migrateLegacyDarwinIdentity(string, int, int, []string) (bool, error) { return false, nil }

func userLookup(name string) (*user.User, error) { return user.Lookup(name) }
