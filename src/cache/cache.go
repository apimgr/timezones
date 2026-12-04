// Package cache provides the configured in-process and Valkey/Redis caches.
package cache

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const probeKey = "healthz:probe"

const rateLimitConsumeScript = `
local key = KEYS[1]
local sequence = KEYS[2]
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local limit = tonumber(ARGV[3])
local cutoff = now - window
redis.call('ZREMRANGEBYSCORE', key, '-inf', cutoff)
local count = redis.call('ZCARD', key)
if count >= limit then
  local oldest = redis.call('ZRANGE', key, 0, 0, 'WITHSCORES')
  local retry = math.max(1, math.ceil((tonumber(oldest[2]) + window - now) / 1000))
  return {0, count, retry}
end
local seq = redis.call('INCR', sequence)
redis.call('ZADD', key, now, tostring(now) .. ':' .. tostring(seq))
redis.call('PEXPIRE', key, window)
redis.call('PEXPIRE', sequence, window * 2)
local oldest = redis.call('ZRANGE', key, 0, 0, 'WITHSCORES')
local retry = math.max(1, math.ceil((tonumber(oldest[2]) + window - now) / 1000))
return {1, count + 1, retry}
`

const rateLimitCountScript = `
local key = KEYS[1]
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
redis.call('ZREMRANGEBYSCORE', key, '-inf', now - window)
local count = redis.call('ZCARD', key)
local oldest = redis.call('ZRANGE', key, 0, 0, 'WITHSCORES')
local retry = math.ceil(window / 1000)
if #oldest > 0 then
  retry = math.max(1, math.ceil((tonumber(oldest[2]) + window - now) / 1000))
end
return {count, retry}
`

const rateLimitRestoreScript = `
local key = KEYS[1]
local sequence = KEYS[2]
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local desired = tonumber(ARGV[3])
redis.call('ZREMRANGEBYSCORE', key, '-inf', now - window)
local count = redis.call('ZCARD', key)
for index = count + 1, desired do
  local seq = redis.call('INCR', sequence)
  redis.call('ZADD', key, now, tostring(now) .. ':restore:' .. tostring(seq))
end
if desired > count then
  redis.call('PEXPIRE', key, window)
  redis.call('PEXPIRE', sequence, window * 2)
end
return math.max(count, desired)
`

// Prober is the health check contract shared by supported cache providers.
type Prober interface {
	Probe(context.Context) error
	Close() error
}

// RateLimiter is implemented by shared cache providers that can atomically
// enforce rolling request windows across server instances.
type RateLimiter interface {
	ConsumeRateLimit(context.Context, string, int, time.Duration, time.Time) (bool, int, error)
	RateLimitCount(context.Context, string, time.Duration, time.Time) (float64, int, error)
}

// RateLimitRestorer restores a conservative persisted request count after cache loss.
type RateLimitRestorer interface {
	EnsureRateLimitCount(context.Context, string, int, time.Duration, time.Time) error
}

type memoryValue struct {
	value     string
	expiresAt time.Time
}

// Memory is the default process-local cache provider.
type Memory struct {
	mu     sync.Mutex
	values map[string]memoryValue
	prefix string
}

// NewMemory creates an empty process-local cache.
func NewMemory(prefix string) *Memory {
	return &Memory{values: make(map[string]memoryValue), prefix: prefix}
}

// Probe verifies SET, GET and DEL against the live in-process store.
func (m *Memory) Probe(ctx context.Context) error {
	if m == nil {
		return errors.New("cache is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	value, err := randomValue()
	if err != nil {
		return err
	}
	key := m.prefix + probeKey
	m.mu.Lock()
	m.values[key] = memoryValue{value: value, expiresAt: time.Now().Add(time.Minute)}
	stored, ok := m.values[key]
	if ok && time.Now().After(stored.expiresAt) {
		ok = false
		delete(m.values, key)
	}
	delete(m.values, key)
	m.mu.Unlock()
	if !ok || stored.value != value {
		return errors.New("cache probe value did not match")
	}
	return ctx.Err()
}

// Close releases provider resources.
func (m *Memory) Close() error { return nil }

// Redis wraps a Valkey/Redis client.
type Redis struct {
	client *redis.Client
	prefix string
}

// NewFromConfig constructs the provider selected by server.cache.type.
func NewFromConfig(values map[string]any, configDir string) (Prober, error) {
	settings := mapAt(values, "server", "cache")
	typeName := strings.ToLower(stringAt(settings, "type"))
	prefix := stringAt(settings, "prefix")
	switch typeName {
	case "", "memory":
		return NewMemory(prefix), nil
	case "none":
		return disabled{}, nil
	case "redis", "valkey":
		options, err := redisOptions(settings, configDir)
		if err != nil {
			return nil, err
		}
		return &Redis{client: redis.NewClient(options), prefix: prefix}, nil
	default:
		return nil, errors.New("unsupported cache provider")
	}
}

type disabled struct{}

func (disabled) Probe(ctx context.Context) error { return ctx.Err() }
func (disabled) Close() error                    { return nil }

// Probe verifies SET, GET and DEL on the configured Valkey/Redis provider.
func (r *Redis) Probe(ctx context.Context) error {
	if r == nil || r.client == nil {
		return errors.New("cache is unavailable")
	}
	value, err := randomValue()
	if err != nil {
		return err
	}
	key := r.prefix + probeKey
	if err := r.client.Set(ctx, key, value, time.Minute).Err(); err != nil {
		return err
	}
	read, readErr := r.client.Get(ctx, key).Result()
	delErr := r.client.Del(ctx, key).Err()
	if readErr != nil {
		return readErr
	}
	if read != value {
		return errors.New("cache probe value did not match")
	}
	return delErr
}

// ConsumeRateLimit atomically applies a rolling window using a Redis sorted set.
func (r *Redis) ConsumeRateLimit(ctx context.Context, key string, limit int, window time.Duration, now time.Time) (bool, int, error) {
	if r == nil || r.client == nil || key == "" || limit < 1 || window <= 0 {
		return false, 0, errors.New("rate-limit key, positive limit, and window are required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	windowMillis := window.Milliseconds()
	if windowMillis < 1 {
		windowMillis = 1
	}
	result, err := r.client.Eval(ctx, rateLimitConsumeScript, []string{r.rateLimitKey(key), r.rateLimitKey(key) + ":sequence"}, now.UnixMilli(), windowMillis, limit).Slice()
	if err != nil {
		return false, 0, err
	}
	if len(result) != 3 {
		return false, 0, errors.New("invalid rate-limit cache response")
	}
	allowed, err := redisInt(result[0])
	if err != nil {
		return false, 0, err
	}
	retry, err := redisInt(result[2])
	if err != nil {
		return false, 0, err
	}
	return allowed == 1, int(retry), nil
}

// RateLimitCount returns the current rolling-window request count.
func (r *Redis) RateLimitCount(ctx context.Context, key string, window time.Duration, now time.Time) (float64, int, error) {
	if r == nil || r.client == nil || key == "" || window <= 0 {
		return 0, 0, errors.New("rate-limit key and window are required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	windowMillis := window.Milliseconds()
	if windowMillis < 1 {
		windowMillis = 1
	}
	result, err := r.client.Eval(ctx, rateLimitCountScript, []string{r.rateLimitKey(key)}, now.UnixMilli(), windowMillis).Slice()
	if err != nil {
		return 0, 0, err
	}
	if len(result) != 2 {
		return 0, 0, errors.New("invalid rate-limit cache response")
	}
	count, err := redisInt(result[0])
	if err != nil {
		return 0, 0, err
	}
	retry, err := redisInt(result[1])
	if err != nil {
		return 0, 0, err
	}
	return float64(count), int(retry), nil
}

// EnsureRateLimitCount raises a rolling window to at least the persisted count.
func (r *Redis) EnsureRateLimitCount(ctx context.Context, key string, count int, window time.Duration, now time.Time) error {
	if r == nil || r.client == nil || key == "" || count < 0 || window <= 0 {
		return errors.New("rate-limit key, nonnegative count, and window are required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	windowMillis := window.Milliseconds()
	if windowMillis < 1 {
		windowMillis = 1
	}
	return r.client.Eval(ctx, rateLimitRestoreScript, []string{r.rateLimitKey(key), r.rateLimitKey(key) + ":sequence"}, now.UnixMilli(), windowMillis, count).Err()
}

func (r *Redis) rateLimitKey(key string) string {
	digest := sha256.Sum256([]byte(key))
	return r.prefix + "rate-limit:{" + hex.EncodeToString(digest[:]) + "}"
}

func redisInt(value any) (int64, error) {
	switch number := value.(type) {
	case int64:
		return number, nil
	case int:
		return int64(number), nil
	case string:
		return strconv.ParseInt(number, 10, 64)
	case []byte:
		return strconv.ParseInt(string(number), 10, 64)
	default:
		return 0, fmt.Errorf("invalid Redis integer response %T", value)
	}
}

// Close closes the Valkey/Redis client.
func (r *Redis) Close() error {
	if r == nil || r.client == nil {
		return nil
	}
	return r.client.Close()
}

func redisOptions(settings map[string]any, configDir string) (*redis.Options, error) {
	connection := strings.TrimSpace(stringAt(settings, "url"))
	var options *redis.Options
	if connection != "" {
		parsed, err := url.Parse(connection)
		if err != nil {
			return nil, errors.New("invalid cache connection URL")
		}
		if strings.EqualFold(parsed.Scheme, "unix") {
			if !filepath.IsAbs(parsed.Path) || parsed.RawQuery != "" || parsed.Fragment != "" {
				return nil, errors.New("invalid cache connection URL")
			}
			options = &redis.Options{
				Network:      "unix",
				Addr:         parsed.Path,
				Username:     stringAt(settings, "username"),
				Password:     stringAt(settings, "password"),
				DB:           intAt(settings, "db"),
				PoolSize:     intAt(settings, "pool_size"),
				MinIdleConns: intAt(settings, "min_idle"),
			}
		} else {
			if parsed.Host == "" {
				return nil, errors.New("invalid cache connection URL")
			}
			switch strings.ToLower(parsed.Scheme) {
			case "valkey":
				parsed.Scheme = "redis"
			case "valkeys":
				parsed.Scheme = "rediss"
			}
			options, err = redis.ParseURL(parsed.String())
			if err != nil {
				return nil, errors.New("invalid cache connection URL")
			}
		}
	} else {
		host := stringAt(settings, "host")
		port := intAt(settings, "port")
		if host == "" {
			host = "localhost"
		}
		if port < 1 || port > 65535 {
			return nil, errors.New("invalid cache port")
		}
		options = &redis.Options{
			Addr:         net.JoinHostPort(host, strconv.Itoa(port)),
			Username:     stringAt(settings, "username"),
			Password:     stringAt(settings, "password"),
			DB:           intAt(settings, "db"),
			PoolSize:     intAt(settings, "pool_size"),
			MinIdleConns: intAt(settings, "min_idle"),
		}
	}
	if poolSize := intAt(settings, "pool_size"); poolSize > 0 {
		options.PoolSize = poolSize
	}
	if minIdle := intAt(settings, "min_idle"); minIdle >= 0 {
		options.MinIdleConns = minIdle
	}
	if timeout := durationAt(settings, "timeout"); timeout > 0 {
		options.DialTimeout, options.ReadTimeout, options.WriteTimeout = timeout, timeout, timeout
	}
	if boolAt(settings, "tls") {
		config, err := cacheTLSConfig(settings, configDir)
		if err != nil {
			return nil, err
		}
		options.TLSConfig = config
	}
	return options, nil
}

func cacheTLSConfig(settings map[string]any, configDir string) (*tls.Config, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: boolAt(settings, "tls_skip_verify")}
	caFile := stringAt(settings, "tls_ca")
	if caFile != "" {
		contents, err := os.ReadFile(filepath.Join(configDir, "ssl", filepath.Base(caFile)))
		if err != nil {
			return nil, errors.New("cache CA certificate is unavailable")
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(contents) {
			return nil, errors.New("cache CA certificate is invalid")
		}
		config.RootCAs = pool
	}
	certFile, keyFile := stringAt(settings, "tls_cert"), stringAt(settings, "tls_key")
	if certFile != "" || keyFile != "" {
		cert, err := tls.LoadX509KeyPair(filepath.Join(configDir, "ssl", filepath.Base(certFile)), filepath.Join(configDir, "ssl", filepath.Base(keyFile)))
		if err != nil {
			return nil, errors.New("cache client certificate is invalid")
		}
		config.Certificates = []tls.Certificate{cert}
	}
	return config, nil
}

func randomValue() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate cache health probe: %w", err)
	}
	return hex.EncodeToString(value[:]), nil
}

func mapAt(values map[string]any, path ...string) map[string]any {
	current := values
	for _, key := range path {
		next, ok := current[key].(map[string]any)
		if !ok {
			return nil
		}
		current = next
	}
	return current
}

func stringAt(values map[string]any, key string) string {
	value, _ := values[key].(string)
	return strings.TrimSpace(value)
}

func intAt(values map[string]any, key string) int {
	switch value := values[key].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	case string:
		parsed, _ := strconv.Atoi(strings.TrimSpace(value))
		return parsed
	default:
		return 0
	}
}

func boolAt(values map[string]any, key string) bool {
	value, _ := values[key].(bool)
	return value
}

func durationAt(values map[string]any, key string) time.Duration {
	value, _ := values[key].(string)
	duration, _ := time.ParseDuration(strings.TrimSpace(value))
	return duration
}
