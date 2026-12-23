package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/apimgr/timezones/src/database"
)

func TestGeneralContactAPIReviewAndHoneypotConfirmation(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	ctx := context.Background()
	root := clientUpdateTempDir(t)
	store, err := database.Open(ctx, database.Options{Driver: "sqlite", Path: filepath.Join(root, "general-contact.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := newTestServer(t)
	server.SetDatabase(store)
	pages := server.config.Values["server"].(map[string]any)["pages"].(map[string]any)
	contact := pages["contact"].(map[string]any)
	contact["antispam"] = map[string]any{"min_fill_seconds": 0, "review_min_seconds": 0}

	formToken, captchaID, captchaAnswer := generalContactChallenge(t, server)

	submission := securitySubmission{
		Type: "abuse", Name: "Reporter", Email: "reporter@example.org", Subject: "Abuse report",
		Message: "Please review this report.", ReportedURL: "https://example.com/timezones",
		Reason: "other", FormToken: formToken, CaptchaID: captchaID,
		CaptchaAnswer: captchaAnswer, Website: "honeypot-filled",
	}
	first := postGeneralContactAPI(t, server, submission)
	if first.Code != http.StatusOK {
		t.Fatalf("contact review API status = %d: %s", first.Code, first.Body)
	}
	review := tokenAPIObject(t, first)
	reviewToken, _ := review["review_token"].(string)
	if reviewToken == "" || review["confirm_after_seconds"] == nil || review["review"] == nil {
		t.Fatalf("contact review response = %#v", review)
	}

	submission.Step, submission.ReviewToken, submission.Confirmed = "confirm", reviewToken, true
	confirmed := postGeneralContactAPI(t, server, submission)
	if confirmed.Code != http.StatusOK {
		t.Fatalf("honeypot confirmation status = %d: %s", confirmed.Code, confirmed.Body)
	}
	if submitted := tokenAPIObject(t, confirmed)["submitted"]; submitted != true {
		t.Fatalf("honeypot confirmation response = %#v", tokenAPIObject(t, confirmed))
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	message := make(chan string, 1)
	serverDone := make(chan error, 1)
	go serveSecurityTestSMTP(listener, message, serverDone)
	serverValues := server.config.Values["server"].(map[string]any)
	notifications := serverValues["notifications"].(map[string]any)
	email := notifications["email"].(map[string]any)
	smtp := email["smtp"].(map[string]any)
	smtp["host"], smtp["port"], smtp["tls"] = "127.0.0.1", listener.Addr().(*net.TCPAddr).Port, "none"
	from := email["from"].(map[string]any)
	from["name"], from["email"] = "Timezones", "no-reply@example.test"
	recipients := serverValues["contact"].(map[string]any)
	abuse := recipients["abuse"].(map[string]any)
	abuse["email"] = "abuse@example.test"

	formToken, captchaID, captchaAnswer = generalContactChallenge(t, server)
	submission.Subject, submission.Message = "Accepted abuse report", "This report should arrive once."
	submission.FormToken, submission.CaptchaID, submission.CaptchaAnswer, submission.Website = formToken, captchaID, captchaAnswer, ""
	submission.Step, submission.ReviewToken, submission.Confirmed = "", "", false
	first = postGeneralContactAPI(t, server, submission)
	if first.Code != http.StatusOK {
		t.Fatalf("normal contact review API status = %d: %s", first.Code, first.Body)
	}
	reviewToken, _ = tokenAPIObject(t, first)["review_token"].(string)
	submission.Step, submission.ReviewToken, submission.Confirmed = "confirm", reviewToken, true
	confirmed = postGeneralContactAPI(t, server, submission)
	if confirmed.Code != http.StatusOK {
		t.Fatalf("normal contact confirmation status = %d: %s", confirmed.Code, confirmed.Body)
	}
	if err := <-serverDone; err != nil {
		t.Fatalf("contact SMTP server: %v", err)
	}
	sent := <-message
	for _, expected := range []string{`From: "Timezones" <no-reply@example.test>`, "To: <abuse@example.test>", "Reply-To: <reporter@example.org>", "Accepted abuse report", "This report should arrive once."} {
		if !strings.Contains(sent, expected) {
			t.Errorf("contact email missing %q from %q", expected, sent)
		}
	}
	if strings.Contains(sent, "localhost") {
		t.Fatal("contact email exposed localhost in its headers")
	}
}

func generalContactChallenge(t *testing.T, server *Server) (string, string, string) {
	t.Helper()
	get := httptest.NewRequest(http.MethodGet, "/api/v1/server/contact", nil)
	get.Header.Set("Accept", "application/json")
	getResponse := httptest.NewRecorder()
	serveTestRequest(server, getResponse, get)
	if getResponse.Code != http.StatusOK {
		t.Fatalf("contact form API status = %d: %s", getResponse.Code, getResponse.Body)
	}
	form := tokenAPIObject(t, getResponse)
	formToken, _ := form["form_token"].(string)
	captcha, _ := form["captcha"].(map[string]any)
	captchaID, _ := captcha["captcha_id"].(string)
	question, _ := captcha["question"].(string)
	if formToken == "" || captchaID == "" || question == "" {
		t.Fatalf("contact form security fields = %#v", form)
	}
	parts := strings.Fields(question)
	if len(parts) != 3 {
		t.Fatalf("simple captcha question = %q", question)
	}
	left, leftErr := strconv.Atoi(parts[0])
	right, rightErr := strconv.Atoi(parts[2])
	if leftErr != nil || rightErr != nil {
		t.Fatalf("simple captcha question = %q", question)
	}
	answer := left + right
	if parts[1] == "-" {
		answer = left - right
	}
	return formToken, captchaID, strconv.Itoa(answer)
}

func postGeneralContactAPI(t *testing.T, server *Server, submission securitySubmission) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(submission)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/contact", strings.NewReader(string(body)))
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = "192.0.2.81:1234"
	response := httptest.NewRecorder()
	serveTestRequest(server, response, request)
	return response
}
