package server

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/apimgr/timezones/src/common/i18n"
)

const securityIDWindowSeconds int64 = 172800
const securityFormMinimumSeconds = 3
const securityFormMaximumAge = 3600
const securityReviewMaximumAge = 1800

var securitySubmissionMu sync.Mutex
var securitySubmissionNonces = make(map[string]int64)

type securitySubmission struct {
	SecurityID            string `json:"security_id"`
	FormToken             string `json:"form_token"`
	ReviewToken           string `json:"review_token"`
	Step                  string `json:"step"`
	Confirmed             bool   `json:"confirmed"`
	Name                  string `json:"name"`
	Email                 string `json:"email"`
	ResearcherGPG         string `json:"researcher_gpg"`
	Component             string `json:"component"`
	ReportedURL           string `json:"reported_url"`
	Severity              string `json:"severity"`
	Summary               string `json:"summary"`
	Steps                 string `json:"steps"`
	Impact                string `json:"impact"`
	SuggestedFix          string `json:"suggested_fix"`
	CVERequested          bool   `json:"cve_requested"`
	DisclosureDays        int    `json:"disclosure_days"`
	CreditPreference      string `json:"credit_preference"`
	CreditHandle          string `json:"credit_handle"`
	CoordinatedDisclosure bool   `json:"coordinated_disclosure"`
	CaptchaID             string `json:"captcha_id"`
	CaptchaAnswer         string `json:"captcha_answer"`
	CaptchaResponse       string `json:"captcha_response"`
	Website               string `json:"website"`
	Type                  string `json:"type"`
	Subject               string `json:"subject"`
	Message               string `json:"message"`
	Reason                string `json:"reason"`
	CopyrightedWork       string `json:"copyrighted_work"`
	GoodFaith             bool   `json:"good_faith"`
	Accuracy              bool   `json:"accuracy"`
	Signature             string `json:"signature"`
	RequestKind           string `json:"request_kind"`
}

type securityIDValue struct {
	Value  string
	Window int64
}

type securityThanksView struct {
	Credit, Severity, Year string
}

func (s *Server) securityID(now time.Time) (securityIDValue, error) {
	window := now.Unix() / securityIDWindowSeconds
	value, err := s.securityIDForWindow(window)
	if err != nil {
		return securityIDValue{}, err
	}
	return securityIDValue{Value: value, Window: window}, nil
}

func (s *Server) securityIDForWindow(window int64) (string, error) {
	if s.db == nil {
		return "", fmt.Errorf("security report storage is unavailable")
	}
	secret, err := s.installationSecret()
	if err != nil {
		return "", fmt.Errorf("load installation secret: %w", err)
	}
	defer clear(secret)
	mac := hmac.New(sha256.New, secret)
	_, _ = fmt.Fprint(mac, window)
	return hex.EncodeToString(mac.Sum(nil))[:16], nil
}

func (s *Server) validSecurityIDForWindow(value string, window int64, now time.Time) bool {
	keys, err := s.installationSecretCandidates(now)
	if err != nil {
		return false
	}
	defer func() {
		for _, key := range keys {
			clear(key)
		}
	}()
	for _, key := range keys {
		mac := hmac.New(sha256.New, key)
		_, _ = fmt.Fprint(mac, window)
		candidate := hex.EncodeToString(mac.Sum(nil))[:16]
		if subtle.ConstantTimeCompare([]byte(value), []byte(candidate)) == 1 {
			return true
		}
	}
	return false
}

func (s *Server) validSecurityID(value string, now time.Time) (int64, bool) {
	if len(value) != 16 {
		return 0, false
	}
	if _, err := hex.DecodeString(value); err != nil {
		return 0, false
	}
	current := now.Unix() / securityIDWindowSeconds
	for _, window := range []int64{current, current - 1} {
		if s.validSecurityIDForWindow(value, window, now) {
			return window, true
		}
	}
	return 0, false
}

func (s *Server) securityContactEmail(r *http.Request) string {
	email := strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "security", "email"))
	if strings.Contains(email, "{fqdn}") {
		resolved, _ := url.Parse(s.buildURL(r, ""))
		if resolved != nil {
			email = strings.ReplaceAll(email, "{fqdn}", resolved.Hostname())
		}
	}
	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Address != email {
		return ""
	}
	return email
}

func (s *Server) securityReportURL() string {
	value := strings.TrimSpace(configStringAt(s.config.Values, "web", "security", "report_url"))
	if value == "" {
		value = "https://github.com/apimgr/timezones/security/advisories/new"
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return "https://github.com/apimgr/timezones/security/advisories/new"
	}
	return parsed.String()
}

func (s *Server) securityPolicy() string {
	if policy := strings.TrimSpace(configStringAt(s.config.Values, "web", "security", "policy")); policy != "" {
		return policy
	}
	return "Scope: The application served at this address, including its API.\n\nOut of scope: Denial of service and volumetric testing, social engineering, physical attacks, findings in third-party services without an exploitable path here, scanner output without demonstrated impact, and missing best-practice headers on non-sensitive pages.\n\nCoordinated disclosure: Please report privately through this security page and allow 90 days from the report to publish. The window ends early once a fix is released and may be extended by agreement.\n\nSafe harbor: Good-faith research that follows this policy, avoids privacy violations and service disruption, accesses only what is needed to show the issue, and stops when it has done so is authorized. No legal action will be taken for such research.\n\nReporting: Use the reporting channels on this security page."
}

func (s *Server) securityPolicyForRequest(r *http.Request) string {
	policy := s.securityPolicy()
	resolved, _ := url.Parse(s.buildURL(r, ""))
	fqdn := "localhost"
	if resolved != nil && resolved.Hostname() != "" {
		fqdn = resolved.Hostname()
	}
	appName := configStringAt(s.config.Values, "server", "branding", "title")
	if appName == "" {
		appName = "Timezones API"
	}
	policy = strings.ReplaceAll(policy, "{app_name}", appName)
	return strings.ReplaceAll(policy, "{fqdn}", fqdn)
}

func (s *Server) handleSecurityTxt(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UTC()
	id, err := s.securityID(now)
	base := strings.TrimRight(s.buildURL(r, ""), "/")
	expires := now.AddDate(1, 0, 0).Format(time.RFC3339)
	if configured := strings.TrimSpace(configStringAt(s.config.Values, "web", "security", "expires")); configured != "" && configured != "{1year}" {
		if parsed, parseErr := time.Parse(time.RFC3339, configured); parseErr == nil && parsed.After(now) {
			expires = parsed.UTC().Format(time.RFC3339)
		}
	}
	var body strings.Builder
	fmt.Fprintf(&body, "Contact: %s\n", s.securityReportURL())
	enabled := configBoolAt(s.config.Values, "server", "pages", "contact", "enabled")
	if err == nil && (enabled || !configBoolPathSet(s.config.Values, "server", "pages", "contact", "enabled")) {
		fmt.Fprintf(&body, "Contact: %s/server/contact?security_id=%s\n", base, id.Value)
	}
	if email := s.securityContactEmail(r); email != "" {
		fmt.Fprintf(&body, "Contact: mailto:%s\n", email)
	}
	fmt.Fprintf(&body, "Policy: %s/server/security/policy\n", base)
	fmt.Fprintf(&body, "Expires: %s\n", expires)
	if _, _, available := s.securityPGPPublicKey(); available {
		fmt.Fprintf(&body, "Encryption: %s/.well-known/pgp-key.asc\n", base)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write([]byte(body.String()))
}

func configBoolPathSet(values map[string]any, path ...string) bool {
	var current any = values
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return false
		}
		current, ok = object[key]
		if !ok {
			return false
		}
	}
	_, ok := current.(bool)
	return ok
}

func (s *Server) handleSecurityOverview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	lang := requestLanguage(r)
	data["Page"], data["Title"] = "security", i18n.Translate(lang, "security.title")
	data["Description"] = i18n.Translate(lang, "security.description")
	data["SecurityURL"] = s.buildURL(r, "/.well-known/security.txt")
	data["PolicyURL"] = s.buildURL(r, "/server/security/policy")
	data["ReportURL"] = s.securityReportURL()
	data["SecurityEmail"] = s.securityContactEmail(r)
	data["PGPURL"] = s.buildURL(r, "/.well-known/pgp-key.asc")
	data["PGPPublished"] = s.securityPGPAvailable()
	data["ThanksURL"] = "/server/security/thanks"
	data["ContactURL"] = ""
	enabled := configBoolAt(s.config.Values, "server", "pages", "contact", "enabled")
	if enabled || !configBoolPathSet(s.config.Values, "server", "pages", "contact", "enabled") {
		id, idErr := s.securityID(time.Now().UTC())
		if idErr == nil {
			data["ContactURL"] = "/server/contact?security_id=" + url.QueryEscape(id.Value)
		}
	}
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The security page could not be displayed.")
	}
}

func (s *Server) handleContactPage(w http.ResponseWriter, r *http.Request) {
	enabled := configBoolAt(s.config.Values, "server", "pages", "contact", "enabled")
	if !enabled && configBoolPathSet(s.config.Values, "server", "pages", "contact", "enabled") {
		s.handleNotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	data["Page"], data["Title"] = "contact", i18n.Translate(requestLanguage(r), "security.contact_title")
	data["Submission"] = securitySubmission{}
	data["NoIndex"] = true
	data["APIVersion"] = s.config.Server.APIVersion
	if data["APIVersion"] == "" {
		data["APIVersion"] = "v1"
	}
	data["SecurityMode"] = false
	if requestOrigin, originErr := url.Parse(s.buildURL(r, "")); originErr == nil {
		data["RequestHost"] = requestOrigin.Hostname()
	}
	data["AbuseEmail"] = strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "abuse", "email"))
	if data["AbuseEmail"] == "" {
		data["AbuseEmail"] = strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "general", "email"))
	}
	if value, ok := data["AbuseEmail"].(string); ok {
		if parsed, parseErr := mail.ParseAddress(value); parseErr != nil || parsed.Address != value {
			data["AbuseEmail"] = ""
		}
	}
	if rawID := r.URL.Query().Get("security_id"); rawID != "" {
		window, valid := s.validSecurityID(rawID, time.Now().UTC())
		if valid {
			data["SecurityMode"], data["SecurityIDWindow"] = true, window
			data["SecurityID"] = rawID
			data["FormToken"], err = s.issueContactFormToken()
			if err != nil {
				s.renderPageError(w, r, http.StatusServiceUnavailable, "Service unavailable", "The contact form is temporarily unavailable.")
				return
			}
			data["CaptchaID"], data["CaptchaQuestion"], err = s.newContactCaptcha(r)
			if err != nil {
				s.renderPageError(w, r, http.StatusServiceUnavailable, "Service unavailable", "The contact form is temporarily unavailable.")
				return
			}
		} else {
			securityIDInvalidLog(r, rawID)
		}
	}
	if !configBoolAt(data, "SecurityMode") {
		typeName := strings.TrimSpace(r.URL.Query().Get("type"))
		if typeName == "abuse" || typeName == "dmca" || typeName == "privacy" {
			submission := securitySubmission{Type: typeName}
			formToken, tokenErr := s.issueContactFormToken()
			if tokenErr != nil {
				s.renderPageError(w, r, http.StatusServiceUnavailable, "Service unavailable", "The contact form is temporarily unavailable.")
				return
			}
			captchaID, captchaQuestion, captchaErr := s.newContactCaptcha(r)
			if captchaErr != nil {
				s.renderPageError(w, r, http.StatusServiceUnavailable, "Service unavailable", "The contact form is temporarily unavailable.")
				return
			}
			data["ContactType"], data["Submission"] = typeName, submission
			data["FormToken"], data["CaptchaID"], data["CaptchaQuestion"] = formToken, captchaID, captchaQuestion
		}
	}
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The contact page could not be displayed.")
	}
}

func (s *Server) handleSecurityAPI(w http.ResponseWriter, r *http.Request) {
	id, err := s.securityID(time.Now().UTC())
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, "Security reporting is temporarily unavailable")
		return
	}
	base := strings.TrimRight(s.buildURL(r, ""), "/")
	policy := base + "/server/security/policy"
	securityContactURL := ""
	reportContactURL := ""
	enabled := configBoolAt(s.config.Values, "server", "pages", "contact", "enabled")
	if enabled || !configBoolPathSet(s.config.Values, "server", "pages", "contact", "enabled") {
		securityContactURL = base + "/server/contact?security_id=" + url.QueryEscape(id.Value)
		reportContactURL = base + "/server/contact"
	}
	pgpURL, pgpFingerprint := any(nil), any(nil)
	pgpAvailable := false
	if _, fingerprint, available := s.securityPGPPublicKey(); available {
		pgpAvailable, pgpURL, pgpFingerprint = true, base+"/.well-known/pgp-key.asc", fingerprint
	}
	contacts := make([]map[string]string, 0, 3)
	if reportURL := s.securityReportURL(); reportURL != "" {
		contacts = append(contacts, map[string]string{"type": "github", "value": reportURL})
	}
	if securityContactURL != "" {
		contacts = append(contacts, map[string]string{"type": "contact_form", "value": securityContactURL})
	}
	if email := s.securityContactEmail(r); email != "" {
		contacts = append(contacts, map[string]string{"type": "email", "value": email})
	}
	expires := time.Now().UTC().AddDate(1, 0, 0).Format(time.RFC3339)
	if configured := strings.TrimSpace(configStringAt(s.config.Values, "web", "security", "expires")); configured != "" {
		if parsed, parseErr := time.Parse(time.RFC3339, configured); parseErr == nil {
			expires = parsed.UTC().Format(time.RFC3339)
		}
	}
	data := map[string]any{
		"contacts":   contacts,
		"policy_url": policy,
		"expires":    expires,
		"pgp":        map[string]any{"available": pgpAvailable, "url": pgpURL, "fingerprint": pgpFingerprint},
		"thanks_url": base + "/server/security/thanks",
	}
	if s.db != nil {
		if metadata, metadataErr := s.db.GetSecurityPGPMetadata(r.Context()); metadataErr == nil {
			pgp := data["pgp"].(map[string]any)
			pgp["fingerprint"] = metadata.Fingerprint
			pgp["created_at"] = metadata.CreatedAt
			pgp["expires_at"] = metadata.ExpiresAt
			pgp["last_rotated_at"] = metadata.LastRotatedAt
			var published any
			if json.Unmarshal([]byte(metadata.KeyserversPublished), &published) == nil {
				pgp["keyservers_published"] = published
			}
			pgp["revoked"] = metadata.Revoked
		}
	}
	if reportContactURL != "" {
		data["report_url"] = reportContactURL
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: data})
}

func (s *Server) handleSecurityPolicy(w http.ResponseWriter, r *http.Request) {
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	lang := requestLanguage(r)
	data["Page"], data["Title"] = "security-policy", i18n.Translate(lang, "security.policy_title")
	data["Description"], data["Policy"] = i18n.Translate(lang, "security.policy_description"), s.securityPolicyForRequest(r)
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The security policy could not be displayed.")
	}
}

func (s *Server) handleSecurityPolicyAPI(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]string{"policy": s.securityPolicyForRequest(r)}})
}

func (s *Server) handleDPOPage(w http.ResponseWriter, r *http.Request) {
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	name := strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "dpo", "name"))
	email := strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "dpo", "email"))
	if email == "" {
		email = strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "general", "email"))
	}
	if parsed, parseErr := mail.ParseAddress(email); parseErr != nil || parsed.Address != email {
		email = ""
	}
	data["Page"], data["Title"] = "dpo", i18n.Translate(requestLanguage(r), "security.dpo_title")
	data["DPOName"], data["DPOEmail"] = name, email
	data["PrivacyURL"] = s.buildURL(r, "/server/privacy")
	data["SecurityURL"] = s.buildURL(r, "/server/security")
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The data protection page could not be displayed.")
	}
}

func (s *Server) handleDPOAPI(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "dpo", "name"))
	email := strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "dpo", "email"))
	if email == "" {
		email = strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "general", "email"))
	}
	if parsed, err := mail.ParseAddress(email); err != nil || parsed.Address != email {
		email = ""
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]string{"name": name, "email": email, "privacy_url": s.buildURL(r, "/server/privacy")}})
}

func (s *Server) handleSecurityThanks(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, "Service unavailable", "Security reports are temporarily unavailable.")
		return
	}
	entries, err := s.db.ListSecurityThanks(r.Context())
	if err != nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, "Service unavailable", "Security acknowledgments are temporarily unavailable.")
		return
	}
	views := make([]securityThanksView, 0, len(entries))
	lang := requestLanguage(r)
	for _, entry := range entries {
		views = append(views, securityThanksView{Credit: entry.Credit, Severity: translatedSeverity(lang, entry.Severity), Year: strings.SplitN(entry.DisclosedOn, "-", 2)[0]})
	}
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	data["Page"], data["Title"] = "security-thanks", i18n.Translate(lang, "security.thanks_title")
	data["Description"], data["SecurityThanks"] = i18n.Translate(lang, "security.thanks_description"), views
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Security acknowledgments could not be displayed.")
	}
}

type securityThanksAPIEntry struct {
	Credit   string `json:"credit"`
	Date     string `json:"date"`
	Severity string `json:"severity"`
}

func (s *Server) handleSecurityThanksAPI(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		respondError(w, http.StatusServiceUnavailable, "Security acknowledgments are temporarily unavailable")
		return
	}
	entries, err := s.db.ListSecurityThanks(r.Context())
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, "Security acknowledgments are temporarily unavailable")
		return
	}
	result := make([]securityThanksAPIEntry, 0, len(entries))
	for _, entry := range entries {
		date := strings.TrimSpace(entry.DisclosedOn)
		if parsed, parseErr := time.Parse(time.RFC3339, date); parseErr == nil {
			date = parsed.UTC().Format("2006-01-02")
		} else if len(date) >= len("2006-01-02") {
			date = date[:len("2006-01-02")]
		}
		result = append(result, securityThanksAPIEntry{Credit: entry.Credit, Date: date, Severity: entry.Severity})
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]any{"entries": result}})
}

func (s *Server) handleSecurityReportStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	trackingID := strings.TrimPrefix(r.URL.Path, "/server/security/report/")
	token := r.URL.Query().Get("token")
	if s.db == nil || !validTrackingID(trackingID) || len(token) < 32 || len(token) > 256 {
		s.renderPageError(w, r, http.StatusNotFound, "Report status unavailable", "This status link is invalid or has expired.")
		return
	}
	hash := sha256.Sum256([]byte(token))
	status, err := s.db.GetSecurityReportStatus(r.Context(), trackingID, hex.EncodeToString(hash[:]), time.Now().UTC().Format("2006-01-02"))
	if err != nil {
		s.renderPageError(w, r, http.StatusNotFound, "Report status unavailable", "This status link is invalid or has expired.")
		return
	}
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	lang := requestLanguage(r)
	data["Page"], data["Title"] = "security-report", i18n.Translate(lang, "security.report_status_title")
	data["TrackingID"], data["ReportStatus"] = trackingID, localizedSecurityStatusLabel(status.Status, lang)
	data["ReportSeverity"], data["ResearcherComment"] = translatedSeverity(lang, status.Severity), status.ResearcherComment
	data["DisclosureDate"] = ""
	if status.DisclosureDate != nil {
		data["DisclosureDate"] = *status.DisclosureDate
	}
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Report status could not be displayed.")
	}
}

func validTrackingID(value string) bool {
	if len(value) != 20 || !strings.HasPrefix(value, "sec_") {
		return false
	}
	_, err := hex.DecodeString(value[4:])
	return err == nil
}

func securityStatusLabel(status string) string {
	return localizedSecurityStatusLabel(status, "en")
}

func localizedSecurityStatusLabel(status, lang string) string {
	key := "security.status_received"
	switch status {
	case "received":
		key = "security.status_received"
	case "triaged":
		key = "security.status_triaged"
	case "confirmed":
		key = "security.status_confirmed"
	case "patching":
		key = "security.status_patching"
	case "disclosed":
		key = "security.status_disclosed"
	case "wont_fix":
		key = "security.status_wont_fix"
	}
	return i18n.Translate(lang, key)
}

func translatedSeverity(lang, severity string) string {
	key := "security.severity_" + strings.ToLower(strings.TrimSpace(severity))
	label := i18n.Translate(lang, key)
	if label == key {
		return severity
	}
	return label
}

func securityIDInvalidLog(r *http.Request, supplied string) {
	digest := sha256.Sum256([]byte(supplied))
	remote := r.RemoteAddr
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	remote = removeLogControls(remote)
	userAgent := removeLogControls(r.UserAgent())
	log.Printf("security.security_id_invalid ip=%q user_agent=%q id_sha256_prefix=%s", remote, userAgent, hex.EncodeToString(digest[:])[:8])
}

func removeLogControls(value string) string {
	return strings.Map(func(char rune) rune {
		if char < 0x20 || char == 0x7f {
			return -1
		}
		return char
	}, value)
}

func (s *Server) newContactCaptcha(r *http.Request) (string, string, error) {
	if s.db == nil {
		return "", "", fmt.Errorf("contact storage is unavailable")
	}
	first, err := rand.Int(rand.Reader, big.NewInt(20))
	if err != nil {
		return "", "", err
	}
	second, err := rand.Int(rand.Reader, big.NewInt(20))
	if err != nil {
		return "", "", err
	}
	a, b := int(first.Int64()+1), int(second.Int64()+1)
	operator := "+"
	answer := a + b
	flip, err := rand.Int(rand.Reader, big.NewInt(2))
	if err != nil {
		return "", "", err
	}
	if flip.Int64() == 1 {
		if a < b {
			a, b = b, a
		}
		operator, answer = "-", a-b
	}
	challenge := make([]byte, 16)
	if _, err := rand.Read(challenge); err != nil {
		return "", "", err
	}
	id := hex.EncodeToString(challenge)
	answerHash := sha256.Sum256([]byte(strconv.Itoa(answer)))
	if err := s.db.CreateCaptchaChallenge(r.Context(), id, hex.EncodeToString(answerHash[:]), time.Now().UTC().Add(10*time.Minute).Unix()); err != nil {
		return "", "", err
	}
	return id, fmt.Sprintf("%d %s %d", a, operator, b), nil
}

func (s *Server) issueContactFormToken() (string, error) {
	key, err := s.installationSecret()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	issued := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	nonceValue := hex.EncodeToString(nonce)
	message := "contact-form|" + issued + "|" + nonceValue
	return issued + "." + nonceValue + "." + signSecurityToken(key, message), nil
}

func (s *Server) installationSecret() ([]byte, error) {
	if s.db == nil {
		return nil, fmt.Errorf("contact storage is unavailable")
	}
	secret, err := s.db.GetSecret(context.Background(), "installation_secret")
	if err != nil {
		return nil, err
	}
	return decodeInstallationSecret(secret)
}

func (s *Server) installationSecretCandidates(now time.Time) ([][]byte, error) {
	current, err := s.installationSecret()
	if err != nil {
		return nil, err
	}
	keys := [][]byte{current}
	previous, until, _, _, err := s.db.InstallationRotationState(context.Background())
	if err != nil {
		return keys, nil
	}
	if previous == "" || until == "" || expired(until, now) {
		return keys, nil
	}
	key, err := decodeInstallationSecret(previous)
	if err != nil {
		return keys, nil
	}
	return append(keys, key), nil
}

func decodeInstallationSecret(value string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(value)
	if err == nil && len(key) == 32 {
		return key, nil
	}
	if len(value) == 32 {
		return []byte(value), nil
	}
	return nil, errors.New("installation secret is invalid")
}

func signSecurityToken(key []byte, value string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))
}

func consumeSecurityNonce(nonce string, expires int64, now int64) bool {
	securitySubmissionMu.Lock()
	defer securitySubmissionMu.Unlock()
	for value, expiry := range securitySubmissionNonces {
		if expiry < now {
			delete(securitySubmissionNonces, value)
		}
	}
	if _, exists := securitySubmissionNonces[nonce]; exists || len(securitySubmissionNonces) >= 50000 {
		return false
	}
	securitySubmissionNonces[nonce] = expires
	return true
}

func parseSignedSecurityToken(value, prefix string, key []byte, minimumAge, maximumAge time.Duration, now time.Time) (string, string, string, bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 3 && len(parts) != 4 {
		return "", "", "", false
	}
	issued, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || len(parts[1]) != 32 {
		return "", "", "", false
	}
	if _, err := hex.DecodeString(parts[1]); err != nil {
		return "", "", "", false
	}
	age := now.Unix() - issued
	if age < int64(minimumAge.Seconds()) || age > int64(maximumAge.Seconds()) {
		return "", "", "", false
	}
	flags, signature := "", parts[2]
	message := prefix + "|" + parts[0] + "|" + parts[1]
	if len(parts) == 4 {
		flags, signature = parts[2], parts[3]
		message += "|" + flags
	}
	if !constantHexEqual(signature, signSecurityToken(key, message)) {
		return "", "", "", false
	}
	return parts[0], parts[1], flags, true
}

func constantHexEqual(left, right string) bool {
	leftBytes, leftErr := hex.DecodeString(left)
	rightBytes, rightErr := hex.DecodeString(right)
	return leftErr == nil && rightErr == nil && len(leftBytes) == len(rightBytes) && subtle.ConstantTimeCompare(leftBytes, rightBytes) == 1
}

func normalizedSecuritySubmission(submission securitySubmission) []byte {
	submission.FormToken, submission.ReviewToken, submission.Step = "", "", ""
	submission.Confirmed = false
	submission.CaptchaID, submission.CaptchaAnswer, submission.CaptchaResponse = "", "", ""
	encoded, _ := json.Marshal(submission)
	return encoded
}

func validateSecuritySubmission(submission securitySubmission) (string, string) {
	if submission.Type != "" || submission.Subject != "" || submission.Message != "" || submission.Reason != "" || submission.CopyrightedWork != "" || submission.GoodFaith || submission.Accuracy || submission.Signature != "" || submission.RequestKind != "" {
		return "type", "The submitted report is invalid."
	}
	values := []struct {
		name, value string
		maximum     int
		required    bool
	}{
		{"name", submission.Name, 100, true}, {"email", submission.Email, 254, true},
		{"researcher_gpg", submission.ResearcherGPG, 16384, false}, {"component", submission.Component, 255, true},
		{"reported_url", submission.ReportedURL, 2048, false}, {"severity", submission.Severity, 16, true},
		{"summary", submission.Summary, 200, true}, {"steps", submission.Steps, 10000, true},
		{"impact", submission.Impact, 5000, true}, {"suggested_fix", submission.SuggestedFix, 5000, false},
		{"credit_handle", submission.CreditHandle, 100, false},
	}
	for _, field := range values {
		value := strings.TrimSpace(field.value)
		if !utf8.ValidString(value) || runeCount(value) > field.maximum || field.required && value == "" || containsUnsafeReportCharacter(value) {
			return field.name, "The submitted report is invalid."
		}
	}
	name, email := strings.TrimSpace(submission.Name), strings.TrimSpace(submission.Email)
	if reportHeaderFieldHasControls(name) || reportHeaderFieldHasControls(email) || reportHeaderFieldHasControls(strings.TrimSpace(submission.Summary)) || strings.ContainsAny(email, ",;<>") {
		return "email", "The submitted report is invalid."
	}
	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Address != email {
		return "email", "Enter one valid email address."
	}
	switch strings.ToLower(strings.TrimSpace(submission.Severity)) {
	case "critical", "high", "medium", "low", "informational":
	default:
		return "severity", "Choose a listed severity."
	}
	switch submission.CreditPreference {
	case "name", "handle", "no", "anon":
	default:
		return "credit_preference", "Choose a listed credit preference."
	}
	if submission.CreditPreference == "handle" && strings.TrimSpace(submission.CreditHandle) == "" {
		return "credit_handle", "A credit handle is required for this preference."
	}
	if !submission.CoordinatedDisclosure {
		return "coordinated_disclosure", "Agreement to coordinated disclosure is required."
	}
	if strings.TrimSpace(submission.ResearcherGPG) != "" && strings.HasPrefix(strings.TrimSpace(submission.ResearcherGPG), "https://") {
		if runeCount(submission.ResearcherGPG) > 2048 {
			return "researcher_gpg", "The key URL is too long."
		}
		parsedURL, parseErr := url.ParseRequestURI(strings.TrimSpace(submission.ResearcherGPG))
		if parseErr != nil || parsedURL.Scheme != "https" || parsedURL.Host == "" {
			return "researcher_gpg", "Enter an HTTPS key URL or an ASCII-armored public key."
		}
		if _, keyErr := parseResearcherPGP(submission.ResearcherGPG); keyErr != nil {
			return "researcher_gpg", "The researcher PGP key could not be verified."
		}
	} else if submission.ResearcherGPG != "" && !strings.Contains(submission.ResearcherGPG, "-----BEGIN PGP PUBLIC KEY BLOCK-----") {
		return "researcher_gpg", "Enter an HTTPS key URL or an ASCII-armored public key."
	} else if strings.TrimSpace(submission.ResearcherGPG) != "" {
		if _, keyErr := parseResearcherPGP(submission.ResearcherGPG); keyErr != nil {
			return "researcher_gpg", "The researcher PGP key is invalid."
		}
	}
	if submission.DisclosureDays != 0 && (submission.DisclosureDays < 1 || submission.DisclosureDays > 365) {
		return "disclosure_days", "Choose a disclosure period between 1 and 365 days."
	}
	return "", ""
}

func containsUnsafeReportCharacter(value string) bool {
	for _, char := range value {
		if char >= 0x202a && char <= 0x202e || char >= 0x2066 && char <= 0x2069 || char == 0x200b || char == 0x200c || char == 0x200d || char == 0xfeff {
			return true
		}
	}
	return false
}

func reportHeaderFieldHasControls(value string) bool {
	return strings.ContainsAny(value, "\r\n\x00")
}

func runeCount(value string) int {
	return utf8.RuneCountInString(value)
}

func (s *Server) securityEncryptionKey() ([]byte, error) {
	return encryptionKey(s.config.Values)
}

func encryptSecurityValue(key, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return append(nonce, aead.Seal(nil, nonce, plaintext, nil)...), nil
}

func decryptSecurityValue(key, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < aead.NonceSize()+aead.Overhead() {
		return nil, fmt.Errorf("invalid encrypted security value")
	}
	nonce := ciphertext[:aead.NonceSize()]
	return aead.Open(nil, nonce, ciphertext[aead.NonceSize():], nil)
}

func (s *Server) decodeSecuritySubmission(r *http.Request) (securitySubmission, error) {
	var submission securitySubmission
	contentType := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
	if contentType == "application/json" {
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&submission); err != nil {
			return submission, err
		}
		if decoder.Decode(new(any)) != io.EOF {
			return submission, fmt.Errorf("request must contain one JSON object")
		}
		return submission, nil
	}
	if err := r.ParseForm(); err != nil {
		return submission, err
	}
	allowed := map[string]bool{"security_id": true, "form_token": true, "review_token": true, "step": true, "confirmed": true, "name": true, "email": true, "researcher_gpg": true, "component": true, "reported_url": true, "severity": true, "summary": true, "steps": true, "impact": true, "suggested_fix": true, "cve_requested": true, "disclosure_days": true, "credit_preference": true, "credit_handle": true, "coordinated_disclosure": true, "captcha_id": true, "captcha_answer": true, "captcha_response": true, "g-recaptcha-response": true, "h-captcha-response": true, "website": true, "csrf_token": true, "type": true, "subject": true, "message": true, "reason": true, "copyrighted_work": true, "good_faith": true, "accuracy": true, "signature": true, "request_kind": true}
	for key := range r.PostForm {
		if !allowed[key] {
			return submission, fmt.Errorf("unknown form field")
		}
	}
	form := r.PostForm
	submission.SecurityID, submission.FormToken, submission.ReviewToken = form.Get("security_id"), form.Get("form_token"), form.Get("review_token")
	submission.Step, submission.Name, submission.Email = form.Get("step"), form.Get("name"), form.Get("email")
	submission.ResearcherGPG, submission.Component, submission.ReportedURL = form.Get("researcher_gpg"), form.Get("component"), form.Get("reported_url")
	submission.Severity, submission.Summary, submission.Steps = form.Get("severity"), form.Get("summary"), form.Get("steps")
	submission.Impact, submission.SuggestedFix, submission.DisclosureDays = form.Get("impact"), form.Get("suggested_fix"), 90
	if form.Get("disclosure_days") != "" {
		parsedDays, err := strconv.Atoi(form.Get("disclosure_days"))
		if err != nil {
			return submission, err
		}
		submission.DisclosureDays = parsedDays
	}
	submission.CreditPreference, submission.CreditHandle = form.Get("credit_preference"), form.Get("credit_handle")
	submission.CVERequested, submission.CoordinatedDisclosure = form.Get("cve_requested") == "true", form.Get("coordinated_disclosure") == "true"
	submission.CaptchaID, submission.CaptchaAnswer, submission.Website = form.Get("captcha_id"), form.Get("captcha_answer"), form.Get("website")
	submission.CaptchaResponse = form.Get("captcha_response")
	providerResponses := []string{form.Get("g-recaptcha-response"), form.Get("h-captcha-response")}
	if providerResponses[0] != "" && providerResponses[1] != "" {
		return submission, fmt.Errorf("multiple captcha proofs supplied")
	}
	if submission.CaptchaResponse == "" {
		submission.CaptchaResponse = providerResponses[0]
		if submission.CaptchaResponse == "" {
			submission.CaptchaResponse = providerResponses[1]
		}
	}
	submission.Type, submission.Subject, submission.Message = form.Get("type"), form.Get("subject"), form.Get("message")
	submission.Reason, submission.CopyrightedWork = form.Get("reason"), form.Get("copyrighted_work")
	submission.GoodFaith, submission.Accuracy = form.Get("good_faith") == "true" || form.Get("good_faith") == "on", form.Get("accuracy") == "true" || form.Get("accuracy") == "on"
	submission.Signature, submission.RequestKind = form.Get("signature"), form.Get("request_kind")
	submission.Confirmed = form.Get("confirmed") == "true" || form.Get("confirmed") == "on"
	return submission, nil
}

func (s *Server) handleSecurityContactInfoAPI(w http.ResponseWriter, r *http.Request) {
	if !configBoolAt(s.config.Values, "server", "pages", "contact", "enabled") && configBoolPathSet(s.config.Values, "server", "pages", "contact", "enabled") {
		s.handleNotFound(w, r)
		return
	}
	securityID := r.URL.Query().Get("security_id")
	if securityID == "" {
		s.handleGeneralContactInfoAPI(w, r)
		return
	}
	if _, ok := s.validSecurityID(securityID, time.Now().UTC()); !ok {
		respondError(w, http.StatusBadRequest, "A current security reporting link is required")
		return
	}
	challengeID, question, err := s.newContactCaptcha(r)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, "Contact form is temporarily unavailable")
		return
	}
	formToken, err := s.issueContactFormToken()
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, "Contact form is temporarily unavailable")
		return
	}
	fields := []map[string]any{
		{"name": "name", "type": "text", "required": true, "max_length": 100},
		{"name": "email", "type": "email", "required": true, "max_length": 254},
		{"name": "researcher_gpg", "type": "textarea", "required": false, "max_length": 16384, "max_length_when": []map[string]any{{"prefix": "https://", "max_length": 2048}}},
		{"name": "component", "type": "text", "required": true, "max_length": 255},
		{"name": "reported_url", "type": "url", "required": false, "max_length": 2048},
		{"name": "severity", "type": "select", "required": true, "max_length": nil},
		{"name": "summary", "type": "text", "required": true, "max_length": 200},
		{"name": "steps", "type": "textarea", "required": true, "max_length": 10000},
		{"name": "impact", "type": "textarea", "required": true, "max_length": 5000},
		{"name": "suggested_fix", "type": "textarea", "required": false, "max_length": 5000},
		{"name": "cve_requested", "type": "checkbox", "required": false, "max_length": nil},
		{"name": "disclosure_days", "type": "number", "required": false, "max_length": nil},
		{"name": "credit_preference", "type": "select", "required": true, "max_length": nil},
		{"name": "credit_handle", "type": "text", "required": false, "max_length": 100, "required_when": map[string]string{"field": "credit_preference", "equals": "handle"}},
		{"name": "coordinated_disclosure", "type": "checkbox", "required": true, "max_length": nil},
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]any{"fields": fields, "types": []string{"security"}, "security_id": securityID, "form_token": formToken, "captcha": s.contactCaptchaDescriptor(r, challengeID, question), "security_url": s.buildURL(r, "/server/security"), "abuse_email": s.publicAbuseEmail()}})
}

func (s *Server) handleSecurityContactAPI(w http.ResponseWriter, r *http.Request) {
	s.handleSecurityContact(w, r, true)
}

func (s *Server) handleSecurityContactPagePost(w http.ResponseWriter, r *http.Request) {
	s.handleSecurityContact(w, r, false)
}

func (s *Server) handleSecurityContact(w http.ResponseWriter, r *http.Request, api bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !configBoolAt(s.config.Values, "server", "pages", "contact", "enabled") && configBoolPathSet(s.config.Values, "server", "pages", "contact", "enabled") {
		s.handleNotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if !api && (!s.contactOriginValid(r) || !s.csrfRequestValid(r)) {
		s.securityContactError(w, r, api, http.StatusForbidden, "origin", "Please submit the form from this site.")
		return
	}
	if remaining := s.contactBanRemaining(r); remaining > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(remaining.Seconds()))))
		s.securityContactError(w, r, api, http.StatusTooManyRequests, "banned", "Please try again later.")
		return
	}
	submission, err := s.decodeSecuritySubmission(r)
	if err != nil {
		s.securityContactError(w, r, api, http.StatusBadRequest, "shape", "Invalid contact submission")
		return
	}
	if strings.TrimSpace(submission.SecurityID) == "" {
		s.handleGeneralContact(w, r, submission, api)
		return
	}
	if submission.DisclosureDays == 0 {
		submission.DisclosureDays = 90
	}
	window, valid := s.validSecurityID(submission.SecurityID, time.Now().UTC())
	if !valid {
		securityIDInvalidLog(r, submission.SecurityID)
		s.securityContactError(w, r, api, http.StatusBadRequest, "security_id", "A current security reporting link is required.")
		return
	}
	field, message := validateSecuritySubmission(submission)
	if field != "" {
		s.securityContactError(w, r, api, http.StatusBadRequest, field, message)
		return
	}
	step := submission.Step
	if step == "" {
		step = "submit"
	}
	key, err := s.installationSecret()
	if err != nil {
		s.securityContactError(w, r, api, http.StatusServiceUnavailable, "form_token", "Contact form is temporarily unavailable.")
		return
	}
	switch step {
	case "submit":
		minimumAge := s.contactAntispamDuration("min_fill_seconds", time.Duration(securityFormMinimumSeconds)*time.Second)
		maximumAge := s.contactAntispamDuration("max_age_seconds", time.Duration(securityFormMaximumAge)*time.Second)
		issued, nonce, _, ok := parseSignedSecurityToken(submission.FormToken, "contact-form", key, minimumAge, maximumAge, time.Now().UTC())
		if !ok {
			s.securityContactError(w, r, api, http.StatusBadRequest, "form_token", "Please wait a moment and submit again.")
			return
		}
		if !consumeSecurityNonce("form:"+nonce, parseInt64(issued)+int64(maximumAge.Seconds()), time.Now().UTC().Unix()) {
			s.securityContactError(w, r, api, http.StatusBadRequest, "form_token_replay", "Please wait a moment and submit again.")
			return
		}
		captchaOK, captchaErr := s.verifyContactCaptcha(r, submission)
		if captchaErr != nil {
			s.securityContactError(w, r, api, http.StatusServiceUnavailable, "captcha", "CAPTCHA verification is temporarily unavailable.")
			return
		}
		if !captchaOK {
			s.securityContactError(w, r, api, http.StatusBadRequest, "captcha", "The security answer is invalid or expired.")
			return
		}
		if reason, remaining := s.checkContactRateLimit(r, submission.Email, false); reason != "" {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(remaining.Seconds()))))
			s.securityContactError(w, r, api, http.StatusTooManyRequests, reason, "Please try again later.")
			return
		}
		flags := ""
		if s.contactAntispamBool("honeypot", true) && submission.Website != "" {
			flags = "d"
			s.contactBlocked(r, "honeypot", true)
		}
		reviewToken, tokenErr := s.issueSecurityReviewToken(key, submission, flags)
		if tokenErr != nil {
			s.securityContactError(w, r, api, http.StatusServiceUnavailable, "review_token", "Contact form is temporarily unavailable.")
			return
		}
		s.securityContactReview(w, r, submission, reviewToken, api)
	case "confirm":
		issued, nonce, flags, ok := s.verifySecurityReviewToken(key, submission, time.Now().UTC())
		if !ok || !submission.Confirmed {
			s.securityContactError(w, r, api, http.StatusBadRequest, "review_token", "Please read the details and confirm.")
			return
		}
		if !consumeSecurityNonce("review:"+nonce, parseInt64(issued)+int64(s.contactAntispamDuration("review_max_seconds", time.Duration(securityReviewMaximumAge)*time.Second).Seconds()), time.Now().UTC().Unix()) {
			s.securityContactError(w, r, api, http.StatusBadRequest, "review_token_replay", "Please read the details and confirm.")
			return
		}
		if flags == "d" {
			s.securityContactSuccess(w, r, api, "", false)
			return
		}
		if reason, remaining := s.checkContactRateLimit(r, submission.Email, true); reason != "" {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(remaining.Seconds()))))
			s.securityContactError(w, r, api, http.StatusTooManyRequests, reason, "Please try again later.")
			return
		}
		trackingID, statusToken, encryptedBody, insertErr := s.persistSecurityReport(r, window, submission)
		if insertErr != nil {
			s.securityContactError(w, r, api, http.StatusServiceUnavailable, "submission", "The report could not be stored. Please try again.")
			return
		}
		notified, acknowledged := s.sendSecurityReportEmails(r, trackingID, statusToken, encryptedBody, submission.Email, submission.ResearcherGPG)
		log.Printf("security.report_received tracking_id=%s notified=%t severity=%s component=%s", trackingID, notified, strings.ToLower(strings.TrimSpace(submission.Severity)), removeLogControls(strings.TrimSpace(submission.Component)))
		s.securityContactSuccess(w, r, api, trackingID, acknowledged)
	case "edit":
		issued, nonce, _, ok := s.verifySecurityReviewToken(key, submission, time.Now().UTC())
		if !ok || !consumeSecurityNonce("review:"+nonce, parseInt64(issued)+securityReviewMaximumAge, time.Now().UTC().Unix()) {
			s.securityContactError(w, r, api, http.StatusBadRequest, "review_token", "Please read the details and review again.")
			return
		}
		s.renderContactPageWithSubmission(w, r, submission, true, "")
	default:
		s.securityContactError(w, r, api, http.StatusBadRequest, "step", "Invalid contact submission step.")
	}
}

func (s *Server) contactOriginValid(r *http.Request) bool {
	return contactOriginValid(s, r)
}

func parseInt64(value string) int64 {
	parsed, _ := strconv.ParseInt(value, 10, 64)
	return parsed
}

func (s *Server) issueSecurityReviewToken(key []byte, submission securitySubmission, flags string) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	issued, nonceValue := strconv.FormatInt(time.Now().UTC().Unix(), 10), hex.EncodeToString(nonce)
	fieldHash := sha256.Sum256(normalizedSecuritySubmission(submission))
	message := strings.Join([]string{"contact-review", issued, nonceValue, flags, hex.EncodeToString(fieldHash[:])}, "|")
	return issued + "." + nonceValue + "." + flags + "." + signSecurityToken(key, message), nil
}

func (s *Server) verifySecurityReviewToken(key []byte, submission securitySubmission, now time.Time) (string, string, string, bool) {
	parts := strings.Split(submission.ReviewToken, ".")
	if len(parts) != 4 || len(parts[1]) != 32 || parts[2] != "" && parts[2] != "d" {
		return "", "", "", false
	}
	issued, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return "", "", "", false
	}
	age := now.Unix() - issued
	minimumAge := int64(s.contactAntispamDuration("review_min_seconds", time.Duration(securityFormMinimumSeconds)*time.Second).Seconds())
	maximumAge := int64(s.contactAntispamDuration("review_max_seconds", time.Duration(securityReviewMaximumAge)*time.Second).Seconds())
	if age < minimumAge || age > maximumAge {
		return "", "", "", false
	}
	fieldHash := sha256.Sum256(normalizedSecuritySubmission(submission))
	message := strings.Join([]string{"contact-review", parts[0], parts[1], parts[2], hex.EncodeToString(fieldHash[:])}, "|")
	if !constantHexEqual(parts[3], signSecurityToken(key, message)) {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

func (s *Server) securityContactReview(w http.ResponseWriter, r *http.Request, submission securitySubmission, reviewToken string, api bool) {
	if api {
		respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]any{"review": map[string]string{"type": "security", "email": strings.TrimSpace(submission.Email), "subject": strings.TrimSpace(submission.Summary)}, "review_token": reviewToken, "confirm_after_seconds": securityFormMinimumSeconds}})
		return
	}
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	data["Page"], data["Title"], data["NoIndex"] = "security-review", i18n.Translate(requestLanguage(r), "security.review_security_report"), true
	data["ReviewEmail"], data["ReviewSubject"] = strings.TrimSpace(submission.Email), strings.TrimSpace(submission.Summary)
	data["ReviewToken"], data["Submission"] = reviewToken, submission
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Report review could not be displayed.")
	}
}

func (s *Server) securityContactSuccess(w http.ResponseWriter, r *http.Request, api bool, trackingID string, acknowledged bool) {
	if api {
		respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]string{"tracking_id": trackingID}})
		return
	}
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	data["Page"], data["Title"], data["NoIndex"] = "security-received", i18n.Translate(requestLanguage(r), "security.security_report_received"), true
	data["TrackingID"] = trackingID
	data["AcknowledgmentSent"] = acknowledged
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Report confirmation could not be displayed.")
	}
}

func (s *Server) securityContactError(w http.ResponseWriter, r *http.Request, api bool, status int, field, message string) {
	if status == http.StatusBadRequest || status == http.StatusForbidden || status == http.StatusTooManyRequests {
		s.recordContactFailure(r, field, message)
	}
	if api {
		details := map[string]any{"field": field}
		if formToken, err := s.issueContactFormToken(); err == nil {
			details["form_token"] = formToken
		}
		if challengeID, question, err := s.newContactCaptcha(r); err == nil {
			details["captcha"] = s.contactCaptchaDescriptor(r, challengeID, question)
		}
		respondJSON(w, status, APIErrorResponse{OK: false, Error: "VALIDATION_FAILED", Message: apiLocalizedMessage(w, apiErrorMessageKey(status)), Details: details})
		return
	}
	submission, err := s.decodeSecuritySubmission(r)
	if err == nil {
		if _, valid := s.validSecurityID(submission.SecurityID, time.Now().UTC()); valid {
			w.WriteHeader(status)
			s.renderContactPageWithSubmission(w, r, submission, true, message)
			return
		}
	}
	s.renderPageError(w, r, status, "Submission rejected", message)
}

func (s *Server) renderContactPageWithSubmission(w http.ResponseWriter, r *http.Request, submission securitySubmission, securityMode bool, message string) {
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	formToken, err := s.issueContactFormToken()
	if err != nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, "Service unavailable", "The contact form is temporarily unavailable.")
		return
	}
	challengeID, question, err := s.newContactCaptcha(r)
	if err != nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, "Service unavailable", "The contact form is temporarily unavailable.")
		return
	}
	data["Page"], data["Title"], data["NoIndex"] = "contact", i18n.Translate(requestLanguage(r), "security.contact_title"), true
	data["SecurityMode"], data["SecurityID"] = securityMode, submission.SecurityID
	data["FormToken"], data["CaptchaID"], data["CaptchaQuestion"] = formToken, challengeID, question
	data["CaptchaProvider"] = s.contactCaptchaProvider(r)
	data["CaptchaSiteKey"] = strings.TrimSpace(configStringAt(s.config.Values, "server", "pages", "contact", "captcha_site_key"))
	data["CaptchaCSPOrigins"] = s.contactCaptchaCSPOrigins(r)
	data["APIVersion"] = s.config.Server.APIVersion
	data["Submission"] = submission
	data["Error"] = message
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The contact page could not be displayed.")
	}
}

func (s *Server) persistSecurityReport(r *http.Request, idWindow int64, submission securitySubmission) (string, string, []byte, error) {
	unlockPGP := s.LockSecurityPGPKeypair()
	defer unlockPGP()
	if s.db == nil {
		return "", "", nil, fmt.Errorf("security report storage is unavailable")
	}
	key, err := s.securityEncryptionKey()
	if err != nil {
		return "", "", nil, err
	}
	body := map[string]any{
		"name": strings.TrimSpace(submission.Name), "email": strings.TrimSpace(submission.Email), "researcher_gpg": strings.TrimSpace(submission.ResearcherGPG),
		"component": strings.TrimSpace(submission.Component), "reported_url": strings.TrimSpace(submission.ReportedURL), "severity": strings.ToLower(strings.TrimSpace(submission.Severity)),
		"summary": strings.TrimSpace(submission.Summary), "steps": strings.TrimSpace(submission.Steps), "impact": strings.TrimSpace(submission.Impact),
		"suggested_fix": strings.TrimSpace(submission.SuggestedFix), "cve_requested": submission.CVERequested, "disclosure_days": submission.DisclosureDays,
		"app_version": s.version, "commit_hash": s.commit, "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "request_user_agent": removeLogControls(r.UserAgent()),
	}
	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return "", "", nil, err
	}
	bodyEncrypted, bodyAlgorithm := []byte(nil), "aes-256-gcm"
	publicPath, privatePath := s.securityPGPPaths()
	if _, publicErr := os.Stat(publicPath); errors.Is(publicErr, os.ErrNotExist) {
		if _, privateErr := os.Stat(privatePath); !errors.Is(privateErr, os.ErrNotExist) {
			return "", "", nil, errors.New("incomplete security PGP keypair")
		}
		bodyEncrypted, err = encryptSecurityValue(key, bodyBytes)
	} else {
		var entity *openpgp.Entity
		entity, _, err = s.loadSecurityPGPKeypair()
		if err == nil {
			bodyEncrypted, err = encryptSecurityPGP(entity, entity, bodyBytes)
			bodyAlgorithm = "pgp"
		}
	}
	if err != nil {
		return "", "", nil, err
	}
	contactBytes, err := json.Marshal(map[string]string{"email": strings.TrimSpace(submission.Email), "researcher_gpg": strings.TrimSpace(submission.ResearcherGPG)})
	if err != nil {
		return "", "", nil, err
	}
	contactEncrypted, err := encryptSecurityValue(key, contactBytes)
	if err != nil {
		return "", "", nil, err
	}
	trackingID, err := newSecurityTrackingID()
	if err != nil {
		return "", "", nil, err
	}
	tokenRandom := make([]byte, 32)
	if _, err := rand.Read(tokenRandom); err != nil {
		return "", "", nil, err
	}
	statusToken := base64.RawURLEncoding.EncodeToString(tokenRandom)
	tokenHash := sha256.Sum256([]byte(statusToken))
	creditPreference, creditName := submission.CreditPreference, (*string)(nil)
	switch creditPreference {
	case "name":
		creditPreference, creditName = "name", stringPointer(strings.TrimSpace(submission.Name))
	case "handle":
		creditName = stringPointer(strings.TrimSpace(submission.CreditHandle))
	case "anon":
		creditPreference = "anon"
	case "no":
	default:
		return "", "", nil, fmt.Errorf("invalid credit preference")
	}
	if err := s.db.InsertSecurityReport(r.Context(), trackingID, idWindow, strings.ToLower(strings.TrimSpace(submission.Severity)), strings.TrimSpace(submission.Component), bodyEncrypted, bodyAlgorithm, contactEncrypted, creditPreference, creditName, submission.CVERequested, hex.EncodeToString(tokenHash[:])); err != nil {
		return "", "", nil, err
	}
	return trackingID, statusToken, bodyEncrypted, nil
}

func stringPointer(value string) *string { return &value }

func newSecurityTrackingID() (string, error) {
	idRandom := make([]byte, 8)
	if _, err := rand.Read(idRandom); err != nil {
		return "", err
	}
	return "sec_" + hex.EncodeToString(idRandom), nil
}
