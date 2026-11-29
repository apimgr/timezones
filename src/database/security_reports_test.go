package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

func TestSecurityReportStatusTokenIsOneUsePerUTCDay(t *testing.T) {
	store := openOperatorTestStore(t)
	ctx := context.Background()
	if err := store.InsertSecurityReport(ctx, "sec_0123456789abcdef", 12, "high", "API", []byte("encrypted-body"), "aes-256-gcm", []byte("encrypted-contact"), "anon", nil, false, securityStatusHash("status-secret")); err != nil {
		t.Fatalf("InsertSecurityReport() error = %v", err)
	}
	status, err := store.GetSecurityReportStatus(ctx, "sec_0123456789abcdef", securityStatusHash("status-secret"), "2026-11-24")
	if err != nil {
		t.Fatalf("GetSecurityReportStatus() error = %v", err)
	}
	if status.Status != "received" || status.Severity != "high" || status.ResearcherComment != "" {
		t.Fatalf("status = %#v", status)
	}
	if _, err := store.GetSecurityReportStatus(ctx, "sec_0123456789abcdef", securityStatusHash("status-secret"), "2026-11-24"); !errors.Is(err, ErrSecurityReportUnavailable) {
		t.Fatalf("reused daily token error = %v, want unavailable", err)
	}
	if _, err := store.GetSecurityReportStatus(ctx, "sec_0123456789abcdef", securityStatusHash("wrong-secret"), "2026-11-25"); !errors.Is(err, ErrSecurityReportUnavailable) {
		t.Fatalf("invalid token error = %v, want unavailable", err)
	}
	if _, err := store.GetSecurityReportStatus(ctx, "sec_0123456789abcdef", securityStatusHash("status-secret"), "2026-11-25"); err != nil {
		t.Fatalf("next-day token use error = %v", err)
	}
}

func TestCaptchaChallengeIsSingleUseAndDeletesWrongAnswers(t *testing.T) {
	store := openOperatorTestStore(t)
	ctx := context.Background()
	expires := time.Now().Add(10 * time.Minute).Unix()
	answer := securityStatusHash("42")
	if err := store.CreateCaptchaChallenge(ctx, "captcha_0123456789abcdef", answer, expires); err != nil {
		t.Fatalf("CreateCaptchaChallenge() error = %v", err)
	}
	if err := store.ConsumeCaptchaChallenge(ctx, "captcha_0123456789abcdef", securityStatusHash("43"), time.Now().Unix()); !errors.Is(err, ErrCaptchaUnavailable) {
		t.Fatalf("wrong answer error = %v, want unavailable", err)
	}
	if err := store.ConsumeCaptchaChallenge(ctx, "captcha_0123456789abcdef", answer, time.Now().Unix()); !errors.Is(err, ErrCaptchaUnavailable) {
		t.Fatalf("reused challenge error = %v, want unavailable", err)
	}
	if err := store.CreateCaptchaChallenge(ctx, "captcha_fedcba9876543210", answer, expires); err != nil {
		t.Fatalf("CreateCaptchaChallenge() second error = %v", err)
	}
	if err := store.ConsumeCaptchaChallenge(ctx, "captcha_fedcba9876543210", answer, time.Now().Unix()); err != nil {
		t.Fatalf("valid answer error = %v", err)
	}
}

func TestSecurityReportSecretAndThanks(t *testing.T) {
	store := openOperatorTestStore(t)
	secret, err := store.GetSecret(context.Background(), "installation_secret")
	if err != nil || secret == "" {
		t.Fatalf("GetSecret() = %q, %v", secret, err)
	}
	entries, err := store.ListSecurityThanks(context.Background())
	if err != nil || len(entries) != 0 {
		t.Fatalf("ListSecurityThanks() = %#v, %v", entries, err)
	}
}

func TestSecurityReportDisclosureLifecycleAndThanks(t *testing.T) {
	store := openOperatorTestStore(t)
	ctx := context.Background()
	if err := store.InsertSecurityReport(ctx, "sec_1111111111111111", 12, "high", "API", []byte("encrypted-body"), "aes-256-gcm", []byte("encrypted-contact"), "anon", nil, false, securityStatusHash("status-secret")); err != nil {
		t.Fatalf("InsertSecurityReport() error = %v", err)
	}
	for _, status := range []string{"triaged", "confirmed", "patching", "disclosed"} {
		if _, _, err := store.UpdateSecurityReport(ctx, "sec_1111111111111111", &status, nil, nil, nil); err != nil {
			t.Fatalf("UpdateSecurityReport(%q) error = %v", status, err)
		}
	}
	backward := "confirmed"
	if _, _, err := store.UpdateSecurityReport(ctx, "sec_1111111111111111", &backward, nil, nil, nil); err == nil {
		t.Fatal("backward security report transition unexpectedly succeeded")
	}
	entries, err := store.ListSecurityThanks(ctx)
	if err != nil || len(entries) != 1 || entries[0].Credit != "Anonymous Researcher #1" || entries[0].Severity != "high" {
		t.Fatalf("ListSecurityThanks() = %#v, %v", entries, err)
	}
	if _, _, err := store.UpdateSecurityReport(ctx, "sec_1111111111111111", nil, nil, nil, nil); err != nil {
		t.Fatalf("idempotent disclosed update error = %v", err)
	}
	entries, err = store.ListSecurityThanks(ctx)
	if err != nil || len(entries) != 1 {
		t.Fatalf("idempotent thanks entries = %#v, %v", entries, err)
	}
}

func securityStatusHash(value string) string {
	hash := sha256.Sum256([]byte(value))
	return hex.EncodeToString(hash[:])
}
