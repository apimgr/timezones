//go:build windows

package app

func prepareServiceIdentity(_ []string, _, _ string) error { return nil }

func dropToServiceIdentity(_ []string, _, _, _ string) error { return nil }
