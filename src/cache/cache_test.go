package cache

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestNewFromConfigSelectsMemoryAndDisabledProviders(t *testing.T) {
	for name, config := range map[string]map[string]any{
		"memory": {"type": "memory", "prefix": "timezones:"},
		"none":   {"type": "none"},
	} {
		provider, err := NewFromConfig(map[string]any{"server": map[string]any{"cache": config}}, t.TempDir())
		if err != nil {
			t.Fatalf("NewFromConfig(%s): %v", name, err)
		}
		if err := provider.Probe(context.Background()); err != nil {
			t.Errorf("%s cache probe: %v", name, err)
		}
		if err := provider.Close(); err != nil {
			t.Errorf("%s cache close: %v", name, err)
		}
	}
}

func TestMemoryProbeUsesAndDeletesTheHealthKey(t *testing.T) {
	provider := NewMemory("app:")
	if err := provider.Probe(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, exists := provider.values["app:"+probeKey]; exists {
		t.Fatal("probe value was not deleted")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := provider.Probe(canceled); err == nil {
		t.Fatal("Probe() succeeded with a canceled context")
	}
}

func TestRedisOptionsNormalizeValkeyAndHonorConnectionSettings(t *testing.T) {
	options, err := redisOptions(map[string]any{
		"url":     "valkey://cache-user:secret@cache.example:6380/2",
		"timeout": "3s", "pool_size": 12, "min_idle": 3,
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if options.Addr != "cache.example:6380" || options.Username != "cache-user" || options.Password != "secret" || options.DB != 2 || options.PoolSize != 12 || options.MinIdleConns != 3 || options.DialTimeout != 3*time.Second {
		t.Fatalf("parsed cache options = %#v", options)
	}
	secure, err := redisOptions(map[string]any{"url": "valkeys://cache.example:6380/0"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if secure.TLSConfig == nil {
		t.Fatal("valkeys URL did not enable TLS")
	}
}

func TestRedisOptionsSupportsUnixSocketURL(t *testing.T) {
	options, err := redisOptions(map[string]any{
		"url": "unix:///run/valkey/valkey.sock", "username": "cache-user",
		"password": "cache-password", "db": 2,
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if options.Network != "unix" || options.Addr != "/run/valkey/valkey.sock" || options.Username != "cache-user" || options.Password != "cache-password" || options.DB != 2 {
		t.Fatalf("unix socket options = %#v", options)
	}
}

func TestRateLimitKeysHideClientIdentityAndKeepClusterHashTag(t *testing.T) {
	provider := &Redis{prefix: "timezones:"}
	key := provider.rateLimitKey("ip:192.0.2.42:read")
	if strings.Contains(key, "192.0.2.42") || !strings.Contains(key, "{") || !strings.HasSuffix(key, "}") {
		t.Fatalf("rate-limit cache key = %q", key)
	}
	if provider.rateLimitKey("ip:192.0.2.42:read") != key {
		t.Fatal("rate-limit cache key is not stable")
	}
}

func TestRedisIntDecodesScriptResults(t *testing.T) {
	for _, test := range []struct {
		value any
		want  int64
	}{
		{int64(4), 4},
		{int(5), 5},
		{"6", 6},
		{[]byte("7"), 7},
	} {
		got, err := redisInt(test.value)
		if err != nil || got != test.want {
			t.Errorf("redisInt(%#v) = %d, %v; want %d", test.value, got, err, test.want)
		}
	}
	if _, err := redisInt(true); err == nil {
		t.Fatal("redisInt accepted a non-integer result")
	}
}

func TestNewFromConfigRejectsUnknownProviderAndMalformedURL(t *testing.T) {
	for _, settings := range []map[string]any{
		{"type": "unknown"},
		{"type": "redis", "url": "://bad"},
	} {
		if _, err := NewFromConfig(map[string]any{"server": map[string]any{"cache": settings}}, t.TempDir()); err == nil {
			t.Errorf("NewFromConfig(%#v) succeeded", settings)
		}
	}
}
