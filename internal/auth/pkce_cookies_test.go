package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestGenerateToken(t *testing.T) {
	if _, err := GenerateToken(0); err == nil {
		t.Fatal("GenerateToken(0) expected error, got nil")
	}
	if _, err := GenerateToken(-1); err == nil {
		t.Fatal("GenerateToken(-1) expected error, got nil")
	}

	t1, err := GenerateToken(32)
	if err != nil {
		t.Fatalf("GenerateToken(32) failed: %v", err)
	}
	t2, err := GenerateToken(32)
	if err != nil {
		t.Fatalf("GenerateToken(32) second call failed: %v", err)
	}
	if t1 == t2 {
		t.Fatal("expected distinct random tokens")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(t1)
	if err != nil {
		t.Fatalf("token is not valid base64url: %v", err)
	}
	if len(decoded) != 32 {
		t.Fatalf("decoded token len = %d, want 32", len(decoded))
	}
}

func TestGeneratePKCE(t *testing.T) {
	verifier, challenge, err := GeneratePKCE()
	if err != nil {
		t.Fatalf("GeneratePKCE() failed: %v", err)
	}
	if len(verifier) < 43 || len(verifier) > 128 {
		t.Fatalf("PKCE verifier length = %d, want [43, 128]", len(verifier))
	}

	sum := sha256.Sum256([]byte(verifier))
	wantChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if challenge != wantChallenge {
		t.Fatalf("challenge = %q, want %q", challenge, wantChallenge)
	}
}

func TestHashSessionToken(t *testing.T) {
	h1 := HashSessionToken("raw-token-abc")
	h2 := HashSessionToken("raw-token-abc")
	h3 := HashSessionToken("raw-token-xyz")

	if len(h1) != 64 {
		t.Fatalf("SHA-256 hex length = %d, want 64", len(h1))
	}
	if h1 != h2 {
		t.Fatal("HashSessionToken should be deterministic")
	}
	if h1 == h3 || h1 == "raw-token-abc" {
		t.Fatal("HashSessionToken should produce distinct digest")
	}
}

func TestSignedCookies(t *testing.T) {
	secret := "super-secret-signing-key"
	now := time.Unix(1700000000, 0)
	payload := `{"state":"abc.123","verifier":"xyz"}`

	signed, err := SignCookieValue(payload, secret, now)
	if err != nil {
		t.Fatalf("SignCookieValue failed: %v", err)
	}

	got, err := VerifyCookieValue(signed, secret, 10*time.Minute, now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("VerifyCookieValue failed: %v", err)
	}
	if got != payload {
		t.Fatalf("payload = %q, want %q", got, payload)
	}

	// Reject expired cookie.
	if _, err := VerifyCookieValue(signed, secret, 10*time.Minute, now.Add(10*time.Minute+time.Second)); !errors.Is(err, ErrExpiredCookie) {
		t.Fatalf("expected ErrExpiredCookie, got %v", err)
	}

	// Reject wrong secret.
	if _, err := VerifyCookieValue(signed, "wrong-secret", 10*time.Minute, now); !errors.Is(err, ErrInvalidCookie) {
		t.Fatalf("expected ErrInvalidCookie for wrong secret, got %v", err)
	}

	// Reject tampered payload or signature.
	parts := strings.Split(signed, ".")
	parts[0] = base64.RawURLEncoding.EncodeToString([]byte(`{"state":"evil"}`))
	tampered := strings.Join(parts, ".")
	if _, err := VerifyCookieValue(tampered, secret, 10*time.Minute, now); !errors.Is(err, ErrInvalidCookie) {
		t.Fatalf("expected ErrInvalidCookie for tampered payload, got %v", err)
	}

	if _, err := VerifyCookieValue("not-enough-parts", secret, 10*time.Minute, now); !errors.Is(err, ErrInvalidCookie) {
		t.Fatalf("expected ErrInvalidCookie for malformed value, got %v", err)
	}

	// Empty secret rejected.
	if _, err := SignCookieValue(payload, "", now); err == nil {
		t.Fatal("expected error for empty secret in SignCookieValue")
	}
	if _, err := VerifyCookieValue(signed, "", 10*time.Minute, now); err == nil {
		t.Fatal("expected error for empty secret in VerifyCookieValue")
	}
}
