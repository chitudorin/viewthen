// Command viewthen runs the ViewThen web server, background worker, digest, or prewarm jobs.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/chitudorin/viewthen/app"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if code := app.RunCLI(ctx, os.Args[1:], os.Stdout, os.Stderr, app.Hooks{}); code != 0 {
		os.Exit(code)
	}
}
