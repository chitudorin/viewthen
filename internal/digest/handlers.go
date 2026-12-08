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

	ent := entitlements.Resolve(r.Context(), h.policy, entitlements.UserInfo{
		ID:          user.ID,
		Email:       user.Email,
		DisplayName: user.DisplayName,
		Plan:        user.Plan,
	})
	if !ent.CanUseDigest {
		http.Error(w, ent.DigestDeniedMsg, http.StatusForbidden)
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

	ent := entitlements.Resolve(r.Context(), h.policy, entitlements.UserInfo{
		ID:          user.ID,
		Email:       user.Email,
		DisplayName: user.DisplayName,
		Plan:        user.Plan,
	})
	if !ent.CanUseDigest {
		writeHandlerError(w, wantsJSON, http.StatusForbidden, ent.DigestDeniedMsg)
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
    <div style="display:flex; align-items:center; margin-bottom:16px; padding-bottom:12px; border-bottom:1px solid #e2e2e2; color:#222222;">
      <svg width="100.13" height="29.00" viewBox="0 0 100.13 29.00" xmlns="http://www.w3.org/2000/svg" role="img" aria-label="ViewThen" style="display:block;">
        <defs>
          <linearGradient id="vtUnsubLogoRed" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stop-color="#ee332c" />
            <stop offset="48%" stop-color="#cc181e" />
            <stop offset="100%" stop-color="#9e0e14" />
          </linearGradient>
          <linearGradient id="vtUnsubLogoSheen" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stop-color="rgba(255,255,255,0.26)" />
            <stop offset="50%" stop-color="rgba(255,255,255,0.06)" />
            <stop offset="100%" stop-color="rgba(255,255,255,0.0)" />
          </linearGradient>
          <clipPath id="vtUnsubLogoClip">
            <path d="M 52.31,2.30 C 60.76,1.05 83.48,1.05 91.93,2.30 C 96.01,2.45 97.78,4.22 97.93,8.30 C 98.88,10.11 98.88,18.89 97.93,20.70 C 97.78,24.78 96.01,26.55 91.93,26.70 C 83.48,27.95 60.76,27.95 52.31,26.70 C 48.23,26.55 46.46,24.78 46.31,20.70 C 45.36,18.89 45.36,10.11 46.31,8.30 C 46.46,4.22 48.23,2.45 52.31,2.30 Z" />
          </clipPath>
        </defs>
        <g transform="translate(0.46, 1.80)">
          <path d="M3.26,11.06L5.42,17.12L7.74,10.80Q8.02,10.04 8.28,9.72Q8.54,9.40 9.08,9.40Q9.59,9.40 9.95,9.75Q10.30,10.09 10.30,10.54Q10.30,10.71 10.24,10.95Q10.18,11.18 10.09,11.39Q10.01,11.59 9.90,11.86L7.34,18.20Q7.24,18.48 7.07,18.90Q6.89,19.32 6.68,19.61Q6.47,19.91 6.17,20.08Q5.86,20.24 5.42,20.24Q4.85,20.24 4.52,19.99Q4.18,19.73 4.02,19.42Q3.86,19.11 3.48,18.20L0.94,11.92Q0.85,11.69 0.76,11.46Q0.66,11.22 0.60,10.98Q0.54,10.73 0.54,10.56Q0.54,10.28 0.70,10.01Q0.87,9.75 1.16,9.58Q1.46,9.40 1.80,9.40Q2.46,9.40 2.71,9.79Q2.96,10.17 3.26,11.06ZM14.53,10.92L14.53,18.62Q14.53,19.42 14.15,19.83Q13.77,20.24 13.19,20.24Q12.60,20.24 12.23,19.82Q11.87,19.40 11.87,18.62L11.87,11.00Q11.87,10.21 12.23,9.80Q12.60,9.40 13.19,9.40Q13.77,9.40 14.15,9.80Q14.53,10.21 14.53,10.92ZM13.21,8.16Q12.66,8.16 12.26,7.82Q11.87,7.48 11.87,6.86Q11.87,6.29 12.27,5.92Q12.68,5.56 13.21,5.56Q13.73,5.56 14.13,5.89Q14.53,6.22 14.53,6.86Q14.53,7.47 14.14,7.82Q13.75,8.16 13.21,8.16ZM24.48,15.48L19.26,15.48Q19.27,16.39 19.63,17.08Q19.99,17.77 20.58,18.12Q21.17,18.48 21.88,18.48Q22.36,18.48 22.75,18.36Q23.15,18.25 23.52,18.01Q23.89,17.77 24.20,17.50Q24.52,17.23 25.02,16.76Q25.22,16.58 25.60,16.58Q26.01,16.58 26.27,16.81Q26.52,17.03 26.52,17.44Q26.52,17.80 26.24,18.29Q25.95,18.77 25.38,19.21Q24.81,19.66 23.95,19.95Q23.08,20.24 21.96,20.24Q19.39,20.24 17.96,18.78Q16.54,17.31 16.54,14.80Q16.54,13.62 16.89,12.61Q17.24,11.60 17.92,10.88Q18.59,10.16 19.58,9.77Q20.56,9.38 21.76,9.38Q23.33,9.38 24.44,10.04Q25.56,10.70 26.12,11.75Q26.68,12.79 26.68,13.88Q26.68,14.88 26.10,15.18Q25.52,15.48 24.48,15.48ZM19.26,13.96L24.10,13.96Q24.00,12.60 23.36,11.92Q22.72,11.24 21.68,11.24Q20.68,11.24 20.04,11.93Q19.40,12.62 19.26,13.96ZM30.28,11.06L32.02,17.02L33.60,11.48Q33.86,10.62 33.98,10.30Q34.10,9.98 34.44,9.69Q34.77,9.40 35.36,9.40Q35.96,9.40 36.29,9.69Q36.63,9.98 36.77,10.32Q36.90,10.65 37.15,11.48L38.73,17.02L40.49,11.06Q40.66,10.42 40.77,10.13Q40.88,9.84 41.13,9.62Q41.39,9.40 41.86,9.40Q42.34,9.40 42.69,9.74Q43.05,10.07 43.05,10.52Q43.05,10.93 42.74,11.76L40.56,18.14Q40.28,18.96 40.13,19.32Q39.97,19.68 39.63,19.96Q39.30,20.24 38.71,20.24Q38.10,20.24 37.76,19.94Q37.41,19.64 37.24,19.20Q37.08,18.76 36.88,18.06L35.36,12.86L33.89,18.06Q33.59,19.14 33.25,19.69Q32.91,20.24 32.05,20.24Q31.61,20.24 31.30,20.07Q30.99,19.90 30.79,19.58Q30.58,19.27 30.43,18.83Q30.27,18.40 30.18,18.14L28.03,11.76Q27.70,10.86 27.70,10.52Q27.70,10.09 28.05,9.75Q28.39,9.40 28.89,9.40Q29.55,9.40 29.78,9.78Q30.02,10.16 30.28,11.06Z" fill="currentColor" />
        </g>
        <path d="M 52.31,2.30 C 60.76,1.05 83.48,1.05 91.93,2.30 C 96.01,2.45 97.78,4.22 97.93,8.30 C 98.88,10.11 98.88,18.89 97.93,20.70 C 97.78,24.78 96.01,26.55 91.93,26.70 C 83.48,27.95 60.76,27.95 52.31,26.70 C 48.23,26.55 46.46,24.78 46.31,20.70 C 45.36,18.89 45.36,10.11 46.31,8.30 C 46.46,4.22 48.23,2.45 52.31,2.30 Z" fill="rgba(0,0,0,0.11)" transform="translate(0, 0.7)" />
        <path d="M 52.31,2.30 C 60.76,1.05 83.48,1.05 91.93,2.30 C 96.01,2.45 97.78,4.22 97.93,8.30 C 98.88,10.11 98.88,18.89 97.93,20.70 C 97.78,24.78 96.01,26.55 91.93,26.70 C 83.48,27.95 60.76,27.95 52.31,26.70 C 48.23,26.55 46.46,24.78 46.31,20.70 C 45.36,18.89 45.36,10.11 46.31,8.30 C 46.46,4.22 48.23,2.45 52.31,2.30 Z" fill="url(#vtUnsubLogoRed)" />
        <g clip-path="url(#vtUnsubLogoClip)">
          <ellipse cx="72.12" cy="1.30" rx="32.00" ry="13.66" fill="url(#vtUnsubLogoSheen)" />
          <path d="M 52.31,2.30 C 60.76,1.05 83.48,1.05 91.93,2.30 C 96.01,2.45 97.78,4.22 97.93,8.30 C 98.88,10.11 98.88,18.89 97.93,20.70 C 97.78,24.78 96.01,26.55 91.93,26.70 C 83.48,27.95 60.76,27.95 52.31,26.70 C 48.23,26.55 46.46,24.78 46.31,20.70 C 45.36,18.89 45.36,10.11 46.31,8.30 C 46.46,4.22 48.23,2.45 52.31,2.30 Z" fill="none" stroke="rgba(255,255,255,0.30)" stroke-width="0.9" transform="translate(0, 0.45)" />
        </g>
        <g transform="translate(51.43, 2.70)">
          <path d="M1.52,9.64L1.82,9.64L1.82,8.04Q1.82,7.39 1.85,7.03Q1.88,6.66 2.04,6.40Q2.20,6.12 2.49,5.95Q2.78,5.78 3.14,5.78Q3.65,5.78 4.06,6.16Q4.34,6.42 4.41,6.78Q4.48,7.15 4.48,7.82L4.48,9.64L5.46,9.64Q6.03,9.64 6.32,9.91Q6.62,10.18 6.62,10.60Q6.62,11.13 6.20,11.35Q5.77,11.56 4.98,11.56L4.48,11.56L4.48,16.46Q4.48,17.09 4.53,17.43Q4.57,17.76 4.76,17.97Q4.95,18.18 5.38,18.18Q5.62,18.18 6.02,18.10Q6.42,18.02 6.64,18.02Q6.96,18.02 7.22,18.28Q7.48,18.54 7.48,18.92Q7.48,19.56 6.78,19.90Q6.07,20.24 4.76,20.24Q3.51,20.24 2.86,19.82Q2.22,19.40 2.02,18.66Q1.82,17.92 1.82,16.68L1.82,11.56L1.46,11.56Q0.89,11.56 0.59,11.29Q0.28,11.02 0.28,10.60Q0.28,10.18 0.60,9.91Q0.92,9.64 1.52,9.64ZM10.81,7.06L10.81,11.02Q11.32,10.43 11.81,10.09Q12.29,9.75 12.88,9.58Q13.46,9.40 14.13,9.40Q15.15,9.40 15.94,9.83Q16.72,10.26 17.17,11.08Q17.46,11.56 17.55,12.15Q17.65,12.74 17.65,13.52L17.65,18.62Q17.65,19.42 17.28,19.83Q16.92,20.24 16.31,20.24Q14.99,20.24 14.99,18.62L14.99,14.12Q14.99,12.84 14.61,12.15Q14.23,11.46 13.17,11.46Q12.46,11.46 11.88,11.87Q11.31,12.28 11.03,12.98Q10.81,13.57 10.81,15.10L10.81,18.62Q10.81,19.41 10.46,19.83Q10.10,20.24 9.47,20.24Q8.15,20.24 8.15,18.62L8.15,7.06Q8.15,6.25 8.50,5.84Q8.84,5.44 9.47,5.44Q10.10,5.44 10.46,5.85Q10.81,6.26 10.81,7.06ZM27.48,15.48L22.26,15.48Q22.27,16.39 22.63,17.08Q22.99,17.77 23.58,18.12Q24.17,18.48 24.88,18.48Q25.36,18.48 25.75,18.36Q26.15,18.25 26.52,18.01Q26.89,17.77 27.21,17.50Q27.52,17.23 28.02,16.76Q28.22,16.58 28.60,16.58Q29.01,16.58 29.27,16.81Q29.52,17.03 29.52,17.44Q29.52,17.80 29.24,18.29Q28.95,18.77 28.38,19.21Q27.81,19.66 26.95,19.95Q26.08,20.24 24.96,20.24Q22.39,20.24 20.96,18.78Q19.54,17.31 19.54,14.80Q19.54,13.62 19.89,12.61Q20.24,11.60 20.92,10.88Q21.59,10.16 22.58,9.77Q23.56,9.38 24.76,9.38Q26.33,9.38 27.44,10.04Q28.56,10.70 29.12,11.75Q29.68,12.79 29.68,13.88Q29.68,14.88 29.10,15.18Q28.52,15.48 27.48,15.48ZM22.26,13.96L27.10,13.96Q27.00,12.60 26.36,11.92Q25.72,11.24 24.68,11.24Q23.68,11.24 23.04,11.93Q22.40,12.62 22.26,13.96ZM34.09,10.88L34.09,11.20Q34.80,10.27 35.63,9.84Q36.47,9.40 37.55,9.40Q38.61,9.40 39.44,9.86Q40.27,10.32 40.68,11.16Q40.94,11.65 41.02,12.22Q41.10,12.78 41.10,13.66L41.10,18.62Q41.10,19.42 40.73,19.83Q40.36,20.24 39.78,20.24Q39.18,20.24 38.81,19.82Q38.44,19.40 38.44,18.62L38.44,14.18Q38.44,12.86 38.07,12.16Q37.71,11.46 36.61,11.46Q35.90,11.46 35.31,11.89Q34.73,12.31 34.46,13.06Q34.26,13.65 34.26,15.28L34.26,18.62Q34.26,19.43 33.88,19.84Q33.51,20.24 32.91,20.24Q32.34,20.24 31.96,19.82Q31.59,19.40 31.59,18.62L31.59,10.92Q31.59,10.16 31.93,9.78Q32.26,9.40 32.83,9.40Q33.19,9.40 33.47,9.57Q33.75,9.74 33.92,10.07Q34.09,10.40 34.09,10.88Z" fill="rgba(80,0,0,0.24)" />
        </g>
        <g transform="translate(51.43, 2.05)">
          <path d="M1.52,9.64L1.82,9.64L1.82,8.04Q1.82,7.39 1.85,7.03Q1.88,6.66 2.04,6.40Q2.20,6.12 2.49,5.95Q2.78,5.78 3.14,5.78Q3.65,5.78 4.06,6.16Q4.34,6.42 4.41,6.78Q4.48,7.15 4.48,7.82L4.48,9.64L5.46,9.64Q6.03,9.64 6.32,9.91Q6.62,10.18 6.62,10.60Q6.62,11.13 6.20,11.35Q5.77,11.56 4.98,11.56L4.48,11.56L4.48,16.46Q4.48,17.09 4.53,17.43Q4.57,17.76 4.76,17.97Q4.95,18.18 5.38,18.18Q5.62,18.18 6.02,18.10Q6.42,18.02 6.64,18.02Q6.96,18.02 7.22,18.28Q7.48,18.54 7.48,18.92Q7.48,19.56 6.78,19.90Q6.07,20.24 4.76,20.24Q3.51,20.24 2.86,19.82Q2.22,19.40 2.02,18.66Q1.82,17.92 1.82,16.68L1.82,11.56L1.46,11.56Q0.89,11.56 0.59,11.29Q0.28,11.02 0.28,10.60Q0.28,10.18 0.60,9.91Q0.92,9.64 1.52,9.64ZM10.81,7.06L10.81,11.02Q11.32,10.43 11.81,10.09Q12.29,9.75 12.88,9.58Q13.46,9.40 14.13,9.40Q15.15,9.40 15.94,9.83Q16.72,10.26 17.17,11.08Q17.46,11.56 17.55,12.15Q17.65,12.74 17.65,13.52L17.65,18.62Q17.65,19.42 17.28,19.83Q16.92,20.24 16.31,20.24Q14.99,20.24 14.99,18.62L14.99,14.12Q14.99,12.84 14.61,12.15Q14.23,11.46 13.17,11.46Q12.46,11.46 11.88,11.87Q11.31,12.28 11.03,12.98Q10.81,13.57 10.81,15.10L10.81,18.62Q10.81,19.41 10.46,19.83Q10.10,20.24 9.47,20.24Q8.15,20.24 8.15,18.62L8.15,7.06Q8.15,6.25 8.50,5.84Q8.84,5.44 9.47,5.44Q10.10,5.44 10.46,5.85Q10.81,6.26 10.81,7.06ZM27.48,15.48L22.26,15.48Q22.27,16.39 22.63,17.08Q22.99,17.77 23.58,18.12Q24.17,18.48 24.88,18.48Q25.36,18.48 25.75,18.36Q26.15,18.25 26.52,18.01Q26.89,17.77 27.21,17.50Q27.52,17.23 28.02,16.76Q28.22,16.58 28.60,16.58Q29.01,16.58 29.27,16.81Q29.52,17.03 29.52,17.44Q29.52,17.80 29.24,18.29Q28.95,18.77 28.38,19.21Q27.81,19.66 26.95,19.95Q26.08,20.24 24.96,20.24Q22.39,20.24 20.96,18.78Q19.54,17.31 19.54,14.80Q19.54,13.62 19.89,12.61Q20.24,11.60 20.92,10.88Q21.59,10.16 22.58,9.77Q23.56,9.38 24.76,9.38Q26.33,9.38 27.44,10.04Q28.56,10.70 29.12,11.75Q29.68,12.79 29.68,13.88Q29.68,14.88 29.10,15.18Q28.52,15.48 27.48,15.48ZM22.26,13.96L27.10,13.96Q27.00,12.60 26.36,11.92Q25.72,11.24 24.68,11.24Q23.68,11.24 23.04,11.93Q22.40,12.62 22.26,13.96ZM34.09,10.88L34.09,11.20Q34.80,10.27 35.63,9.84Q36.47,9.40 37.55,9.40Q38.61,9.40 39.44,9.86Q40.27,10.32 40.68,11.16Q40.94,11.65 41.02,12.22Q41.10,12.78 41.10,13.66L41.10,18.62Q41.10,19.42 40.73,19.83Q40.36,20.24 39.78,20.24Q39.18,20.24 38.81,19.82Q38.44,19.40 38.44,18.62L38.44,14.18Q38.44,12.86 38.07,12.16Q37.71,11.46 36.61,11.46Q35.90,11.46 35.31,11.89Q34.73,12.31 34.46,13.06Q34.26,13.65 34.26,15.28L34.26,18.62Q34.26,19.43 33.88,19.84Q33.51,20.24 32.91,20.24Q32.34,20.24 31.96,19.82Q31.59,19.40 31.59,18.62L31.59,10.92Q31.59,10.16 31.93,9.78Q32.26,9.40 32.83,9.40Q33.19,9.40 33.47,9.57Q33.75,9.74 33.92,10.07Q34.09,10.40 34.09,10.88Z" fill="#ffffff" />
        </g>
      </svg>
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
