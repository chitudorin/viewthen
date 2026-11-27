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
	"github.com/chitudorin/viewthen/internal/digest"
	"github.com/chitudorin/viewthen/internal/discovery"
	"github.com/chitudorin/viewthen/internal/rss"
	"github.com/chitudorin/viewthen/internal/store"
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

// ReadinessFunc checks whether the server's dependencies are ready to serve traffic.
type ReadinessFunc func(ctx context.Context) error

// ServerConfig configures the HTTP server.
type ServerConfig struct {
	Addr            string
	AppBaseURL      string
	ReadinessCheck  ReadinessFunc
	ShutdownTimeout time.Duration
	Store           auth.AuthStore
	FeedStore       FeedStore
	RSSStore        rss.Store
	DigestStore     digest.Store
	Mailer          digest.Mailer
	Discovery       *discovery.Service
	Subscriptions   *subscriptions.Service
	SessionSecret   string
	CookieSecure    bool
	SelfHosted      bool
	GoogleOAuth     auth.GoogleOAuthConfig
	Now             func() time.Time
}

// Server wraps an http.Server with ViewThen routes and lifecycle management.
type Server struct {
	httpServer      *http.Server
	handler         http.Handler
	readinessCheck  ReadinessFunc
	shutdownTimeout time.Duration
	sessionSecret   string
	appBaseURL      string
	selfHosted      bool
	feedStore       FeedStore
	discovery       *discovery.Service
	templates       map[string]*template.Template
	now             func() time.Time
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
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	feedStore := cfg.FeedStore
	if feedStore == nil {
		if fs, ok := cfg.Store.(FeedStore); ok {
			feedStore = fs
		}
	}

	rssStore := cfg.RSSStore
	if rssStore == nil {
		if rs, ok := cfg.Store.(rss.Store); ok {
			rssStore = rs
		} else if rs, ok := cfg.FeedStore.(rss.Store); ok {
			rssStore = rs
		}
	}

	discSvc := cfg.Discovery
	if discSvc == nil {
		if st, ok := cfg.Store.(*store.Store); ok && st != nil && st.Pool() != nil {
			if svc, err := discovery.NewService(discovery.Config{Pool: st.Pool(), Now: nowFn}); err == nil {
				discSvc = svc
			}
		}
	}

	s := &Server{
		readinessCheck:  cfg.ReadinessCheck,
		shutdownTimeout: shutdownTimeout,
		sessionSecret:   cfg.SessionSecret,
		appBaseURL:      cfg.AppBaseURL,
		selfHosted:      cfg.SelfHosted,
		feedStore:       feedStore,
		discovery:       discSvc,
		templates:       loadPageTemplates(),
		now:             nowFn,
	}

	appMux := http.NewServeMux()
	authHandler := auth.NewHandler(auth.HandlerConfig{
		Store:         cfg.Store,
		SessionSecret: cfg.SessionSecret,
		CookieSecure:  cfg.CookieSecure,
		SelfHosted:    cfg.SelfHosted,
		Google:        cfg.GoogleOAuth,
		Now:           nowFn,
	})
	authHandler.RegisterRoutes(appMux)

	// Public pages & assets
	appMux.HandleFunc("GET /{$}", s.handleLanding)
	appMux.HandleFunc("GET /pricing", s.handlePricingPage)
	appMux.HandleFunc("GET /about", s.handleAboutPage)
	appMux.HandleFunc("GET /era", s.handleEraQueryRedirect)
	appMux.HandleFunc("GET /era/{year}", s.handleEraRedirect)
	appMux.HandleFunc("GET /privacy", s.handlePrivacyPage)
	appMux.HandleFunc("GET /terms", s.handleTermsPage)
	appMux.Handle("GET /static/", http.StripPrefix("/static/", staticHandler()))
	appMux.HandleFunc("GET /favicon.ico", s.handleStaticFile("static/favicon.svg", "image/svg+xml"))
	appMux.HandleFunc("GET /favicon.svg", s.handleStaticFile("static/favicon.svg", "image/svg+xml"))
	appMux.HandleFunc("GET /manifest.webmanifest", s.handleStaticFile("static/manifest.webmanifest", "application/manifest+json; charset=utf-8"))

	// Authenticated pages & actions
	appMux.Handle("GET /subscriptions", auth.RequireAuth(http.HandlerFunc(s.handleSubscriptionsPage)))
	appMux.Handle("GET /settings", auth.RequireAuth(http.HandlerFunc(s.handleSettingsPage)))
	appMux.Handle("POST /settings", auth.RequireAuth(http.HandlerFunc(s.handleSettingsSave)))
	appMux.Handle("POST /settings/rss/rotate", auth.RequireAuth(http.HandlerFunc(s.handleRotateRSSToken)))
	if cfg.SelfHosted {
		appMux.Handle("POST /settings/plan", auth.RequireAuth(http.HandlerFunc(s.handleSettingsPlan)))
	}
	appMux.Handle("POST /api/watch-state", auth.RequireAuth(http.HandlerFunc(s.handleWatchState)))
	appMux.Handle("POST /api/watch-later", auth.RequireAuth(http.HandlerFunc(s.handleWatchLater)))
	appMux.Handle("POST /api/preferences/year", auth.RequireAuth(http.HandlerFunc(s.handleUpdateYear)))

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

	digestStore := cfg.DigestStore
	if digestStore == nil {
		if ds, ok := cfg.Store.(digest.Store); ok {
			digestStore = ds
		} else if ds, ok := cfg.FeedStore.(digest.Store); ok {
			digestStore = ds
		}
	}
	if digestStore != nil {
		var discProvider digest.DiscoveryProvider
		if discSvc != nil {
			discProvider = discSvc
		}
		digest.NewHTTPHandler(digest.HandlerConfig{
			Store:         digestStore,
			Discovery:     discProvider,
			Mailer:        cfg.Mailer,
			AppBaseURL:    cfg.AppBaseURL,
			SessionSecret: cfg.SessionSecret,
			SelfHosted:    cfg.SelfHosted,
			Now:           nowFn,
		}).RegisterRoutes(appMux, auth.RequireAuth)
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
	if rssStore != nil {
		rss.NewHandler(rss.HandlerConfig{
			Store:      rssStore,
			AppBaseURL: cfg.AppBaseURL,
			SelfHosted: cfg.SelfHosted,
			Now:        nowFn,
		}).RegisterRoutes(rootMux)
	}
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

func writeJSONStatus(w http.ResponseWriter, code int, status string) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(struct {
		Status string `json:"status"`
	}{
		Status: status,
	})
}
