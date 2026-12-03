package subscriptions

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/takeout"
)

const maxRequestBodyBytes = (2 << 20) + (512 << 10) // 2.5 MiB

// Handler exposes HTTP endpoints for Takeout import preview/confirm,
// single subscribe/swap/unsubscribe, and live indexing status.
type Handler struct {
	svc *Service
}

// NewHandler constructs a subscriptions HTTP handler backed by svc.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// RegisterRoutes mounts the authenticated subscription endpoints onto mux.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.Handle("POST /subscriptions/import/preview", auth.RequireAuth(http.HandlerFunc(h.handleImportPreview)))
	mux.Handle("POST /subscriptions/import/confirm", auth.RequireAuth(http.HandlerFunc(h.handleImportConfirm)))
	mux.Handle("POST /subscriptions/subscribe", auth.RequireAuth(http.HandlerFunc(h.handleSubscribe)))
	mux.Handle("POST /subscriptions/unsubscribe", auth.RequireAuth(http.HandlerFunc(h.handleUnsubscribe)))
	mux.Handle("GET /api/subscriptions/status", auth.RequireAuth(http.HandlerFunc(h.handleStatus)))
}

func (h *Handler) handleImportPreview(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)

	reader, closeFn, err := extractCSVReader(r)
	if err != nil {
		if isMaxBytesError(err) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request body exceeds 2.5 MiB limit")
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if closeFn != nil {
		defer closeFn()
	}

	preview, err := h.svc.PreviewImport(r.Context(), user, reader)
	if err != nil {
		switch {
		case errors.Is(err, ErrRateLimited):
			writeJSONError(w, http.StatusTooManyRequests, "rate limit exceeded; please try again shortly")
		case errors.Is(err, takeout.ErrInputTooLarge):
			writeJSONError(w, http.StatusRequestEntityTooLarge, err.Error())
		case errors.Is(err, takeout.ErrTooManyRows):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		case isCSVParseError(err):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		default:
			writeJSONError(w, http.StatusInternalServerError, "failed to preview import")
		}
		return
	}

	writeJSON(w, http.StatusOK, preview)
}

func (h *Handler) handleImportConfirm(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)

	channels, err := decodeConfirmChannels(r)
	if err != nil {
		if isMaxBytesError(err) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request body exceeds 2.5 MiB limit")
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	res, err := h.svc.ConfirmImport(r.Context(), user, channels)
	if err != nil {
		h.writeServiceError(w, err, "failed to confirm import")
		return
	}

	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleSubscribe(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)

	var req struct {
		ChannelID     string `json:"channel_id"`
		Title         string `json:"title"`
		SwapChannelID string `json:"swap_channel_id"`
	}
	if isJSONContentType(r.Header.Get("Content-Type")) {
		if err := decodeJSONBody(r.Body, &req); err != nil {
			if isMaxBytesError(err) {
				writeJSONError(w, http.StatusRequestEntityTooLarge, "request body exceeds 2.5 MiB limit")
				return
			}
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	} else {
		if err := r.ParseForm(); err != nil {
			if isMaxBytesError(err) {
				writeJSONError(w, http.StatusRequestEntityTooLarge, "request body exceeds 2.5 MiB limit")
				return
			}
			writeJSONError(w, http.StatusBadRequest, "invalid form body")
			return
		}
		req.ChannelID = r.FormValue("channel_id")
		req.Title = r.FormValue("title")
		req.SwapChannelID = r.FormValue("swap_channel_id")
	}

	res, err := h.svc.Subscribe(r.Context(), user, req.ChannelID, req.Title, req.SwapChannelID)
	if err != nil {
		h.writeServiceError(w, err, "failed to subscribe")
		return
	}

	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleUnsubscribe(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)

	var req struct {
		ChannelID string `json:"channel_id"`
	}
	if isJSONContentType(r.Header.Get("Content-Type")) {
		if err := decodeJSONBody(r.Body, &req); err != nil {
			if isMaxBytesError(err) {
				writeJSONError(w, http.StatusRequestEntityTooLarge, "request body exceeds 2.5 MiB limit")
				return
			}
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	} else {
		if err := r.ParseForm(); err != nil {
			if isMaxBytesError(err) {
				writeJSONError(w, http.StatusRequestEntityTooLarge, "request body exceeds 2.5 MiB limit")
				return
			}
			writeJSONError(w, http.StatusBadRequest, "invalid form body")
			return
		}
		req.ChannelID = r.FormValue("channel_id")
	}

	status, err := h.svc.Unsubscribe(r.Context(), user, req.ChannelID)
	if err != nil {
		h.writeServiceError(w, err, "failed to unsubscribe")
		return
	}

	writeJSON(w, http.StatusOK, struct {
		Status store.IndexingStatus `json:"status"`
	}{
		Status: status,
	})
}

func (h *Handler) handleStatus(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	res, err := h.svc.Status(r.Context(), user)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to load subscription status")
		return
	}

	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) writeServiceError(w http.ResponseWriter, err error, fallback string) {
	var capErr *store.ChannelCapReachedError
	if errors.Is(err, store.ErrChannelCapReached) && errors.As(err, &capErr) {
		writeJSON(w, http.StatusConflict, struct {
			Error   string `json:"error"`
			Code    string `json:"code"`
			Current int    `json:"current"`
			Cap     int    `json:"cap"`
		}{
			Error:   capErr.Error(),
			Code:    "channel_cap_reached",
			Current: capErr.Current,
			Cap:     capErr.Cap,
		})
		return
	}

	if errors.Is(err, ErrRateLimited) {
		writeJSONError(w, http.StatusTooManyRequests, "rate limit exceeded; please try again shortly")
		return
	}
	if errors.Is(err, ErrInvalidChannelID) || errors.Is(err, ErrInvalidSwapChannelID) || errors.Is(err, ErrNoChannels) {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	writeJSONError(w, http.StatusInternalServerError, fallback)
}

func extractCSVReader(r *http.Request) (io.Reader, func() error, error) {
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))

	if strings.HasPrefix(ct, "multipart/form-data") {
		if r.MultipartForm == nil {
			if err := r.ParseMultipartForm(maxRequestBodyBytes); err != nil {
				return nil, nil, err
			}
		}
		file, hdr, err := r.FormFile("file")
		if err == nil {
			if hdr != nil && hdr.Size > takeout.MaxInputBytes {
				_ = file.Close()
				return nil, nil, takeout.ErrInputTooLarge
			}
			return file, file.Close, nil
		}
		if !errors.Is(err, http.ErrMissingFile) {
			return nil, nil, err
		}
		csvVal := r.FormValue("csv")
		if strings.TrimSpace(csvVal) == "" {
			return nil, nil, errors.New("missing multipart file or csv field")
		}
		return strings.NewReader(csvVal), nil, nil
	}

	if isJSONContentType(ct) {
		var payload struct {
			CSV string `json:"csv"`
		}
		if err := decodeJSONBody(r.Body, &payload); err != nil {
			return nil, nil, err
		}
		if strings.TrimSpace(payload.CSV) == "" {
			return nil, nil, errors.New("missing csv field")
		}
		return strings.NewReader(payload.CSV), nil, nil
	}

	if err := r.ParseForm(); err != nil {
		return nil, nil, err
	}
	csvVal := r.FormValue("csv")
	if strings.TrimSpace(csvVal) == "" {
		return nil, nil, errors.New("missing csv field")
	}
	return strings.NewReader(csvVal), nil, nil
}

func decodeConfirmChannels(r *http.Request) ([]takeout.Channel, error) {
	if isJSONContentType(r.Header.Get("Content-Type")) {
		var payload struct {
			Channels []struct {
				ChannelID string `json:"channel_id"`
				ID        string `json:"id"`
				Title     string `json:"title"`
			} `json:"channels"`
			ChannelIDs []string `json:"channel_ids"`
		}
		if err := decodeJSONBody(r.Body, &payload); err != nil {
			return nil, err
		}
		if len(payload.Channels) > 0 {
			out := make([]takeout.Channel, 0, len(payload.Channels))
			for _, c := range payload.Channels {
				id := strings.TrimSpace(c.ChannelID)
				if id == "" {
					id = strings.TrimSpace(c.ID)
				}
				out = append(out, takeout.Channel{ID: id, Title: c.Title})
			}
			return out, nil
		}
		if len(payload.ChannelIDs) > 0 {
			out := make([]takeout.Channel, 0, len(payload.ChannelIDs))
			for _, id := range payload.ChannelIDs {
				out = append(out, takeout.Channel{ID: strings.TrimSpace(id)})
			}
			return out, nil
		}
		return nil, ErrNoChannels
	}

	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	var out []takeout.Channel
	for _, raw := range r.Form["channel_ids"] {
		for _, part := range strings.Split(raw, ",") {
			id := strings.TrimSpace(part)
			if id == "" {
				continue
			}
			out = append(out, takeout.Channel{ID: id})
		}
	}
	if len(out) == 0 {
		return nil, ErrNoChannels
	}
	return out, nil
}

func decodeJSONBody(body io.Reader, dst any) error {
	dec := json.NewDecoder(body)
	return dec.Decode(dst)
}

func isJSONContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	return strings.HasPrefix(ct, "application/json")
}

func isMaxBytesError(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

func isCSVParseError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "takeout: parse csv:")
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
