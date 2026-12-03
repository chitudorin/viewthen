package digest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/discovery"
	"github.com/chitudorin/viewthen/internal/entitlements"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/timeproj"
)

const (
	maxDailySamplesPerUser  = 3
	maxUnsubscribeBodyBytes = 8 << 10
	fallbackPreviewNotice   = "Showing uploads from the past 7 projected days (none recorded for today yet)."
)

// HandlerConfig configures HTTPHandler for preview, sample send, and unsubscribe endpoints.
type HandlerConfig struct {
	Store         Store
	Discovery     DiscoveryProvider
	Mailer        Mailer
	AppBaseURL    string
	SessionSecret string
	Policy        entitlements.Policy
	Logger        *slog.Logger
	Now           func() time.Time
}

// HTTPHandler serves /digest/preview, /digest/sample, and GET/POST /digest/unsubscribe.
type HTTPHandler struct {
	store         Store
	discovery     DiscoveryProvider
	mailer        Mailer
	appBaseURL    string
	sessionSecret string
	policy        entitlements.Policy
	logger        *slog.Logger
	now           func() time.Time
}

var (
	previewModalTemplate = template.Must(template.New("digest_preview_modal").Parse(previewModalSource))
	unsubscribeTemplate  = template.Must(template.New("digest_unsubscribe").Parse(unsubscribePageSource))
)

// NewHTTPHandler constructs a digest HTTPHandler.
func NewHTTPHandler(cfg HandlerConfig) *HTTPHandler {
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &HTTPHandler{
		store:         cfg.Store,
		discovery:     cfg.Discovery,
		mailer:        cfg.Mailer,
		appBaseURL:    strings.TrimRight(strings.TrimSpace(cfg.AppBaseURL), "/"),
		sessionSecret: cfg.SessionSecret,
		policy:        cfg.Policy,
		logger:        logger,
		now:           nowFn,
	}
}

// RegisterRoutes mounts digest preview, sample send, and unsubscribe routes on mux.
func (h *HTTPHandler) RegisterRoutes(mux *http.ServeMux, requireAuth func(http.Handler) http.Handler) {
	if requireAuth == nil {
		requireAuth = func(next http.Handler) http.Handler { return next }
	}
	mux.Handle("GET /digest/preview", requireAuth(http.HandlerFunc(h.HandlePreview)))
	mux.Handle("POST /digest/sample", requireAuth(http.HandlerFunc(h.HandleSample)))
	mux.HandleFunc("GET /digest/unsubscribe", h.HandleUnsubscribeGet)
	mux.HandleFunc("POST /digest/unsubscribe", h.HandleUnsubscribePost)
}

// HandlePreview renders the user's 2013 daily digest preview without recording discovery
// impressions or sending email.
func (h *HTTPHandler) HandlePreview(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h == nil || h.store == nil {
		http.Error(w, "store unavailable", http.StatusServiceUnavailable)
		return
	}

	rendered, _, err := h.buildUserDigest(r.Context(), user, false)
	if err != nil {
		http.Error(w, "failed to render digest preview", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	if r.URL.Query().Get("modal") == "1" {
		var buf bytes.Buffer
		if err := previewModalTemplate.Execute(&buf, struct {
			HTMLBody string
		}{
			HTMLBody: rendered.HTMLBody,
		}); err != nil {
			http.Error(w, "failed to render preview modal", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(buf.Bytes())
		return
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(rendered.HTMLBody))
}

// HandleSample sends an immediate sample digest email to the authenticated user
// (capped at 3 sent samples per user per local day).
func (h *HTTPHandler) HandleSample(w http.ResponseWriter, r *http.Request) {
	wantsJSON := requestWantsJSON(r)
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeHandlerError(w, wantsJSON, http.StatusUnauthorized, "unauthorized")
		return
	}
	if h == nil || h.store == nil {
		writeHandlerError(w, wantsJSON, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	if h.mailer == nil {
		writeHandlerError(w, wantsJSON, http.StatusServiceUnavailable, "email delivery is not configured")
		return
	}

	now := h.now()
	loc := timeproj.ParseLocation(user.Timezone)
	userNow := now.In(loc)
	localDate := time.Date(userNow.Year(), userNow.Month(), userNow.Day(), 0, 0, 0, 0, time.UTC)

	count, err := h.store.CountUserSamplesOnDate(r.Context(), user.ID, localDate)
	if err != nil {
		writeHandlerError(w, wantsJSON, http.StatusInternalServerError, "failed to check sample digest quota")
		return
	}
	if count >= maxDailySamplesPerUser {
		writeHandlerError(w, wantsJSON, http.StatusTooManyRequests, "Sample digest limit reached (3 per day)")
		return
	}

	rendered, unsubURL, err := h.buildUserDigest(r.Context(), user, true)
	if err != nil {
		writeHandlerError(w, wantsJSON, http.StatusInternalServerError, "failed to prepare sample digest")
		return
	}
	if rendered.VideoCount == 0 {
		writeHandlerError(w, wantsJSON, http.StatusBadRequest, "No cached uploads in your window yet — wait for indexing or subscribe to a channel.")
		return
	}

	msgID, sendErr := h.mailer.Send(r.Context(), Message{
		To:             user.Email,
		Subject:        rendered.Subject,
		HTMLBody:       rendered.HTMLBody,
		TextBody:       rendered.TextBody,
		UnsubscribeURL: unsubURL,
	})
	if sendErr != nil {
		_, _ = h.store.RecordDigestLog(r.Context(), store.DigestLog{
			UserID:       user.ID,
			DigestDate:   localDate,
			Kind:         "sample",
			VideoCount:   rendered.VideoCount,
			Status:       "failed",
			ErrorMessage: truncateString(sendErr.Error(), maxErrorMessageLen),
		})
		writeHandlerError(w, wantsJSON, http.StatusBadGateway, "failed to send sample digest email")
		return
	}

	if _, err := h.store.RecordDigestLog(r.Context(), store.DigestLog{
		UserID:            user.ID,
		DigestDate:        localDate,
		Kind:              "sample",
		VideoCount:        rendered.VideoCount,
		Status:            "sent",
		ProviderMessageID: msgID,
	}); err != nil {
		writeHandlerError(w, wantsJSON, http.StatusInternalServerError, "failed to record sample digest log")
		return
	}

	if wantsJSON {
		writeHandlerJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"video_count": rendered.VideoCount,
		})
		return
	}
	http.Redirect(w, r, "/settings?saved=1", http.StatusSeeOther)
}

// HandleUnsubscribeGet renders a non-mutating confirmation page for a signed unsubscribe token.
func (h *HTTPHandler) HandleUnsubscribeGet(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if h == nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if _, err := VerifyUnsubscribeToken(h.sessionSecret, token, h.now()); err != nil {
		h.renderUnsubscribePage(w, http.StatusBadRequest, unsubscribePageData{
			Title:      "Invalid Unsubscribe Link — ViewThen",
			Heading:    "Invalid or expired unsubscribe link",
			Message:    "This unsubscribe link is invalid or has expired. You can manage your digest preferences in Settings.",
			ActionURL:  "/settings",
			ActionText: "Go to Settings",
		})
		return
	}

	actionURL := "/digest/unsubscribe?token=" + url.QueryEscape(token)
	h.renderUnsubscribePage(w, http.StatusOK, unsubscribePageData{
		Title:      "Unsubscribe — ViewThen",
		Heading:    "Unsubscribe from daily digest",
		Message:    "Confirm below to stop receiving ViewThen daily email digests.",
		ShowForm:   true,
		FormAction: actionURL,
		Token:      token,
	})
}

// HandleUnsubscribePost validates a signed unsubscribe token (RFC 8058 one-click or form submit)
// and disables the user's daily email digest.
func (h *HTTPHandler) HandleUnsubscribePost(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.store == nil {
		http.Error(w, "store unavailable", http.StatusServiceUnavailable)
		return
	}

	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" && r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxUnsubscribeBodyBytes)
		if err := r.ParseForm(); err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
		} else {
			token = strings.TrimSpace(r.PostFormValue("token"))
		}
	}

	userID, err := VerifyUnsubscribeToken(h.sessionSecret, token, h.now())
	if err != nil {
		h.renderUnsubscribePage(w, http.StatusBadRequest, unsubscribePageData{
			Title:      "Invalid Unsubscribe Link — ViewThen",
			Heading:    "Invalid or expired unsubscribe link",
			Message:    "This unsubscribe link is invalid or has expired. You can manage your digest preferences in Settings.",
			ActionURL:  "/settings",
			ActionText: "Go to Settings",
		})
		return
	}

	if err := h.store.DisableUserDigest(r.Context(), userID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to disable digest", http.StatusInternalServerError)
		return
	}

	h.renderUnsubscribePage(w, http.StatusOK, unsubscribePageData{
		Title:      "Unsubscribed — ViewThen",
		Heading:    "Unsubscribed from ViewThen daily digest",
		Message:    "Your daily email digest has been turned off. You can re-enable it anytime in Settings.",
		ActionURL:  "/settings",
		ActionText: "Manage preferences in Settings",
	})
}

func (h *HTTPHandler) buildUserDigest(ctx context.Context, user store.User, isSample bool) (RenderedDigest, string, error) {
	now := h.now()
	loc := timeproj.ParseLocation(user.Timezone)
	today := timeproj.ProjectSchedule(now, loc, user.ReplaySchedule())
	ent := entitlements.Resolve(ctx, h.policy, entitlements.UserInfo{
		ID:          user.ID,
		Email:       user.Email,
		DisplayName: user.DisplayName,
		Plan:        user.Plan,
	})
	cap := ent.ChannelCap

	videos, err := h.store.ListUserFeedVideos(ctx, store.FeedQuery{
		UserID:     user.ID,
		StartUTC:   today.StartUTC,
		EndUTC:     today.EndUTC,
		ChannelCap: cap,
		Filter:     "all",
		Limit:      maxDigestVideos,
	})
	if err != nil {
		return RenderedDigest{}, "", err
	}

	previewNotice := ""
	if len(videos) == 0 {
		startUTC, endUTC := timeproj.FeedWindowForDate(today)
		fallbackVideos, err := h.store.ListUserFeedVideos(ctx, store.FeedQuery{
			UserID:     user.ID,
			StartUTC:   startUTC,
			EndUTC:     endUTC,
			ChannelCap: cap,
			Filter:     "all",
			Limit:      maxDigestVideos,
		})
		if err != nil {
			return RenderedDigest{}, "", err
		}
		videos = fallbackVideos
		if len(videos) > 0 {
			previewNotice = fallbackPreviewNotice
		}
	}

	var disc []discovery.Recommendation
	if h.discovery != nil {
		if recs, discErr := h.discovery.Preview(ctx, user.ID, today); discErr == nil {
			disc = recs
		}
	}

	unsubURL := ""
	if strings.TrimSpace(h.sessionSecret) != "" {
		if signed, signErr := buildUnsubscribeURL(h.appBaseURL, h.sessionSecret, user.ID, now); signErr == nil {
			unsubURL = signed
		}
	}

	rendered, err := RenderDigest(RenderData{
		User:           user,
		Projected:      today,
		Location:       loc,
		AppBaseURL:     h.appBaseURL,
		UnsubscribeURL: unsubURL,
		SettingsURL:    buildSettingsURL(h.appBaseURL),
		Videos:         videos,
		Discovery:      disc,
		IsSample:       isSample,
		PreviewNotice:  previewNotice,
	})
	return rendered, unsubURL, err
}

type unsubscribePageData struct {
	Title      string
	Heading    string
	Message    string
	ShowForm   bool
	FormAction string
	Token      string
	ActionURL  string
	ActionText string
}

func (h *HTTPHandler) renderUnsubscribePage(w http.ResponseWriter, status int, data unsubscribePageData) {
	var buf bytes.Buffer
	if err := unsubscribeTemplate.Execute(&buf, data); err != nil {
		http.Error(w, "failed to render page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func requestWantsJSON(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") ||
		r.Header.Get("X-Requested-With") == "fetch"
}

func writeHandlerJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeHandlerError(w http.ResponseWriter, wantsJSON bool, status int, msg string) {
	if wantsJSON {
		writeHandlerJSON(w, status, struct {
			Error string `json:"error"`
		}{Error: msg})
		return
	}
	http.Error(w, msg, status)
}

const previewModalSource = `<div class="vt-modal" role="dialog" aria-modal="true" aria-label="Daily digest preview">
  <div class="vt-modal-head">
    <h2>Daily Email Digest Preview</h2>
    <button type="button" class="yt-btn yt-btn-default yt-btn-sm js-close-email" aria-label="Close">&times;</button>
  </div>
  <div class="vt-modal-body">
    <div id="digest-sample-status" class="vt-notice" hidden></div>
    <iframe class="vt-digest-preview-frame" title="Daily email digest preview" sandbox="allow-popups allow-popups-to-escape-sandbox" srcdoc="{{.HTMLBody}}"></iframe>
  </div>
  <div class="vt-modal-foot">
    <a href="/settings" class="yt-btn yt-btn-default">Email Settings</a>
    <button type="button" class="yt-btn yt-btn-primary" id="digest-send-sample-btn">Send today's sample digest</button>
    <button type="button" class="yt-btn yt-btn-default js-close-email">Close</button>
  </div>
</div>`

const unsubscribePageSource = `<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <title>{{.Title}}</title>
</head>
<body style="margin:0; padding:32px 16px; background:#f1f1f1; font-family:Arial, Helvetica, sans-serif; color:#222222;">
  <div style="max-width:480px; margin:0 auto; background:#ffffff; border:1px solid #d4d4d4; padding:20px 24px;">
    <div style="display:flex; align-items:center; gap:8px; margin-bottom:16px; padding-bottom:12px; border-bottom:1px solid #e2e2e2;">
      <svg width="26" height="19" viewBox="0 0 36 26" aria-hidden="true">
        <defs>
          <linearGradient id="vtUnsubRed" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stop-color="#e62d26" />
            <stop offset="55%" stop-color="#cc181e" />
            <stop offset="100%" stop-color="#a61015" />
          </linearGradient>
        </defs>
        <path d="M35.2 4.1c-.4-1.6-1.7-2.8-3.3-3.2C29 0 18 0 18 0S7 0 4.1.9C2.5 1.3 1.2 2.5.8 4.1 0 7 0 13 0 13s0 6 .8 8.9c.4 1.6 1.7 2.8 3.3 3.2C7 26 18 26 18 26s11 0 13.9-.9c1.6-.4 2.9-1.6 3.3-3.2C36 19 36 13 36 13s0-6-.8-8.9z" fill="url(#vtUnsubRed)" />
        <polygon points="17.2,8.0 9.6,13 17.2,18.0" fill="#ffffff" />
        <polygon points="26.0,8.0 18.4,13 26.0,18.0" fill="#ffffff" />
      </svg>
      <strong style="font-size:18px; letter-spacing:-0.02em; color:#222222;">ViewThen</strong>
    </div>
    <h1 style="margin:0 0 10px; font-size:18px; color:#222222;">{{.Heading}}</h1>
    <p style="margin:0 0 16px; font-size:13px; line-height:1.5; color:#444444;">{{.Message}}</p>
    {{if .ShowForm}}
    <form method="post" action="{{.FormAction}}" style="margin:0;">
      <input type="hidden" name="token" value="{{.Token}}" />
      <button type="submit" style="padding:8px 14px; background:#167ac6; color:#ffffff; border:1px solid #1266a7; font-size:13px; font-weight:bold; cursor:pointer;">Confirm unsubscribe</button>
    </form>
    {{else if .ActionURL}}
    <a href="{{.ActionURL}}" style="display:inline-block; padding:8px 14px; background:#f8f8f8; color:#333333; border:1px solid #cccccc; font-size:13px; text-decoration:none;">{{.ActionText}}</a>
    {{end}}
  </div>
</body>
</html>`
