package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/timezones/src/blocklist"
	"github.com/apimgr/timezones/src/cache"
	"github.com/apimgr/timezones/src/common/logging"
	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
	"github.com/apimgr/timezones/src/geoip"
	"github.com/apimgr/timezones/src/health"
	"github.com/apimgr/timezones/src/mode"
	"github.com/apimgr/timezones/src/paths"
	"github.com/apimgr/timezones/src/timezones"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

type trustedProxyContextKey struct{}

// Server represents the HTTP server
type Server struct {
	router          *chi.Mux
	tzService       *timezones.Service
	config          *config.Config
	configSnapshot  atomic.Pointer[config.Config]
	address         string
	port            string
	version         string
	buildDate       string
	commit          string
	startedAt       time.Time
	limiters        [64]rateLimitShard
	graphqlSchemas  sync.Map
	db              *database.Store
	databaseHealthy atomic.Bool
	cacheHealthy    atomic.Bool
	cacheProbe      cache.Prober
	rateLimitCache  cache.RateLimiter
	diskHealthy     atomic.Bool
	geoIP           *geoip.Database
	blocklists      *blocklist.Manager
	healthChecks    *health.Registry
	geoIPWarnings   sync.Map
	dataDir         string
	configDir       string
	logsDir         string
	torStatus       func() any
	i2pStatus       func() any
	schedulerStatus func() bool
	routes          []Route
	accessLogger    interface{ Request(logging.Request) error }
	urlLearningMu   sync.Mutex
	urlSamples      map[string][]time.Time
	learnedOrigins  map[string]string
}

// New creates a new HTTP server
func New(tzService *timezones.Service, cfg *config.Config, address, port, version, buildDate, commit string) *Server {
	s := &Server{
		router:       chi.NewRouter(),
		tzService:    tzService,
		config:       cfg,
		address:      address,
		port:         port,
		version:      version,
		buildDate:    buildDate,
		commit:       commit,
		startedAt:    time.Now(),
		healthChecks: health.NewRegistry(),
		logsDir:      paths.GetLogsDir("timezones"),
	}
	s.configSnapshot.Store(cfg)
	s.cacheProbe = cache.NewMemory("")
	s.cacheHealthy.Store(true)
	_ = s.healthChecks.Register("data_timezones", true, func() string {
		if s.tzService == nil || s.tzService.Count() == 0 {
			return "error"
		}
		return "ok"
	})
	s.healthChecks.Refresh()

	s.setupMiddleware()
	s.setupRoutes()
	s.logOperatorFooterPreview(cfg)
	return s
}

// SetConfig atomically replaces the active immutable configuration snapshot.
func (s *Server) SetConfig(cfg *config.Config) {
	if s != nil && cfg != nil {
		s.configSnapshot.Store(cfg)
		s.logOperatorFooterPreview(cfg)
	}
}

// SetAccessLogger installs the shared request logger used for HTTP access events.
func (s *Server) SetAccessLogger(logger interface{ Request(logging.Request) error }) {
	if s != nil {
		s.accessLogger = logger
	}
}

func (s *Server) currentConfig() *config.Config {
	if s != nil {
		if cfg := s.configSnapshot.Load(); cfg != nil {
			return cfg
		}
		return s.config
	}
	return nil
}

// Router returns the chi router
func (s *Server) Router() *chi.Mux {
	return s.router
}

func (s *Server) SetDatabase(store *database.Store) {
	s.db = store
	if store == nil {
		s.databaseHealthy.Store(false)
		return
	}
	_ = s.RefreshDatabaseHealth(context.Background())
}

// RefreshDatabaseHealth runs the bounded scheduler probe and caches its result for health requests.
func (s *Server) RefreshDatabaseHealth(ctx context.Context) error {
	if s == nil || s.db == nil {
		if s != nil {
			s.databaseHealthy.Store(false)
		}
		return errors.New("database is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	err := s.db.Ping(ctx)
	if err != nil {
		if mirror := s.db.MirrorEngine(); mirror != nil {
			mirror.MarkRemoteFailure(err)
			if mirror.Ready(ctx) {
				err = nil
			}
		}
	}
	s.databaseHealthy.Store(err == nil)
	return err
}

func (s *Server) databaseStatus() string {
	if s == nil || !s.databaseHealthy.Load() {
		return "error"
	}
	if s.db != nil {
		switch s.db.MirrorStatus() {
		case database.MirrorDegraded, database.MirrorReconnecting, database.MirrorSyncing:
			return "degraded"
		case database.MirrorMaintenance:
			return "error"
		}
	}
	return "ok"
}

// SetCacheProbe installs the configured cache provider and refreshes its cached health state.
func (s *Server) SetCacheProbe(probe cache.Prober) {
	if s == nil {
		return
	}
	s.cacheProbe = probe
	s.rateLimitCache, _ = probe.(cache.RateLimiter)
	_ = s.RefreshCacheHealth(context.Background())
}

// RefreshCacheHealth runs the configured SET/GET/DEL probe with a one-second deadline.
func (s *Server) RefreshCacheHealth(ctx context.Context) error {
	if s == nil {
		return errors.New("cache is unavailable")
	}
	if s.cacheProbe == nil {
		s.cacheHealthy.Store(true)
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	err := s.cacheProbe.Probe(probeCtx)
	s.cacheHealthy.Store(err == nil)
	return err
}

func (s *Server) cacheStatus() string {
	if s == nil || !s.cacheHealthy.Load() {
		if s != nil && s.rateLimitCache != nil {
			return "degraded"
		}
		return "error"
	}
	return "ok"
}

// SetDataDir sets the already-resolved application data directory.
func (s *Server) SetDataDir(path string) {
	s.dataDir = path
	s.RefreshDiskHealth()
}

// RefreshDiskHealth checks writable data storage and its available space.
func (s *Server) RefreshDiskHealth() error {
	if s == nil || strings.TrimSpace(s.dataDir) == "" {
		if s != nil {
			s.diskHealthy.Store(false)
		}
		return errors.New("data directory is unavailable")
	}
	err := probeDisk(s.dataDir)
	s.diskHealthy.Store(err == nil)
	return err
}

func (s *Server) diskStatus() string {
	if s == nil || !s.diskHealthy.Load() {
		return "error"
	}
	return "ok"
}

// SetSchedulerStatus supplies the scheduler lifecycle state used by health output.
func (s *Server) SetSchedulerStatus(status func() bool) {
	if s != nil {
		s.schedulerStatus = status
	}
}

// SetGeoIP installs the optional GeoIP lookup used by the country risk policy.
func (s *Server) SetGeoIP(database *geoip.Database) {
	s.geoIP = database
	if database != nil && geoIPEnabled(s.currentConfig().Values) {
		_ = database.RegisterHealthChecks(s.healthChecks)
		s.healthChecks.Refresh()
	}
}

// SetBlocklists installs the current IP and domain blocklist manager.
func (s *Server) SetBlocklists(manager *blocklist.Manager) {
	s.blocklists = manager
	if manager != nil {
		_ = manager.RegisterHealthChecks(s.healthChecks)
		s.healthChecks.Refresh()
	}
}

// RefreshHealthChecks refreshes registered dataset checks outside the request path.
func (s *Server) RefreshHealthChecks() {
	if s != nil && s.healthChecks != nil {
		s.healthChecks.Refresh()
	}
}

// SetConfigDir sets the already-resolved application configuration directory.
func (s *Server) SetConfigDir(path string) {
	s.configDir = path
}

// SetLogsDir sets the already-resolved application audit-log directory.
func (s *Server) SetLogsDir(path string) {
	if s != nil && strings.TrimSpace(path) != "" {
		s.logsDir = path
	}
}

// SetOverlayStatus supplies live status snapshots for the managed overlay services.
func (s *Server) SetOverlayStatus(torStatus, i2pStatus func() any) {
	s.torStatus, s.i2pStatus = torStatus, i2pStatus
}

func (s *Server) apiPrefix() string {
	version := s.config.Server.APIVersion
	if version == "" {
		version = "v1"
	}
	return "/api/" + version
}

// setupMiddleware configures global middleware
func (s *Server) setupMiddleware() {
	s.router.Use(RequestIDMiddleware)
	s.router.Use(s.realIPMiddleware)
	s.router.Use(s.requestLoggingMiddleware)
	s.router.Use(URLNormalizeMiddleware)
	s.router.Use(PathSecurityMiddleware)
	s.router.Use(s.apiRootSlashRedirect)
	s.router.Use(s.metricsMiddleware)
	s.router.Use(s.buildHeaderMiddleware)
	s.router.Use(s.responseCacheMiddleware)
	// Recovery from panics
	s.router.Use(middleware.Recoverer)

	s.router.Use(s.languageMiddleware)

	// Negotiate JSON, browser HTML, and non-interactive text responses.
	s.router.Use(s.contentNegotiationMiddleware)

	// Timeout
	s.router.Use(middleware.Timeout(30 * time.Second))

	// Bound request targets and bodies before handlers process untrusted input.
	s.router.Use(s.requestLimitsMiddleware)

	// Throttle concurrent requests.
	s.router.Use(middleware.Throttle(1000))

	// CORS
	s.router.Use(s.corsMiddleware)

	// Security headers
	s.router.Use(s.securityHeadersMiddleware)

	// Rate limiting runs inside response-header middleware so limited replies
	// receive the same CORS and security headers as normal responses.
	s.router.Use(s.blocklistMiddleware)
	s.router.Use(s.rateLimitMiddleware)
	s.router.Use(s.geoIPMiddleware)
	s.router.Use(s.htmlDocumentMiddleware)
}

type requestLogWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *requestLogWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *requestLogWriter) Write(payload []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(payload)
	w.bytes += n
	return n, err
}

func (w *requestLogWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *requestLogWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *requestLogWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	return hijacker.Hijack()
}

func (w *requestLogWriter) Push(target string, options *http.PushOptions) error {
	pusher, ok := w.ResponseWriter.(http.Pusher)
	if !ok {
		return http.ErrNotSupported
	}
	return pusher.Push(target, options)
}

func (s *Server) requestLoggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		tracked := &requestLogWriter{ResponseWriter: w}
		next.ServeHTTP(tracked, r)
		status := tracked.status
		if status == 0 {
			status = http.StatusOK
		}
		if s.accessLogger == nil {
			return
		}
		request := logging.Request{
			RemoteIP: logging.ClientIP(r.RemoteAddr), Method: r.Method, Path: r.URL.Path,
			Query: r.URL.RawQuery, UserAgent: r.UserAgent(), Referer: r.Referer(),
			RequestID: middleware.GetReqID(r.Context()), Host: r.Host, Protocol: r.Proto,
			Status: status, Bytes: tracked.bytes, Started: started,
		}
		if r.TLS != nil {
			request.TLSVersion = tlsVersionName(r.TLS.Version)
		}
		_ = s.accessLogger.Request(request)
	})
}

func tlsVersionName(version uint16) string {
	switch version {
	case tls.VersionTLS10:
		return "TLSv1.0"
	case tls.VersionTLS11:
		return "TLSv1.1"
	case tls.VersionTLS12:
		return "TLSv1.2"
	case tls.VersionTLS13:
		return "TLSv1.3"
	default:
		return "unknown"
	}
}

func (s *Server) apiRootSlashRedirect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.Path == s.apiPrefix()+"/" {
			http.Redirect(w, r, s.apiPrefix(), http.StatusMovedPermanently)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) buildHeaderMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Build", s.assetStamp())
		next.ServeHTTP(w, r)
	})
}

func (s *Server) responseCacheMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !strings.Contains(r.URL.Path, "/preferences/") {
				w.Header().Set("Cache-Control", "public, max-age=60")
			} else {
				w.Header().Set("Cache-Control", "private, no-store")
			}
		}
		next.ServeHTTP(w, r)
	})
}

type htmlDocumentWriter struct {
	http.ResponseWriter
	server      *Server
	request     *http.Request
	status      int
	committed   bool
	discardBody bool
}

func (w *htmlDocumentWriter) WriteHeader(status int) {
	if w.committed || w.status != 0 {
		return
	}
	w.status = status
}

func (w *htmlDocumentWriter) Write(body []byte) (int, error) {
	w.commit(body)
	if w.discardBody {
		return len(body), nil
	}
	return w.ResponseWriter.Write(body)
}

func (w *htmlDocumentWriter) commit(body []byte) {
	if w.committed {
		return
	}
	status := w.status
	if status == 0 {
		status = http.StatusOK
	}
	contentType := strings.ToLower(w.Header().Get("Content-Type"))
	if contentType == "" && len(body) > 0 {
		probe := body
		if len(probe) > 512 {
			probe = probe[:512]
		}
		contentType = http.DetectContentType(probe)
	}
	if status >= 200 && status < 300 && strings.HasPrefix(contentType, "text/html") && w.request.Method == http.MethodGet {
		stamp := w.server.assetStamp()
		etag := w.Header().Get("ETag")
		if status == http.StatusOK && etag != "" && ifNoneMatch(w.request.Header, etag) {
			status = http.StatusNotModified
			w.discardBody = true
		}
		if status == http.StatusOK || status == http.StatusNotModified {
			if topLevelNavigation(w.request) {
				if cookie, err := w.request.Cookie("timezones_build"); err == nil && cookie.Value != stamp {
					w.Header().Set("Clear-Site-Data", `"cache", "storage"`)
				}
			}
			http.SetCookie(w, &http.Cookie{
				Name: "timezones_build", Value: stamp, Path: "/", MaxAge: 31536000,
				SameSite: http.SameSiteLaxMode, Secure: strings.EqualFold(schemeForRequest(w.request), "https"),
			})
		}
	}
	w.committed = true
	w.ResponseWriter.WriteHeader(status)
}

// ifNoneMatch implements If-None-Match matching for GET requests, including
// wildcard and weak entity-tag comparisons.
func ifNoneMatch(header http.Header, etag string) bool {
	for _, line := range header.Values("If-None-Match") {
		for _, candidate := range splitEntityTags(line) {
			candidate = strings.TrimSpace(candidate)
			if candidate == "*" {
				return true
			}
			if weakEntityTag(candidate) == weakEntityTag(etag) && weakEntityTag(candidate) != "" {
				return true
			}
		}
	}
	return false
}

func splitEntityTags(value string) []string {
	var tags []string
	start := 0
	quoted := false
	for i, char := range value {
		if char == '"' {
			quoted = !quoted
		} else if char == ',' && !quoted {
			tags = append(tags, value[start:i])
			start = i + 1
		}
	}
	return append(tags, value[start:])
}

func weakEntityTag(value string) string {
	value = strings.TrimSpace(value)
	return strings.TrimSpace(strings.TrimPrefix(value, "W/"))
}

func (w *htmlDocumentWriter) Flush() {
	w.commit(nil)
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *htmlDocumentWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func topLevelNavigation(r *http.Request) bool {
	destination, hasDestination := r.Header["Sec-Fetch-Dest"]
	mode, hasMode := r.Header["Sec-Fetch-Mode"]
	if !hasDestination && !hasMode {
		return true
	}
	return strings.EqualFold(firstHeaderValue(strings.Join(destination, ",")), "document") && strings.EqualFold(firstHeaderValue(strings.Join(mode, ",")), "navigate")
}

func (s *Server) htmlDocumentMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wrapped := &htmlDocumentWriter{ResponseWriter: w, server: s, request: r}
		next.ServeHTTP(wrapped, r)
		wrapped.commit(nil)
	})
}

func (s *Server) assetStamp() string {
	stamp := strings.Trim(s.version+"-"+s.commit, "-")
	if stamp == "" {
		return "devel-unknown"
	}
	return stamp
}

func (s *Server) serveStaticAsset(w http.ResponseWriter, r *http.Request) {
	stamp := s.assetStamp()
	assetPath, err := paths.SafeResourcePath(strings.TrimPrefix(r.URL.Path, "/static/"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	asset, err := staticAssets.Open(assetPath)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	info, statErr := asset.Stat()
	_ = asset.Close()
	if statErr != nil || info.IsDir() {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	etag := `"` + stamp + "-" + strings.ReplaceAll(assetPath, `"`, "") + `"`
	w.Header().Set("ETag", etag)
	if r.URL.Query().Get("v") == stamp {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if ifNoneMatch(r.Header, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	http.StripPrefix("/static/", http.FileServer(http.FS(staticAssets))).ServeHTTP(w, r)
}

// setupRoutes configures all HTTP routes
func (s *Server) setupRoutes() {
	s.router.NotFound(s.handleNotFound)
	s.router.MethodNotAllowed(s.handleMethodNotAllowed)
	version := s.config.Server.APIVersion
	if version == "" {
		version = "v1"
	}
	registry := newRouteRegistry(s.router)
	registry.version = version
	add := func(method, path, summary, auth string, listed, sitemap bool, handler http.HandlerFunc) {
		registry.Add(Route{Method: method, Path: path, OperationID: routeOperationID(method, path), Summary: summary, Auth: auth, Listed: listed, Page: !strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, "/cli/"), Sitemap: sitemap, Handler: handler})
	}

	add("GET", "/static/css/runtime.css", "Serve generated runtime CSS", "none", false, false, s.handleRuntimeCSS)
	add("HEAD", "/static/css/runtime.css", "Check generated runtime CSS", "none", false, false, headOnly(s.handleRuntimeCSS))
	add("GET", "/static/css/swagger-theme.css", "Serve generated Swagger theme CSS", "none", false, false, s.handleGeneratedThemeCSS)
	add("HEAD", "/static/css/swagger-theme.css", "Check generated Swagger theme CSS", "none", false, false, headOnly(s.handleGeneratedThemeCSS))
	add("GET", "/static/css/graphql-theme.css", "Serve generated GraphQL theme CSS", "none", false, false, s.handleGeneratedThemeCSS)
	add("HEAD", "/static/css/graphql-theme.css", "Check generated GraphQL theme CSS", "none", false, false, headOnly(s.handleGeneratedThemeCSS))
	add("GET", "/static/*", "Serve static assets", "none", false, false, s.serveStaticAsset)
	add("HEAD", "/static/*", "Check static assets", "none", false, false, s.serveStaticAsset)
	add("GET", "/locales/*", "Serve locale resources", "none", false, false, s.handleLocale)
	add("GET", "/favicon.ico", "Serve the site favicon", "none", false, false, s.handleFavicon)
	add("GET", "/", "Show the home page", "none", true, true, s.handleHome)
	add("GET", "/server", "Redirect to server information", "none", false, false, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/server/about", http.StatusMovedPermanently)
	})
	add("GET", "/server/about", "Show server information", "none", true, true, s.handleAbout)
	add("GET", "/server/help", "Show help information", "none", true, true, s.handleHelp)
	add("GET", "/server/help/mcp", "Show MCP connection help", "none", true, true, s.handleMCPHelpPage)
	add("GET", "/server/privacy", "Show the privacy notice", "none", true, true, s.handlePrivacy)
	add("GET", "/server/terms", "Show the terms of use", "none", true, true, s.handleTerms)
	add("GET", "/server/dpo", "Show data protection contact information", "none", true, true, s.handleDPOPage)
	add("GET", "/server/security", "Show security reporting information", "none", true, true, s.handleSecurityOverview)
	add("GET", "/server/security/policy", "Show the security disclosure policy", "none", true, true, s.handleSecurityPolicy)
	add("GET", "/server/security/thanks", "Show security acknowledgments", "none", true, true, s.handleSecurityThanks)
	add("GET", "/server/security/report", "Show security report status", "none", false, false, s.handleSecurityReportStatus)
	add("GET", "/server/security/report/*", "Show security report status", "none", false, false, s.handleSecurityReportStatus)
	add("GET", "/server/contact", "Show the contact form", "none", false, false, s.handleContactPage)
	add("POST", "/server/security/report", "Submit a security report", "none", false, false, s.handleSecurityContactPagePost)
	add("POST", "/server/contact", "Submit the contact form", "none", false, false, s.handleSecurityContactPagePost)
	add("GET", "/server/preferences", "Show browser preferences", "none", true, false, s.handlePreferencesPage)
	add("GET", "/server/preferences/sync", "Show preference sync", "none", true, false, s.handlePreferencesSync)
	add("POST", "/server/preferences/sync", "Apply preference sync", "none", false, false, s.handlePreferencesSync)
	add("GET", "/server/preferences/sync/import", "Import preference sync", "none", false, false, s.handlePreferencesSyncImport)
	add("GET", "/server/preferences/tokens", "Manage owner tokens", "owner", true, false, s.handleOwnerTokensPage)
	add("POST", "/server/preferences/token/create", "Create the primary owner token", "owner", false, false, s.handleCreatePrimaryTokenWeb)
	add("POST", "/server/preferences/token/restore", "Restore the primary owner token", "owner", false, false, s.handleRestorePrimaryTokenWeb)
	add("POST", "/server/preferences/token/reveal", "Reveal the primary owner token", "owner", false, false, s.handleRevealPrimaryTokenWeb)
	add("POST", "/server/preferences/token/rotate", "Rotate the primary owner token", "owner", false, false, s.handleRotatePrimaryTokenWeb)
	add("POST", "/server/preferences/token/revoke", "Revoke the primary owner token", "owner", false, false, s.handleRevokePrimaryTokenWeb)
	add("POST", "/server/preferences/token/forget", "Forget the owner token", "owner", false, false, s.handleForgetOwnerTokenWeb)
	add("POST", "/server/preferences/tokens", "Create a linked owner token", "owner", false, false, s.handleCreateLinkedTokenWeb)
	add("POST", "/server/preferences/tokens/{id}/reveal", "Reveal a linked owner token", "owner", false, false, s.handleRevealLinkedTokenWeb)
	add("POST", "/server/preferences/tokens/{id}/rotate", "Rotate a linked owner token", "owner", false, false, s.handleRotateLinkedTokenWeb)
	add("POST", "/server/preferences/tokens/{id}/update", "Update a linked owner token", "owner", false, false, s.handleUpdateLinkedTokenWeb)
	add("POST", "/server/preferences/tokens/{id}/revoke", "Revoke a linked owner token", "owner", false, false, s.handleRevokeLinkedTokenWeb)
	add("GET", "/server/docs/swagger", "Show the Swagger UI", "none", true, true, s.handleSwaggerPage)
	add("GET", "/server/docs/graphql", "Show the GraphQL explorer", "none", true, true, s.handleGraphQLPage)
	add("GET", "/timezones", "Browse timezone records", "none", true, true, s.handleTimezoneCollectionPage)
	add("GET", "/timezones/search", "Search timezone records", "none", true, true, s.handleTimezoneCollectionPage)
	add("GET", "/timezones/random", "Browse a random timezone", "none", true, true, s.handleTimezoneCollectionPage)
	add("GET", "/timezones/offset/{offset}", "Browse timezone records by UTC offset", "none", true, true, s.handleTimezoneCollectionPage)
	add("GET", "/timezones/abbr/{abbr}", "Browse timezone records by abbreviation", "none", true, true, s.handleTimezoneCollectionPage)
	add("GET", "/timezones/utc/*", "Browse timezone records by identifier", "none", true, true, s.handleTimezoneCollectionPage)
	add("GET", "/timezones/value/{value}", "Browse timezone records by display name", "none", true, true, s.handleTimezoneCollectionPage)
	add("GET", "/stats", "Show timezone statistics", "none", true, true, s.handleStatsPage)
	add("GET", "/count", "Show the timezone count", "none", true, true, s.handleStatsPage)
	add("GET", "/timezones/current/*", "Show the current time for a timezone", "none", true, true, s.handleCurrentTimePage)
	add("GET", "/server/healthz", "Show server health", "none", false, false, s.handleHealth)
	add("GET", "/server/healthz.txt", "Show server health as text", "none", false, false, s.handleHealth)
	add("GET", "/server/metrics", "Show server metrics", "service", false, false, s.handleMetrics)
	add("GET", "/server/metrics/{service}", "Show service metrics", "service", false, false, s.handleMetrics)
	add("GET", "/metrics", "Show root metrics alias", "service", false, false, s.handleMetrics)
	add("GET", "/metrics/{service}", "Show root service metrics alias", "service", false, false, s.handleMetrics)
	add("POST", "/server/preferences", "Save browser preferences", "none", false, false, s.handlePreferencesSave)
	add("POST", "/server/consent", "Save privacy consent", "none", false, false, s.handleConsent)

	add("GET", "/manifest.json", "Serve the web app manifest", "none", false, false, s.handleManifest)
	add("GET", "/sw.js", "Serve the service worker", "none", false, false, s.handleServiceWorker)
	add("GET", "/robots.txt", "Serve crawler directives", "none", false, false, s.handleRobotsTxt)
	add("HEAD", "/robots.txt", "Check crawler directives", "none", false, false, headOnly(s.handleRobotsTxt))
	add("GET", "/sitemap.xml", "Serve the sitemap", "none", false, false, s.handleSitemap)
	add("HEAD", "/sitemap.xml", "Check the sitemap", "none", false, false, headOnly(s.handleSitemap))
	add("GET", "/feed.xml", "Serve the Atom feed", "none", false, false, s.handleAtomFeed)
	add("HEAD", "/feed.xml", "Check the Atom feed", "none", false, false, headOnly(s.handleAtomFeed))
	add("GET", "/rss.xml", "Serve the RSS feed", "none", false, false, s.handleRSSFeed)
	add("HEAD", "/rss.xml", "Check the RSS feed", "none", false, false, headOnly(s.handleRSSFeed))
	add("GET", "/.well-known/llms.txt", "Serve the llms.txt route inventory", "none", false, false, s.handleLLMSTxt)
	add("HEAD", "/.well-known/llms.txt", "Check the llms.txt route inventory", "none", false, false, headOnly(s.handleLLMSTxt))
	add("GET", "/llms.txt", "Serve the llms.txt route inventory alias", "none", false, false, s.handleLLMSTxt)
	add("HEAD", "/llms.txt", "Check the llms.txt route inventory alias", "none", false, false, headOnly(s.handleLLMSTxt))
	add("GET", "/.well-known/security.txt", "Serve security contact details", "none", false, false, s.handleSecurityTxt)
	add("HEAD", "/.well-known/security.txt", "Check security contact details", "none", false, false, headOnly(s.handleSecurityTxt))
	add("GET", "/.well-known/pgp-key.asc", "Serve the public security key", "none", false, false, s.handlePGPPublicKey)
	add("HEAD", "/.well-known/pgp-key.asc", "Check the public security key", "none", false, false, headOnly(s.handlePGPPublicKey))

	s.mountAPIRoutes(registry)
	if mode.DebugEnabled() {
		s.mountDebugRoutes(registry)
	}
	s.routes = registry.Routes()
}

// corsMiddleware adds CORS headers
func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := s.currentConfig()
		cors := strings.TrimSpace(cfg.WebSecurity.CORS)
		if cors == "" {
			origins, _ := configValueAt(cfg.Values, "server", "cors", "allowed_origins").([]any)
			if len(origins) == 1 {
				if origin, ok := origins[0].(string); ok && strings.TrimSpace(origin) == "" {
					cors = ""
				} else {
					cors = "*"
				}
			} else {
				cors = "*"
			}
		}
		if cors != "" {
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Accept, X-Requested-With, Authorization, X-CSRF-Token, X-XSRF-Token, MCP-Protocol-Version, Mcp-Method, Mcp-Name")
			w.Header().Set("Access-Control-Max-Age", "86400")
		}
		if cors == "*" {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if cors != "" && cors != "*" && origin != "" {
			allowed := map[string]bool{}
			for _, value := range strings.Split(cors, ",") {
				value = strings.TrimSpace(value)
				if value == "fqdn" {
					value = s.requestURLOrigin(r)
				}
				if value != "" && value != "remote" && value != "fqdn" {
					allowed[value] = true
				}
			}
			for _, host := range configuredDomains(os.Getenv("DOMAIN")) {
				host = strings.TrimPrefix(host, "*.")
				allowed["https://"+host] = true
			}
			for _, learned := range s.learnedURLOrigins() {
				allowed[learned] = true
			}
			if allowed[origin] {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
			}
		}

		if r.Method == "OPTIONS" {
			requested := strings.TrimSpace(r.Header.Get("Access-Control-Request-Method"))
			if requested == "" {
				http.NotFound(w, r)
				return
			}
			if _, ok := s.routeFor(requested, r.URL.Path); !ok {
				for _, name := range []string{"Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Access-Control-Allow-Methods", "Access-Control-Allow-Headers", "Access-Control-Max-Age"} {
					w.Header().Del(name)
				}
				http.NotFound(w, r)
				return
			}
			methods := s.corsMethods(r.URL.Path)
			if cors != "" && methods != "" {
				w.Header().Set("Access-Control-Allow-Methods", methods)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if methods := s.corsMethods(r.URL.Path); cors != "" && methods != "" {
			w.Header().Set("Access-Control-Allow-Methods", methods)
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) corsMethods(path string) string {
	seen := map[string]bool{}
	methods := []string{}
	for _, route := range s.routes {
		if !s.routeRegistry().pathMatches(route.Path, path) {
			continue
		}
		method := strings.ToUpper(route.Method)
		if method == http.MethodGet && !seen[http.MethodHead] {
			methods = append(methods, http.MethodHead)
			seen[http.MethodHead] = true
		}
		if !seen[method] {
			methods = append(methods, method)
			seen[method] = true
		}
	}
	if len(methods) == 0 {
		return ""
	}
	if !seen[http.MethodOptions] {
		methods = append(methods, http.MethodOptions)
	}
	return strings.Join(methods, ", ")
}

// securityHeadersMiddleware adds security headers
func (s *Server) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-XSS-Protection", "1; mode=block")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		captchaSources := append([]string{"'self'"}, s.contactCaptchaCSPOrigins(r)...)
		captchaPolicy := strings.Join(captchaSources, " ")
		connectSources := []string{"'self'"}
		for _, host := range configuredDomains(os.Getenv("DOMAIN")) {
			connectSources = append(connectSources, "https://"+strings.TrimPrefix(host, "*."))
		}
		connectSources = append(connectSources, s.learnedURLOrigins()...)
		connectPolicy := strings.Join(connectSources, " ")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src "+captchaPolicy+"; style-src 'self'; img-src 'self' data:; font-src 'self' data:; connect-src "+connectPolicy+"; frame-src "+captchaPolicy+"; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}
