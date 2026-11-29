package database

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAutomaticSecretRotationHonorsGraceAndAge(t *testing.T) {
	store := openOperatorTestStore(t)
	ctx := context.Background()
	previous, err := store.GetSecret(ctx, "cookie_signing_key")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rotated, err := store.RotateAutomaticSecret(ctx, "cookie_signing_key", 90*24*time.Hour, 7*24*time.Hour, false, now.Add(89*24*time.Hour))
	if err != nil || rotated {
		t.Fatalf("early cookie key rotation = %t, %v", rotated, err)
	}
	rotated, err = store.RotateAutomaticSecret(ctx, "cookie_signing_key", 90*24*time.Hour, 7*24*time.Hour, false, now.Add(91*24*time.Hour))
	if err != nil || !rotated {
		t.Fatalf("due cookie key rotation = %t, %v", rotated, err)
	}
	current, err := store.GetSecret(ctx, "cookie_signing_key")
	if err != nil || current == previous {
		t.Fatalf("rotated cookie key = %q, previous %q, %v", current, previous, err)
	}
	grace, err := store.GetSecret(ctx, "cookie_signing_key_previous")
	if err != nil || grace != previous {
		t.Fatalf("cookie grace key = %q, want prior key, error %v", grace, err)
	}
	until, err := store.GetSecret(ctx, "cookie_signing_key_previous_until")
	if err != nil {
		t.Fatal(err)
	}
	expires, err := time.Parse(time.RFC3339, until)
	if err != nil || !expires.Equal(now.Add(98*24*time.Hour).Truncate(time.Second)) {
		t.Fatalf("cookie grace expiry = %q, %v", until, err)
	}
	if err := store.CleanupAutomaticSecretGrace(ctx, now.Add(97*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if value, err := store.GetSecret(ctx, "cookie_signing_key_previous"); err != nil || value != previous {
		t.Fatalf("cookie grace was retired early: %q, %v", value, err)
	}
	if err := store.CleanupAutomaticSecretGrace(ctx, expires); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetSecret(ctx, "cookie_signing_key_previous"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("expired cookie grace key error = %v, want missing", err)
	}
}

func TestAutomaticCSRFSecretRotationHasNoGraceKey(t *testing.T) {
	store := openOperatorTestStore(t)
	ctx := context.Background()
	previous, err := store.GetSecret(ctx, "csrf_token_secret")
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := store.RotateAutomaticSecret(ctx, "csrf_token_secret", 180*24*time.Hour, 0, true, time.Now().UTC())
	if err != nil || !rotated {
		t.Fatalf("forced CSRF rotation = %t, %v", rotated, err)
	}
	current, err := store.GetSecret(ctx, "csrf_token_secret")
	if err != nil || current == previous {
		t.Fatalf("rotated CSRF secret = %q, previous %q, %v", current, previous, err)
	}
	if _, err := store.GetSecret(ctx, "csrf_token_secret_previous"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("unexpected CSRF grace key: %v", err)
	}
	if _, err := store.RotateAutomaticSecret(ctx, "installation_secret", time.Hour, 0, false, time.Now()); err == nil {
		t.Fatal("unsupported secret rotation was accepted")
	}
}
