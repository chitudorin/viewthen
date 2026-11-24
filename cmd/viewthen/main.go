// Command viewthen runs the ViewThen web server, background worker, digest, or prewarm jobs.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/config"
	"github.com/chitudorin/viewthen/internal/db"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/web"
	"github.com/jackc/pgx/v5/pgxpool"
)

type runner struct {
	loadConfig func() (config.Config, error)
	runServer  func(ctx context.Context, cfg config.Config) error
}

func defaultRunner() runner {
	return runner{
		loadConfig: func() (config.Config, error) {
			return config.Load()
		},
		runServer: runServe,
	}
}

func runServe(ctx context.Context, cfg config.Config) error {
	pool, err := openAndMigrate(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	srv := newServeServer(cfg, pool)
	return srv.Run(ctx)
}

func openAndMigrate(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	pool, err := db.Open(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	if err := db.Migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

func newServeServer(cfg config.Config, pool *pgxpool.Pool) *web.Server {
	st := store.New(pool)
	return web.NewServer(web.ServerConfig{
		Addr:          cfg.ListenAddr(),
		Store:         st,
		SessionSecret: cfg.SessionSecret,
		CookieSecure:  cfg.CookieSecure,
		SelfHosted:    cfg.SelfHosted,
		GoogleOAuth:   auth.GoogleConfigFromAppConfig(cfg),
		ReadinessCheck: func(checkCtx context.Context) error {
			pingCtx, cancel := context.WithTimeout(checkCtx, 2*time.Second)
			defer cancel()
			return st.Ping(pingCtx)
		},
	})
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, defaultRunner()); code != 0 {
		os.Exit(code)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, r runner) int {
	if len(args) == 0 {
		writeUsage(stderr)
		return 2
	}

	cmd := args[0]
	switch cmd {
	case "-h", "--help", "help":
		writeUsage(stdout)
		return 0
	case "serve", "worker", "digest", "prewarm":
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", cmd)
		writeUsage(stderr)
		return 2
	}

	if len(args) > 1 {
		if args[1] == "-h" || args[1] == "--help" {
			writeUsage(stdout)
			return 0
		}
		fmt.Fprintf(stderr, "unexpected arguments for %s: %v\n\n", cmd, args[1:])
		writeUsage(stderr)
		return 2
	}

	cfg, err := r.loadConfig()
	if err != nil {
		fmt.Fprintf(stderr, "load config: %v\n", err)
		return 1
	}

	if err := cfg.Validate(cmd); err != nil {
		fmt.Fprintf(stderr, "invalid config for %s: %v\n", cmd, err)
		return 1
	}

	switch cmd {
	case "serve":
		fmt.Fprintf(stdout, "viewthen serve listening on %s\n", cfg.ListenAddr())
		if err := r.runServer(ctx, cfg); err != nil {
			fmt.Fprintf(stderr, "serve error: %v\n", err)
			return 1
		}
		return 0
	case "worker":
		fmt.Fprintln(stdout, "viewthen worker: not yet implemented")
		return 0
	case "digest":
		fmt.Fprintln(stdout, "viewthen digest: not yet implemented")
		return 0
	case "prewarm":
		fmt.Fprintln(stdout, "viewthen prewarm: not yet implemented")
		return 0
	default:
		return 2
	}
}

func writeUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: viewthen <command>

Commands:
  serve     Start the ViewThen HTTP server
  worker    Run the channel ingestion worker
  digest    Send scheduled email digests
  prewarm   Prewarm channel metadata and feeds
`)
}
