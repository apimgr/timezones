package server

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const contactDuplicateCapacity = 10000

type contactAntispamState struct {
	sync.Mutex
	rates      map[string]contactRateEntry
	strikes    map[string][]int64
	bans       map[string]int64
	duplicates map[string]*list.Element
	order      *list.List
	blocked    map[string]uint64
}

type contactRateEntry struct {
	start int64
	count int
}

type contactDuplicateEntry struct {
	digest  string
	expires int64
}

var contactAntispam = contactAntispamState{}

var contactCaptchaWarning sync.Map

func (s *Server) contactAntispamInt(name string, fallback int) int {
	value := configValueAt(s.config.Values, "server", "pages", "contact", "antispam", name)
	switch typed := value.(type) {
	case int:
		if typed >= 0 {
			return typed
		}
	case int64:
		if typed >= 0 {
			return int(typed)
		}
	case float64:
		if typed >= 0 && typed == float64(int(typed)) {
			return int(typed)
		}
	}
	return fallback
}

func (s *Server) contactAntispamDuration(name string, fallback time.Duration) time.Duration {
	value := configValueAt(s.config.Values, "server", "pages", "contact", "antispam", name)
	switch typed := value.(type) {
	case string:
		parsed, err := time.ParseDuration(strings.TrimSpace(typed))
		if err == nil && parsed >= 0 {
			return parsed
		}
	case int:
		if typed >= 0 {
			return time.Duration(typed) * time.Second
		}
	case int64:
		if typed >= 0 {
			return time.Duration(typed) * time.Second
		}
	case float64:
		if typed >= 0 && typed == float64(int(typed)) {
			return time.Duration(int(typed)) * time.Second
		}
	}
	return fallback
}

func (s *Server) contactAntispamBool(name string, fallback bool) bool {
	value := configValueAt(s.config.Values, "server", "pages", "contact", "antispam", name)
	if typed, ok := value.(bool); ok {
		return typed
	}
	if typed, ok := value.(int); ok {
		return typed != 0
	}
	return fallback
}

func (s *Server) contactUsesAnonymizingNetwork(r *http.Request) bool {
	resolved, err := url.Parse(s.buildURL(r, ""))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(resolved.Hostname(), "."))
	return strings.HasSuffix(host, ".onion") || strings.HasSuffix(host, ".i2p")
}

func (s *Server) contactCaptchaProvider(r *http.Request) string {
	if s.contactUsesAnonymizingNetwork(r) {
		return "simple"
	}
	provider := strings.ToLower(strings.TrimSpace(configStringAt(s.config.Values, "server", "pages", "contact", "captcha")))
	if provider == "" {
		provider = "simple"
	}
	if provider != "simple" && provider != "recaptcha" && provider != "hcaptcha" {
		return "simple"
	}
	if provider == "simple" {
		return provider
	}
	for _, name := range []string{"captcha_site_key", "captcha_secret_key"} {
		if strings.TrimSpace(configStringAt(s.config.Values, "server", "pages", "contact", name)) == "" {
			key := provider + ":" + name
			if _, loaded := contactCaptchaWarning.LoadOrStore(key, struct{}{}); !loaded {
				log.Printf("contact.captcha_config_invalid provider=%s missing_key=%s; using simple challenge", provider, name)
			}
			return "simple"
		}
	}
	return provider
}

func (s *Server) contactCaptchaDescriptor(r *http.Request, id, question string) map[string]any {
	provider := s.contactCaptchaProvider(r)
	fallback := map[string]string{"provider": "simple", "captcha_id": id, "question": question}
	if provider == "simple" {
		return map[string]any{"provider": fallback["provider"], "captcha_id": fallback["captcha_id"], "question": fallback["question"]}
	}
	return map[string]any{
		"provider": provider,
		"site_key": strings.TrimSpace(configStringAt(s.config.Values, "server", "pages", "contact", "captcha_site_key")),
		"fallback": fallback,
	}
}

func (s *Server) contactCaptchaCSPOrigins(r *http.Request) []string {
	if r.URL.Path != "/server/contact" && r.URL.Path != "/server/security" {
		return nil
	}
	switch s.contactCaptchaProvider(r) {
	case "recaptcha":
		return []string{"https://www.google.com", "https://www.gstatic.com"}
	case "hcaptcha":
		return []string{"https://hcaptcha.com", "https://*.hcaptcha.com"}
	default:
		return nil
	}
}

func (s *Server) verifyContactCaptcha(r *http.Request, submission securitySubmission) (bool, error) {
	provider := s.contactCaptchaProvider(r)
	response := strings.TrimSpace(submission.CaptchaResponse)
	if response != "" {
		if provider == "simple" {
			return false, nil
		}
		return s.verifyContactProviderCaptcha(r, provider, response)
	}
	if submission.CaptchaID == "" || s.db == nil {
		return false, nil
	}
	answer := strings.TrimSpace(submission.CaptchaAnswer)
	answerHash := sha256.Sum256([]byte(answer))
	expected := hex.EncodeToString(answerHash[:])
	return s.db.ConsumeCaptchaChallenge(r.Context(), submission.CaptchaID, expected, time.Now().UTC().Unix()) == nil, nil
}

func (s *Server) verifyContactProviderCaptcha(r *http.Request, provider, response string) (bool, error) {
	endpoint := ""
	switch provider {
	case "recaptcha":
		endpoint = "https://www.google.com/recaptcha/api/siteverify"
	case "hcaptcha":
		endpoint = "https://api.hcaptcha.com/siteverify"
	default:
		return false, nil
	}
	secret := strings.TrimSpace(configStringAt(s.config.Values, "server", "pages", "contact", "captcha_secret_key"))
	if secret == "" || response == "" || s.contactUsesAnonymizingNetwork(r) {
		return false, nil
	}
	form := url.Values{"secret": {secret}, "response": {response}}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		if net.ParseIP(host) != nil {
			form.Set("remoteip", host)
		}
	} else if net.ParseIP(r.RemoteAddr) != nil {
		form.Set("remoteip", r.RemoteAddr)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return false, errors.New("captcha request could not be created")
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	result, err := client.Do(request)
	if err != nil {
		return false, errors.New("captcha provider could not be reached")
	}
	defer result.Body.Close()
	if result.StatusCode != http.StatusOK {
		return false, errors.New("captcha provider returned an invalid response")
	}
	var payload struct {
		Success bool `json:"success"`
	}
	responseBody, err := io.ReadAll(io.LimitReader(result.Body, (16<<10)+1))
	if err != nil || len(responseBody) > 16<<10 {
		return false, errors.New("captcha provider returned an invalid response")
	}
	if err := json.Unmarshal(responseBody, &payload); err != nil {
		return false, errors.New("captcha provider returned an invalid response")
	}
	return payload.Success, nil
}

func contactClientIP(r *http.Request) string {
	address := rateLimitClientAddress(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(address); err == nil {
		address = host
	}
	if parsed := net.ParseIP(address); parsed != nil {
		return parsed.String()
	}
	return ""
}

func (s *Server) checkContactRateLimit(r *http.Request, email string, count bool) (string, time.Duration) {
	now := time.Now().UTC().Unix()
	window := int64(s.contactAntispamDuration("window", time.Hour).Seconds())
	if window <= 0 {
		window = int64(time.Hour.Seconds())
	}
	ip := contactClientIP(r)
	useIP := ip != "" && !s.contactUsesAnonymizingNetwork(r)
	perIP := s.contactAntispamInt("per_ip", 5)
	perEmail := s.contactAntispamInt("per_email", 3)
	global := s.contactAntispamInt("global", 60)
	keys := []struct {
		key    string
		limit  int
		reason string
	}{
		{key: "global", limit: global, reason: "rate_global"},
		{key: "email:" + strings.ToLower(strings.TrimSpace(email)), limit: perEmail, reason: "rate_email"},
	}
	if useIP {
		keys = append(keys, struct {
			key    string
			limit  int
			reason string
		}{key: "ip:" + ip, limit: perIP, reason: "rate_ip"})
	}
	contactAntispam.Lock()
	defer contactAntispam.Unlock()
	if contactAntispam.rates == nil {
		contactAntispam.rates = make(map[string]contactRateEntry)
	}
	for key, value := range contactAntispam.rates {
		if value.start+window < now {
			delete(contactAntispam.rates, key)
		}
	}
	for len(contactAntispam.rates) > 50000 {
		for key := range contactAntispam.rates {
			delete(contactAntispam.rates, key)
			if len(contactAntispam.rates) <= 50000 {
				break
			}
		}
	}
	for _, candidate := range keys {
		if candidate.limit == 0 {
			continue
		}
		entry := contactAntispam.rates[candidate.key]
		if entry.start == 0 || entry.start+window < now {
			entry = contactRateEntry{start: now}
		}
		if entry.count >= candidate.limit {
			remaining := time.Duration(entry.start+window-now) * time.Second
			if remaining < time.Second {
				remaining = time.Second
			}
			return candidate.reason, remaining
		}
	}
	if count {
		for _, candidate := range keys {
			if candidate.limit == 0 {
				continue
			}
			entry := contactAntispam.rates[candidate.key]
			if entry.start == 0 || entry.start+window < now {
				entry.start = now
			}
			entry.count++
			contactAntispam.rates[candidate.key] = entry
		}
	}
	return "", 0
}

func (s *Server) contactBanRemaining(r *http.Request) time.Duration {
	if s.contactUsesAnonymizingNetwork(r) {
		return 0
	}
	ip := contactClientIP(r)
	if ip == "" {
		return 0
	}
	now := time.Now().UTC().Unix()
	contactAntispam.Lock()
	defer contactAntispam.Unlock()
	if contactAntispam.bans == nil {
		contactAntispam.bans = make(map[string]int64)
	}
	expires := contactAntispam.bans[ip]
	if expires <= now {
		delete(contactAntispam.bans, ip)
		return 0
	}
	return time.Duration(expires-now) * time.Second
}

func (s *Server) recordContactStrike(r *http.Request) {
	if s.contactUsesAnonymizingNetwork(r) {
		return
	}
	ip := contactClientIP(r)
	if ip == "" {
		return
	}
	threshold := s.contactAntispamInt("strikes", 3)
	if threshold == 0 {
		return
	}
	now := time.Now().UTC().Unix()
	window := int64(s.contactAntispamDuration("window", time.Hour).Seconds())
	if window <= 0 {
		window = int64(time.Hour.Seconds())
	}
	contactAntispam.Lock()
	defer contactAntispam.Unlock()
	if contactAntispam.strikes == nil {
		contactAntispam.strikes = make(map[string][]int64)
	}
	strikes := contactAntispam.strikes[ip]
	kept := strikes[:0]
	for _, strike := range strikes {
		if strike+window >= now {
			kept = append(kept, strike)
		}
	}
	kept = append(kept, now)
	if len(contactAntispam.strikes) > 50000 {
		for address := range contactAntispam.strikes {
			if len(contactAntispam.strikes) <= 50000 {
				break
			}
			delete(contactAntispam.strikes, address)
			delete(contactAntispam.bans, address)
		}
	}
	contactAntispam.strikes[ip] = kept
	if len(kept) >= threshold {
		banHours := s.contactAntispamInt("ban_hours", 24)
		if banHours > 0 {
			if contactAntispam.bans == nil {
				contactAntispam.bans = make(map[string]int64)
			}
			contactAntispam.bans[ip] = now + int64(time.Duration(banHours)*time.Hour/time.Second)
		}
	}
}

func (s *Server) contactBlocked(r *http.Request, reason string, strike bool) {
	allowed := map[string]bool{"shape": true, "honeypot": true, "fill_time": true, "captcha": true, "rate_ip": true, "rate_email": true, "rate_global": true, "content": true, "markup": true, "duplicate": true, "banned": true, "origin": true, "replay": true, "review": true}
	if !allowed[reason] {
		reason = "shape"
	}
	if strike {
		s.recordContactStrike(r)
	}
	contactAntispam.Lock()
	if contactAntispam.blocked == nil {
		contactAntispam.blocked = make(map[string]uint64)
	}
	contactAntispam.blocked[reason]++
	contactAntispam.Unlock()
	log.Printf("contact.spam_blocked reason=%s client_ip=%q", reason, contactClientIP(r))
}

func contactFailureDetails(field, message string) (string, bool) {
	switch {
	case field == "origin":
		return "origin", true
	case field == "honeypot":
		return "honeypot", true
	case field == "captcha":
		return "captcha", true
	case field == "form_token_replay" || field == "review_token_replay":
		return "replay", true
	case field == "form_token":
		return "fill_time", false
	case field == "review_token":
		return "review", true
	case field == "message_markup" || strings.EqualFold(message, "markup"):
		return "markup", true
	case field == "message" || field == "reported_url" || field == "content":
		return "content", true
	case field == "duplicate":
		return "duplicate", true
	case field == "rate_ip", field == "rate_email", field == "rate_global", field == "banned":
		return field, false
	case field == "shape":
		return "shape", false
	default:
		return "shape", false
	}
}

func (s *Server) recordContactFailure(r *http.Request, field, message string) {
	reason, strike := contactFailureDetails(field, message)
	contactAntispam.Lock()
	if contactAntispam.blocked == nil {
		contactAntispam.blocked = make(map[string]uint64)
	}
	contactAntispam.blocked[reason]++
	contactAntispam.Unlock()
	if strike {
		s.recordContactStrike(r)
	}
	log.Printf("contact.spam_blocked reason=%s client_ip=%q", reason, contactClientIP(r))
}

func ContactBlockedMetrics() map[string]uint64 {
	contactAntispam.Lock()
	defer contactAntispam.Unlock()
	result := make(map[string]uint64, len(contactAntispam.blocked))
	for reason, count := range contactAntispam.blocked {
		result[reason] = count
	}
	return result
}

func (s *Server) contactDuplicateSeen(submission securitySubmission, now time.Time) bool {
	normalize := func(value string) string {
		return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(value))), " ")
	}
	digest := sha256.Sum256([]byte(strings.Join([]string{normalize(submission.Email), normalize(submission.Subject), normalize(submission.Message)}, "\x00")))
	key := hex.EncodeToString(digest[:])
	window := s.contactAntispamInt("duplicate_window_hours", 24)
	if window == 0 {
		return false
	}
	contactAntispam.Lock()
	defer contactAntispam.Unlock()
	if contactAntispam.duplicates == nil {
		contactAntispam.duplicates = make(map[string]*list.Element)
		contactAntispam.order = list.New()
	}
	for contactAntispam.order.Len() > 0 {
		entry := contactAntispam.order.Front()
		item := entry.Value.(contactDuplicateEntry)
		if item.expires >= now.Unix() {
			break
		}
		delete(contactAntispam.duplicates, item.digest)
		contactAntispam.order.Remove(entry)
	}
	if existing := contactAntispam.duplicates[key]; existing != nil {
		item := existing.Value.(contactDuplicateEntry)
		if item.expires >= now.Unix() {
			contactAntispam.order.MoveToBack(existing)
			return true
		}
		contactAntispam.order.Remove(existing)
		delete(contactAntispam.duplicates, key)
	}
	if contactAntispam.order.Len() >= contactDuplicateCapacity {
		oldest := contactAntispam.order.Front()
		item := oldest.Value.(contactDuplicateEntry)
		delete(contactAntispam.duplicates, item.digest)
		contactAntispam.order.Remove(oldest)
	}
	entry := contactAntispam.order.PushBack(contactDuplicateEntry{digest: key, expires: now.Add(time.Duration(window) * time.Hour).Unix()})
	contactAntispam.duplicates[key] = entry
	return false
}

func contactOriginValid(s *Server, r *http.Request) bool {
	fetchSite := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))
	if fetchSite != "" && !strings.EqualFold(fetchSite, "same-origin") {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		origin = strings.TrimSpace(r.Header.Get("Referer"))
	}
	if origin == "" {
		return strings.EqualFold(fetchSite, "same-origin")
	}
	submitted, err := url.Parse(origin)
	if err != nil || submitted.Scheme == "" || submitted.Host == "" {
		return false
	}
	requestURL, err := url.Parse(s.buildURL(r, ""))
	if err != nil {
		return false
	}
	return strings.EqualFold(submitted.Scheme, requestURL.Scheme) && strings.EqualFold(submitted.Host, requestURL.Host)
}

func contactMarkup(value string) bool {
	lower := strings.ToLower(value)
	decoded := strings.ToLower(html.UnescapeString(value))
	return strings.Contains(lower, "<") || strings.Contains(decoded, "<") || strings.Contains(decoded, ">") || strings.Contains(lower, "[url") || strings.Contains(lower, "[img") || strings.Contains(lower, "[b]") || strings.Contains(lower, "[/")
}

func contactSubmissionStrings(submission securitySubmission) []string {
	return []string{
		submission.SecurityID, submission.FormToken, submission.ReviewToken, submission.Step,
		submission.Name, submission.Email, submission.ResearcherGPG, submission.Component,
		submission.ReportedURL, submission.Severity, submission.Summary, submission.Steps,
		submission.Impact, submission.SuggestedFix, submission.CreditPreference, submission.CreditHandle,
		submission.CaptchaID, submission.CaptchaAnswer, submission.CaptchaResponse, submission.Website,
		submission.Type, submission.Subject, submission.Message, submission.Reason,
		submission.CopyrightedWork, submission.Signature, submission.RequestKind,
	}
}

func (s *Server) contactContentAllowed(submission securitySubmission, r *http.Request) (string, bool) {
	if submission.Type == "security" {
		return "", true
	}
	values := []string{submission.Name, submission.Email, submission.Subject, submission.Message, submission.ReportedURL, submission.Reason, submission.CopyrightedWork, submission.Signature, submission.RequestKind}
	if s.contactAntispamBool("reject_markup", true) {
		for _, value := range values {
			if contactMarkup(value) {
				return "markup", false
			}
		}
	}
	maximumLinks := s.contactAntispamInt("max_links", 10)
	linkCount := 0
	for _, value := range values {
		links := findContactLinks(value)
		linkCount += len(links)
		if maximumLinks > 0 && linkCount > maximumLinks {
			return "content", false
		}
		if !s.contactLinksAllowed(value, r) {
			return "content", false
		}
	}
	if len(findContactLinks(submission.Name)) != 0 || len(findContactLinks(submission.Subject)) != 0 {
		return "content", false
	}
	for _, candidate := range configuredContactValues(s.config.Values, "blocked_words") {
		candidate = strings.ToLower(strings.TrimSpace(candidate))
		if candidate == "" {
			continue
		}
		for _, value := range []string{submission.Name, submission.Subject, submission.Message} {
			if strings.Contains(strings.ToLower(value), candidate) {
				return "content", false
			}
		}
	}
	emailParts := strings.Split(strings.ToLower(strings.TrimSpace(submission.Email)), "@")
	if len(emailParts) == 2 {
		for _, domain := range configuredContactValues(s.config.Values, "blocked_email_domains") {
			if strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(domain), "@"), emailParts[1]) {
				return "content", false
			}
		}
	}
	if submission.Type == "abuse" || submission.Type == "dmca" {
		if !s.validateContactReportedURL(submission.ReportedURL, r) {
			return "content", false
		}
	}
	return "", true
}

func configuredContactValues(values map[string]any, key string) []string {
	value := configValueAt(values, "server", "pages", "contact", "antispam", key)
	switch typed := value.(type) {
	case []string:
		return append([]string(nil), typed...)
	case []any:
		result := make([]string, 0, len(typed))
		for _, item := range typed {
			if value, ok := item.(string); ok {
				result = append(result, value)
			}
		}
		return result
	case string:
		return strings.Fields(typed)
	default:
		return nil
	}
}

func findContactLinks(value string) []string {
	withoutEmails := contactEmailPattern.ReplaceAllString(value, " ")
	return contactLinkPattern.FindAllString(withoutEmails, -1)
}

var contactEmailPattern = regexp.MustCompile(`(?i)[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}`)
