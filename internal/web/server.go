// Package web provides the ViewThen HTTP server and routing primitives.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"time"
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
	ReadinessCheck  ReadinessFunc
	ShutdownTimeout time.Duration
}

// Server wraps an http.Server with ViewThen routes and lifecycle management.
type Server struct {
	httpServer      *http.Server
	mux             *http.ServeMux
	readinessCheck  ReadinessFunc
	shutdownTimeout time.Duration
}

// NewServer constructs a configured Server with secure timeouts and health routes.
func NewServer(cfg ServerConfig) *Server {
	addr := cfg.Addr
	if addr == "" {
		addr = defaultAddr
	}
	shutdownTimeout := cfg.ShutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = defaultShutdownTimeout
	}

	mux := http.NewServeMux()
	s := &Server{
		mux:             mux,
		readinessCheck:  cfg.ReadinessCheck,
		shutdownTimeout: shutdownTimeout,
	}

	mux.HandleFunc("GET /healthz", s.handleHealthz)

	s.httpServer = &http.Server{
		Addr:              addr,
		Handler:           mux,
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
	return s.mux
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
