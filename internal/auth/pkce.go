// Package auth implements ViewThen authentication, session loading, CSRF protection, and OAuth2 handlers.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
)

// GenerateToken returns a cryptographically random base64url-encoded string from numBytes random bytes.
func GenerateToken(numBytes int) (string, error) {
	if numBytes <= 0 {
		return "", errors.New("auth: token byte length must be positive")
	}
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("auth: generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// GeneratePKCE generates a PKCE code verifier and its corresponding S256 code challenge.
func GeneratePKCE() (verifier, challenge string, err error) {
	verifier, err = GenerateToken(32)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

// HashSessionToken returns the lowercase hex-encoded SHA-256 hash of a raw session token.
func HashSessionToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}
