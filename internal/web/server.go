// Package web provides the ViewThen HTTP server and routing primitives.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"net"
	"net/http"
	"time"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/subscriptions"
)

const (
	defaultAddr              = ":8080"
	defaultReadHeaderTimeout = 5 * time.Second
	defaultReadTimeout       = 15 * time.Second
	defaultWriteTimeout      = 30 * time.Second
	defaultIdleTimeout       = 60 * time.Second
	defaultShutdownTimeout   = 5 * time.Second
)

var subscriptionsStubTmpl = template.Must(template.New("subscriptions_stub").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>ViewThen Subscriptions</title>
</head>
<body>
<h1>Subscriptions</h1>
<p>Signed in as {{.DisplayName}}</p>
<form method="post" action="/auth/logout">
  <input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
  <button type="submit">Sign out</button>
</form>
</body>
</html>
`))

// ReadinessFunc checks whether the server's dependencies are ready to serve traffic.
type ReadinessFunc func(ctx context.Context) error

// ServerConfig configures the HTTP server.
type ServerConfig struct {
	Addr            string
	ReadinessCheck  ReadinessFunc
	ShutdownTimeout time.Duration
	Store           auth.AuthStore
	Subscriptions   *subscriptions.Service
	SessionSecret   string
	CookieSecure    bool
	SelfHosted      bool
	GoogleOAuth     auth.GoogleOAuthConfig
}

// Server wraps an http.Server with ViewThen routes and lifecycle management.
type Server struct {
	httpServer      *http.Server
	handler         http.Handler
	readinessCheck  ReadinessFunc
	shutdownTimeout time.Duration
	sessionSecret   string
}

// NewServer constructs a configured Server with secure timeouts, health checks, and auth middleware.
func NewServer(cfg ServerConfig) *Server {
	addr := cfg.Addr
	if addr == "" {
		addr = defaultAddr
	}
	shutdownTimeout := cfg.ShutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = defaultShutdownTimeout
	}

	s := &Server{
		readinessCheck:  cfg.ReadinessCheck,
		shutdownTimeout: shutdownTimeout,
		sessionSecret:   cfg.SessionSecret,
	}

	appMux := http.NewServeMux()
	authHandler := auth.NewHandler(auth.HandlerConfig{
		Store:         cfg.Store,
		SessionSecret: cfg.SessionSecret,
		CookieSecure:  cfg.CookieSecure,
		SelfHosted:    cfg.SelfHosted,
		Google:        cfg.GoogleOAuth,
	})
	authHandler.RegisterRoutes(appMux)
	appMux.Handle("GET /subscriptions", auth.RequireAuth(http.HandlerFunc(s.handleSubscriptionsStub)))

	subSvc := cfg.Subscriptions
	if subSvc == nil {
		if subStore, ok := cfg.Store.(subscriptions.Store); ok {
			subSvc = subscriptions.NewService(subscriptions.Config{
				Store:      subStore,
				SelfHosted: cfg.SelfHosted,
			})
		}
	}
	if subSvc != nil {
		subscriptions.NewHandler(subSvc).RegisterRoutes(appMux)
	}

	protectedApp := auth.LoadSession(cfg.Store)(auth.CSRFMiddleware(cfg.SessionSecret, cfg.CookieSecure)(appMux))

	rootMux := http.NewServeMux()
	rootMux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		s.handleHealthz(w, r)
	})
	rootMux.Handle("/", protectedApp)

	s.handler = rootMux
	s.httpServer = &http.Server{
		Addr:              addr,
		Handler:           rootMux,
		ReadHeaderTimeout: defaultReadHeaderTimeout,
		ReadTimeout:       defaultReadTimeout,
		WriteTimeout:      defaultWriteTimeout,
		IdleTimeout:       defaultIdleTimeout,
		MaxHeaderBytes:    1 << 20,
	}

	return s
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// HTTPServer returns the underlying http.Server.
func (s *Server) HTTPServer() *http.Server {
	return s.httpServer
}

// Run binds to the configured address and serves until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.httpServer.Addr)
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln)
}

// Serve accepts connections on ln until ctx is cancelled, then gracefully shuts down.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	errCh := make(chan error, 1)
	go func() {
		errCh <- s.httpServer.Serve(ln)
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), s.shutdownTimeout)
		defer cancel()

		shutdownErr := s.httpServer.Shutdown(shutdownCtx)
		serveErr := <-errCh
		if shutdownErr != nil {
			return shutdownErr
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			return serveErr
		}
		return nil
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	if s.readinessCheck != nil {
		if err := s.readinessCheck(r.Context()); err != nil {
			writeJSONStatus(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
	}

	writeJSONStatus(w, http.StatusOK, "ok")
}

func (s *Server) handleSubscriptionsStub(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	displayName := user.DisplayName
	if displayName == "" {
		displayName = user.Email
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = subscriptionsStubTmpl.Execute(w, struct {
		DisplayName string
		CSRFToken   string
	}{
		DisplayName: displayName,
		CSRFToken:   auth.CSRFToken(r, s.sessionSecret),
	})
}

func writeJSONStatus(w http.ResponseWriter, code int, status string) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(struct {
		Status string `json:"status"`
	}{
		Status: status,
	})
}
