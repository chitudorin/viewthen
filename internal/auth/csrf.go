package auth

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	csrfCookieMaxAge = 30 * 24 * time.Hour
	maxCSRFFormBytes = 4 << 20 // 4 MiB
)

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
				if nonce == "" {
					if wantsJSON(r) {
						writeJSONError(w, http.StatusForbidden, "invalid CSRF token")
						return
					}
					http.Error(w, "forbidden: invalid CSRF token", http.StatusForbidden)
					return
				}
				valid, tooLarge := validateCSRFRequest(w, r, secret, nonce)
				if tooLarge {
					if wantsJSON(r) {
						writeJSONError(w, http.StatusRequestEntityTooLarge, "request body exceeds limit")
						return
					}
					http.Error(w, "request entity too large", http.StatusRequestEntityTooLarge)
					return
				}
				if !valid {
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

func validateCSRFRequest(w http.ResponseWriter, r *http.Request, secret, nonce string) (valid bool, tooLarge bool) {
	if secret == "" || nonce == "" {
		return false, false
	}

	got := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
	if got == "" {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxCSRFFormBytes)
		}
		ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
		if strings.HasPrefix(ct, "multipart/form-data") {
			if err := r.ParseMultipartForm(maxCSRFFormBytes); err != nil {
				var mbe *http.MaxBytesError
				if errors.As(err, &mbe) {
					return false, true
				}
			}
		} else if strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
			if err := r.ParseForm(); err != nil {
				var mbe *http.MaxBytesError
				if errors.As(err, &mbe) {
					return false, true
				}
			}
		}
		got = strings.TrimSpace(r.PostFormValue("csrf_token"))
	}
	if got == "" {
		return false, false
	}

	expected := computeCSRFToken(secret, csrfBindingKey(r), nonce)
	return hmac.Equal([]byte(got), []byte(expected)), false
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}
