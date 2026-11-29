package server

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/timezones/src/cache"
)

const (
	maxClientsPerShard       = 1024
	authFailureResponseFloor = 100 * time.Millisecond
)

type rateLimitShard struct {
	mu      sync.Mutex
	clients map[string]rateLimitClient
	checks  uint16
}

type rateLimitClient struct {
	windowStart time.Time
	requests    int
}

func (s *Server) rateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestStarted := time.Now()
		response := &authStatusWriter{ResponseWriter: w}
		defer func() {
			if response.status == http.StatusUnauthorized {
				if elapsed := time.Since(requestStarted); elapsed < authFailureResponseFloor {
					time.Sleep(authFailureResponseFloor - elapsed)
				}
			}
		}()
		w = response
		if ip := requestIP(r.RemoteAddr); ip != nil && allowlistedIP(ip, s.currentConfig().Values, func(message string, args ...any) {
			s.warnGeoIP("allowlist:"+fmt.Sprintf(message, args...), message, args...)
		}) {
			next.ServeHTTP(w, r)
			return
		}
		key := rateLimitIdentity(r, s)
		ipKey := "ip:" + rateLimitClientAddress(r.RemoteAddr)
		authFailures := configIntAt(s.currentConfig().Values, "server", "rate_limit", "auth_failures", "requests")
		authWindow := time.Duration(configIntAt(s.currentConfig().Values, "server", "rate_limit", "auth_failures", "window")) * time.Second
		if authFailures < 1 {
			authFailures = 5
		}
		if authWindow <= 0 {
			authWindow = 15 * time.Minute
		}
		if count, retry := s.rateLimitCount(ipKey+":auth_failures", authWindow); count >= float64(authFailures) {
			writeRateLimitError(w, retry)
			return
		}
		class, limit, window := rateLimitClass(r, s.currentConfig().Values)
		if ok, retry := s.consumeRateLimit(key+":"+class, limit, window); !ok {
			writeRateLimitError(w, retry)
			return
		}
		globalLimit := configIntAt(s.currentConfig().Values, "server", "rate_limit", "global_burst")
		if globalLimit < 1 {
			globalLimit = 240
		}
		if ok, retry := s.consumeRateLimit(key+":global", globalLimit, time.Minute); !ok {
			writeRateLimitError(w, retry)
			return
		}
		next.ServeHTTP(response, r)
		if response.status == http.StatusUnauthorized {
			_, _ = s.consumeRateLimit(ipKey+":auth_failures", authFailures, authWindow)
		}
	})
}

type authStatusWriter struct {
	http.ResponseWriter
	status int
}

func (w *authStatusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *authStatusWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(data)
}

func (w *authStatusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *authStatusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	return hijacker.Hijack()
}

func (w *authStatusWriter) Push(target string, options *http.PushOptions) error {
	pusher, ok := w.ResponseWriter.(http.Pusher)
	if !ok {
		return http.ErrNotSupported
	}
	return pusher.Push(target, options)
}

func (w *authStatusWriter) ReadFrom(reader io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if readerFrom, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return readerFrom.ReadFrom(reader)
	}
	return io.Copy(struct{ io.Writer }{w}, reader)
}

func (w *authStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func rateLimitIdentity(r *http.Request, s *Server) string {
	address := rateLimitClientAddress(r.RemoteAddr)
	if parsed, ok := normalizeProxyAddress(address); ok {
		address = parsed.String()
	}
	key := "ip:" + address
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(header, "Bearer ") {
		return key
	}
	token := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	if token == "" {
		return key
	}
	operator := configStringAt(s.currentConfig().Values, "server", "token")
	if operator != "" {
		providedHash, operatorHash := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(operator))
		if subtle.ConstantTimeCompare(providedHash[:], operatorHash[:]) == 1 {
			return "token:operator"
		}
	}
	if s.db == nil {
		return key
	}
	hash := sha256.Sum256([]byte(token))
	if _, err := s.db.CheckToken(r.Context(), hex.EncodeToString(hash[:])); err != nil {
		return key
	}
	return "token:" + hex.EncodeToString(hash[:])
}

func rateLimitClass(r *http.Request, values map[string]any) (string, int, time.Duration) {
	class := "read"
	path := strings.TrimSuffix(r.URL.Path, ".txt")
	if path == "/server/healthz" || path == "/healthz" {
		class = "health"
	} else if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		class = "write"
	}
	limit := configIntAt(values, "server", "rate_limit", class, "requests")
	windowSeconds := configIntAt(values, "server", "rate_limit", class, "window")
	if limit < 1 {
		limit = map[string]int{"read": 120, "write": 10, "health": 120}[class]
	}
	if windowSeconds < 1 {
		if class == "strict" || class == "auth_failures" {
			windowSeconds = 900
		} else {
			windowSeconds = 60
		}
	}
	return class, limit, time.Duration(windowSeconds) * time.Second
}

func (s *Server) consumeRateLimit(key string, limit int, window time.Duration) (bool, int) {
	if s.rateLimitCache != nil {
		if err := s.restoreRateLimitMirror(key, window); err != nil {
			s.markRateLimitCacheUnavailable(err)
		} else {
			allowed, retry, err := s.rateLimitCache.ConsumeRateLimit(context.Background(), key, limit, window, time.Now())
			if err == nil {
				s.cacheHealthy.Store(true)
				if allowed {
					s.persistRateLimitMirror(key, limit, window)
				}
				return allowed, retry
			}
			s.markRateLimitCacheUnavailable(err)
		}
	}
	if s.db != nil {
		databaseKey := key
		if s.rateLimitCache != nil {
			databaseKey = rateLimitMirrorKey(key)
		}
		allowed, retry, err := s.db.ConsumeRateLimit(context.Background(), databaseKey, limit, window, time.Now())
		if err == nil {
			return allowed, retry
		}
		s.warnGeoIP("rate_limit_backend", "persistent rate-limit backend failed; using bounded in-memory counters: %v", err)
	}
	return s.consumeRateLimitMemory(key, limit, window)
}

func (s *Server) rateLimitCount(key string, window time.Duration) (float64, int) {
	if s.rateLimitCache != nil {
		if err := s.restoreRateLimitMirror(key, window); err != nil {
			s.markRateLimitCacheUnavailable(err)
		} else {
			count, retry, err := s.rateLimitCache.RateLimitCount(context.Background(), key, window, time.Now())
			if err == nil {
				s.cacheHealthy.Store(true)
				return count, retry
			}
			s.markRateLimitCacheUnavailable(err)
		}
	}
	if s.db != nil {
		databaseKey := key
		if s.rateLimitCache != nil {
			databaseKey = rateLimitMirrorKey(key)
		}
		count, retry, err := s.db.RateLimitCount(context.Background(), databaseKey, window, time.Now())
		if err == nil {
			return count, retry
		}
		s.warnGeoIP("rate_limit_backend", "persistent rate-limit backend failed; using bounded in-memory counters: %v", err)
	}
	return s.rateLimitCountMemory(key, window)
}

func (s *Server) restoreRateLimitMirror(key string, window time.Duration) error {
	if s.db == nil {
		return nil
	}
	restored, ok := s.rateLimitCache.(cache.RateLimitRestorer)
	if !ok {
		return errors.New("external rate-limit cache cannot restore persisted counters")
	}
	count, _, err := s.db.RateLimitCount(context.Background(), rateLimitMirrorKey(key), window, time.Now())
	if err != nil {
		return err
	}
	if count <= 0 {
		return nil
	}
	return restored.EnsureRateLimitCount(context.Background(), key, int(math.Ceil(count)), window, time.Now())
}

func (s *Server) persistRateLimitMirror(key string, limit int, window time.Duration) {
	if s.db == nil {
		return
	}
	if _, _, err := s.db.ConsumeRateLimit(context.Background(), rateLimitMirrorKey(key), limit, window, time.Now()); err != nil {
		s.warnGeoIP("rate_limit_mirror", "could not persist shared rate-limit counter: %v", err)
	}
}

func (s *Server) markRateLimitCacheUnavailable(err error) {
	s.cacheHealthy.Store(false)
	s.warnGeoIP("rate_limit_backend", "external rate-limit cache failed; using persistent database counters: %v", err)
}

func rateLimitMirrorKey(key string) string {
	return "cache-mirror:" + key
}

func (s *Server) rateLimitCountMemory(key string, window time.Duration) (float64, int) {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(key))
	shard := &s.limiters[hash.Sum32()%uint32(len(s.limiters))]
	shard.mu.Lock()
	defer shard.mu.Unlock()
	entry, ok := shard.clients[key]
	if !ok {
		return 0, int(window.Seconds())
	}
	elapsed := time.Since(entry.windowStart)
	if elapsed < 0 {
		elapsed = 0
	}
	if elapsed >= window {
		return 0, 1
	}
	return float64(entry.requests), int(math.Ceil((window - elapsed).Seconds()))
}

func (s *Server) consumeRateLimitMemory(key string, limit int, window time.Duration) (bool, int) {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(key))
	shard := &s.limiters[hash.Sum32()%uint32(len(s.limiters))]
	now := time.Now()
	shard.mu.Lock()
	defer shard.mu.Unlock()
	if shard.clients == nil {
		shard.clients = make(map[string]rateLimitClient)
	}
	entry, exists := shard.clients[key]
	if !exists && len(shard.clients) >= maxClientsPerShard {
		shard.checks++
		if shard.checks%128 == 0 {
			for candidate, value := range shard.clients {
				if now.Sub(value.windowStart) >= window {
					delete(shard.clients, candidate)
				}
			}
		}
		if len(shard.clients) >= maxClientsPerShard {
			return false, int(math.Ceil(window.Seconds()))
		}
	}
	if !exists || now.Sub(entry.windowStart) >= window {
		entry = rateLimitClient{windowStart: now}
	}
	entry.requests++
	shard.clients[key] = entry
	remaining := int(math.Ceil((window - now.Sub(entry.windowStart)).Seconds()))
	if remaining < 1 {
		remaining = 1
	}
	return entry.requests <= limit, remaining
}

func rateLimitClientAddress(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil && host != "" {
		return host
	}
	return remoteAddr
}

func writeRateLimitError(w http.ResponseWriter, retryAfter int) {
	w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	respondError(w, http.StatusTooManyRequests, "Too many requests")
}
