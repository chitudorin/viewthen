package digest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	unsubscribeTokenDomain = "viewthen-digest-unsubscribe-v1:"
	unsubscribeTokenMaxAge = 365 * 24 * time.Hour
)

var (
	// ErrInvalidUnsubscribeToken indicates a missing, malformed, or tampered unsubscribe token.
	ErrInvalidUnsubscribeToken = errors.New("digest: invalid unsubscribe token")
	// ErrExpiredUnsubscribeToken indicates an unsubscribe token older than 365 days.
	ErrExpiredUnsubscribeToken = errors.New("digest: expired unsubscribe token")
)

// SignUnsubscribeToken creates a stateless HMAC-SHA256 signed unsubscribe token for userID.
func SignUnsubscribeToken(secret string, userID int64, now time.Time) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", errors.New("digest: session secret is required")
	}
	if userID <= 0 {
		return "", errors.New("digest: valid userID is required")
	}
	if now.IsZero() {
		now = time.Now()
	}

	payload := fmt.Sprintf("%d.%d", userID, now.UTC().Unix())
	mac := computeUnsubscribeMAC(secret, payload)
	return payload + "." + hex.EncodeToString(mac), nil
}

// VerifyUnsubscribeToken validates a signed unsubscribe token and returns the embedded userID.
func VerifyUnsubscribeToken(secret, token string, now time.Time) (int64, error) {
	if strings.TrimSpace(secret) == "" {
		return 0, ErrInvalidUnsubscribeToken
	}

	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return 0, ErrInvalidUnsubscribeToken
	}

	parts := strings.Split(trimmed, ".")
	if len(parts) != 3 {
		return 0, ErrInvalidUnsubscribeToken
	}

	userID, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || userID <= 0 {
		return 0, ErrInvalidUnsubscribeToken
	}

	ts, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || ts <= 0 {
		return 0, ErrInvalidUnsubscribeToken
	}

	sigBytes, err := hex.DecodeString(parts[2])
	if err != nil || len(sigBytes) != sha256.Size {
		return 0, ErrInvalidUnsubscribeToken
	}

	payload := parts[0] + "." + parts[1]
	expectedMAC := computeUnsubscribeMAC(secret, payload)
	if !hmac.Equal(sigBytes, expectedMAC) {
		return 0, ErrInvalidUnsubscribeToken
	}

	if now.IsZero() {
		now = time.Now()
	}
	issuedAt := time.Unix(ts, 0).UTC()
	if now.UTC().Sub(issuedAt) > unsubscribeTokenMaxAge {
		return 0, ErrExpiredUnsubscribeToken
	}

	return userID, nil
}

func computeUnsubscribeMAC(secret, payload string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(unsubscribeTokenDomain))
	_, _ = mac.Write([]byte(payload))
	return mac.Sum(nil)
}
