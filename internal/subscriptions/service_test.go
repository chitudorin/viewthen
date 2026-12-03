package subscriptions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/entitlements"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/takeout"
)

type stubStore struct {
	subs         map[string]store.Channel
	eraStats     map[string]store.ChannelEraStat
	status       store.IndexingStatus
	bulkCalls    int
	lastPriority int16
	lastCap      int
	enqueuedJobs []string
	swapErr      error
	bulkErr      error
}

func newStubStore() *stubStore {
	return &stubStore{
		subs:     make(map[string]store.Channel),
		eraStats: make(map[string]store.ChannelEraStat),
	}
}

func (s *stubStore) ListUserSubscriptions(_ context.Context, _ int64) ([]store.Channel, error) {
	out := make([]store.Channel, 0, len(s.subs))
	for _, c := range s.subs {
		out = append(out, c)
	}
	return out, nil
}

func (s *stubStore) SwapSubscriptionWithCap(_ context.Context, _ int64, addChannelID, addTitle, removeChannelID string, channelCap int) error {
	s.lastCap = channelCap
	if s.swapErr != nil {
		return s.swapErr
	}
	if removeChannelID != "" {
		delete(s.subs, removeChannelID)
	}
	if _, exists := s.subs[addChannelID]; !exists && channelCap > 0 && len(s.subs) >= channelCap {
		return &store.ChannelCapReachedError{Current: len(s.subs), Cap: channelCap}
	}
	if _, exists := s.subs[addChannelID]; !exists {
		s.subs[addChannelID] = store.Channel{ID: addChannelID, Title: addTitle, IndexStatus: "pending"}
	}
	return nil
}

func (s *stubStore) BulkImportSubscriptions(_ context.Context, _ int64, inputs []store.ChannelImportInput, channelCap int, priority, _ int16) (store.ImportResult, error) {
	s.bulkCalls++
	s.lastCap = channelCap
	s.lastPriority = priority
	if s.bulkErr != nil {
		return store.ImportResult{}, s.bulkErr
	}
	if channelCap > 0 && len(s.subs)+len(inputs) > channelCap {
		return store.ImportResult{}, &store.ChannelCapReachedError{Current: len(s.subs), Cap: channelCap}
	}
	for _, in := range inputs {
		s.subs[in.ChannelID] = store.Channel{ID: in.ChannelID, Title: in.Title, IndexStatus: "pending"}
	}
	return store.ImportResult{
		ImportedCount:      len(inputs),
		JobsEnqueued:       len(inputs),
		TotalSubscriptions: len(s.subs),
	}, nil
}

func (s *stubStore) Unsubscribe(_ context.Context, _ int64, channelID string) error {
	delete(s.subs, channelID)
	return nil
}

func (s *stubStore) PreviewChannelEraStats(_ context.Context, _ []string) (map[string]store.ChannelEraStat, error) {
	return s.eraStats, nil
}

func (s *stubStore) GetUserIndexingStatus(_ context.Context, _ int64) (store.IndexingStatus, error) {
	if s.status.Summary != "" {
		return s.status, nil
	}
	return store.IndexingStatus{
		Total:   len(s.subs),
		Ready:   len(s.subs),
		Summary: fmt.Sprintf("%d of %d ready", len(s.subs), len(s.subs)),
	}, nil
}

func (s *stubStore) GetChannel(_ context.Context, id string) (store.Channel, error) {
	c, ok := s.subs[id]
	if !ok {
		return store.Channel{ID: id, IndexStatus: "pending"}, nil
	}
	return c, nil
}

func (s *stubStore) EnqueueIndexJob(_ context.Context, channelID, _ string, priority, _ int16) (store.IndexJob, error) {
	s.lastPriority = priority
	s.enqueuedJobs = append(s.enqueuedJobs, channelID)
	return store.IndexJob{ChannelID: channelID, Priority: priority}, nil
}

func TestPreviewImportSmartEraMatchAndYearStats(t *testing.T) {
	st := newStubStore()

	// Build 25 channels:
	// - 18 cached & active in 2013 (with varying counts)
	// - 4 cached & active only in 2011 (not in 2013)
	// - 3 uncached
	var csvBuilder strings.Builder
	csvBuilder.WriteString("Channel Id,Channel Url,Channel Title\n")

	var active2013IDs []string
	for i := 1; i <= 18; i++ {
		id := fmt.Sprintf("UC%022d", i)
		active2013IDs = append(active2013IDs, id)
		st.eraStats[id] = store.ChannelEraStat{
			ChannelID:   id,
			Title:       fmt.Sprintf("Era2013_%02d", i),
			IndexStatus: "ready",
			Cached:      true,
			YearCounts:  map[int]int{2013: i * 3},
			TotalEra:    i * 3,
		}
		csvBuilder.WriteString(id + ",,\n")
	}

	var otherCachedIDs []string
	for i := 19; i <= 22; i++ {
		id := fmt.Sprintf("UC%022d", i)
		otherCachedIDs = append(otherCachedIDs, id)
		st.eraStats[id] = store.ChannelEraStat{
			ChannelID:   id,
			Title:       fmt.Sprintf("Era2011_%02d", i),
			IndexStatus: "ready",
			Cached:      true,
			YearCounts:  map[int]int{2011: 52},
			TotalEra:    52,
		}
		csvBuilder.WriteString(id + ",,\n")
	}

	for i := 23; i <= 25; i++ {
		id := fmt.Sprintf("UC%022d", i)
		csvBuilder.WriteString(fmt.Sprintf("%s,,Uncached_%02d\n", id, i))
	}

	cappedPolicy := entitlements.PolicyFunc(func(_ context.Context, u entitlements.UserInfo) entitlements.Entitlement {
		return entitlements.Entitlement{ChannelCap: 20, JobPriority: 2}
	})
	svc := NewService(Config{Store: st, Policy: cappedPolicy})
	freeUser := store.User{ID: 1, Plan: "free", SelectedYear: 2013}

	preview, err := svc.PreviewImport(context.Background(), freeUser, strings.NewReader(csvBuilder.String()))
	if err != nil {
		t.Fatalf("PreviewImport failed: %v", err)
	}
	if preview.Cap != 20 || preview.SelectedCount != 20 || preview.TotalParsed != 25 {
		t.Fatalf("unexpected preview counts: cap=%d selected=%d parsed=%d", preview.Cap, preview.SelectedCount, preview.TotalParsed)
	}

	// Highest 2013 upload count must be selected first (#18 with 54 uploads).
	if preview.Channels[0].ChannelID != active2013IDs[17] || !preview.Channels[0].Selected {
		t.Fatalf("top channel = %+v, want %s", preview.Channels[0], active2013IDs[17])
	}
	// All 18 active 2013 channels + first 2 other cached channels (19, 20) should be selected; 21..25 unselected.
	if preview.Channels[18].ChannelID != otherCachedIDs[0] || !preview.Channels[18].Selected {
		t.Fatalf("channel[18] = %+v", preview.Channels[18])
	}
	if preview.Channels[19].ChannelID != otherCachedIDs[1] || !preview.Channels[19].Selected {
		t.Fatalf("channel[19] = %+v", preview.Channels[19])
	}
	if preview.Channels[20].Selected {
		t.Fatalf("channel[20] should not be selected under Free cap 20")
	}

	// Verify 2011 aggregate year stats: 4 active channels, 208 uploads -> 4.0 weekly uploads.
	var found2011 YearStat
	for _, ys := range preview.YearStats {
		if ys.Year == 2011 {
			found2011 = ys
		}
	}
	if found2011.ActiveChannels != 4 || found2011.TotalUploads != 208 || found2011.WeeklyUploads != 4.0 {
		t.Fatalf("unexpected 2011 year stat: %+v", found2011)
	}

	// Default nil policy selects all 25 channels with cap=0.
	unlimSvc := NewService(Config{Store: st})
	unlimPreview, err := unlimSvc.PreviewImport(context.Background(), freeUser, strings.NewReader(csvBuilder.String()))
	if err != nil {
		t.Fatalf("unlimited PreviewImport failed: %v", err)
	}
	if unlimPreview.Cap != 0 || unlimPreview.SelectedCount != 25 {
		t.Fatalf("unlimited preview = (cap=%d, selected=%d), want (0, 25)", unlimPreview.Cap, unlimPreview.SelectedCount)
	}
}

func TestHandlersMultipartJSONFormAndCapConflict(t *testing.T) {
	st := newStubStore()
	svc := NewService(Config{
		Store: st,
		Policy: entitlements.PolicyFunc(func(context.Context, entitlements.UserInfo) entitlements.Entitlement {
			return entitlements.Entitlement{ChannelCap: 20, JobPriority: 2, UpgradeURL: "/billing"}
		}),
	})
	h := NewHandler(svc)

	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	user := store.User{ID: 7, Email: "u@example.com", Plan: "free", SelectedYear: 2013}
	withAuth := func(req *http.Request) *http.Request {
		return req.WithContext(auth.WithUser(req.Context(), user))
	}

	// 1. Unauthenticated returns 401 on /api/subscriptions/status.
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/subscriptions/status", nil)
	unauthRec := httptest.NewRecorder()
	mux.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", unauthRec.Code)
	}

	// 2. Multipart upload to POST /subscriptions/import/preview.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "subscriptions.csv")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	id1 := "UC_x5XG1OV2P6uZZ5FSM9Ttw"
	_, _ = fw.Write([]byte("Channel Id,Channel Url,Channel Title\n" + id1 + ",,Google Developers\n"))
	_ = mw.Close()

	prevReq := withAuth(httptest.NewRequest(http.MethodPost, "/subscriptions/import/preview", &body))
	prevReq.Header.Set("Content-Type", mw.FormDataContentType())
	prevRec := httptest.NewRecorder()
	mux.ServeHTTP(prevRec, prevReq)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body=%s", prevRec.Code, prevRec.Body.String())
	}

	// 3. Confirm import JSON returns 409 Conflict with structured JSON when cap reached.
	st.bulkErr = &store.ChannelCapReachedError{Current: 20, Cap: 20}
	confirmBody := fmt.Sprintf(`{"channels":[{"channel_id":%q,"title":"Google Developers"}]}`, id1)
	confReq := withAuth(httptest.NewRequest(http.MethodPost, "/subscriptions/import/confirm", strings.NewReader(confirmBody)))
	confReq.Header.Set("Content-Type", "application/json")
	confRec := httptest.NewRecorder()
	mux.ServeHTTP(confRec, confReq)
	if confRec.Code != http.StatusConflict {
		t.Fatalf("confirm cap conflict = %d, want 409 (%s)", confRec.Code, confRec.Body.String())
	}
	var errPayload map[string]any
	if err := json.Unmarshal(confRec.Body.Bytes(), &errPayload); err != nil {
		t.Fatalf("decode 409 JSON: %v", err)
	}
	if errPayload["code"] != "channel_cap_reached" || errPayload["current"] != float64(20) || errPayload["cap"] != float64(20) {
		t.Fatalf("unexpected 409 payload: %+v", errPayload)
	}

	// 4. Subscribe form POST succeeds and enqueues job, then unsubscribe removes it.
	st.bulkErr = nil
	form := url.Values{"channel_id": {id1}, "title": {"Google Developers"}}
	subReq := withAuth(httptest.NewRequest(http.MethodPost, "/subscriptions/subscribe", strings.NewReader(form.Encode())))
	subReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	subRec := httptest.NewRecorder()
	mux.ServeHTTP(subRec, subReq)
	if subRec.Code != http.StatusOK {
		t.Fatalf("subscribe = %d, body=%s", subRec.Code, subRec.Body.String())
	}
	if len(st.enqueuedJobs) != 1 || st.enqueuedJobs[0] != id1 {
		t.Fatalf("enqueuedJobs = %v, want [%s]", st.enqueuedJobs, id1)
	}

	unsubReq := withAuth(httptest.NewRequest(http.MethodPost, "/subscriptions/unsubscribe", strings.NewReader(fmt.Sprintf(`{"channel_id":%q}`, id1))))
	unsubReq.Header.Set("Content-Type", "application/json")
	unsubRec := httptest.NewRecorder()
	mux.ServeHTTP(unsubRec, unsubReq)
	if unsubRec.Code != http.StatusOK {
		t.Fatalf("unsubscribe = %d, body=%s", unsubRec.Code, unsubRec.Body.String())
	}

	// 5. Invalid channel ID returns 400.
	badSubReq := withAuth(httptest.NewRequest(http.MethodPost, "/subscriptions/subscribe", strings.NewReader(`{"channel_id":"bad"}`)))
	badSubReq.Header.Set("Content-Type", "application/json")
	badSubRec := httptest.NewRecorder()
	mux.ServeHTTP(badSubRec, badSubReq)
	if badSubRec.Code != http.StatusBadRequest {
		t.Fatalf("bad channel_id subscribe = %d, want 400", badSubRec.Code)
	}

	// Verify ErrInvalidChannelID sentinel is returned by service directly too.
	_, err = svc.ConfirmImport(context.Background(), user, []takeout.Channel{{ID: "bad"}})
	if !errors.Is(err, ErrInvalidChannelID) {
		t.Fatalf("ConfirmImport err = %v, want ErrInvalidChannelID", err)
	}

	// Verify Status propagates UpgradeURL from Policy.
	statusRes, err := svc.Status(context.Background(), user)
	if err != nil || statusRes.UpgradeURL != "/billing" || statusRes.Cap != 20 {
		t.Fatalf("Status() = (%+v, %v), want Cap=20 UpgradeURL=/billing", statusRes, err)
	}
}

func TestRateLimiterAndErrorChannelCooldown(t *testing.T) {
	st := newStubStore()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	svc := NewService(Config{
		Store:                  st,
		Now:                    func() time.Time { return now },
		RateLimitWindow:        10 * time.Minute,
		MaxSubscribesPerWindow: 2,
		MaxImportsPerWindow:    1,
	})
	h := NewHandler(svc)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	user := store.User{ID: 42, Email: "rate@example.com", SelectedYear: 2013}
	withAuth := func(req *http.Request) *http.Request {
		return req.WithContext(auth.WithUser(req.Context(), user))
	}

	idMissing := "UC_MISSING_0000000000001"
	idRecentErr := "UC_RECENT_ERR_0000000001"
	idStaleErr := "UC_STALE_ERR_00000000001"
	st.subs[idMissing] = store.Channel{ID: idMissing, IndexStatus: "error", LastError: errChannelNotFound, UpdatedAt: now.Add(-48 * time.Hour)}
	st.subs[idRecentErr] = store.Channel{ID: idRecentErr, IndexStatus: "error", LastError: "youtube 503", UpdatedAt: now.Add(-2 * time.Hour)}
	st.subs[idStaleErr] = store.Channel{ID: idStaleErr, IndexStatus: "error", LastError: "youtube 503", UpdatedAt: now.Add(-25 * time.Hour)}

	// 1. Missing and recent-error channels do not enqueue jobs.
	if _, err := svc.Subscribe(context.Background(), user, idMissing, "Missing", ""); err != nil {
		t.Fatalf("Subscribe idMissing: %v", err)
	}
	if _, err := svc.Subscribe(context.Background(), user, idRecentErr, "Recent", ""); err != nil {
		t.Fatalf("Subscribe idRecentErr: %v", err)
	}
	if len(st.enqueuedJobs) != 0 {
		t.Fatalf("expected 0 enqueued jobs for missing/recent error channels, got %v", st.enqueuedJobs)
	}

	// 2. Third subscribe within window triggers ErrRateLimited -> 429 Too Many Requests.
	req := withAuth(httptest.NewRequest(http.MethodPost, "/subscriptions/subscribe", strings.NewReader(fmt.Sprintf(`{"channel_id":%q}`, idStaleErr))))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd subscribe status = %d, want 429 (%s)", rec.Code, rec.Body.String())
	}

	// 3. Advancing past window restores allowance and stale error (>24h) re-enqueues.
	now = now.Add(11 * time.Minute)
	if _, err := svc.Subscribe(context.Background(), user, idStaleErr, "Stale", ""); err != nil {
		t.Fatalf("Subscribe idStaleErr after window: %v", err)
	}
	if len(st.enqueuedJobs) != 1 || st.enqueuedJobs[0] != idStaleErr {
		t.Fatalf("enqueuedJobs = %v, want [%s]", st.enqueuedJobs, idStaleErr)
	}

	// 4. Import rate limit returns 429 on 2nd import in window.
	if _, err := svc.PreviewImport(context.Background(), user, strings.NewReader("Channel Id\n"+idStaleErr+"\n")); err != nil {
		t.Fatalf("1st PreviewImport failed: %v", err)
	}
	impReq := withAuth(httptest.NewRequest(http.MethodPost, "/subscriptions/import/preview", strings.NewReader(`{"csv":"Channel Id\n`+idStaleErr+`\n"}`)))
	impReq.Header.Set("Content-Type", "application/json")
	impRec := httptest.NewRecorder()
	mux.ServeHTTP(impRec, impReq)
	if impRec.Code != http.StatusTooManyRequests {
		t.Fatalf("2nd import preview status = %d, want 429", impRec.Code)
	}
}
