package app

import (
	"sync/atomic"
	"testing"

	"github.com/apimgr/timezones/src/config"
)

func TestSecurityCleanupReadsReloadedConfigSnapshot(t *testing.T) {
	var snapshot atomic.Pointer[config.Config]
	initial := config.DefaultConfig()
	reloaded := config.DefaultConfig()
	initial.Values["server"].(map[string]any)["mode"] = "initial"
	reloaded.Values["server"].(map[string]any)["mode"] = "reloaded"
	snapshot.Store(initial)
	snapshot.Store(reloaded)
	current, err := loadCurrentConfigSnapshot(&snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if got := current.Values["server"].(map[string]any)["mode"]; got != "reloaded" {
		t.Fatalf("security cleanup config snapshot = %v", got)
	}
}
