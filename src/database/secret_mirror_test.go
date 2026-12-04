package database

import "testing"

func TestGetSecretDecryptsValueFromDegradedMirror(t *testing.T) {
	engine, _, ctx := newTestMirror(t)
	engine.MarkDegraded(nil)
	store := &Store{mirror: engine, driver: "libsql"}
	value, err := store.GetSecret(ctx, "csrf_token_secret")
	if err != nil {
		t.Fatalf("GetSecret() error = %v", err)
	}
	if value != "plaintext-secret" {
		t.Fatalf("GetSecret() = %q, want plaintext secret", value)
	}
}
