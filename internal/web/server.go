// Package web provides the ViewThen HTTP server and routing primitives.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/digest"
	"github.com/chitudorin/viewthen/internal/discovery"
	"github.com/chitudorin/viewthen/internal/entitlements"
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
	Addr               string
	AppBaseURL         string
	ReadinessCheck     ReadinessFunc
	ShutdownTimeout    time.Duration
	Store              auth.AuthStore
	FeedStore          FeedStore
	RSSStore           rss.Store
	DigestStore        digest.Store
	Mailer             digest.Mailer
	Discovery          *discovery.Service
	Subscriptions      *subscriptions.Service
	SessionSecret      string
	CookieSecure       bool
	DevLogin           bool
	Policy             entitlements.Policy
	Logger             *slog.Logger
	SettingsPanel      func(ctx context.Context, r *http.Request, user store.User) template.HTML
	RegisterAppRoutes  func(mux *http.ServeMux, requireAuth func(http.Handler) http.Handler, renderPage func(http.ResponseWriter, *http.Request, string, string, template.HTML))
	RegisterRootRoutes func(mux *http.ServeMux)
	AboutHandler       http.Handler
	PrivacyHandler     http.Handler
	TermsHandler       http.Handler
	FooterLinks        []FooterLink
	HeadExtraHTML      template.HTML
	GoogleOAuth        auth.GoogleOAuthConfig
	Now                func() time.Time
}

// Server wraps an http.Server with ViewThen routes and lifecycle management.
type Server struct {
	httpServer      *http.Server
	handler         http.Handler
	readinessCheck  ReadinessFunc
	shutdownTimeout time.Duration
	sessionSecret   string
	appBaseURL      string
	devLogin        bool
	policy          entitlements.Policy
	logger          *slog.Logger
	settingsPanel   func(ctx context.Context, r *http.Request, user store.User) template.HTML
	footerLinks     []FooterLink
	headExtraHTML   template.HTML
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

	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	s := &Server{
		readinessCheck:  cfg.ReadinessCheck,
		shutdownTimeout: shutdownTimeout,
		sessionSecret:   cfg.SessionSecret,
		appBaseURL:      cfg.AppBaseURL,
		devLogin:        cfg.DevLogin,
		policy:          cfg.Policy,
		logger:          logger,
		settingsPanel:   cfg.SettingsPanel,
		footerLinks:     append([]FooterLink(nil), cfg.FooterLinks...),
		headExtraHTML:   cfg.HeadExtraHTML,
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
		DevLogin:      cfg.DevLogin,
		Google:        cfg.GoogleOAuth,
		Now:           nowFn,
	})
	authHandler.RegisterRoutes(appMux)

	// Public pages & assets
	appMux.HandleFunc("GET /{$}", s.handleLanding)
	if cfg.AboutHandler != nil {
		appMux.Handle("GET /about", cfg.AboutHandler)
	} else {
		appMux.HandleFunc("GET /about", s.handleAboutPage)
	}
	appMux.HandleFunc("GET /era", s.handleEraQueryRedirect)
	appMux.HandleFunc("GET /era/{year}", s.handleEraPage)
	if cfg.PrivacyHandler != nil {
		appMux.Handle("GET /privacy", cfg.PrivacyHandler)
	} else {
		appMux.HandleFunc("GET /privacy", s.handlePrivacyPage)
	}
	if cfg.TermsHandler != nil {
		appMux.Handle("GET /terms", cfg.TermsHandler)
	} else {
		appMux.HandleFunc("GET /terms", s.handleTermsPage)
	}
	appMux.Handle("GET /static/", http.StripPrefix("/static/", staticHandler()))
	appMux.HandleFunc("GET /favicon.ico", s.handleStaticFile("static/favicon.svg", "image/svg+xml"))
	appMux.HandleFunc("GET /favicon.svg", s.handleStaticFile("static/favicon.svg", "image/svg+xml"))
	appMux.HandleFunc("GET /manifest.webmanifest", s.handleStaticFile("static/manifest.webmanifest", "application/manifest+json; charset=utf-8"))

	// Authenticated pages & actions
	appMux.Handle("GET /subscriptions", auth.RequireAuth(http.HandlerFunc(s.handleSubscriptionsPage)))
	appMux.Handle("GET /settings", auth.RequireAuth(http.HandlerFunc(s.handleSettingsPage)))
	appMux.Handle("POST /settings", auth.RequireAuth(http.HandlerFunc(s.handleSettingsSave)))
	appMux.Handle("POST /settings/rss/rotate", auth.RequireAuth(http.HandlerFunc(s.handleRotateRSSToken)))
	appMux.Handle("POST /api/watch-state", auth.RequireAuth(http.HandlerFunc(s.handleWatchState)))
	appMux.Handle("POST /api/watch-later", auth.RequireAuth(http.HandlerFunc(s.handleWatchLater)))
	appMux.Handle("POST /api/preferences/year", auth.RequireAuth(http.HandlerFunc(s.handleUpdateYear)))

	subSvc := cfg.Subscriptions
	if subSvc == nil {
		if subStore, ok := cfg.Store.(subscriptions.Store); ok {
			subSvc = subscriptions.NewService(subscriptions.Config{
				Store:  subStore,
				Policy: cfg.Policy,
				Now:    nowFn,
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
			Policy:        cfg.Policy,
			Logger:        logger,
			Now:           nowFn,
		}).RegisterRoutes(appMux, auth.RequireAuth)
	}

	if cfg.RegisterAppRoutes != nil {
		cfg.RegisterAppRoutes(appMux, auth.RequireAuth, s.RenderCustomPage)
	}

	protectedApp := auth.LoadSessionWithLogger(cfg.Store, logger)(auth.CSRFMiddleware(cfg.SessionSecret, cfg.CookieSecure)(appMux))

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
			Policy:     cfg.Policy,
			Logger:     logger,
			Now:        nowFn,
		}).RegisterRoutes(rootMux)
	}
	if cfg.RegisterRootRoutes != nil {
		cfg.RegisterRootRoutes(rootMux)
	}
	rootMux.Handle("/", protectedApp)

	loggedHandler := requestLoggingMiddleware(logger, rootMux)
	s.handler = loggedHandler
	s.httpServer = &http.Server{
		Addr:              addr,
		Handler:           loggedHandler,
		ReadHeaderTimeout: defaultReadHeaderTimeout,
		ReadTimeout:       defaultReadTimeout,
		WriteTimeout:      defaultWriteTimeout,
		IdleTimeout:       defaultIdleTimeout,
		MaxHeaderBytes:    1 << 20,
	}

	return s
}

type statusResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusResponseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusResponseWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func requestLoggingMiddleware(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		srw := &statusResponseWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(srw, r)
		dur := time.Since(start)
		attrs := []any{
			"method", r.Method,
			"path", redactLogPath(r.URL.Path),
			"status", srw.status,
			"duration_ms", dur.Milliseconds(),
		}
		switch {
		case srw.status >= http.StatusInternalServerError:
			logger.Error("http request", attrs...)
		case r.URL.Path == "/healthz":
			logger.Debug("http request", attrs...)
		default:
			logger.Info("http request", attrs...)
		}
	})
}

func redactLogPath(path string) string {
	if strings.HasPrefix(path, "/rss/") && len(path) > len("/rss/") {
		return "/rss/[redacted]"
	}
	return path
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
