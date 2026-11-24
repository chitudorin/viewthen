package auth

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
)

const csrfCookieMaxAge = 30 * 24 * time.Hour

// CSRFMiddleware ensures a vt_csrf cookie is present and validates HMAC-SHA256 CSRF tokens
// on mutating HTTP methods (POST, PUT, PATCH, DELETE), except exact path /digest/unsubscribe.
func CSRFMiddleware(secret string, cookieSecure bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nonce := ""
			if c, err := r.Cookie(CSRFCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
				nonce = c.Value
			}

			if isMutatingMethod(r.Method) && r.URL.Path != "/digest/unsubscribe" {
				if nonce == "" || !validateCSRFRequest(r, secret, nonce) {
					if wantsJSON(r) {
						writeJSONError(w, http.StatusForbidden, "invalid CSRF token")
						return
					}
					http.Error(w, "forbidden: invalid CSRF token", http.StatusForbidden)
					return
				}
			}

			if nonce == "" {
				generated, err := GenerateToken(32)
				if err != nil {
					http.Error(w, "internal server error", http.StatusInternalServerError)
					return
				}
				nonce = generated
				http.SetCookie(w, &http.Cookie{
					Name:     CSRFCookieName,
					Value:    nonce,
					Path:     "/",
					MaxAge:   int(csrfCookieMaxAge.Seconds()),
					HttpOnly: true,
					SameSite: http.SameSiteLaxMode,
					Secure:   cookieSecure,
				})
			}

			ctx := context.WithValue(r.Context(), csrfNonceContextKey, nonce)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// CSRFToken computes the HMAC-SHA256 CSRF token bound to the current session ID (or "anon")
// and the request's vt_csrf cookie nonce.
func CSRFToken(r *http.Request, secret string) string {
	nonce := csrfNonceFromRequest(r)
	binding := csrfBindingKey(r)
	return computeCSRFToken(secret, binding, nonce)
}

func csrfNonceFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	if v, ok := r.Context().Value(csrfNonceContextKey).(string); ok && v != "" {
		return v
	}
	if c, err := r.Cookie(CSRFCookieName); err == nil {
		return c.Value
	}
	return ""
}

func csrfBindingKey(r *http.Request) string {
	if r != nil {
		if sessionID, ok := SessionIDFromContext(r.Context()); ok {
			return sessionID
		}
	}
	return "anon"
}

func computeCSRFToken(secret, binding, nonce string) string {
	mac := computeHMAC([]byte(binding+":"+nonce), []byte(secret))
	return hex.EncodeToString(mac)
}

func validateCSRFRequest(r *http.Request, secret, nonce string) bool {
	if secret == "" || nonce == "" {
		return false
	}

	got := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
	if got == "" {
		got = strings.TrimSpace(r.PostFormValue("csrf_token"))
	}
	if got == "" {
		return false
	}

	expected := computeCSRFToken(secret, csrfBindingKey(r), nonce)
	return hmac.Equal([]byte(got), []byte(expected))
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}
