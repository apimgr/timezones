package server

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"net/url"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/timezones/src/common/i18n"
	"github.com/apimgr/timezones/src/common/theme"
	"github.com/apimgr/timezones/src/database"
	"github.com/apimgr/timezones/src/mode"
	"github.com/apimgr/timezones/src/timezones"
	"github.com/go-chi/chi/v5"
)

// APIResponse represents a standardized API response
type APIResponse struct {
	OK         bool        `json:"ok"`
	Data       interface{} `json:"data,omitempty"`
	Pagination *Pagination `json:"pagination,omitempty"`
}

type Pagination struct {
	Page  int `json:"page"`
	Limit int `json:"limit"`
	Total int `json:"total"`
	Pages int `json:"pages"`
}

type APIErrorResponse struct {
	OK      bool                   `json:"ok"`
	Error   string                 `json:"error"`
	Message string                 `json:"message"`
	Details map[string]interface{} `json:"details,omitempty"`
}

// handleHome serves the homepage
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	lang := requestLanguage(r)
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	homepage := homepageContract(lang)
	data["Page"], data["Title"] = "home", homepage.Title
	data["Homepage"] = homepage

	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be displayed.")
		return
	}
}

type homepageData struct {
	Title         string            `json:"title"`
	Description   string            `json:"description"`
	Badge         *homepageBadge    `json:"badge"`
	LeadComponent *string           `json:"lead_component"`
	Actions       []homepageAction  `json:"actions"`
	Stats         []homepageStat    `json:"stats"`
	Sections      []homepageSection `json:"sections"`
}

type homepageBadge struct {
	Label  string `json:"label"`
	Status string `json:"status"`
}

type homepageAction struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	URL     string `json:"url"`
	Primary bool   `json:"primary"`
}

type homepageStat struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Value string `json:"value"`
}

type homepageSection struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Items       []homepageItem `json:"items"`
}

type homepageItem struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	URL         string `json:"url"`
	Description string `json:"description"`
}

func homepageContract(lang string) homepageData {
	leadComponent := "timezone-search"
	return homepageData{
		Title:         i18n.TranslateFormat(lang, "homepage.title", map[string]string{"project_name": "Timezones"}),
		Description:   i18n.Translate(lang, "homepage.description"),
		LeadComponent: &leadComponent,
		Actions: []homepageAction{{
			ID:      "browse-timezones",
			Label:   i18n.Translate(lang, "homepage.actions.browse-timezones.label"),
			URL:     "/timezones",
			Primary: false,
		}},
		Stats:    []homepageStat{},
		Sections: []homepageSection{},
	}
}

func (s *Server) handleHomepageAPI(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: homepageContract(requestLanguage(r))})
}

func (s *Server) handleNotFound(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		respondError(w, http.StatusNotFound, "Route not found")
		return
	}
	if strings.HasSuffix(r.URL.Path, ".txt") || strings.Contains(r.Header.Get("Accept"), "text/plain") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintln(w, "Not found")
		return
	}
	s.renderPageError(w, r, http.StatusNotFound, "Not Found", "The requested page could not be found.")
}

func (s *Server) handleMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		respondError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	w.Header().Set("Allow", "GET, HEAD, POST, OPTIONS")
	s.renderPageError(w, r, http.StatusMethodNotAllowed, "Method Not Allowed", "This method is not supported for the requested page.")
}

func nextTheme(current string) string {
	switch current {
	case "dark":
		return "light"
	case "light":
		return "auto"
	default:
		return "dark"
	}
}

// handleHealth returns server health status
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	plainPath := strings.TrimSuffix(r.URL.Path, ".txt")
	databaseStatus := s.databaseStatus()
	requestTotal, requests24h := int64(0), int64(0)
	if s.db != nil {
		requestTotal, requests24h = s.db.CachedRequestMetrics()
	}
	requestStats := map[string]int64{"requests_total": requestTotal, "requests_24h": requests24h, "active_connections": serverMetrics.inFlight.Load()}
	geoIPEnabled := geoIPEnabled(s.currentConfig().Values)
	features := map[string]any{
		"geoip": geoIPEnabled,
		"tor":   map[string]any{"enabled": false, "running": false, "state": "disabled", "status": "disabled", "hostname": ""},
		"i2p":   map[string]any{"enabled": false, "running": false, "state": "disabled", "status": "disabled", "hostname": "", "provider": "none"},
	}
	if s.db != nil && s.db.MirrorEngine() != nil {
		mirrorStatus := s.db.MirrorStatus()
		features["database"] = map[string]any{"fallback": mirrorStatus == database.MirrorDegraded || mirrorStatus == database.MirrorReconnecting || mirrorStatus == database.MirrorSyncing}
	}
	checks := map[string]string{"database": databaseStatus}
	checkOrder := []string{"database", "cache", "disk", "scheduler"}
	geoChecks := map[string]string{}
	checks["cache"] = s.cacheStatus()
	checks["disk"] = s.diskStatus()
	checks["scheduler"] = "error"
	if s.schedulerStatus != nil && s.schedulerStatus() {
		checks["scheduler"] = "ok"
	}
	criticalDatasetError := false
	registeredChecks := s.healthChecks.Snapshot()
	for _, item := range registeredChecks {
		if strings.HasPrefix(item.Key, "geoip_") && !geoIPEnabled {
			continue
		}
		checks[item.Key] = item.Result.Status
		if strings.HasPrefix(item.Key, "geoip_") && geoIPEnabled {
			geoChecks[item.Key] = item.Result.Status
		}
		if item.Result.Critical && item.Result.Status == "error" {
			criticalDatasetError = true
		}
	}
	features["blocklists"] = configBoolAt(s.currentConfig().Values, "server", "security", "blocklists", "enabled")
	if s.torStatus != nil {
		tor := normalizeHealthOverlay(s.torStatus())
		if !configBoolAt(s.currentConfig().Values, "server", "tor", "expose") {
			tor["hostname"] = ""
		}
		features["tor"] = tor
		if enabled, _, state := overlayHealthFields(tor); enabled {
			checks["tor"] = state
		}
	}
	if s.i2pStatus != nil {
		i2p := normalizeHealthOverlay(s.i2pStatus())
		if !configBoolAt(s.currentConfig().Values, "server", "i2p", "expose") {
			i2p["hostname"] = ""
		}
		features["i2p"] = i2p
		if enabled, _, state := overlayHealthFields(i2p); enabled {
			checks["i2p"] = state
		}
	}
	if _, exists := checks["tor"]; exists {
		checkOrder = append(checkOrder, "tor")
	}
	if _, exists := checks["i2p"]; exists {
		checkOrder = append(checkOrder, "i2p")
	}
	for _, item := range registeredChecks {
		checkOrder = append(checkOrder, item.Key)
	}
	status := "healthy"
	if databaseStatus == "error" || checks["disk"] == "error" || criticalDatasetError {
		status = "unhealthy"
	} else {
		for _, state := range checks {
			if state == "degraded" || state == "error" {
				status = "degraded"
				break
			}
		}
	}
	cfg := s.currentConfig()
	degradedReasons := append([]string(nil), cfg.DegradedReasons...)
	if len(degradedReasons) > 0 && status == "healthy" {
		status = "degraded"
	}
	if status != "degraded" {
		degradedReasons = nil
	}
	values := s.currentConfig().Values
	projectName := configStringAt(values, "server", "branding", "title")
	if projectName == "" || projectName == "{project_name}" {
		projectName = "Timezones API"
	}
	selectedMode := configStringAt(values, "server", "mode")
	if parsedMode, err := mode.ParseMode(selectedMode); err == nil {
		selectedMode = string(parsedMode)
	} else {
		selectedMode = string(mode.Production)
	}
	now := time.Now().UTC().Truncate(time.Second)
	response := healthResponse{
		Project: projectInfo{
			Name:        projectName,
			Tagline:     configStringAt(values, "server", "branding", "tagline"),
			Description: configStringAt(values, "server", "branding", "description"),
		},
		Status:          status,
		DegradedReasons: degradedReasons,
		Version:         s.version,
		GoVersion:       runtime.Version(),
		Build:           buildInfo{Commit: s.commit, Date: s.buildDate},
		Uptime:          formatHealthUptime(s.startedAt, now),
		Mode:            selectedMode,
		Timestamp:       now,
		Features:        orderedHealthFeatures(features),
		Checks:          newOrderedHealthChecks(checks, checkOrder),
		Stats: statsInfo{
			RequestsTotal:     requestTotal,
			Requests24h:       requests24h,
			ActiveConnections: serverMetrics.inFlight.Load(),
		},
	}
	healthHTTPStatus := http.StatusOK
	if status == "unhealthy" || status == "maintenance" || status == "shutting_down" {
		healthHTTPStatus = http.StatusServiceUnavailable
	}
	if plainPath == "/server/healthz" && strings.Contains(r.Header.Get("Accept"), "text/html") {
		w.WriteHeader(healthHTTPStatus)
		data, err := s.pageControlsReadOnly(w, r)
		if err != nil {
			s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The health page could not be prepared.")
			return
		}
		data["Page"], data["Title"] = "health", i18n.Translate(requestLanguage(r), "health.title")
		data["HideConfirmDialog"] = true
		data["Version"], data["TimezoneCount"] = s.version, s.tzService.Count()
		data["HealthStatus"], data["DatabaseStatus"] = status, databaseStatus
		data["HealthDegradedReasons"] = degradedReasons
		data["Health"] = response
		data["HealthBuildDate"] = formatHealthTimestamp(response.Build.Date, requestLanguage(r))
		data["HealthTimestamp"] = formatHealthTimestamp(now.Format(time.RFC3339), requestLanguage(r))
		data["HealthFeatures"] = healthFeatureRows(features, requestLanguage(r))
		data["HealthChecks"] = healthCheckRows(checks, requestLanguage(r), checkOrder)
		data["HealthFrontendUptime"] = formatHealthFrontendUptime(s.startedAt, now, requestLanguage(r))
		data["HealthFormattedStats"] = map[string]string{
			"requests_total":     formatHealthCount(requestTotal),
			"requests_24h":       formatHealthCount(requests24h),
			"active_connections": formatHealthCount(serverMetrics.inFlight.Load()),
		}
		data["GeoIPChecks"] = geoChecks
		data["RequestStats"] = requestStats
		if s.torStatus != nil {
			data["TorStatus"] = s.torStatus()
		}
		if s.i2pStatus != nil {
			data["I2PStatus"] = s.i2pStatus()
		}
		if err := renderTemplate(w, "base.html", data); err != nil {
			s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The health page could not be displayed.")
		}
		return
	}
	if strings.HasSuffix(r.URL.Path, ".txt") || strings.Contains(r.Header.Get("Accept"), "text/plain") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(healthHTTPStatus)
		if !strings.HasPrefix(plainPath, "/api/") {
			_, _ = fmt.Fprint(w, formatHealthFrontendText(response, requestLanguage(r)))
			return
		}
		body, err := json.Marshal(response)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintln(w, apiJSONToTextWithMetadata(body, http.MethodGet, r.URL.Path, "", ""))
		return
	}
	respondJSON(w, healthHTTPStatus, response)
}

func formatHealthFrontendText(response healthResponse, language string) string {
	var output strings.Builder
	name := response.Project.Name
	if response.Project.Tagline != "" {
		name += " - " + response.Project.Tagline
	}
	fmt.Fprintln(&output, name)
	if response.Project.Description != "" {
		fmt.Fprintln(&output, response.Project.Description)
	}
	fmt.Fprintln(&output)
	fmt.Fprintf(&output, "%s: %s\n", i18n.Translate(language, "health.status"), healthFrontendStatus(response.Status, language))
	if len(response.DegradedReasons) > 0 {
		fmt.Fprintf(&output, "degraded_reasons: %s\n", strings.Join(response.DegradedReasons, ", "))
	}
	fmt.Fprintf(&output, "%s: %s\n", i18n.Translate(language, "health.version"), response.Version)
	build := response.Build.Commit
	if response.Build.Date != "" {
		build += " (" + formatHealthTimestamp(response.Build.Date, language) + ")"
	}
	fmt.Fprintf(&output, "%s: %s\n", i18n.Translate(language, "health.build"), strings.TrimSpace(build))
	fmt.Fprintf(&output, "%s: %s\n", i18n.Translate(language, "health.go_version"), response.GoVersion)
	fmt.Fprintf(&output, "%s: %s\n", i18n.Translate(language, "health.uptime"), formatHealthCompactUptime(response.Uptime, language))
	fmt.Fprintf(&output, "%s: %s\n", i18n.Translate(language, "health.mode"), response.Mode)
	fmt.Fprintf(&output, "%s: %s\n\n", i18n.Translate(language, "health.last_checked"), formatHealthTimestamp(response.Timestamp.Format(time.RFC3339), language))

	fmt.Fprintln(&output, i18n.Translate(language, "health.section.features"))
	for _, key := range []string{"tor", "i2p", "geoip", "blocklists"} {
		value, exists := response.Features[key]
		if !exists {
			continue
		}
		label := i18n.Translate(language, "health.feature."+key)
		if label == "health.feature."+key {
			legacyKey := "health.feature_" + key
			label = i18n.Translate(language, legacyKey)
			if label == legacyKey {
				label = i18n.TranslateFormat(language, "health.feature_unknown", map[string]string{"key": key})
			}
		}
		state, address := healthFrontendFeatureState(value, language)
		if address != "" {
			fmt.Fprintf(&output, "  %s: %s - %s\n", label, state, address)
		} else {
			fmt.Fprintf(&output, "  %s: %s\n", label, state)
		}
	}
	fmt.Fprintf(&output, "\n%s\n", i18n.Translate(language, "health.section.checks"))
	for _, row := range healthCheckRows(response.Checks.values, language, response.Checks.order) {
		fmt.Fprintf(&output, "  %s: %s\n", row.Label, row.State)
	}
	fmt.Fprintf(&output, "\n%s\n", i18n.Translate(language, "health.section.stats"))
	for _, item := range []struct {
		key   string
		value int64
	}{{"requests_total", response.Stats.RequestsTotal}, {"requests_24h", response.Stats.Requests24h}, {"active_connections", response.Stats.ActiveConnections}} {
		labelKey := "health.stat." + item.key
		label := i18n.Translate(language, labelKey)
		if label == labelKey {
			label = i18n.TranslateFormat(language, "health.stat.unknown", map[string]string{"key": item.key})
		}
		fmt.Fprintf(&output, "  %s: %s\n", label, formatHealthCount(item.value))
	}
	return output.String()
}

func healthFrontendStatus(status, language string) string {
	key := "health.state_" + status
	value := i18n.Translate(language, key)
	if value == key {
		value = status
	}
	if status == "unhealthy" {
		value = strings.SplitN(value, ";", 2)[0]
	}
	if value == "" {
		return status
	}
	return strings.ToUpper(value[:1]) + value[1:]
}

func healthFrontendFeatureState(value any, language string) (string, string) {
	if enabled, ok := value.(bool); ok {
		key := "health.state_disabled"
		if enabled {
			key = "health.state_enabled"
		}
		return i18n.Translate(language, key), ""
	}
	fields, ok := value.(map[string]any)
	if !ok {
		return i18n.Translate(language, "health.state_enabled"), ""
	}
	state, _ := fields["status"].(string)
	address, _ := fields["hostname"].(string)
	if state == "" {
		state = "unavailable"
	}
	return strings.ToLower(healthFrontendStatus(state, language)), address
}

func formatHealthCompactUptime(value, language string) string {
	parts := strings.Fields(value)
	units := map[string]string{"d": "health.duration_days", "h": "health.duration_hours", "m": "health.duration_minutes", "s": "health.duration_seconds"}
	if len(parts) == 0 {
		return formatHealthFrontendUptime(time.Time{}, time.Time{}, language)
	}
	formatted := make([]string, 0, len(parts))
	for _, part := range parts {
		unit := part[len(part)-1:]
		key, exists := units[unit]
		if !exists {
			return value
		}
		formatted = append(formatted, i18n.TranslateFormat(language, key, map[string]string{"count": strings.TrimSuffix(part, unit)}))
	}
	return strings.Join(formatted, " ")
}

func formatHealthTimestamp(value, language string) string {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return value
	}
	months := map[string][]string{
		"en": {"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
		"es": {"enero", "febrero", "marzo", "abril", "mayo", "junio", "julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre"},
		"fr": {"janvier", "février", "mars", "avril", "mai", "juin", "juillet", "août", "septembre", "octobre", "novembre", "décembre"},
		"de": {"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"},
		"it": {"gennaio", "febbraio", "marzo", "aprile", "maggio", "giugno", "luglio", "agosto", "settembre", "ottobre", "novembre", "dicembre"},
		"ar": {"يناير", "فبراير", "مارس", "أبريل", "مايو", "يونيو", "يوليو", "أغسطس", "سبتمبر", "أكتوبر", "نوفمبر", "ديسمبر"},
	}
	monthNames := months[language]
	if len(monthNames) == 0 {
		monthNames = months["en"]
	}
	parsed = parsed.UTC()
	return fmt.Sprintf("%s %02d, %04d at %02d:%02d:%02d UTC", monthNames[int(parsed.Month())-1], parsed.Day(), parsed.Year(), parsed.Hour(), parsed.Minute(), parsed.Second())
}

type healthRow struct {
	Name  string
	Label string
	Value any
	State string
}

func healthFeatureRows(features map[string]any, language string) []healthRow {
	rows := make([]healthRow, 0, len(features))
	for name, value := range features {
		labelKey := "health.feature." + name
		label := i18n.Translate(language, labelKey)
		if label == labelKey {
			label = i18n.TranslateFormat(language, "health.feature_unknown", map[string]string{"key": name})
		}
		if name == "tor" || name == "i2p" {
			fields, _ := value.(map[string]any)
			enabled, _ := fields["enabled"].(bool)
			state := fmt.Sprint(fields["status"])
			if !enabled {
				state = "disabled"
			}
			rows = append(rows, healthRow{Name: name, Label: label, Value: value, State: state})
			continue
		}
		state := "disabled"
		if enabled, ok := value.(bool); ok && enabled {
			state = "enabled"
		}
		rows = append(rows, healthRow{Name: name, Label: label, Value: value, State: state})
	}
	featureOrder := map[string]int{"tor": 0, "i2p": 1, "geoip": 2, "blocklists": 3}
	sort.Slice(rows, func(i, j int) bool {
		left, leftKnown := featureOrder[rows[i].Name]
		right, rightKnown := featureOrder[rows[j].Name]
		if leftKnown && rightKnown {
			return left < right
		}
		if leftKnown != rightKnown {
			return leftKnown
		}
		return rows[i].Name < rows[j].Name
	})
	return rows
}

func formatHealthFrontendUptime(startedAt, now time.Time, language string) string {
	if startedAt.IsZero() || now.Before(startedAt) {
		return i18n.TranslateFormat(language, "health.duration_seconds", map[string]string{"count": "0"})
	}
	remaining := now.Sub(startedAt)
	units := []struct {
		duration time.Duration
		key      string
	}{
		{24 * time.Hour, "health.duration_days"},
		{time.Hour, "health.duration_hours"},
		{time.Minute, "health.duration_minutes"},
		{time.Second, "health.duration_seconds"},
	}
	parts := make([]string, 0, len(units))
	for _, unit := range units {
		count := int(remaining / unit.duration)
		if count == 0 || len(parts) == 2 {
			continue
		}
		remaining %= unit.duration
		parts = append(parts, i18n.TranslateFormat(language, unit.key, map[string]string{"count": strconv.Itoa(count)}))
	}
	if len(parts) == 0 {
		return i18n.TranslateFormat(language, "health.duration_seconds", map[string]string{"count": "0"})
	}
	return strings.Join(parts, " ")
}

func formatHealthCount(value int64) string {
	formatted := strconv.FormatInt(value, 10)
	for index := len(formatted) - 3; index > 0; index -= 3 {
		formatted = formatted[:index] + "," + formatted[index:]
	}
	return formatted
}

func healthCheckRows(checks map[string]string, language string, order ...[]string) []healthRow {
	rows := make([]healthRow, 0, len(checks))
	for name, state := range checks {
		labelKey := "health.check." + name
		label := i18n.Translate(language, labelKey)
		if label == labelKey {
			legacyKey := "health." + name
			label = i18n.Translate(language, legacyKey)
			if label == legacyKey {
				label = i18n.TranslateFormat(language, "health.check.unknown", map[string]string{"key": name})
			}
		}
		rows = append(rows, healthRow{Name: name, Label: label, Value: state, State: state})
	}
	positions := make(map[string]int)
	if len(order) > 0 {
		for index, key := range order[0] {
			positions[key] = index
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		left, leftFound := positions[rows[i].Name]
		right, rightFound := positions[rows[j].Name]
		if leftFound && rightFound {
			return left < right
		}
		if leftFound != rightFound {
			return leftFound
		}
		coreOrder := map[string]int{"database": 0, "cache": 1, "disk": 2, "scheduler": 3}
		left, leftCore := coreOrder[rows[i].Name]
		right, rightCore := coreOrder[rows[j].Name]
		if leftCore && rightCore {
			return left < right
		}
		if leftCore != rightCore {
			return leftCore
		}
		return rows[i].Name < rows[j].Name
	})
	return rows
}

func overlayHealthFields(value any) (bool, string, string) {
	fields, ok := value.(map[string]any)
	if !ok {
		return false, "disabled", "degraded"
	}
	enabled, _ := fields["enabled"].(bool)
	lifecycle, _ := fields["state"].(string)
	status, _ := fields["status"].(string)
	if status == "healthy" || status == "starting" {
		return enabled, lifecycle, "ok"
	}
	return enabled, lifecycle, "degraded"
}

func normalizeHealthOverlay(value any) map[string]any {
	fields, ok := value.(map[string]any)
	if !ok {
		return map[string]any{"enabled": false, "running": false, "state": "disabled", "status": "disabled", "hostname": "", "provider": "none"}
	}
	result := make(map[string]any, len(fields))
	for key, field := range fields {
		result[key] = field
	}
	enabled, _ := result["enabled"].(bool)
	if !enabled {
		result["running"] = false
		result["status"] = "disabled"
		result["hostname"] = ""
		if _, hasProvider := result["provider"]; hasProvider {
			result["provider"] = "none"
		}
	}
	if state, _ := result["state"].(string); state == "" {
		result["state"] = "disabled"
	}
	return result
}

func (s *Server) handleAPIRoot(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]interface{}{
		"name": "Timezones API", "version": s.version,
		"endpoints": []string{s.apiPrefix() + "/timezones", s.apiPrefix() + "/timezones/search", s.apiPrefix() + "/stats", s.apiPrefix() + "/server/healthz", s.apiPrefix() + "/server/graphql"},
	}})
}

// handleTimezonesJSON returns the raw JSON file
func (s *Server) handleTimezonesJSON(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: json.RawMessage(s.tzService.GetRawJSON())})
}

// handleTimezonesAll returns all timezones, with optional offset and DST filters.
func (s *Server) handleTimezonesAll(w http.ResponseWriter, r *http.Request) {
	records := s.tzService.GetAll()
	if rawOffset := r.URL.Query().Get("offset"); rawOffset != "" {
		offset, err := strconv.ParseFloat(rawOffset, 64)
		if err != nil || math.IsNaN(offset) || math.IsInf(offset, 0) || offset < -14 || offset > 14 {
			respondError(w, http.StatusBadRequest, "Invalid UTC offset filter")
			return
		}
		filtered := records[:0]
		for _, timezone := range records {
			if timezone.Offset == offset {
				filtered = append(filtered, timezone)
			}
		}
		records = filtered
	}
	if rawDST := r.URL.Query().Get("isdst"); rawDST != "" {
		isDST, err := strconv.ParseBool(rawDST)
		if err != nil {
			respondError(w, http.StatusBadRequest, "Invalid daylight-saving filter")
			return
		}
		filtered := records[:0]
		for _, timezone := range records {
			if timezone.IsDST == isDST {
				filtered = append(filtered, timezone)
			}
		}
		records = filtered
	}
	paged, pagination, err := paginateTimezones(records, r)
	if err != nil {
		respondError(w, http.StatusBadRequest, "Invalid pagination parameters")
		return
	}
	respondJSON(w, http.StatusOK, APIResponse{
		OK:         true,
		Data:       paged,
		Pagination: &pagination,
	})
}

// handleTimezonesSearch searches timezones
func (s *Server) handleTimezonesSearch(w http.ResponseWriter, r *http.Request) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		respondError(w, http.StatusBadRequest, "Missing search query parameter 'q'")
		return
	}
	if len(query) > 128 {
		respondError(w, http.StatusBadRequest, "Search query must be at most 128 bytes")
		return
	}

	results := s.tzService.Search(query)
	paged, pagination, err := paginateTimezones(results, r)
	if err != nil {
		respondError(w, http.StatusBadRequest, "Invalid pagination parameters")
		return
	}
	respondJSON(w, http.StatusOK, APIResponse{
		OK:         true,
		Data:       paged,
		Pagination: &pagination,
	})
}

// handleTimezonesByOffset returns timezones by UTC offset
func (s *Server) handleTimezonesByOffset(w http.ResponseWriter, r *http.Request) {
	offsetStr := chi.URLParam(r, "offset")

	offset, err := strconv.ParseFloat(offsetStr, 64)
	if err != nil || math.IsNaN(offset) || math.IsInf(offset, 0) || offset < -14 || offset > 14 {
		respondError(w, http.StatusBadRequest, "Invalid offset value")
		return
	}

	results := s.tzService.GetByOffset(offset)
	respondTimezones(w, r, results)
}

// handleTimezonesByAbbr returns timezones by abbreviation
func (s *Server) handleTimezonesByAbbr(w http.ResponseWriter, r *http.Request) {
	abbr := chi.URLParam(r, "abbr")

	results := s.tzService.GetByAbbr(abbr)
	respondTimezones(w, r, results)
}

// handleTimezonesByUTC returns timezone by UTC identifier
func (s *Server) handleTimezonesByUTC(w http.ResponseWriter, r *http.Request) {
	// Chi routes on r.URL.RawPath (still percent-encoded) whenever it is
	// set, so the "*" wildcard param comes back percent-encoded too (e.g.
	// "America%2FNew_York" for a request to .../utc/America%2FNew_York).
	// Decode it before lookup so slash-containing IANA identifiers match.
	utc := chi.URLParam(r, "*")
	if decoded, err := url.PathUnescape(utc); err == nil {
		utc = decoded
	}

	result := s.tzService.GetByUTC(utc)
	if result == nil {
		respondError(w, http.StatusNotFound, "Timezone not found")
		return
	}

	respondJSON(w, http.StatusOK, APIResponse{
		OK:   true,
		Data: result,
	})
}

// handleTimezoneByValue returns timezone by value
func (s *Server) handleTimezoneByValue(w http.ResponseWriter, r *http.Request) {
	value := chi.URLParam(r, "value")

	result := s.tzService.GetByValue(value)
	if result == nil {
		respondError(w, http.StatusNotFound, "Timezone not found")
		return
	}

	respondJSON(w, http.StatusOK, APIResponse{
		OK:   true,
		Data: result,
	})
}

// handleTimezonesRandom returns a random timezone
func (s *Server) handleTimezonesRandom(w http.ResponseWriter, r *http.Request) {
	timezones := s.tzService.GetAll()
	if len(timezones) == 0 {
		respondError(w, http.StatusNotFound, "No timezones available")
		return
	}

	randomTz := timezones[rand.Intn(len(timezones))]
	respondJSON(w, http.StatusOK, APIResponse{
		OK:   true,
		Data: randomTz,
	})
}

// handleStats returns statistics about timezone data
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	stats := s.tzService.GetStats()
	stats["version"] = s.version
	respondJSON(w, http.StatusOK, APIResponse{
		OK:   true,
		Data: stats,
	})
}

// handleCount returns the total count
func (s *Server) handleCount(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, APIResponse{
		OK: true,
		Data: map[string]interface{}{
			"count": s.tzService.Count(),
		},
	})
}

// handleManifest serves the PWA manifest
func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	stamp := s.assetStamp()
	baseURL := s.baseURL(r)
	etag := `"` + stamp + "-manifest-" + strings.ReplaceAll(baseURL, "/", "-") + `"`
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	if ifNoneMatch(r.Header, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	mode := configStringAt(s.config.Values, "web", "ui", "theme")
	if readConsent(r).Preferences {
		if cookie, err := r.Cookie("theme"); err == nil && (cookie.Value == "light" || cookie.Value == "dark") {
			mode = cookie.Value
		}
	}
	palette := theme.GetThemePalette(mode)
	manifest := map[string]interface{}{
		"name":             "Timezones API",
		"short_name":       "Timezones",
		"description":      "Timezone lookup API",
		"start_url":        baseURL + "/",
		"display":          "standalone",
		"background_color": palette.Background,
		"theme_color":      palette.Primary,
		"icons": []map[string]string{
			{"src": baseURL + "/static/images/icon.svg?v=" + stamp, "sizes": "any", "type": "image/svg+xml", "purpose": "any maskable"},
		},
	}
	respondJSON(w, http.StatusOK, manifest)
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	file, err := staticFS.Open("static/favicon.png")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = file.Close() }()
	w.Header().Set("Content-Type", "image/png")
	_, _ = io.Copy(w, file)
}

// handleRobotsTxt serves robots.txt
func (s *Server) handleRobotsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintln(w, "User-agent: *")
	for _, path := range s.config.WebRobots.Allow {
		_, _ = fmt.Fprintf(w, "Allow: %s\n", path)
	}
	for _, path := range s.config.WebRobots.Deny {
		_, _ = fmt.Fprintf(w, "Disallow: %s\n", path)
	}
	_, _ = fmt.Fprintf(w, "Sitemap: %s\n", s.buildURL(r, "/sitemap.xml"))
}

// respondJSON writes a JSON response
func respondJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

// respondError writes an error JSON response
func respondError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	errorCode := "SERVER_ERROR"
	messageKey := apiErrorMessageKey(status)
	switch status {
	case http.StatusBadRequest:
		errorCode = "BAD_REQUEST"
	case http.StatusRequestURITooLong:
		errorCode = "BAD_REQUEST"
	case http.StatusUnauthorized:
		errorCode = "UNAUTHORIZED"
	case http.StatusForbidden:
		errorCode = "FORBIDDEN"
	case http.StatusNotFound:
		errorCode = "NOT_FOUND"
	case http.StatusMethodNotAllowed:
		errorCode = "METHOD_NOT_ALLOWED"
	case http.StatusUnsupportedMediaType:
		errorCode = "UNSUPPORTED_MEDIA_TYPE"
	case http.StatusTooManyRequests:
		errorCode = "RATE_LIMITED"
	case http.StatusRequestEntityTooLarge:
		errorCode = "PAYLOAD_TOO_LARGE"
	case http.StatusConflict:
		errorCode = "CONFLICT"
	case http.StatusServiceUnavailable:
		errorCode = "SERVICE_UNAVAILABLE"
	}
	if message == "Invalid IANA timezone identifier" {
		messageKey = "errors.invalid_timezone"
	}
	respondJSON(w, status, APIErrorResponse{OK: false, Error: errorCode, Message: apiLocalizedMessage(w, messageKey)})
}

func apiErrorMessageKey(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusRequestURITooLong:
		return "errors.api_bad_request"
	case http.StatusUnauthorized:
		return "errors.api_unauthorized"
	case http.StatusForbidden:
		return "errors.forbidden"
	case http.StatusNotFound:
		return "errors.not_found"
	case http.StatusMethodNotAllowed:
		return "errors.api_method_not_allowed"
	case http.StatusUnsupportedMediaType:
		return "errors.api_unsupported_media_type"
	case http.StatusTooManyRequests:
		return "errors.api_rate_limited"
	case http.StatusRequestEntityTooLarge:
		return "errors.api_payload_too_large"
	case http.StatusConflict:
		return "errors.api_conflict"
	case http.StatusServiceUnavailable:
		return "errors.api_unavailable"
	default:
		return "errors.api_server_error"
	}
}

func apiLocalizedMessage(w http.ResponseWriter, key string) string {
	lang := w.Header().Get("Content-Language")
	if !i18n.IsSupported(lang) {
		lang = "en"
	}
	return i18n.Translate(lang, key)
}

func paginateTimezones(records []timezones.Timezone, r *http.Request) ([]timezones.Timezone, Pagination, error) {
	page, limit := 1, 250
	var err error
	if value := r.URL.Query().Get("page"); value != "" {
		page, err = strconv.Atoi(value)
		if err != nil || page < 1 {
			return nil, Pagination{}, fmt.Errorf("invalid page")
		}
	}
	if value := r.URL.Query().Get("limit"); value != "" {
		limit, err = strconv.Atoi(value)
		if err != nil || limit < 1 {
			return nil, Pagination{}, fmt.Errorf("invalid limit")
		}
	}
	total := len(records)
	pages := 0
	if total > 0 {
		pages = 1 + (total-1)/limit
	}
	pagination := Pagination{Page: page, Limit: limit, Total: total, Pages: pages}
	if page > pages {
		return []timezones.Timezone{}, pagination, nil
	}
	start := (page - 1) * limit
	end := total
	if limit < total-start {
		end = start + limit
	}
	return records[start:end], pagination, nil
}

func respondTimezones(w http.ResponseWriter, r *http.Request, records []timezones.Timezone) {
	paged, pagination, err := paginateTimezones(records, r)
	if err != nil {
		respondError(w, http.StatusBadRequest, "Invalid pagination parameters")
		return
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: paged, Pagination: &pagination})
}
