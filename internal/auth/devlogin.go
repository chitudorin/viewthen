package auth

import (
	"errors"
	"html/template"
	"net/http"
	"net/mail"
	"strings"

	"github.com/chitudorin/viewthen/internal/store"
)

const maxDevLoginBodyBytes = 8 << 10

var devLoginTmpl = template.Must(template.New("dev_login").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>ViewThen Local Dev Sign In</title>
</head>
<body>
<h1>Local Dev Sign In</h1>
<form method="post" action="/auth/dev-login">
  <input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
  <label for="email">Email</label>
  <input id="email" type="email" name="email" required>
  <label for="display_name">Display Name</label>
  <input id="display_name" type="text" name="display_name">
  <button type="submit">Sign in</button>
</form>
</body>
</html>
`))

// HandleDevLoginPage renders a minimal local dev sign-in form with a CSRF token.
func (h *Handler) HandleDevLoginPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = devLoginTmpl.Execute(w, struct {
		CSRFToken string
	}{
		CSRFToken: CSRFToken(r, h.sessionSecret),
	})
}

// HandleDevLoginSubmit authenticates a local user by email when DEV_LOGIN=true.
func (h *Handler) HandleDevLoginSubmit(w http.ResponseWriter, r *http.Request) {
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxDevLoginBodyBytes)
	}
	if err := r.ParseForm(); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid form submission", http.StatusBadRequest)
		return
	}

	email := strings.ToLower(strings.TrimSpace(r.PostFormValue("email")))
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || !strings.Contains(email, "@") {
		http.Error(w, "valid email is required", http.StatusBadRequest)
		return
	}

	displayName := strings.TrimSpace(r.PostFormValue("display_name"))
	if displayName == "" {
		displayName = strings.SplitN(email, "@", 2)[0]
	}

	user, err := h.store.UpsertGoogleUser(r.Context(), store.UpsertGoogleUserParams{
		GoogleSub:   "",
		Email:       email,
		DisplayName: displayName,
	})
	if err != nil {
		if errors.Is(err, store.ErrAccountConflict) {
			http.Error(w, "account is linked to Google sign-in", http.StatusConflict)
			return
		}
		http.Error(w, "failed to sign in user", http.StatusInternalServerError)
		return
	}

	if err := h.createSessionAndSetCookie(r.Context(), w, user.ID); err != nil {
		http.Error(w, "failed to create session", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/subscriptions", http.StatusSeeOther)
}
