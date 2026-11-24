package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// SessionCookieName is the HTTP cookie holding the raw session token.
	SessionCookieName = "vt_session"
	// OAuthCookieName is the HMAC-signed cookie holding transient OAuth state and PKCE verifier.
	OAuthCookieName = "vt_oauth"
	// CSRFCookieName is the HTTP-only cookie used to bind anonymous CSRF tokens.
	CSRFCookieName = "vt_csrf"
)

var (
	// ErrInvalidCookie indicates a malformed or tampered signed cookie value.
	ErrInvalidCookie = errors.New("auth: invalid signed cookie")
	// ErrExpiredCookie indicates a signed cookie has exceeded its maximum age.
	ErrExpiredCookie = errors.New("auth: expired signed cookie")
)

// SignCookieValue encodes payload with a timestamp and signs it using HMAC-SHA256.
func SignCookieValue(payload, secret string, now time.Time) (string, error) {
	if secret == "" {
		return "", errors.New("auth: cookie signing secret is required")
	}
	if now.IsZero() {
		now = time.Now()
	}

	encodedPayload := base64.RawURLEncoding.EncodeToString([]byte(payload))
	ts := strconv.FormatInt(now.UnixNano(), 10)
	msg := encodedPayload + "." + ts
	sig := computeHMAC([]byte(msg), []byte(secret))
	return msg + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// VerifyCookieValue verifies an HMAC-SHA256 signed cookie value and checks its maxAge against now.
func VerifyCookieValue(signed, secret string, maxAge time.Duration, now time.Time) (string, error) {
	if secret == "" {
		return "", errors.New("auth: cookie signing secret is required")
	}
	if now.IsZero() {
		now = time.Now()
	}

	parts := strings.Split(signed, ".")
	if len(parts) != 3 {
		return "", ErrInvalidCookie
	}

	encodedPayload, tsStr, sigStr := parts[0], parts[1], parts[2]
	gotSig, err := base64.RawURLEncoding.DecodeString(sigStr)
	if err != nil {
		return "", ErrInvalidCookie
	}

	msg := encodedPayload + "." + tsStr
	wantSig := computeHMAC([]byte(msg), []byte(secret))
	if !hmac.Equal(gotSig, wantSig) {
		return "", ErrInvalidCookie
	}

	tsNano, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return "", ErrInvalidCookie
	}
	issuedAt := time.Unix(0, tsNano)
	if maxAge > 0 && now.Sub(issuedAt) > maxAge {
		return "", ErrExpiredCookie
	}

	rawPayload, err := base64.RawURLEncoding.DecodeString(encodedPayload)
	if err != nil {
		return "", fmt.Errorf("%w: decode payload: %v", ErrInvalidCookie, err)
	}
	return string(rawPayload), nil
}

func computeHMAC(msg, secret []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(msg)
	return mac.Sum(nil)
}
