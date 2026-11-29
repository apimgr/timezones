package database

import (
	"context"
	"testing"
	"time"
)

func TestTemporaryIPBlockPersistenceAndExpiry(t *testing.T) {
	store := openOperatorTestStore(t)
	ctx := context.Background()
	expires := time.Now().Add(time.Hour)
	if created, err := store.BlockIP(ctx, "::ffff:192.0.2.7", "request flood", expires, 10); err != nil || !created {
		t.Fatalf("BlockIP() created=%t err=%v", created, err)
	}
	if created, err := store.BlockIP(ctx, "192.0.2.7", "request flood", expires.Add(time.Hour), 11); err != nil || created {
		t.Fatalf("repeat BlockIP() created=%t err=%v", created, err)
	}
	if blocked, err := store.IsIPBlocked(ctx, "192.0.2.7"); err != nil || !blocked {
		t.Fatalf("IsIPBlocked() = %t, %v", blocked, err)
	}
	if blocked, err := store.IsIPBlocked(ctx, "192.0.2.8"); err != nil || blocked {
		t.Fatalf("IsIPBlocked(other IP) = %t, %v", blocked, err)
	}
	if count, err := store.CleanupExpiredIPBlocks(ctx, time.Now().Add(2*time.Hour)); err != nil || count != 1 {
		t.Fatalf("CleanupExpiredIPBlocks() = %d, %v", count, err)
	}
	if blocked, err := store.IsIPBlocked(ctx, "192.0.2.7"); err != nil || blocked {
		t.Fatalf("expired IsIPBlocked() = %t, %v", blocked, err)
	}
}
