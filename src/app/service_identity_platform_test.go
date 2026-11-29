//go:build darwin || freebsd

package app

import (
	"reflect"
	"testing"
)

func TestPlatformServiceIdentityCommands(t *testing.T) {
	groups := platformGroupCommands("timezones", 399)
	users := platformUserCommands("timezones", 399, "/Library/Application Support/apimgr/timezones/data")
	if platformIsDarwin {
		wantGroup := [][]string{{"dscl", ".", "-create", "/Groups/timezones"}, {"dscl", ".", "-create", "/Groups/timezones", "PrimaryGroupID", "399"}, {"dscl", ".", "-create", "/Groups/timezones", "Password", "*"}}
		wantUser := [][]string{{"dscl", ".", "-create", "/Users/timezones"}, {"dscl", ".", "-create", "/Users/timezones", "UniqueID", "399"}, {"dscl", ".", "-create", "/Users/timezones", "PrimaryGroupID", "399"}, {"dscl", ".", "-create", "/Users/timezones", "UserShell", "/usr/bin/false"}, {"dscl", ".", "-create", "/Users/timezones", "RealName", "timezones service account"}, {"dscl", ".", "-create", "/Users/timezones", "NFSHomeDirectory", "/Library/Application Support/apimgr/timezones/data"}, {"dscl", ".", "-create", "/Users/timezones", "Password", "*"}, {"dscl", ".", "-create", "/Users/timezones", "IsHidden", "1"}}
		if !reflect.DeepEqual(groups, wantGroup) {
			t.Fatalf("macOS group commands = %v, want %v", groups, wantGroup)
		}
		if !reflect.DeepEqual(users, wantUser) {
			t.Fatalf("macOS user commands = %v, want %v", users, wantUser)
		}
		return
	}
	if want := [][]string{{"pw", "groupadd", "-n", "timezones", "-g", "399"}}; !reflect.DeepEqual(groups, want) {
		t.Fatalf("FreeBSD group commands = %v, want %v", groups, want)
	}
	if want := [][]string{{"pw", "useradd", "-n", "timezones", "-u", "399", "-g", "399", "-d", "/Library/Application Support/apimgr/timezones/data", "-s", "/usr/sbin/nologin", "-c", "timezones service account"}}; !reflect.DeepEqual(users, want) {
		t.Fatalf("FreeBSD user commands = %v, want %v", users, want)
	}
}
