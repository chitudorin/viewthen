package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/chitudorin/viewthen/internal/store"
)

const activityTouchInterval = time.Hour

type contextKey int

const (
	userContextKey contextKey = iota + 1
	sessionIDContextKey
	csrfNonceContextKey
)

// SessionStore is the subset of store.Store needed by session-loading middleware.
type SessionStore interface {
	GetSessionUser(ctx context.Context, sessionID string) (store.User, error)
	TouchUserActivity(ctx context.Context, userID int64) error
}

// WithUser returns a copy of ctx carrying user.
func WithUser(ctx context.Context, user store.User) context.Context {
	return context.WithValue(ctx, userContextKey, user)
}

// UserFromContext returns the authenticated user attached to ctx, if any.
func UserFromContext(ctx context.Context) (store.User, bool) {
	u, ok := ctx.Value(userContextKey).(store.User)
	return u, ok
}

func withSessionID(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, sessionIDContextKey, sessionID)
}

// SessionIDFromContext returns the hashed session ID attached to ctx, if any.
func SessionIDFromContext(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(sessionIDContextKey).(string)
	return id, ok && id != ""
}

// LoadSession loads the user for a valid vt_session cookie into the request context
// and throttles TouchUserActivity updates to once per hour.
func LoadSession(sessions SessionStore) func(http.Handler) http.Handler {
	return LoadSessionWithLogger(sessions, nil)
}

// LoadSessionWithLogger behaves like LoadSession and logs unexpected store errors to logger.
func LoadSessionWithLogger(sessions SessionStore, logger *slog.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if sessions == nil {
				next.ServeHTTP(w, r)
				return
			}

			cookie, err := r.Cookie(SessionCookieName)
			if err != nil || strings.TrimSpace(cookie.Value) == "" {
				next.ServeHTTP(w, r)
				return
			}

			sessionID := HashSessionToken(cookie.Value)
			user, err := sessions.GetSessionUser(r.Context(), sessionID)
			if err != nil {
				if !errors.Is(err, store.ErrNotFound) {
					logger.Error("load session failed", "err", err)
				}
				next.ServeHTTP(w, r)
				return
			}

			if time.Since(user.LastActiveAt) > activityTouchInterval {
				if err := sessions.TouchUserActivity(r.Context(), user.ID); err != nil {
					logger.Warn("touch user activity failed", "user_id", user.ID, "err", err)
				}
			}

			ctx := WithUser(r.Context(), user)
			ctx = withSessionID(ctx, sessionID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireAuth blocks unauthenticated requests with 401 JSON for API/JSON clients
// or a 303 See Other redirect to "/" for browser requests.
func RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := UserFromContext(r.Context()); ok {
			next.ServeHTTP(w, r)
			return
		}

		if wantsJSON(r) {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
}

// MeResponse represents the public profile fields returned by GET /auth/me.
type MeResponse struct {
	ID           int64  `json:"id"`
	Email        string `json:"email"`
	DisplayName  string `json:"display_name"`
	AvatarURL    string `json:"avatar_url"`
	Plan         string `json:"plan"`
	SelectedYear int16  `json:"selected_year"`
	Timezone     string `json:"timezone"`
}

// HandleMe serves GET /auth/me with the authenticated user's safe profile JSON.
func HandleMe(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	writeJSON(w, http.StatusOK, MeResponse{
		ID:           user.ID,
		Email:        user.Email,
		DisplayName:  user.DisplayName,
		AvatarURL:    user.AvatarURL,
		Plan:         user.Plan,
		SelectedYear: user.SelectedYear,
		Timezone:     user.Timezone,
	})
}

func wantsJSON(r *http.Request) bool {
	if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
		return true
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	return strings.Contains(accept, "application/json")
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
	}{
		Error: msg,
	})
}
