package database

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTokenOwnerLifecycle(t *testing.T) {
	store := openOperatorTestStore(t)
	ctx := context.Background()
	owner := TokenIssue{ID: "owner-token", OwnerID: "owner-lifecycle", Kind: "primary", Hash: "primary-hash", Prefix: "own_Primary", Last4: "mary", Encrypted: "cipher-primary"}
	if err := store.CreateOwnerPrimary(ctx, owner, "test"); err != nil {
		t.Fatal(err)
	}
	identity, err := store.AuthenticateToken(ctx, owner.Hash)
	if err != nil || identity.OwnerID != owner.OwnerID || identity.Kind != "primary" {
		t.Fatalf("AuthenticateToken = %+v, %v", identity, err)
	}
	if err := store.FlushTokenUsage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RestorePrimaryToken(ctx, owner.Hash, "test"); err != nil {
		t.Fatal(err)
	}
	linkedName := "automation"
	linked := TokenIssue{ID: "linked-token", OwnerID: owner.OwnerID, Kind: "linked", Name: &linkedName, Hash: "linked-hash", Prefix: "lnk_Automation", Last4: "tion", Encrypted: "cipher-linked"}
	if err := store.CreateLinkedToken(ctx, linked, 1, "test"); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateLinkedToken(ctx, TokenIssue{ID: "linked-overflow", OwnerID: owner.OwnerID, Kind: "linked", Name: ptrString("second"), Hash: "second-hash", Encrypted: "cipher"}, 1, "test"); !errors.Is(err, ErrTokenLimit) {
		t.Fatalf("token limit error = %v", err)
	}
	if err := store.CreateLinkedToken(ctx, TokenIssue{ID: "linked-duplicate", OwnerID: owner.OwnerID, Kind: "linked", Name: &linkedName, Hash: "duplicate-hash", Encrypted: "cipher"}, 2, "test"); !errors.Is(err, ErrTokenNameConflict) {
		t.Fatalf("duplicate name error = %v", err)
	}
	if hash, err := store.TokenHash(ctx, owner.OwnerID, linked.ID); err != nil || hash != linked.Hash {
		t.Fatalf("TokenHash = %q, %v", hash, err)
	}
	if _, _, err := store.RevealToken(ctx, owner.OwnerID, linked.ID, "primary", "test"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("wrong-kind reveal error = %v", err)
	}
	if _, ciphertext, err := store.RevealToken(ctx, owner.OwnerID, linked.ID, "linked", "test"); err != nil || ciphertext != linked.Encrypted {
		t.Fatalf("RevealToken ciphertext = %q, %v", ciphertext, err)
	}
	newName := "automation-renamed"
	expires := time.Now().Add(time.Hour).Unix()
	expiresValue := &expires
	if err := store.UpdateLinkedToken(ctx, owner.OwnerID, linked.ID, &newName, &expiresValue); err != nil {
		t.Fatal(err)
	}
	if err := store.RotateToken(ctx, owner.OwnerID, linked.ID, TokenIssue{OwnerID: owner.OwnerID, Kind: "linked", Hash: "rotated-hash", Prefix: "lnk_Rotated", Last4: "ated", Encrypted: "cipher-rotated"}, linked.Hash, "test"); err != nil {
		t.Fatal(err)
	}
	if err := store.RotateToken(ctx, owner.OwnerID, linked.ID, TokenIssue{OwnerID: owner.OwnerID, Kind: "linked", Hash: "bad", Prefix: "bad", Encrypted: "bad"}, "wrong-hash", "test"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("wrong rotation hash error = %v", err)
	}
	if _, linkedCount, err := store.TokenCount(ctx, owner.OwnerID); err != nil || linkedCount != 1 {
		t.Fatalf("TokenCount = %d, %v", linkedCount, err)
	}
	if !VerifyTokenHash("same", "same") || VerifyTokenHash("same", "different") {
		t.Fatal("token hash comparison is incorrect")
	}
	if err := store.RevokeLinkedToken(ctx, owner.OwnerID, linked.ID, "retired", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AuthenticateToken(ctx, "rotated-hash"); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("revoked token authentication error = %v", err)
	}
	if _, _, err := store.RevokeOwner(ctx, owner.OwnerID, "test", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AuthenticateToken(ctx, owner.Hash); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("deleted owner token authentication error = %v", err)
	}
}

func TestCheckTokenDoesNotRecordUsage(t *testing.T) {
	store := openOperatorTestStore(t)
	ctx := context.Background()
	issue := TokenIssue{ID: "check-token", OwnerID: "check-owner", Kind: "primary", Hash: "check-hash", Prefix: "own_Check", Encrypted: "cipher"}
	if err := store.CreateOwnerPrimary(ctx, issue, "test"); err != nil {
		t.Fatal(err)
	}
	identity, err := store.CheckToken(ctx, issue.Hash)
	if err != nil || identity.OwnerID != issue.OwnerID || identity.Kind != issue.Kind {
		t.Fatalf("CheckToken() = %+v, %v", identity, err)
	}
	if identity.LastUsedAt != nil {
		t.Fatalf("CheckToken() changed usage metadata: %+v", identity.LastUsedAt)
	}
	if err := store.FlushTokenUsage(ctx); err != nil {
		t.Fatal(err)
	}
	identity, err = store.CheckToken(ctx, issue.Hash)
	if err != nil || identity.LastUsedAt != nil {
		t.Fatalf("CheckToken() after flush = %+v, %v", identity, err)
	}
}

func TestSecurityMetadataAndOperationCooldown(t *testing.T) {
	store := openOperatorTestStore(t)
	ctx := context.Background()
	if _, err := store.GetSecurityPGPMetadata(ctx); !errors.Is(err, ErrSecurityPGPMetadataUnavailable) {
		t.Fatalf("missing metadata error = %v", err)
	}
	metadata := SecurityPGPMetadata{Fingerprint: strings.Repeat("a", 40), CreatedAt: "2026-01-01T00:00:00Z", ExpiresAt: "2027-01-01T00:00:00Z"}
	if err := store.SetSecurityPGPMetadata(ctx, SecurityPGPMetadata{}); err == nil {
		t.Fatal("invalid metadata accepted")
	}
	if err := store.SetSecurityPGPMetadata(ctx, metadata); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.GetSecurityPGPMetadata(ctx)
	if err != nil || loaded.Fingerprint != metadata.Fingerprint || loaded.KeyserversPublished != "[]" {
		t.Fatalf("metadata = %+v, %v", loaded, err)
	}
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	if err := store.ReserveSecurityOperation(ctx, "operator", "pgp.rotate", now, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := store.ReserveSecurityOperation(ctx, "operator", "pgp.rotate", now.Add(30*time.Minute), time.Hour); !errors.Is(err, ErrSecurityOperationRateLimited) {
		t.Fatalf("cooldown error = %v", err)
	}
	if err := store.ReserveSecurityOperation(ctx, "operator", "pgp.rotate", now.Add(2*time.Hour), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := store.ReserveSecurityOperation(ctx, "", "", now, 0); err == nil {
		t.Fatal("invalid reservation accepted")
	}
	if err := store.RecordSecurityAuditEvent(ctx, "key.rotated", "key", "fingerprint", "127.0.0.1", map[string]string{"scope": "test"}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordSecurityAuditEvent(ctx, "", "", "", "", nil); err == nil {
		t.Fatal("invalid security audit accepted")
	}
	if err := store.MarkSecurityPGPRevoked(ctx); err != nil {
		t.Fatal(err)
	}
	loaded, err = store.GetSecurityPGPMetadata(ctx)
	if err != nil || !loaded.Revoked {
		t.Fatalf("revoked metadata = %+v, %v", loaded, err)
	}
}

func ptrString(value string) *string { return &value }
