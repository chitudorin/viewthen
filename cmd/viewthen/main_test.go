package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/config"
)

func validTestConfig() config.Config {
	return config.Config{
		AppBaseURL:       "http://localhost:8080",
		Port:             8080,
		SessionSecret:    "test-session-secret",
		DatabaseURL:      "postgres://viewthen:viewthen@localhost:5432/viewthen",
		YouTubeAPIKey:    "test-youtube-key",
		SMTPHost:         "localhost",
		SMTPPort:         1025,
		MailFrom:         "noreply@example.com",
		MailProvider:     "smtp",
		MaxBackfillPages: 200,
		MaxChannelVideos: 10000,
		DailyQuotaLimit:  10000,
	}
}

func TestRunUsageAndUnknownCommands(t *testing.T) {
	r := runner{
		loadConfig: func() (config.Config, error) {
			t.Fatal("loadConfig should not be called for usage/unknown command")
			return config.Config{}, nil
		},
	}

	t.Run("missing subcommand", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), nil, &stdout, &stderr, r)
		if code != 2 {
			t.Fatalf("code = %d, want 2", code)
		}
		if !strings.Contains(stderr.String(), "Usage: viewthen <command>") {
			t.Errorf("stderr = %q, want usage", stderr.String())
		}
	})

	t.Run("unknown subcommand", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"bogus"}, &stdout, &stderr, r)
		if code != 2 {
			t.Fatalf("code = %d, want 2", code)
		}
		if !strings.Contains(stderr.String(), `unknown command "bogus"`) {
			t.Errorf("stderr = %q, want unknown command message", stderr.String())
		}
		if !strings.Contains(stderr.String(), "Usage: viewthen <command>") {
			t.Errorf("stderr = %q, want usage", stderr.String())
		}
	})

	t.Run("help flags", func(t *testing.T) {
		for _, arg := range []string{"-h", "--help", "help"} {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{arg}, &stdout, &stderr, r)
			if code != 0 {
				t.Errorf("%s code = %d, want 0", arg, code)
			}
			if !strings.Contains(stdout.String(), "Usage: viewthen <command>") {
				t.Errorf("%s stdout = %q, want usage", arg, stdout.String())
			}
		}
	})

	t.Run("unexpected extra args", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"worker", "--extra"}, &stdout, &stderr, r)
		if code != 2 {
			t.Fatalf("code = %d, want 2", code)
		}
		if !strings.Contains(stderr.String(), "unexpected arguments") {
			t.Errorf("stderr = %q, want unexpected arguments", stderr.String())
		}
	})
}

func TestRunServe(t *testing.T) {
	t.Run("starts and stops on context cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		called := false
		r := runner{
			loadConfig: func() (config.Config, error) {
				return validTestConfig(), nil
			},
			runServer: func(runCtx context.Context, cfg config.Config) error {
				called = true
				if cfg.ListenAddr() != ":8080" {
					t.Errorf("ListenAddr() = %q, want :8080", cfg.ListenAddr())
				}
				cancel()
				<-runCtx.Done()
				return nil
			},
		}

		var stdout, stderr bytes.Buffer
		code := run(ctx, []string{"serve"}, &stdout, &stderr, r)
		if code != 0 {
			t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr.String())
		}
		if !called {
			t.Fatal("expected runServer to be called")
		}
		if !strings.Contains(stdout.String(), "listening on :8080") {
			t.Errorf("stdout = %q, want listening banner", stdout.String())
		}
	})

	t.Run("returns non-zero on server error", func(t *testing.T) {
		r := runner{
			loadConfig: func() (config.Config, error) {
				return validTestConfig(), nil
			},
			runServer: func(context.Context, config.Config) error {
				return errors.New("bind failed")
			},
		}

		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"serve"}, &stdout, &stderr, r)
		if code != 1 {
			t.Fatalf("code = %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "bind failed") {
			t.Errorf("stderr = %q, want bind failed", stderr.String())
		}
	})
}

func TestRunStubbedSubcommands(t *testing.T) {
	r := runner{
		loadConfig: func() (config.Config, error) {
			return validTestConfig(), nil
		},
		runServer: func(context.Context, config.Config) error {
			t.Fatal("runServer should not be called for non-serve subcommands")
			return nil
		},
	}

	for _, cmd := range []string{"worker", "digest", "prewarm"} {
		t.Run(cmd, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{cmd}, &stdout, &stderr, r)
			if code != 0 {
				t.Fatalf("%s code = %d, want 0 (stderr=%q)", cmd, code, stderr.String())
			}
			if !strings.Contains(stdout.String(), "viewthen "+cmd+": not yet implemented") {
				t.Errorf("%s stdout = %q, want stub message", cmd, stdout.String())
			}
		})
	}
}

func TestRunConfigErrors(t *testing.T) {
	t.Run("load error", func(t *testing.T) {
		r := runner{
			loadConfig: func() (config.Config, error) {
				return config.Config{}, errors.New("bad env file")
			},
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"serve"}, &stdout, &stderr, r)
		if code != 1 {
			t.Fatalf("code = %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "bad env file") {
			t.Errorf("stderr = %q, want bad env file", stderr.String())
		}
	})

	t.Run("validation error", func(t *testing.T) {
		r := runner{
			loadConfig: func() (config.Config, error) {
				cfg := validTestConfig()
				cfg.SessionSecret = ""
				return cfg, nil
			},
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"serve"}, &stdout, &stderr, r)
		if code != 1 {
			t.Fatalf("code = %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "SESSION_SECRET") {
			t.Errorf("stderr = %q, want SESSION_SECRET validation error", stderr.String())
		}
	})
}

func TestRunServeRejectsInvalidDatabaseURL(t *testing.T) {
	cfg := validTestConfig()
	cfg.DatabaseURL = "://bad-url"
	if err := runServe(context.Background(), cfg); err == nil {
		t.Fatal("expected error for invalid DATABASE_URL")
	}
}

func TestServeWithDatabaseReadiness(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		dsn = "postgres://viewthen:viewthen@127.0.0.1:5432/viewthen_test?sslmode=disable"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := openAndMigrate(ctx, dsn)
	if err != nil {
		t.Fatalf("openAndMigrate failed: %v", err)
	}
	defer pool.Close()

	cfg := validTestConfig()
	cfg.DatabaseURL = dsn
	srv := newServeServer(cfg, pool)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral port: %v", err)
	}

	serveCtx, serveCancel := context.WithCancel(ctx)
	defer serveCancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(serveCtx, ln)
	}()

	baseURL := "http://" + ln.Addr().String()
	client := &http.Client{Timeout: 3 * time.Second}

	resp, err := client.Get(baseURL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz failed: %v", err)
	}
	var payload struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		resp.Body.Close()
		t.Fatalf("decode /healthz body: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || payload.Status != "ok" {
		t.Fatalf("healthy /healthz = (%d, %q), want (200, \"ok\")", resp.StatusCode, payload.Status)
	}

	// Closing the pool must flip /healthz to 503 unavailable.
	pool.Close()
	resp, err = client.Get(baseURL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz after pool close failed: %v", err)
	}
	payload.Status = ""
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		resp.Body.Close()
		t.Fatalf("decode unhealthy /healthz body: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || payload.Status != "unavailable" {
		t.Fatalf("unhealthy /healthz = (%d, %q), want (503, \"unavailable\")", resp.StatusCode, payload.Status)
	}

	serveCancel()
	if err := <-errCh; err != nil {
		t.Fatalf("srv.Serve returned error: %v", err)
	}
}
