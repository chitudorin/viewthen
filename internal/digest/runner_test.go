package digest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/db"
	"github.com/chitudorin/viewthen/internal/discovery"
	"github.com/chitudorin/viewthen/internal/entitlements"
	"github.com/chitudorin/viewthen/internal/store"
)

func testDigestPlanPolicy() entitlements.Policy {
	return entitlements.PolicyFunc(func(_ context.Context, u entitlements.UserInfo) entitlements.Entitlement {
		if strings.EqualFold(strings.TrimSpace(u.Plan), "pro") {
			return entitlements.Entitlement{
				PlanLabel:    "Pro",
				IsPaid:       true,
				ChannelCap:   500,
				CanUseRSS:    true,
				CanUseDigest: true,
				JobPriority:  1,
			}
		}
		return entitlements.Entitlement{
			PlanLabel:   "Free",
			ChannelCap:  20,
			JobPriority: 2,
		}
	})
}

const (
	defaultTestDatabaseURL = "postgres://viewthen:viewthen@127.0.0.1:5432/viewthen_test?sslmode=disable"
	defaultMailpitSMTPHost = "127.0.0.1"
	defaultMailpitSMTPPort = 1025
	defaultMailpitAPIURL   = "http://127.0.0.1:8025"
)

func openIntegrationStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		dsn = defaultTestDatabaseURL
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("invalid TEST_DATABASE_URL %q: %v", dsn, err)
	}
	if strings.TrimPrefix(u.Path, "/") == "viewthen" {
		t.Fatalf("refusing to run destructive digest tests against main database %q", dsn)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := db.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}

	_, err = pool.Exec(ctx, `
		TRUNCATE TABLE
			channel_similarities,
			discovery_impressions,
			digest_logs,
			index_jobs,
			quota_usage,
			watch_later,
			watch_state,
			user_subscriptions,
			videos,
			channels,
			sessions,
			users
		RESTART IDENTITY CASCADE
	`)
	if err != nil {
		t.Fatalf("truncate test tables: %v", err)
	}

	return store.New(pool)
}

func mailpitConfig() (host string, port int, apiBase string) {
	host = strings.TrimSpace(os.Getenv("TEST_SMTP_HOST"))
	if host == "" {
		host = defaultMailpitSMTPHost
	}
	port = defaultMailpitSMTPPort
	if raw := strings.TrimSpace(os.Getenv("TEST_SMTP_PORT")); raw != "" {
		if p, err := strconv.Atoi(raw); err == nil && p > 0 {
			port = p
		}
	}
	apiBase = strings.TrimRight(strings.TrimSpace(os.Getenv("TEST_MAILPIT_URL")), "/")
	if apiBase == "" {
		apiBase = defaultMailpitAPIURL
	}
	return host, port, apiBase
}

type mailpitMessageSummary struct {
	ID      string `json:"ID"`
	Subject string `json:"Subject"`
}

type mailpitSearchResponse struct {
	Messages []mailpitMessageSummary `json:"messages"`
}

type mailpitMessageDetail struct {
	ID      string `json:"ID"`
	Subject string `json:"Subject"`
	HTML    string `json:"HTML"`
	Text    string `json:"Text"`
}

func fetchMailpitMessagesForRecipient(t *testing.T, apiBase, recipient string) []mailpitMessageSummary {
	t.Helper()
	u := fmt.Sprintf("%s/api/v1/search?query=%s", apiBase, url.QueryEscape("to:"+recipient))
	resp, err := http.Get(u)
	if err != nil {
		t.Fatalf("mailpit search %s: %v", recipient, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("mailpit search status=%d body=%s", resp.StatusCode, string(body))
	}
	var out mailpitSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode mailpit search: %v", err)
	}
	return out.Messages
}

func fetchMailpitMessageDetail(t *testing.T, apiBase, id string) (mailpitMessageDetail, string) {
	t.Helper()
	resp, err := http.Get(fmt.Sprintf("%s/api/v1/message/%s", apiBase, url.PathEscape(id)))
	if err != nil {
		t.Fatalf("mailpit message detail %s: %v", id, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mailpit detail status=%d", resp.StatusCode)
	}
	var detail mailpitMessageDetail
	if err := json.NewDecoder(resp.Body).Decode(&detail); err != nil {
		t.Fatalf("decode mailpit detail: %v", err)
	}

	rawResp, err := http.Get(fmt.Sprintf("%s/api/v1/message/%s/raw", apiBase, url.PathEscape(id)))
	if err != nil {
		t.Fatalf("mailpit raw %s: %v", id, err)
	}
	defer rawResp.Body.Close()
	rawBytes, err := io.ReadAll(rawResp.Body)
	if err != nil {
		t.Fatalf("read mailpit raw: %v", err)
	}
	return detail, string(rawBytes)
}

func deleteMailpitMessagesForRecipients(t *testing.T, apiBase string, recipients ...string) {
	t.Helper()
	var ids []string
	for _, rcpt := range recipients {
		msgs := fetchMailpitMessagesForRecipient(t, apiBase, rcpt)
		for _, m := range msgs {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	payload, _ := json.Marshal(struct {
		IDs []string `json:"IDs"`
	}{IDs: ids})
	req, err := http.NewRequest(http.MethodDelete, apiBase+"/api/v1/messages", bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

func TestRunnerIntegration_MailpitAndPostgres(t *testing.T) {
	st := openIntegrationStore(t)
	ctx := context.Background()

	smtpHost, smtpPort, mailpitAPI := mailpitConfig()
	runID := time.Now().UnixNano()
	proEmail := fmt.Sprintf("digest-pro-%d@example.com", runID)
	freeEmail := fmt.Sprintf("digest-free-%d@example.com", runID)
	inactiveEmail := fmt.Sprintf("digest-inactive-%d@example.com", runID)
	emptyEmail := fmt.Sprintf("digest-empty-%d@example.com", runID)
	t.Cleanup(func() {
		deleteMailpitMessagesForRecipients(t, mailpitAPI, proEmail, freeEmail, inactiveEmail, emptyEmail)
	})

	now := time.Date(2026, 11, 24, 7, 15, 0, 0, time.UTC)

	createUser := func(email, display, plan, tz string, digestHour int16, enabled bool) store.User {
		u, err := st.UpsertGoogleUser(ctx, store.UpsertGoogleUserParams{
			Email:       email,
			DisplayName: display,
		})
		if err != nil {
			t.Fatalf("create %s: %v", email, err)
		}
		if plan != "free" {
			u, err = st.UpdateUserPlan(ctx, u.ID, plan)
			if err != nil {
				t.Fatalf("UpdateUserPlan %s: %v", email, err)
			}
		}
		u, err = st.UpdateUserPreferences(ctx, store.UpdateUserPreferencesParams{
			UserID:        u.ID,
			SelectedYear:  2013,
			Timezone:      tz,
			DigestEnabled: enabled,
			DigestHour:    digestHour,
		})
		if err != nil {
			t.Fatalf("UpdateUserPreferences %s: %v", email, err)
		}
		return u
	}

	proUser := createUser(proEmail, "Pro Viewer", "pro", "UTC", 7, true)
	freeUser := createUser(freeEmail, "Free Viewer", "free", "UTC", 7, true)
	inactiveUser := createUser(inactiveEmail, "Inactive Pro", "pro", "UTC", 7, true)
	emptyUser := createUser(emptyEmail, "Empty Pro", "pro", "UTC", 7, true)

	// Mark inactiveUser as inactive for 61 days; keep others active.
	if _, err := st.Pool().Exec(ctx, `UPDATE users SET last_active_at = $1 WHERE id IN ($2, $3, $4)`, now, proUser.ID, freeUser.ID, emptyUser.ID); err != nil {
		t.Fatalf("set active timestamps: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `UPDATE users SET last_active_at = $1 WHERE id = $2`, now.AddDate(0, 0, -61), inactiveUser.ID); err != nil {
		t.Fatalf("set inactive timestamp: %v", err)
	}

	// Channels: 2 subscribed channels for pro/free/inactive, plus 3 discovery candidates.
	sub1 := "UC_DIGEST_SUB1"
	sub2 := "UC_DIGEST_SUB2"
	disc1 := "UC_DIGEST_DISC1"
	disc2 := "UC_DIGEST_DISC2"
	disc3 := "UC_DIGEST_DISC3"
	for _, ch := range []store.Channel{
		{ID: sub1, Title: "Retro Tech", ThumbnailURL: "https://example.com/sub1.jpg", Country: "US", DefaultLanguage: "en", TopicCategories: []string{"Technology"}, IndexStatus: "ready"},
		{ID: sub2, Title: "Arcade History", Country: "US", DefaultLanguage: "en", TopicCategories: []string{"Gaming"}, IndexStatus: "ready"},
		{ID: disc1, Title: "Disc Alpha", Country: "US", DefaultLanguage: "en", TopicCategories: []string{"Technology"}, IndexStatus: "ready"},
		{ID: disc2, Title: "Disc Beta", Country: "US", DefaultLanguage: "en", TopicCategories: []string{"Gaming"}, IndexStatus: "ready"},
		{ID: disc3, Title: "Disc Gamma", Country: "US", DefaultLanguage: "en", TopicCategories: []string{"Science"}, IndexStatus: "ready"},
	} {
		if _, err := st.UpsertChannel(ctx, ch); err != nil {
			t.Fatalf("UpsertChannel %s: %v", ch.ID, err)
		}
	}

	for _, uid := range []int64{proUser.ID, freeUser.ID, inactiveUser.ID} {
		for _, cid := range []string{sub1, sub2} {
			if err := st.SubscribeWithCap(ctx, uid, cid, 500); err != nil {
				t.Fatalf("SubscribeWithCap: %v", err)
			}
		}
	}

	// Empty user subscribes to a channel with 0 uploads on Nov 24, 2013.
	emptyCh := "UC_DIGEST_EMPTY"
	if _, err := st.UpsertChannel(ctx, store.Channel{ID: emptyCh, Title: "Quiet Channel", IndexStatus: "ready"}); err != nil {
		t.Fatalf("UpsertChannel emptyCh: %v", err)
	}
	if err := st.SubscribeWithCap(ctx, emptyUser.ID, emptyCh, 500); err != nil {
		t.Fatalf("SubscribeWithCap emptyUser: %v", err)
	}

	projDay := time.Date(2013, 11, 24, 14, 0, 0, 0, time.UTC)
	if err := st.UpsertVideos(ctx, []store.Video{
		{ID: "vidSub1New", ChannelID: sub1, Title: "Retro Tech Latest", PublishedAt: projDay.Add(2 * time.Hour), DurationSeconds: 315, ViewCount: 50000},
		{ID: "vidSub1Old", ChannelID: sub1, Title: "Retro Tech Earlier", PublishedAt: projDay, DurationSeconds: 180, ViewCount: 25000},
		{ID: "vidSub2Solo", ChannelID: sub2, Title: "Arcade Special", PublishedAt: projDay.Add(time.Hour), DurationSeconds: 420, ViewCount: 12000},
		{ID: "vidDisc1", ChannelID: disc1, Title: "Discovery One", PublishedAt: projDay, DurationSeconds: 200, ViewCount: 900000},
		{ID: "vidDisc2", ChannelID: disc2, Title: "Discovery Two", PublishedAt: projDay, DurationSeconds: 150, ViewCount: 400000},
		{ID: "vidDisc3", ChannelID: disc3, Title: "Discovery Three", PublishedAt: projDay, DurationSeconds: 95, ViewCount: 100000},
	}); err != nil {
		t.Fatalf("UpsertVideos: %v", err)
	}

	discSvc, err := discovery.NewService(discovery.Config{
		Pool: st.Pool(),
		Now:  func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("discovery.NewService: %v", err)
	}

	mailer := &SMTPMailer{
		Host: smtpHost,
		Port: smtpPort,
		From: "ViewThen <digest@viewthen.example.com>",
		Now:  func() time.Time { return now },
	}
	secret := "integration-test-session-secret"

	// 1. Capped policy RunOnce: Pro user gets emailed, inactive user paused, empty user logged skipped_empty, free user excluded.
	rHosted := NewRunner(RunnerConfig{
		Store:         st,
		Discovery:     discSvc,
		Mailer:        mailer,
		AppBaseURL:    "https://viewthen.example.com",
		SessionSecret: secret,
		Policy:        testDigestPlanPolicy(),
		Now:           func() time.Time { return now },
	})

	stats1, err := rHosted.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce hosted: %v", err)
	}
	if stats1.PausedUsers != 1 || stats1.Sent != 1 || stats1.SkippedEmpty != 1 || stats1.Failed != 0 {
		t.Fatalf("unexpected stats1: %+v", stats1)
	}

	// Verify inactive user paused in DB and received 0 emails.
	gotInactive, err := st.GetUserByID(ctx, inactiveUser.ID)
	if err != nil || gotInactive.DigestEnabled || gotInactive.DigestPausedAt == nil {
		t.Fatalf("expected inactiveUser paused, got (%+v, %v)", gotInactive, err)
	}
	if msgs := fetchMailpitMessagesForRecipient(t, mailpitAPI, inactiveEmail); len(msgs) != 0 {
		t.Fatalf("inactive user received %d emails, want 0", len(msgs))
	}

	// Verify empty user received 0 emails and has skipped_empty daily log.
	if msgs := fetchMailpitMessagesForRecipient(t, mailpitAPI, emptyEmail); len(msgs) != 0 {
		t.Fatalf("empty user received %d emails, want 0", len(msgs))
	}
	if loggedEmpty, err := st.HasDailyDigestLog(ctx, emptyUser.ID, now); err != nil || !loggedEmpty {
		t.Fatalf("expected skipped_empty daily log for emptyUser, got (%v, %v)", loggedEmpty, err)
	}

	// Verify free user excluded in hosted mode.
	if msgs := fetchMailpitMessagesForRecipient(t, mailpitAPI, freeEmail); len(msgs) != 0 {
		t.Fatalf("free user received %d emails in hosted mode, want 0", len(msgs))
	}

	// Verify Pro user email in Mailpit.
	proMsgs := fetchMailpitMessagesForRecipient(t, mailpitAPI, proEmail)
	if len(proMsgs) != 1 {
		t.Fatalf("pro user Mailpit count = %d, want 1", len(proMsgs))
	}
	detail, rawMIME := fetchMailpitMessageDetail(t, mailpitAPI, proMsgs[0].ID)
	for _, want := range []string{
		`background-color:#cc181e;`,
		`width="50%" valign="top"`,
		`+ 1 video`,
		`Also uploaded on Nov 24, 2013...`,
		`width="33%" valign="top"`,
		`https://i.ytimg.com/vi/vidSub1New/mqdefault.jpg`,
		`https://i.ytimg.com/vi/vidDisc1/mqdefault.jpg`,
	} {
		if !strings.Contains(detail.HTML, want) {
			t.Errorf("Mailpit HTML missing %q", want)
		}
	}
	if !strings.Contains(rawMIME, "List-Unsubscribe: <https://viewthen.example.com/digest/unsubscribe?token=") {
		t.Errorf("raw MIME missing List-Unsubscribe header:\n%s", rawMIME)
	}
	if !strings.Contains(rawMIME, "List-Unsubscribe-Post: List-Unsubscribe=One-Click") {
		t.Errorf("raw MIME missing List-Unsubscribe-Post header:\n%s", rawMIME)
	}

	// 2. Second RunOnce on same day is idempotent (0 duplicate sends).
	stats2, err := rHosted.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce second pass: %v", err)
	}
	if stats2.Sent != 0 || stats2.SkippedAlreadyLogged != 2 {
		t.Fatalf("unexpected stats2 (expected idempotent skips): %+v", stats2)
	}
	if msgs := fetchMailpitMessagesForRecipient(t, mailpitAPI, proEmail); len(msgs) != 1 {
		t.Fatalf("pro user Mailpit count after second run = %d, want 1", len(msgs))
	}

	// 5. Default nil policy includes Free user!
	rUnlimited := NewRunner(RunnerConfig{
		Store:         st,
		Discovery:     discSvc,
		Mailer:        mailer,
		AppBaseURL:    "https://viewthen.example.com",
		SessionSecret: secret,
		Now:           func() time.Time { return now },
	})
	statsSH, err := rUnlimited.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce unlimited: %v", err)
	}
	if statsSH.Sent != 1 {
		t.Fatalf("unlimited statsSH.Sent = %d, want 1 (free user)", statsSH.Sent)
	}
	if msgs := fetchMailpitMessagesForRecipient(t, mailpitAPI, freeEmail); len(msgs) != 1 {
		t.Fatalf("free user Mailpit count in unlimited mode = %d, want 1", len(msgs))
	}

	// 6. HTTPHandler integration: entitlement gating, preview, sample (+429 on 4th), GET/POST unsubscribe.
	handler := NewHTTPHandler(HandlerConfig{
		Store:         st,
		Discovery:     discSvc,
		Mailer:        mailer,
		AppBaseURL:    "https://viewthen.example.com",
		SessionSecret: secret,
		Policy:        testDigestPlanPolicy(),
		Now:           func() time.Time { return now },
	})
	unlimitedHandler := NewHTTPHandler(HandlerConfig{
		Store:         st,
		Discovery:     discSvc,
		Mailer:        mailer,
		AppBaseURL:    "https://viewthen.example.com",
		SessionSecret: secret,
		Now:           func() time.Time { return now },
	})

	// Non-entitled user is blocked from /digest/preview and /digest/sample under restricted policy.
	deniedPreviewReq := httptest.NewRequest(http.MethodGet, "/digest/preview", nil)
	deniedPreviewReq = deniedPreviewReq.WithContext(auth.WithUser(deniedPreviewReq.Context(), freeUser))
	deniedPreviewRec := httptest.NewRecorder()
	handler.HandlePreview(deniedPreviewRec, deniedPreviewReq)
	if deniedPreviewRec.Code != http.StatusForbidden {
		t.Fatalf("denied GET /digest/preview = %d, want 403", deniedPreviewRec.Code)
	}
	deniedSampleReq := httptest.NewRequest(http.MethodPost, "/digest/sample", nil)
	deniedSampleReq.Header.Set("Accept", "application/json")
	deniedSampleReq = deniedSampleReq.WithContext(auth.WithUser(deniedSampleReq.Context(), freeUser))
	deniedSampleRec := httptest.NewRecorder()
	handler.HandleSample(deniedSampleRec, deniedSampleReq)
	if deniedSampleRec.Code != http.StatusForbidden {
		t.Fatalf("denied POST /digest/sample = %d, want 403", deniedSampleRec.Code)
	}

	var impBefore int
	if err := st.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM discovery_impressions WHERE user_id = $1`, freeUser.ID).Scan(&impBefore); err != nil {
		t.Fatalf("count impressions before preview: %v", err)
	}

	// GET /digest/preview (standalone & modal) under default unlimited policy
	previewReq := httptest.NewRequest(http.MethodGet, "/digest/preview", nil)
	previewReq = previewReq.WithContext(auth.WithUser(previewReq.Context(), freeUser))
	previewRec := httptest.NewRecorder()
	unlimitedHandler.HandlePreview(previewRec, previewReq)
	if previewRec.Code != http.StatusOK || !strings.Contains(previewRec.Body.String(), "Retro Tech Latest") {
		t.Fatalf("GET /digest/preview = (%d, missing expected video)", previewRec.Code)
	}

	modalReq := httptest.NewRequest(http.MethodGet, "/digest/preview?modal=1", nil)
	modalReq = modalReq.WithContext(auth.WithUser(modalReq.Context(), freeUser))
	modalRec := httptest.NewRecorder()
	unlimitedHandler.HandlePreview(modalRec, modalReq)
	if modalRec.Code != http.StatusOK || !strings.Contains(modalRec.Body.String(), `id="digest-send-sample-btn"`) {
		t.Fatalf("GET /digest/preview?modal=1 = %d, missing send button", modalRec.Code)
	}

	// Preview must be read-only (no new discovery_impressions).
	var impAfter int
	if err := st.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM discovery_impressions WHERE user_id = $1`, freeUser.ID).Scan(&impAfter); err != nil {
		t.Fatalf("count impressions after preview: %v", err)
	}
	if impAfter != impBefore {
		t.Fatalf("preview recorded discovery_impressions: before=%d after=%d", impBefore, impAfter)
	}

	// POST /digest/sample: 3 succeed, 4th returns 429.
	for i := 1; i <= 3; i++ {
		sReq := httptest.NewRequest(http.MethodPost, "/digest/sample", nil)
		sReq.Header.Set("Accept", "application/json")
		sReq = sReq.WithContext(auth.WithUser(sReq.Context(), freeUser))
		sRec := httptest.NewRecorder()
		unlimitedHandler.HandleSample(sRec, sReq)
		if sRec.Code != http.StatusOK {
			t.Fatalf("POST /digest/sample #%d = %d (%s), want 200", i, sRec.Code, sRec.Body.String())
		}
	}
	if msgs := fetchMailpitMessagesForRecipient(t, mailpitAPI, freeEmail); len(msgs) != 4 { // 1 daily + 3 samples
		t.Fatalf("free user Mailpit count after 3 samples = %d, want 4", len(msgs))
	}
	sReq4 := httptest.NewRequest(http.MethodPost, "/digest/sample", nil)
	sReq4.Header.Set("Accept", "application/json")
	sReq4 = sReq4.WithContext(auth.WithUser(sReq4.Context(), freeUser))
	sRec4 := httptest.NewRecorder()
	unlimitedHandler.HandleSample(sRec4, sReq4)
	if sRec4.Code != http.StatusTooManyRequests {
		t.Fatalf("4th POST /digest/sample = %d, want 429", sRec4.Code)
	}

	// Extract signed unsubscribe URL from Pro user's email and test GET (no mutation) + POST (disables digest).
	reUnsub := regexp.MustCompile(`https://viewthen\.example\.com(/digest/unsubscribe\?token=[A-Za-z0-9._-]+)`)
	match := reUnsub.FindStringSubmatch(rawMIME)
	if len(match) < 2 {
		t.Fatalf("could not extract unsubscribe URL from raw MIME")
	}
	unsubPath := match[1]

	// Tampered token -> 400 Bad Request
	badUnsubReq := httptest.NewRequest(http.MethodPost, unsubPath+"tamper", nil)
	badUnsubRec := httptest.NewRecorder()
	handler.HandleUnsubscribePost(badUnsubRec, badUnsubReq)
	if badUnsubRec.Code != http.StatusBadRequest {
		t.Fatalf("tampered POST /digest/unsubscribe = %d, want 400", badUnsubRec.Code)
	}

	// GET /digest/unsubscribe -> 200 confirmation form, NO mutation
	getUnsubReq := httptest.NewRequest(http.MethodGet, unsubPath, nil)
	getUnsubRec := httptest.NewRecorder()
	handler.HandleUnsubscribeGet(getUnsubRec, getUnsubReq)
	if getUnsubRec.Code != http.StatusOK || !strings.Contains(getUnsubRec.Body.String(), "Confirm unsubscribe") {
		t.Fatalf("GET /digest/unsubscribe = %d", getUnsubRec.Code)
	}
	proStillEnabled, err := st.GetUserByID(ctx, proUser.ID)
	if err != nil || !proStillEnabled.DigestEnabled {
		t.Fatalf("GET /digest/unsubscribe mutated user: %+v, err=%v", proStillEnabled, err)
	}

	// POST /digest/unsubscribe -> 200 OK and sets digest_enabled = false
	postUnsubReq := httptest.NewRequest(http.MethodPost, unsubPath, nil)
	postUnsubRec := httptest.NewRecorder()
	handler.HandleUnsubscribePost(postUnsubRec, postUnsubReq)
	if postUnsubRec.Code != http.StatusOK {
		t.Fatalf("POST /digest/unsubscribe = %d (%s), want 200", postUnsubRec.Code, postUnsubRec.Body.String())
	}
	proAfterUnsub, err := st.GetUserByID(ctx, proUser.ID)
	if err != nil || proAfterUnsub.DigestEnabled {
		t.Fatalf("expected proUser digest disabled after POST unsubscribe, got %+v, err=%v", proAfterUnsub, err)
	}

	// Custom replay start date user receives digest for their custom projected date rather than today's month/day.
	customEmail := fmt.Sprintf("custom-digest-%d@example.com", runID)
	t.Cleanup(func() {
		deleteMailpitMessagesForRecipients(t, mailpitAPI, customEmail)
	})
	customUser := createUser(customEmail, "Custom Start Viewer", "pro", "UTC", 7, true)
	customStart := time.Date(2013, time.June, 15, 0, 0, 0, 0, time.UTC)
	customAnchor := time.Date(2026, time.November, 24, 0, 0, 0, 0, time.UTC)
	customUser, err = st.UpdateUserPreferences(ctx, store.UpdateUserPreferencesParams{
		UserID:           customUser.ID,
		SelectedYear:     2013,
		Timezone:         "UTC",
		DigestEnabled:    true,
		DigestHour:       7,
		ReplayStartDate:  &customStart,
		ReplayAnchorDate: &customAnchor,
	})
	if err != nil {
		t.Fatalf("UpdateUserPreferences customUser: %v", err)
	}
	if err := st.SubscribeWithCap(ctx, customUser.ID, sub1, 500); err != nil {
		t.Fatalf("SubscribeWithCap customUser: %v", err)
	}
	if err := st.UpsertVideos(ctx, []store.Video{{
		ID:              "vidCustomJune15",
		ChannelID:       sub1,
		Title:           "Summer 2013 Special",
		PublishedAt:     time.Date(2013, time.June, 15, 16, 0, 0, 0, time.UTC),
		DurationSeconds: 240,
		ViewCount:       75000,
	}}); err != nil {
		t.Fatalf("UpsertVideos custom: %v", err)
	}
	statsCustom, err := rHosted.RunOnce(ctx)
	if err != nil {
		t.Fatalf("RunOnce custom: %v", err)
	}
	if statsCustom.Sent != 1 || statsCustom.Failed != 0 {
		t.Fatalf("statsCustom = %+v, want Sent=1 Failed=0", statsCustom)
	}
	customMsgs := fetchMailpitMessagesForRecipient(t, mailpitAPI, customEmail)
	if len(customMsgs) != 1 {
		t.Fatalf("customMsgs = %d, want 1", len(customMsgs))
	}
	if !strings.Contains(customMsgs[0].Subject, "Summer 2013 Special") {
		t.Fatalf("custom digest subject = %q, want Summer 2013 Special", customMsgs[0].Subject)
	}
	customDetail, _ := fetchMailpitMessageDetail(t, mailpitAPI, customMsgs[0].ID)
	if !strings.Contains(customDetail.HTML, "Jun 15, 2013") {
		t.Fatalf("custom digest HTML missing Jun 15, 2013")
	}
}
