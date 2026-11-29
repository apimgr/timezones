package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
)

type cachedResponse struct {
	CreatedAt time.Time       `json:"created_at"`
	Data      json.RawMessage `json:"data"`
}

type responseCache struct {
	dir      string
	ttl      time.Duration
	maxBytes int64
	enabled  bool
}

func (c *apiClient) configureCache(cfg *viper.Viper) error {
	cache := responseCache{
		dir:      cliCacheDir(),
		enabled:  cfg.GetBool("cache.enabled"),
		maxBytes: 100 << 20,
	}
	var err error
	cache.ttl, err = time.ParseDuration(cfg.GetString("cache.ttl"))
	if err != nil || cache.ttl <= 0 {
		return errInvalidCacheConfig
	}
	if configuredSize := cfg.GetString("cache.max_size"); configuredSize != "" {
		cache.maxBytes, err = parseByteSize(configuredSize)
		if err != nil || cache.maxBytes < 1 {
			return errInvalidCacheConfig
		}
	}
	c.cache = cache
	return nil
}

var errInvalidCacheConfig = &cacheConfigError{}

type cacheConfigError struct{}

func (*cacheConfigError) Error() string {
	return "cache.ttl and cache.max_size must be positive values"
}

func (c responseCache) read(key string) (json.RawMessage, bool) {
	if !c.enabled || c.ttl <= 0 {
		return nil, false
	}
	path := c.path(key)
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var entry cachedResponse
	if err := json.Unmarshal(content, &entry); err != nil || len(entry.Data) == 0 || time.Since(entry.CreatedAt) > c.ttl || entry.CreatedAt.After(time.Now().Add(time.Minute)) {
		_ = os.Remove(path)
		return nil, false
	}
	return entry.Data, true
}

func (c responseCache) write(key string, data json.RawMessage) {
	if !c.enabled || c.ttl <= 0 || c.maxBytes <= 0 || len(data) == 0 || int64(len(data)) > c.maxBytes {
		return
	}
	if err := os.MkdirAll(c.dir, 0700); err != nil {
		return
	}
	if err := os.Chmod(c.dir, 0700); err != nil {
		return
	}
	content, err := json.Marshal(cachedResponse{CreatedAt: time.Now().UTC(), Data: data})
	if err != nil || int64(len(content)) > c.maxBytes {
		return
	}
	temporary, err := os.CreateTemp(c.dir, ".response-cache-")
	if err != nil {
		return
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0600); err != nil {
		_ = temporary.Close()
		return
	}
	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()
		return
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return
	}
	if err := temporary.Close(); err != nil {
		return
	}
	if err := os.Rename(temporaryPath, c.path(key)); err != nil {
		return
	}
	c.prune()
}

func (c responseCache) path(key string) string {
	digest := sha256.Sum256([]byte(key))
	return filepath.Join(c.dir, hex.EncodeToString(digest[:])+".json")
}

func (c responseCache) prune() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	type fileInfo struct {
		path string
		size int64
		mod  time.Time
	}
	files := make([]fileInfo, 0, len(entries))
	var total int64
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		files = append(files, fileInfo{filepath.Join(c.dir, entry.Name()), info.Size(), info.ModTime()})
		total += info.Size()
	}
	if total <= c.maxBytes {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for _, file := range files {
		if total <= c.maxBytes {
			break
		}
		if os.Remove(file.path) == nil {
			total -= file.size
		}
	}
}

func parseByteSize(value string) (int64, error) {
	text := strings.TrimSpace(strings.ToUpper(value))
	units := []struct {
		suffix string
		factor int64
	}{{"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10}, {"B", 1}}
	for _, unit := range units {
		if strings.HasSuffix(text, unit.suffix) {
			number := strings.TrimSpace(strings.TrimSuffix(text, unit.suffix))
			parsed, err := strconv.ParseInt(number, 10, 64)
			if err != nil || parsed < 0 || parsed > (1<<63-1)/unit.factor {
				return 0, errInvalidCacheConfig
			}
			return parsed * unit.factor, nil
		}
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	if err != nil || parsed < 0 {
		return 0, errInvalidCacheConfig
	}
	return parsed, nil
}
