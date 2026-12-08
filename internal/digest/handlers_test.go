package digest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/entitlements"
	"github.com/chitudorin/viewthen/internal/store"
)

type stubDigestStore struct{}

func (stubDigestStore) PauseInactiveDigestUsers(context.Context, time.Time, int) (int64, error) {
	return 0, nil
}
func (stubDigestStore) ListDigestEligibleUsers(context.Context) ([]store.User, error) {
	return nil, nil
}
func (stubDigestStore) ListUserFeedVideos(context.Context, store.FeedQuery) ([]store.FeedVideo, error) {
	return nil, nil
}
func (stubDigestStore) HasDailyDigestLog(context.Context, int64, time.Time) (bool, error) {
	return false, nil
}
func (stubDigestStore) CountUserSamplesOnDate(context.Context, int64, time.Time) (int, error) {
	return 0, nil
}
func (stubDigestStore) RecordDigestLog(context.Context, store.DigestLog) (store.DigestLog, error) {
	return store.DigestLog{}, nil
}
func (stubDigestStore) DisableUserDigest(context.Context, int64) error {
	return nil
}

func TestHTTPHandlerDigestEntitlementGate(t *testing.T) {
	deniedMsg := "Upgrade to Pro for daily email digests."
	policy := entitlements.PolicyFunc(func(_ context.Context, _ entitlements.UserInfo) entitlements.Entitlement {
		return entitlements.Entitlement{
			CanUseDigest:    false,
			DigestDeniedMsg: deniedMsg,
		}
	})
	handler := NewHTTPHandler(HandlerConfig{
		Store:         stubDigestStore{},
		SessionSecret: "0123456789abcdef0123456789abcdef",
		Policy:        policy,
	})
	user := store.User{ID: 7, Email: "free@example.com", Plan: "free"}

	t.Run("GET /digest/preview forbidden when CanUseDigest is false", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/digest/preview", nil)
		req = req.WithContext(auth.WithUser(req.Context(), user))
		rec := httptest.NewRecorder()
		handler.HandlePreview(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), deniedMsg) {
			t.Fatalf("body = %q, want %q", rec.Body.String(), deniedMsg)
		}
	})

	t.Run("POST /digest/sample forbidden JSON when CanUseDigest is false", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/digest/sample", nil)
		req.Header.Set("Accept", "application/json")
		req = req.WithContext(auth.WithUser(req.Context(), user))
		rec := httptest.NewRecorder()
		handler.HandleSample(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		var body struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal JSON: %v", err)
		}
		if body.Error != deniedMsg {
			t.Fatalf("error = %q, want %q", body.Error, deniedMsg)
		}
	})
}

func TestUnsubscribePageUsesRetroCRTLogo(t *testing.T) {
	now := time.Date(2026, time.November, 24, 12, 0, 0, 0, time.UTC)
	secret := "0123456789abcdef0123456789abcdef"
	token, err := SignUnsubscribeToken(secret, 42, now)
	if err != nil {
		t.Fatalf("SignUnsubscribeToken: %v", err)
	}

	handler := NewHTTPHandler(HandlerConfig{
		SessionSecret: secret,
		Now:           func() time.Time { return now },
	})

	req := httptest.NewRequest(http.MethodGet, "/digest/unsubscribe?token="+token, nil)
	rec := httptest.NewRecorder()
	handler.HandleUnsubscribeGet(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="vtUnsubLogoRed"`) || !strings.Contains(body, `aria-label="ViewThen"`) {
		t.Fatalf("unsubscribe page missing retro CRT ViewThen logo SVG")
	}
	if strings.Contains(body, "vtUnsubRed") || strings.Contains(body, "M35.2 4.1") {
		t.Fatalf("unsubscribe page still contains old YouTube-style squircle SVG")
	}
}
