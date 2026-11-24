// Command viewthen runs the ViewThen web server, background worker, digest, or prewarm jobs.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/chitudorin/viewthen/internal/config"
	"github.com/chitudorin/viewthen/internal/web"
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
		runServer: func(ctx context.Context, cfg config.Config) error {
			srv := web.NewServer(web.ServerConfig{
				Addr: cfg.ListenAddr(),
			})
			return srv.Run(ctx)
		},
	}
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
