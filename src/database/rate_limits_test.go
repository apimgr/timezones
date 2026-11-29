package database

import (
	"context"
	"testing"
	"time"
)

func TestConsumeRateLimitAppliesSlidingWindows(t *testing.T) {
	store := openOperatorTestStore(t)
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for index := 0; index < 2; index++ {
		allowed, _, err := store.ConsumeRateLimit(context.Background(), "ip:192.0.2.1:read", 2, time.Minute, start)
		if err != nil || !allowed {
			t.Fatalf("request %d allowed=%t err=%v", index+1, allowed, err)
		}
	}
	allowed, retry, err := store.ConsumeRateLimit(context.Background(), "ip:192.0.2.1:read", 2, time.Minute, start)
	if err != nil || allowed || retry != 60 {
		t.Fatalf("over-limit request allowed=%t retry=%d err=%v", allowed, retry, err)
	}
	allowed, _, err = store.ConsumeRateLimit(context.Background(), "ip:192.0.2.1:read", 2, time.Minute, start.Add(time.Minute))
	if err != nil || allowed {
		t.Fatalf("boundary request allowed=%t err=%v; want prior-window weight to remain", allowed, err)
	}
	allowed, _, err = store.ConsumeRateLimit(context.Background(), "ip:192.0.2.1:read", 2, time.Minute, start.Add(2*time.Minute))
	if err != nil || !allowed {
		t.Fatalf("next window request allowed=%t err=%v", allowed, err)
	}
}
