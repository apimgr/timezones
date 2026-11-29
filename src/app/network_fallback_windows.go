//go:build windows

package app

func ipv6Unavailable(error) bool { return false }
