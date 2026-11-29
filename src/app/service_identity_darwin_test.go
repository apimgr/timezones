//go:build darwin

package app

import (
	"errors"
	"os/user"
	"testing"
)

func TestLegacyIdentityMigrationIsNotRepeated(t *testing.T) {
	oldLookup := userLookup
	userLookup = func(string) (*user.User, error) { return nil, errors.New("lookup should not run") }
	t.Cleanup(func() { userLookup = oldLookup })
	ownership := serviceIdentityOwnership{LegacyMigrationCompleted: true}
	if err := migrateLegacyDarwinOnce(&ownership, "timezones", 899, 899, nil); err != nil {
		t.Fatalf("completed migration was retried: %v", err)
	}
}
