package rss

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/chitudorin/viewthen/internal/entitlements"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/timeproj"
)

const rssFeedLimit = 100

// Store defines the read-only persistence queries needed to serve private Atom feeds.
type Store interface {
	GetUserByRSSToken(ctx context.Context, token string) (store.User, error)
	ListUserFeedVideos(ctx context.Context, q store.FeedQuery) ([]store.FeedVideo, error)
}

// HandlerConfig configures the private RSS HTTP handler.
type HandlerConfig struct {
	Store      Store
	AppBaseURL string
	Policy     entitlements.Policy
	Logger     *slog.Logger
	Now        func() time.Time
}

// Handler serves deterministic private Atom 1.0 feeds with strong ETag caching.
type Handler struct {
	store      Store
	appBaseURL string
	policy     entitlements.Policy
	logger     *slog.Logger
	now        func() time.Time
}

// NewHandler constructs a private RSS Handler.
func NewHandler(cfg HandlerConfig) *Handler {
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{
		store:      cfg.Store,
		appBaseURL: cfg.AppBaseURL,
		policy:     cfg.Policy,
		logger:     logger,
		now:        nowFn,
	}
}

// RegisterRoutes mounts the private RSS feed route on mux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /rss/{file}", h.ServeHTTP)
}

// ServeHTTP handles GET/HEAD /rss/{token}.xml strictly from Postgres with zero YouTube API calls.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		http.Error(w, "feed store unavailable", http.StatusServiceUnavailable)
		return
	}

	token, ok := parseRSSTokenFile(r.PathValue("file"))
	if !ok {
		http.NotFound(w, r)
		return
	}

	user, err := h.store.GetUserByRSSToken(r.Context(), token)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		h.logger.Error("rss get user failed", "err", err)
		http.Error(w, "failed to load feed", http.StatusInternalServerError)
		return
	}

	ent := entitlements.Resolve(r.Context(), h.policy, entitlements.UserInfo{
		ID:          user.ID,
		Email:       user.Email,
		DisplayName: user.DisplayName,
		Plan:        user.Plan,
	})
	if !ent.CanUseRSS {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.Error(w, ent.RSSDeniedMsg, http.StatusForbidden)
		return
	}

	now := h.now()
	loc := timeproj.ParseLocation(user.Timezone)
	projected := timeproj.ProjectSchedule(now, loc, user.ReplaySchedule())
	startUTC, endUTC := timeproj.FeedWindowForDate(projected)
	cap := ent.ChannelCap

	videos, err := h.store.ListUserFeedVideos(r.Context(), store.FeedQuery{
		UserID:     user.ID,
		StartUTC:   startUTC,
		EndUTC:     endUTC,
		ChannelCap: cap,
		Filter:     "all",
		Limit:      rssFeedLimit,
	})
	if err != nil {
		h.logger.Error("rss list feed videos failed", "user_id", user.ID, "err", err)
		http.Error(w, "failed to load feed videos", http.StatusInternalServerError)
		return
	}

	xmlBytes, err := BuildAtomFeed(FeedParams{
		User:     user,
		Year:     projected.Year,
		Location: loc,
		Now:      now,
		BaseURL:  h.appBaseURL,
		Videos:   videos,
	})
	if err != nil {
		h.logger.Error("rss build atom feed failed", "user_id", user.ID, "err", err)
		http.Error(w, "failed to render feed", http.StatusInternalServerError)
		return
	}

	sum := sha256.Sum256(xmlBytes)
	etag := fmt.Sprintf("\"%x\"", sum)

	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age=900")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")

	if matchIfNoneMatch(r.Header.Values("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(xmlBytes)
	}
}

func parseRSSTokenFile(file string) (string, bool) {
	if !strings.HasSuffix(file, ".xml") {
		return "", false
	}
	token := strings.TrimSuffix(file, ".xml")
	if token == "" {
		return "", false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		isAlphaNum := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !isAlphaNum {
			return "", false
		}
	}
	return token, true
}

// matchIfNoneMatch implements RFC 9110 §13.1.2 If-None-Match weak comparison against a strong ETag.
func matchIfNoneMatch(headerValues []string, strongETag string) bool {
	for _, raw := range headerValues {
		s := raw
		for len(s) > 0 {
			s = strings.TrimLeft(s, " \t,")
			if len(s) == 0 {
				break
			}
			if s[0] == '*' {
				rest := strings.TrimLeft(s[1:], " \t")
				if len(rest) == 0 || rest[0] == ',' {
					return true
				}
			}

			tag := s
			if strings.HasPrefix(tag, "W/") {
				tag = tag[2:]
			}
			if len(tag) > 0 && tag[0] == '"' {
				end := strings.IndexByte(tag[1:], '"')
				if end < 0 {
					break
				}
				candidate := tag[:end+2]
				if candidate == strongETag {
					return true
				}
				s = tag[end+2:]
				continue
			}

			// Unquoted malformed token: advance past next comma.
			if comma := strings.IndexByte(s, ','); comma >= 0 {
				s = s[comma+1:]
			} else {
				break
			}
		}
	}
	return false
}
