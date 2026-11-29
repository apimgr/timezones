package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestResponseCacheRoundTripAndExpiry(t *testing.T) {
	cache := responseCache{dir: t.TempDir(), ttl: time.Minute, maxBytes: 1024, enabled: true}
	key := "https://timezones.example/api/v1/timezones/search?q=Paris"
	data := []byte(`[{"value":"Paris"}]`)
	cache.write(key, data)
	cached, ok := cache.read(key)
	if !ok || string(cached) != string(data) {
		t.Fatalf("read() = (%s, %v), want cached value", cached, ok)
	}
	path := cache.path(key)
	entry := cachedResponse{CreatedAt: time.Now().Add(-2 * time.Minute), Data: data}
	encoded, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.read(key); ok {
		t.Fatal("expired response was returned from cache")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expired cache file remains: %v", err)
	}
}

func TestParseByteSize(t *testing.T) {
	cases := map[string]int64{"1KB": 1024, "2MB": 2 << 20, "3GB": 3 << 30, "4096": 4096}
	for input, expected := range cases {
		actual, err := parseByteSize(input)
		if err != nil || actual != expected {
			t.Errorf("parseByteSize(%q) = (%d, %v), want %d", input, actual, err, expected)
		}
	}
	for _, input := range []string{"bad", "-1MB", "999999999999999999999GB"} {
		if _, err := parseByteSize(input); err == nil {
			t.Errorf("parseByteSize(%q) returned no error", input)
		}
	}
}

func TestResponseCacheWriteKeepsUserOnlyFileMode(t *testing.T) {
	cache := responseCache{dir: filepath.Join(t.TempDir(), "cache"), ttl: time.Minute, maxBytes: 1024, enabled: true}
	cache.write("cache-key", []byte(`{"value":1}`))
	info, err := os.Stat(cache.path("cache-key"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("cache file mode = %o, want 600", info.Mode().Perm())
	}
}
