package server

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
)

const generalReviewMinimumSeconds = 2
const generalReviewMaximumSeconds = 900

var contactLinkPattern = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^\s<>]+|www\.[^\s<>]+|(?:[a-z0-9-]+\.)+[a-z]{2,}(?:/[^\s<>]*)?)`)

func (s *Server) handleGeneralContact(w http.ResponseWriter, r *http.Request, submission securitySubmission, api bool) {
	if submission.Type != "abuse" && submission.Type != "dmca" && submission.Type != "privacy" {
		s.generalContactError(w, r, api, 400, "type", "Choose a supported report type.")
		return
	}
	if remaining := s.contactBanRemaining(r); remaining > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(remaining.Seconds()))))
		s.generalContactError(w, r, api, http.StatusTooManyRequests, "banned", "Please try again later.")
		return
	}
	step := submission.Step
	if step == "" {
		step = "submit"
	}
	key, err := s.installationSecret()
	if err != nil {
		s.generalContactError(w, r, api, 503, "form_token", "The form is temporarily unavailable.")
		return
	}
	switch step {
	case "submit":
		if field, message := s.validateGeneralContact(submission); field != "" {
			s.generalContactError(w, r, api, 400, field, message)
			return
		}
		minimumAge := s.contactAntispamDuration("min_fill_seconds", 3*time.Second)
		maximumAge := s.contactAntispamDuration("max_age_seconds", 12*time.Hour)
		issued, nonce, _, ok := parseSignedSecurityToken(submission.FormToken, "contact-form", key, minimumAge, maximumAge, time.Now().UTC())
		if !ok {
			s.generalContactError(w, r, api, 400, "form_token", "Please wait a moment and submit again.")
			return
		}
		if !consumeSecurityNonce("form:"+nonce, parseInt64(issued)+int64(maximumAge.Seconds()), time.Now().UTC().Unix()) {
			s.generalContactError(w, r, api, 400, "form_token_replay", "Please wait a moment and submit again.")
			return
		}
		captchaOK, captchaErr := s.verifyContactCaptcha(r, submission)
		if captchaErr != nil {
			s.generalContactError(w, r, api, http.StatusServiceUnavailable, "captcha", "CAPTCHA verification is temporarily unavailable.")
			return
		}
		if !captchaOK {
			s.generalContactError(w, r, api, 400, "captcha", "The security answer is invalid or expired.")
			return
		}
		if remaining := s.contactBanRemaining(r); remaining > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(remaining.Seconds()))))
			s.generalContactError(w, r, api, 429, "banned", "Please try again later.")
			return
		}
		if reason, remaining := s.checkContactRateLimit(r, submission.Email, false); reason != "" {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(remaining.Seconds()))))
			s.generalContactError(w, r, api, 429, reason, "Please try again later.")
			return
		}
		flags := ""
		if s.contactAntispamBool("honeypot", true) && submission.Website != "" {
			flags = "d"
			s.contactBlocked(r, "honeypot", true)
		} else if reason, ok := s.contactContentAllowed(submission, r); !ok {
			field := "message"
			if reason == "markup" {
				field = "message_markup"
			}
			s.generalContactError(w, r, api, 400, field, "Your message could not be sent.")
			return
		}
		token, tokenErr := s.issueGeneralReviewToken(key, submission, flags)
		if tokenErr != nil {
			s.generalContactError(w, r, api, 503, "review_token", "The form is temporarily unavailable.")
			return
		}
		s.generalContactReview(w, r, submission, token, api)
	case "confirm":
		issued, nonce, flags, ok := s.verifyGeneralReviewToken(key, submission, time.Now().UTC())
		if !ok || !submission.Confirmed {
			s.generalContactError(w, r, api, 400, "review_token", "Please read the details and confirm.")
			return
		}
		if field, message := s.validateGeneralContact(submission); field != "" {
			s.generalContactError(w, r, api, 400, field, message)
			return
		}
		if !consumeSecurityNonce("review:"+nonce, parseInt64(issued)+int64(s.contactAntispamDuration("review_max_seconds", 900*time.Second).Seconds()), time.Now().UTC().Unix()) {
			s.generalContactError(w, r, api, 400, "review_token_replay", "Please read the details and confirm.")
			return
		}
		if flags == "d" {
			s.generalContactSuccess(w, r, api)
			return
		}
		if reason, remaining := s.checkContactRateLimit(r, submission.Email, true); reason != "" {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(remaining.Seconds()))))
			s.generalContactError(w, r, api, 429, reason, "Please try again later.")
			return
		}
		if s.isGeneralContactDuplicate(submission) {
			s.contactBlocked(r, "duplicate", true)
			s.generalContactSuccess(w, r, api)
			return
		}
		if err := s.sendGeneralContact(r, submission); err != nil {
			s.generalContactError(w, r, api, 503, "submission", "Email reporting is temporarily unavailable.")
			return
		}
		log.Printf("contact.report_received type=%s", submission.Type)
		s.generalContactSuccess(w, r, api)
	case "edit":
		_, nonce, _, ok := s.verifyGeneralReviewToken(key, submission, time.Now().UTC())
		if !ok {
			s.generalContactError(w, r, api, 400, "review_token", "Please review the details again.")
			return
		}
		if !consumeSecurityNonce("review:"+nonce, time.Now().UTC().Unix()+int64(s.contactAntispamDuration("review_max_seconds", 900*time.Second).Seconds()), time.Now().UTC().Unix()) {
			s.generalContactError(w, r, api, 400, "review_token_replay", "Please review the details again.")
			return
		}
		s.renderGeneralContactForm(w, r, submission, "")
	default:
		s.generalContactError(w, r, api, 400, "step", "Invalid contact submission step.")
	}
}

func (s *Server) validateGeneralContact(submission securitySubmission) (string, string) {
	if strings.TrimSpace(submission.SecurityID) != "" || submission.ResearcherGPG != "" || submission.Component != "" || submission.Severity != "" || submission.Summary != "" || submission.Steps != "" || submission.Impact != "" || submission.SuggestedFix != "" || submission.CVERequested || submission.DisclosureDays != 0 || submission.CreditPreference != "" || submission.CreditHandle != "" || submission.CoordinatedDisclosure {
		return "type", "The submitted report is invalid."
	}
	fields := []struct {
		name     string
		value    string
		max      int
		required bool
	}{
		{"name", submission.Name, 100, true}, {"email", submission.Email, 254, true},
		{"subject", submission.Subject, 200, true}, {"message", submission.Message, 5000, true},
		{"reported_url", submission.ReportedURL, 2048, submission.Type == "abuse" || submission.Type == "dmca"},
		{"reason", submission.Reason, 32, submission.Type == "abuse"},
		{"copyrighted_work", submission.CopyrightedWork, 2000, submission.Type == "dmca"},
		{"signature", submission.Signature, 100, submission.Type == "dmca"},
	}
	for _, field := range fields {
		value := strings.TrimSpace(field.value)
		if !utf8.ValidString(value) || runeCount(value) > field.max || field.required && value == "" || containsUnsafeReportCharacter(value) {
			return field.name, "The submitted report is invalid."
		}
	}
	for _, value := range contactSubmissionStrings(submission) {
		if !utf8.ValidString(value) || containsUnsafeReportCharacter(value) {
			return "shape", "The submitted report is invalid."
		}
	}
	if submission.Type == "abuse" && !containsString([]string{"illegal_content", "terms_violation", "harassment", "malware_phishing", "other"}, submission.Reason) {
		return "reason", "Choose a listed reason."
	}
	if submission.Type == "dmca" && (!submission.GoodFaith || !submission.Accuracy) {
		return "good_faith", "Both required statements must be confirmed."
	}
	if submission.Type == "privacy" && !containsString([]string{"access", "export", "deletion", "correction", "opt_out", "other"}, submission.RequestKind) {
		return "request_kind", "Choose a listed request kind."
	}
	if len(submission.FormToken) > 128 || len(submission.ReviewToken) > 300 || len(submission.CaptchaID) > 32 || len(submission.CaptchaAnswer) > 64 || len(submission.CaptchaResponse) > 16384 || len(submission.Website) > 200 {
		return "shape", "The submitted report is invalid."
	}
	if submission.Type != "dmca" && (submission.CopyrightedWork != "" || submission.GoodFaith || submission.Accuracy || submission.Signature != "") || submission.Type != "abuse" && submission.Reason != "" || submission.Type != "privacy" && submission.RequestKind != "" || submission.Type == "privacy" && submission.ReportedURL != "" {
		return "type", "The submitted report is invalid."
	}
	if strings.ContainsAny(submission.Name+submission.Email+submission.Subject, "\r\n\x00") || strings.ContainsAny(submission.Email, ",;<> ") {
		return "email", "The submitted report is invalid."
	}
	parsedEmail, err := mail.ParseAddress(strings.TrimSpace(submission.Email))
	if err != nil || parsedEmail.Address != strings.TrimSpace(submission.Email) {
		return "email", "Enter one valid email address."
	}
	return "", ""
}

func (s *Server) contactLinksAllowed(value string, r *http.Request) bool {
	links := findContactLinks(value)
	allowed := map[string]bool{}
	if origin, err := url.Parse(s.buildURL(r, "")); err == nil {
		allowed[strings.ToLower(origin.Hostname())] = true
	}
	for _, host := range append(strings.FieldsFunc(os.Getenv("DOMAIN"), func(char rune) bool { return char == ',' || char == ' ' || char == '\t' }), configuredDomainNames(s.config.Values)...) {
		if parsed, err := url.Parse("https://" + strings.TrimSpace(host)); err == nil && parsed.Hostname() != "" {
			allowed[strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))] = true
		}
	}
	if host := s.localOnionAddress(); host != "" {
		allowed[strings.ToLower(strings.TrimSuffix(host, "."))] = true
	}
	if configBoolAt(s.config.Values, "server", "i2p", "enabled") {
		if host := s.localI2PAddress(); host != "" {
			allowed[strings.ToLower(strings.TrimSuffix(host, "."))] = true
		}
	}
	for _, token := range links {
		token = strings.TrimRight(token, ".,;:!?)]}")
		if strings.HasPrefix(strings.ToLower(token), "www.") {
			token = "https://" + token
		} else if !strings.Contains(token, "://") {
			token = "https://" + token
		}
		parsed, err := url.Parse(token)
		if err != nil || parsed.Hostname() == "" || !allowed[strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))] {
			return false
		}
	}
	return true
}

func (s *Server) isGeneralContactDuplicate(submission securitySubmission) bool {
	return s.contactDuplicateSeen(submission, time.Now().UTC())
}

func configuredDomainNames(values map[string]any) []string {
	for _, path := range [][]string{{"server", "domains"}, {"server", "domain"}} {
		switch value := configValueAt(values, path...).(type) {
		case string:
			return strings.FieldsFunc(value, func(char rune) bool { return char == ',' || char == ' ' || char == '\t' })
		case []any:
			domains := make([]string, 0, len(value))
			for _, item := range value {
				if domain, ok := item.(string); ok {
					domains = append(domains, domain)
				}
			}
			return domains
		}
	}
	return nil
}

func (s *Server) publicAbuseEmail() string {
	for _, role := range []string{"abuse", "general"} {
		candidate := strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", role, "email"))
		if parsed, err := mail.ParseAddress(candidate); err == nil && parsed.Address == candidate {
			return candidate
		}
	}
	return ""
}

func (s *Server) handleGeneralContactInfoAPI(w http.ResponseWriter, r *http.Request) {
	formToken, err := s.issueContactFormToken()
	if err != nil {
		respondError(w, 503, "Contact form is temporarily unavailable")
		return
	}
	challengeID, question, err := s.newContactCaptcha(r)
	if err != nil {
		respondError(w, 503, "Contact form is temporarily unavailable")
		return
	}
	fields := []map[string]any{
		{"name": "name", "type": "text", "required": true, "max_length": 100},
		{"name": "email", "type": "email", "required": true, "max_length": 254},
		{"name": "reported_url", "type": "url", "required": false, "max_length": 2048, "required_when": map[string]any{"field": "type", "in": []string{"abuse", "dmca"}}},
		{"name": "reason", "type": "select", "required": false, "max_length": nil, "required_when": map[string]string{"field": "type", "equals": "abuse"}},
		{"name": "copyrighted_work", "type": "textarea", "required": false, "max_length": 2000, "required_when": map[string]string{"field": "type", "equals": "dmca"}},
		{"name": "good_faith", "type": "checkbox", "required": false, "max_length": nil, "required_when": map[string]string{"field": "type", "equals": "dmca"}},
		{"name": "accuracy", "type": "checkbox", "required": false, "max_length": nil, "required_when": map[string]string{"field": "type", "equals": "dmca"}},
		{"name": "signature", "type": "text", "required": false, "max_length": 100, "required_when": map[string]string{"field": "type", "equals": "dmca"}},
		{"name": "request_kind", "type": "select", "required": false, "max_length": nil, "required_when": map[string]string{"field": "type", "equals": "privacy"}},
		{"name": "subject", "type": "text", "required": true, "max_length": 200},
		{"name": "message", "type": "textarea", "required": true, "max_length": 5000},
	}
	respondJSON(w, 200, APIResponse{OK: true, Data: map[string]any{"fields": fields, "types": []string{"abuse", "dmca", "privacy"}, "captcha": s.contactCaptchaDescriptor(r, challengeID, question), "form_token": formToken, "security_url": s.buildURL(r, "/server/security"), "abuse_email": s.publicAbuseEmail()}})
}

func containsString(values []string, candidate string) bool {
	for _, value := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func generalContactNormalized(submission securitySubmission) []byte {
	submission.FormToken, submission.ReviewToken, submission.Step = "", "", ""
	submission.Confirmed, submission.CaptchaID, submission.CaptchaAnswer, submission.CaptchaResponse = false, "", "", ""
	encoded, _ := json.Marshal(submission)
	return encoded
}

func (s *Server) issueGeneralReviewToken(key []byte, submission securitySubmission, flags string) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	issued := strconv.FormatInt(time.Now().UTC().Unix(), 10)
	nonceText := hex.EncodeToString(nonce)
	digest := sha256.Sum256(generalContactNormalized(submission))
	message := strings.Join([]string{"contact-review", issued, nonceText, flags, hex.EncodeToString(digest[:])}, "|")
	return strings.Join([]string{issued, nonceText, flags, signSecurityToken(key, message)}, "."), nil
}

func (s *Server) verifyGeneralReviewToken(key []byte, submission securitySubmission, now time.Time) (string, string, string, bool) {
	parts := strings.Split(submission.ReviewToken, ".")
	if len(parts) != 4 || parts[2] != "" && parts[2] != "d" || len(parts[1]) != 32 {
		return "", "", "", false
	}
	issued, err := strconv.ParseInt(parts[0], 10, 64)
	minimumAge := int64(s.contactAntispamDuration("review_min_seconds", generalReviewMinimumSeconds*time.Second).Seconds())
	maximumAge := int64(s.contactAntispamDuration("review_max_seconds", generalReviewMaximumSeconds*time.Second).Seconds())
	if err != nil || now.Unix()-issued < minimumAge || now.Unix()-issued > maximumAge {
		return "", "", "", false
	}
	digest := sha256.Sum256(generalContactNormalized(submission))
	message := strings.Join([]string{"contact-review", parts[0], parts[1], parts[2], hex.EncodeToString(digest[:])}, "|")
	if !constantHexEqual(parts[3], signSecurityToken(key, message)) {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

func (s *Server) sendGeneralContact(r *http.Request, submission securitySubmission) error {
	settings, enabled := s.securitySMTPSettings(r)
	if !enabled {
		return errors.New("SMTP is not configured")
	}
	roles := []string{"abuse", "general", "admin"}
	if submission.Type == "privacy" {
		roles = []string{"dpo", "general", "admin"}
	}
	recipient := ""
	for _, role := range roles {
		candidate := strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", role, "email"))
		if parsed, err := mail.ParseAddress(candidate); err == nil && parsed.Address == candidate {
			recipient = candidate
			break
		}
	}
	if recipient == "" {
		return errors.New("contact recipient is unavailable")
	}
	appName := strings.TrimSpace(configStringAt(s.config.Values, "server", "branding", "title"))
	if appName == "" {
		appName = "Timezones API"
	}
	subject := "[" + appName + " " + submission.Type + "] " + strings.TrimSpace(submission.Subject)
	body := &bytes.Buffer{}
	fmt.Fprintf(body, "Type: %s\r\nName: %s\r\nEmail: %s\r\n", submission.Type, strings.TrimSpace(submission.Name), strings.TrimSpace(submission.Email))
	if submission.ReportedURL != "" {
		fmt.Fprintf(body, "Reported URL: %s\r\n", strings.TrimSpace(submission.ReportedURL))
	}
	if submission.Reason != "" {
		fmt.Fprintf(body, "Reason: %s\r\n", submission.Reason)
	}
	if submission.CopyrightedWork != "" {
		fmt.Fprintf(body, "Copyrighted work: %s\r\nGood-faith statement: confirmed\r\nAccuracy statement: confirmed\r\nSignature: %s\r\n", strings.TrimSpace(submission.CopyrightedWork), strings.TrimSpace(submission.Signature))
	}
	if submission.RequestKind != "" {
		fmt.Fprintf(body, "Request kind: %s\r\n", submission.RequestKind)
	}
	fmt.Fprintf(body, "Subject: %s\r\n\r\n%s\r\n", strings.TrimSpace(submission.Subject), strings.TrimSpace(submission.Message))
	message, err := contactMailMessage(settings, recipient, strings.TrimSpace(submission.Email), subject, body.String())
	if err != nil {
		return err
	}
	return sendSecuritySMTP(settings, recipient, message)
}

func contactMailMessage(settings securitySMTPConfig, recipient, replyTo, subject, body string) ([]byte, error) {
	to, err := mail.ParseAddress(recipient)
	reply, replyErr := mail.ParseAddress(replyTo)
	if err != nil || to.Address != recipient || replyErr != nil || reply.Address != replyTo || strings.ContainsAny(subject+replyTo, "\r\n") || strings.TrimSpace(subject) == "" || strings.TrimSpace(body) == "" {
		return nil, errors.New("invalid contact message")
	}
	from := (&mail.Address{Name: settings.FromName, Address: settings.FromEmail}).String()
	fromHost := "localhost"
	if at := strings.LastIndexByte(settings.FromEmail, '@'); at >= 0 && at+1 < len(settings.FromEmail) {
		fromHost = settings.FromEmail[at+1:]
	}
	messageID := make([]byte, 16)
	if _, err := rand.Read(messageID); err != nil {
		return nil, err
	}
	var output bytes.Buffer
	fmt.Fprintf(&output, "From: %s\r\nTo: %s\r\nReply-To: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nMIME-Version: 1.0\r\nAuto-Submitted: auto-generated\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", from, to.String(), reply.String(), mime.QEncoding.Encode("UTF-8", subject), time.Now().Format(time.RFC1123Z), hex.EncodeToString(messageID), fromHost)
	writer := quotedprintable.NewWriter(&output)
	if _, err := io.WriteString(writer, body); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func (s *Server) generalContactReview(w http.ResponseWriter, r *http.Request, submission securitySubmission, token string, api bool) {
	if api {
		respondJSON(w, 200, APIResponse{OK: true, Data: map[string]any{"review": map[string]string{"type": submission.Type, "email": strings.TrimSpace(submission.Email), "subject": strings.TrimSpace(submission.Subject)}, "review_token": token, "confirm_after_seconds": generalReviewMinimumSeconds}})
		return
	}
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	data["Page"], data["Title"], data["NoIndex"] = "contact-review", "Review report", true
	data["Submission"], data["ReviewToken"] = submission, token
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Report review could not be displayed.")
	}
}

func (s *Server) renderGeneralContactForm(w http.ResponseWriter, r *http.Request, submission securitySubmission, message string) {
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
	data["Page"], data["Title"], data["NoIndex"] = "contact", "Contact and reporting", true
	data["ContactType"], data["Submission"] = submission.Type, submission
	data["FormToken"], data["CaptchaID"], data["CaptchaQuestion"] = formToken, challengeID, question
	data["CaptchaProvider"] = s.contactCaptchaProvider(r)
	data["CaptchaSiteKey"] = strings.TrimSpace(configStringAt(s.config.Values, "server", "pages", "contact", "captcha_site_key"))
	data["CaptchaCSPOrigins"] = s.contactCaptchaCSPOrigins(r)
	data["Error"] = message
	if origin, originErr := url.Parse(s.buildURL(r, "")); originErr == nil {
		data["RequestHost"] = origin.Hostname()
	}
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The contact form could not be displayed.")
	}
}

func (s *Server) generalContactSuccess(w http.ResponseWriter, r *http.Request, api bool) {
	if api {
		respondJSON(w, 200, APIResponse{OK: true, Data: map[string]bool{"submitted": true}})
		return
	}
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	data["Page"], data["Title"], data["NoIndex"] = "contact-received", "Report received", true
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Report confirmation could not be displayed.")
	}
}

func (s *Server) generalContactError(w http.ResponseWriter, r *http.Request, api bool, status int, field, message string) {
	if status == 400 || status == 429 {
		s.recordContactFailure(r, field, message)
	}
	if api {
		apiField := strings.TrimSuffix(strings.TrimSuffix(field, "_replay"), "_markup")
		details := map[string]any{"field": apiField}
		if token, err := s.issueContactFormToken(); err == nil {
			details["form_token"] = token
		}
		if id, question, err := s.newContactCaptcha(r); err == nil {
			details["captcha"] = s.contactCaptchaDescriptor(r, id, question)
		}
		respondJSON(w, status, APIErrorResponse{OK: false, Error: "VALIDATION_FAILED", Message: apiLocalizedMessage(w, apiErrorMessageKey(status)), Details: details})
		return
	}
	submission, err := s.decodeSecuritySubmission(r)
	if err == nil && submission.Type != "" {
		w.WriteHeader(status)
		s.renderGeneralContactForm(w, r, submission, message)
		return
	}
	s.renderPageError(w, r, status, "Submission rejected", message)
}

func (s *Server) validateContactReportedURL(raw string, r *http.Request) bool {
	parsed, err := url.ParseRequestURI(strings.TrimSpace(raw))
	if err != nil || parsed.Path == "" || parsed.Path == "/" || parsed.User != nil {
		return false
	}
	if parsed.IsAbs() {
		origin, originErr := url.Parse(s.buildURL(r, ""))
		if parsed.Scheme != "https" && parsed.Scheme != "http" || originErr != nil || !strings.EqualFold(parsed.Hostname(), origin.Hostname()) && !s.contactLinksAllowed(raw, r) {
			return false
		}
	}
	path := parsed.Path
	prefix := normalizedBaseURL(s.baseURL(r))
	if prefix != "" && strings.HasPrefix(path, prefix+"/") {
		path = strings.TrimPrefix(path, prefix)
	}
	if strings.HasPrefix(path, "/api/") || path == "/server/contact" || path == "/server/security/report" || strings.HasPrefix(path, "/server/security/report/") || path == "/" {
		return false
	}
	routeContext := chi.NewRouteContext()
	if !s.router.Match(routeContext, http.MethodGet, path) {
		return false
	}
	switch {
	case strings.HasPrefix(path, "/timezones/utc/"):
		return s.tzService.GetByUTC(strings.TrimPrefix(path, "/timezones/utc/")) != nil
	case strings.HasPrefix(path, "/timezones/value/"):
		return s.tzService.GetByValue(strings.TrimPrefix(path, "/timezones/value/")) != nil
	case strings.HasPrefix(path, "/timezones/abbr/"):
		return len(s.tzService.GetByAbbr(strings.TrimPrefix(path, "/timezones/abbr/"))) > 0
	case strings.HasPrefix(path, "/timezones/offset/"):
		offset, err := strconv.ParseFloat(strings.TrimPrefix(path, "/timezones/offset/"), 64)
		return err == nil && len(s.tzService.GetByOffset(offset)) > 0
	case strings.HasPrefix(path, "/timezones/current/"):
		return s.tzService.GetByUTC(strings.TrimPrefix(path, "/timezones/current/")) != nil
	default:
		return true
	}
}
