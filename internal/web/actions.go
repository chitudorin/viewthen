package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/timeproj"
)

const maxActionBodyBytes = 64 << 10 // 64 KiB

func (s *Server) handleWatchState(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if s.feedStore == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxActionBodyBytes)
	var req struct {
		VideoID string `json:"video_id"`
		Watched bool   `json:"watched"`
		Hidden  bool   `json:"hidden"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if isActionMaxBytesError(err) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	req.VideoID = strings.TrimSpace(req.VideoID)
	if req.VideoID == "" {
		writeJSONError(w, http.StatusBadRequest, "video_id is required")
		return
	}

	if err := s.feedStore.SetWatchState(r.Context(), user.ID, req.VideoID, req.Watched, req.Hidden); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to update watch state")
		return
	}

	writeJSONPayload(w, http.StatusOK, map[string]any{
		"ok":       true,
		"video_id": req.VideoID,
		"watched":  req.Watched,
		"hidden":   req.Hidden,
	})
}

func (s *Server) handleWatchLater(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if s.feedStore == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxActionBodyBytes)
	var req struct {
		VideoID string `json:"video_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if isActionMaxBytesError(err) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	req.VideoID = strings.TrimSpace(req.VideoID)
	if req.VideoID == "" {
		writeJSONError(w, http.StatusBadRequest, "video_id is required")
		return
	}

	inWatchLater, err := s.feedStore.ToggleWatchLater(r.Context(), user.ID, req.VideoID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to update watch later")
		return
	}
	count, err := s.feedStore.CountUserWatchLater(r.Context(), user.ID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to count watch later")
		return
	}

	writeJSONPayload(w, http.StatusOK, map[string]any{
		"in_watch_later": inWatchLater,
		"count":          count,
	})
}

func (s *Server) handleUpdateYear(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if s.feedStore == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxActionBodyBytes)
	var req struct {
		Year int `json:"year"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if isActionMaxBytesError(err) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	now := s.now()
	if !timeproj.ValidYearAt(req.Year, now) {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("year must be between %d and %d", timeproj.MinYear, timeproj.MaxYearFor(now)))
		return
	}

	var updated store.User
	var updErr error
	if user.ReplayStartDate != nil && user.ReplayAnchorDate != nil {
		loc := timeproj.ParseLocation(user.Timezone)
		projected := timeproj.ProjectSchedule(now, loc, user.ReplaySchedule())
		day := projected.Day
		if maxDay := timeproj.DaysInMonth(req.Year, projected.Month); day > maxDay {
			day = maxDay
		}
		newStart := time.Date(req.Year, projected.Month, day, 0, 0, 0, 0, time.UTC)
		localNow := now.In(loc)
		newAnchor := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, time.UTC)
		updated, updErr = s.feedStore.UpdateUserPreferences(r.Context(), store.UpdateUserPreferencesParams{
			UserID:           user.ID,
			SelectedYear:     int16(req.Year),
			Timezone:         user.Timezone,
			DigestEnabled:    user.DigestEnabled,
			DigestHour:       user.DigestHour,
			ReplayStartDate:  &newStart,
			ReplayAnchorDate: &newAnchor,
		})
	} else {
		updated, updErr = s.feedStore.UpdateUserYear(r.Context(), user.ID, int16(req.Year))
	}
	if updErr != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to update selected year")
		return
	}

	writeJSONPayload(w, http.StatusOK, map[string]any{
		"selected_year": updated.SelectedYear,
	})
}

func (s *Server) handleSettingsSave(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if s.feedStore == nil {
		http.Error(w, "store unavailable", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxActionBodyBytes)
	if err := r.ParseForm(); err != nil {
		if isActionMaxBytesError(err) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Redirect(w, r, "/settings?error="+url.QueryEscape("Invalid form submission."), http.StatusSeeOther)
		return
	}

	now := s.now()
	year, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("selected_year")))
	if err != nil || !timeproj.ValidYearAt(year, now) {
		http.Redirect(w, r, "/settings?error="+url.QueryEscape(fmt.Sprintf("Year must be between %d and %d.", timeproj.MinYear, timeproj.MaxYearFor(now))), http.StatusSeeOther)
		return
	}

	tz := strings.TrimSpace(r.PostFormValue("timezone"))
	if tz == "" {
		http.Redirect(w, r, "/settings?error="+url.QueryEscape("Timezone is required."), http.StatusSeeOther)
		return
	}
	if _, err := time.LoadLocation(tz); err != nil {
		http.Redirect(w, r, "/settings?error="+url.QueryEscape("Invalid timezone."), http.StatusSeeOther)
		return
	}

	canUseDigest := store.CanUseProFeatures(user, s.selfHosted)
	digestEnabled := false
	digestHour := user.DigestHour
	if canUseDigest {
		rawEnabled := strings.ToLower(strings.TrimSpace(r.PostFormValue("digest_enabled")))
		digestEnabled = rawEnabled == "1" || rawEnabled == "true" || rawEnabled == "on"
		if rawHour := strings.TrimSpace(r.PostFormValue("digest_hour")); rawHour != "" {
			h, err := strconv.Atoi(rawHour)
			if err != nil || h < 0 || h > 23 {
				http.Redirect(w, r, "/settings?error="+url.QueryEscape("Digest hour must be between 0 and 23."), http.StatusSeeOther)
				return
			}
			digestHour = int16(h)
		}
	}

	var replayStartDate, replayAnchorDate *time.Time
	replayMode := strings.ToLower(strings.TrimSpace(r.PostFormValue("replay_date_mode")))
	if replayMode == "custom" {
		month, mErr := strconv.Atoi(strings.TrimSpace(r.PostFormValue("replay_start_month")))
		day, dErr := strconv.Atoi(strings.TrimSpace(r.PostFormValue("replay_start_day")))
		maxDay := timeproj.DaysInMonth(year, time.Month(month))
		if mErr != nil || dErr != nil || month < 1 || month > 12 || day < 1 || day > maxDay {
			http.Redirect(w, r, "/settings?error="+url.QueryEscape("Invalid start date for the selected year and month."), http.StatusSeeOther)
			return
		}
		start := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
		var anchor time.Time
		if user.ReplayStartDate != nil && user.ReplayAnchorDate != nil &&
			user.ReplayStartDate.Year() == start.Year() &&
			user.ReplayStartDate.Month() == start.Month() &&
			user.ReplayStartDate.Day() == start.Day() {
			anchor = *user.ReplayAnchorDate
		} else {
			loc := timeproj.ParseLocation(tz)
			localNow := now.In(loc)
			anchor = time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, time.UTC)
		}
		replayStartDate = &start
		replayAnchorDate = &anchor
	}

	if _, err := s.feedStore.UpdateUserPreferences(r.Context(), store.UpdateUserPreferencesParams{
		UserID:           user.ID,
		SelectedYear:     int16(year),
		Timezone:         tz,
		DigestEnabled:    digestEnabled,
		DigestHour:       digestHour,
		ReplayStartDate:  replayStartDate,
		ReplayAnchorDate: replayAnchorDate,
	}); err != nil {
		http.Error(w, "failed to save settings", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/settings?saved=1", http.StatusSeeOther)
}

func (s *Server) handleSettingsPlan(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if s.feedStore == nil {
		http.Error(w, "store unavailable", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxActionBodyBytes)
	if err := r.ParseForm(); err != nil {
		if isActionMaxBytesError(err) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Redirect(w, r, "/settings?error="+url.QueryEscape("Invalid form submission."), http.StatusSeeOther)
		return
	}

	plan := strings.ToLower(strings.TrimSpace(r.PostFormValue("plan")))
	if plan != "free" && plan != "pro" {
		http.Redirect(w, r, "/settings?error="+url.QueryEscape("Plan must be free or pro."), http.StatusSeeOther)
		return
	}

	if _, err := s.feedStore.UpdateUserPlan(r.Context(), user.ID, plan); err != nil {
		http.Error(w, "failed to update plan", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/settings?saved=1", http.StatusSeeOther)
}

func (s *Server) handleRotateRSSToken(w http.ResponseWriter, r *http.Request) {
	wantsJSON := strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") ||
		r.Header.Get("X-Requested-With") == "fetch"

	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		if wantsJSON {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !store.CanUseProFeatures(user, s.selfHosted) {
		if wantsJSON {
			writeJSONError(w, http.StatusForbidden, "private RSS feeds require a Pro plan")
			return
		}
		http.Redirect(w, r, "/settings?error="+url.QueryEscape("Private RSS feeds require a Pro plan."), http.StatusSeeOther)
		return
	}
	if s.feedStore == nil {
		if wantsJSON {
			writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
			return
		}
		http.Error(w, "store unavailable", http.StatusServiceUnavailable)
		return
	}

	newToken, err := s.feedStore.RotateRSSToken(r.Context(), user.ID)
	if err != nil {
		if wantsJSON {
			writeJSONError(w, http.StatusInternalServerError, "failed to rotate RSS token")
			return
		}
		http.Error(w, "failed to rotate RSS token", http.StatusInternalServerError)
		return
	}

	rssURL := strings.TrimRight(s.appBaseURL, "/") + "/rss/" + url.PathEscape(newToken) + ".xml"
	if wantsJSON {
		writeJSONPayload(w, http.StatusOK, map[string]any{
			"rss_url":   rssURL,
			"rss_token": newToken,
		})
		return
	}

	http.Redirect(w, r, "/settings?saved=1", http.StatusSeeOther)
}

func isActionMaxBytesError(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

func writeJSONPayload(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSONPayload(w, status, struct {
		Error string `json:"error"`
	}{
		Error: msg,
	})
}
