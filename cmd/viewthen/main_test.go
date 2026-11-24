package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chitudorin/viewthen/internal/config"
	"github.com/chitudorin/viewthen/internal/indexer"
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

func TestRunDigestCommand(t *testing.T) {
	t.Run("dispatches with --once", func(t *testing.T) {
		var gotOnce bool
		r := runner{
			loadConfig: func() (config.Config, error) {
				return validTestConfig(), nil
			},
			runDigest: func(_ context.Context, cfg config.Config, opts digestOptions, stdout io.Writer) error {
				gotOnce = opts.Once
				if cfg.MailFrom == "" {
					t.Error("expected MailFrom")
				}
				_, _ = io.WriteString(stdout, "digest ok\n")
				return nil
			},
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"digest", "--once"}, &stdout, &stderr, r)
		if code != 0 || !gotOnce || !strings.Contains(stdout.String(), "digest ok") {
			t.Fatalf("code=%d gotOnce=%v stdout=%q stderr=%q", code, gotOnce, stdout.String(), stderr.String())
		}
	})

	t.Run("rejects invalid flags before loadConfig", func(t *testing.T) {
		r := runner{
			loadConfig: func() (config.Config, error) {
				t.Fatal("loadConfig should not run on invalid flags")
				return config.Config{}, nil
			},
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"digest", "--bogus"}, &stdout, &stderr, r)
		if code != 2 || !strings.Contains(stderr.String(), "unexpected arguments for digest") {
			t.Fatalf("code=%d stderr=%q", code, stderr.String())
		}
	})

	t.Run("returns non-zero on digest error", func(t *testing.T) {
		r := runner{
			loadConfig: func() (config.Config, error) {
				return validTestConfig(), nil
			},
			runDigest: func(context.Context, config.Config, digestOptions, io.Writer) error {
				return errors.New("smtp dial boom")
			},
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"digest"}, &stdout, &stderr, r)
		if code != 1 || !strings.Contains(stderr.String(), "smtp dial boom") {
			t.Fatalf("code=%d stderr=%q", code, stderr.String())
		}
	})
}

func TestRunWorkerCommand(t *testing.T) {
	t.Run("dispatches with --once", func(t *testing.T) {
		var gotOnce bool
		r := runner{
			loadConfig: func() (config.Config, error) {
				return validTestConfig(), nil
			},
			runWorker: func(_ context.Context, cfg config.Config, opts workerOptions, stdout io.Writer) error {
				gotOnce = opts.Once
				if cfg.YouTubeAPIKey == "" {
					t.Error("expected YouTubeAPIKey")
				}
				_, _ = io.WriteString(stdout, "worker ok\n")
				return nil
			},
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"worker", "--once"}, &stdout, &stderr, r)
		if code != 0 || !gotOnce || !strings.Contains(stdout.String(), "worker ok") {
			t.Fatalf("code=%d gotOnce=%v stdout=%q stderr=%q", code, gotOnce, stdout.String(), stderr.String())
		}
	})

	t.Run("returns non-zero on worker error", func(t *testing.T) {
		r := runner{
			loadConfig: func() (config.Config, error) {
				return validTestConfig(), nil
			},
			runWorker: func(context.Context, config.Config, workerOptions, io.Writer) error {
				return errors.New("worker db boom")
			},
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"worker"}, &stdout, &stderr, r)
		if code != 1 || !strings.Contains(stderr.String(), "worker db boom") {
			t.Fatalf("code=%d stderr=%q", code, stderr.String())
		}
	})
}

func TestRunPrewarmCommand(t *testing.T) {
	t.Run("dispatches --limit and --dry-run", func(t *testing.T) {
		var gotOpts indexer.PrewarmOptions
		r := runner{
			loadConfig: func() (config.Config, error) {
				return validTestConfig(), nil
			},
			runPrewarm: func(_ context.Context, _ config.Config, opts indexer.PrewarmOptions, stdout io.Writer) error {
				gotOpts = opts
				_, _ = io.WriteString(stdout, "prewarm ok\n")
				return nil
			},
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"prewarm", "--limit", "5", "--dry-run"}, &stdout, &stderr, r)
		if code != 0 || gotOpts.Limit != 5 || !gotOpts.DryRun {
			t.Fatalf("code=%d opts=%+v stderr=%q", code, gotOpts, stderr.String())
		}
	})

	t.Run("rejects negative --limit before loadConfig", func(t *testing.T) {
		r := runner{
			loadConfig: func() (config.Config, error) {
				t.Fatal("loadConfig should not run on invalid flags")
				return config.Config{}, nil
			},
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"prewarm", "--limit", "-1"}, &stdout, &stderr, r)
		if code != 2 || !strings.Contains(stderr.String(), "invalid --limit") {
			t.Fatalf("code=%d stderr=%q", code, stderr.String())
		}
	})

	t.Run("dry-run executes end-to-end without DB or YouTube", func(t *testing.T) {
		r := defaultRunner()
		r.loadConfig = func() (config.Config, error) {
			return validTestConfig(), nil
		}
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"prewarm", "--limit", "3", "--dry-run"}, &stdout, &stderr, r)
		if code != 0 {
			t.Fatalf("code=%d stderr=%q", code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "3 curated seed channel(s)") {
			t.Fatalf("stdout=%q, want 3 curated seed channel(s)", stdout.String())
		}
	})
}

func TestRunWorkerOnceWithDatabase(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		dsn = "postgres://viewthen:viewthen@127.0.0.1:5432/viewthen_test?sslmode=disable"
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("invalid TEST_DATABASE_URL: %v", err)
	}
	if strings.TrimPrefix(parsed.Path, "/") == "viewthen" {
		t.Fatalf("refusing to run destructive test against main database %q", dsn)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := openAndMigrate(ctx, dsn)
	if err != nil {
		t.Fatalf("openAndMigrate failed: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE TABLE channel_similarities, index_jobs, quota_usage, videos, channels RESTART IDENTITY CASCADE`); err != nil {
		pool.Close()
		t.Fatalf("truncate tables: %v", err)
	}
	pool.Close()

	cfg := validTestConfig()
	cfg.DatabaseURL = dsn
	var stdout bytes.Buffer
	if err := runWorkerCmd(ctx, cfg, workerOptions{Once: true}, &stdout); err != nil {
		t.Fatalf("runWorkerCmd --once failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "processed 0 backfill job(s)") {
		t.Fatalf("stdout = %q, want processed 0 backfill job(s)", stdout.String())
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

func TestServeAuthEndToEnd(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		dsn = "postgres://viewthen:viewthen@127.0.0.1:5432/viewthen_test?sslmode=disable"
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("invalid TEST_DATABASE_URL: %v", err)
	}
	if strings.TrimPrefix(parsed.Path, "/") == "viewthen" {
		t.Fatalf("refusing to run destructive test against main database %q", dsn)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := openAndMigrate(ctx, dsn)
	if err != nil {
		t.Fatalf("openAndMigrate failed: %v", err)
	}
	defer pool.Close()

	if _, err := pool.Exec(ctx, `TRUNCATE TABLE sessions, users RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate tables: %v", err)
	}

	cfg := validTestConfig()
	cfg.DatabaseURL = dsn
	cfg.SelfHosted = true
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

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	tr := &http.Transport{DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: tr,
		Jar:       jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	baseURL := "http://" + ln.Addr().String()

	// Unauthenticated /subscriptions redirects 303 to /.
	resp, err := client.Get(baseURL + "/subscriptions")
	if err != nil {
		t.Fatalf("GET /subscriptions: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("unauthenticated /subscriptions = (%d, %q), want (303, /)", resp.StatusCode, resp.Header.Get("Location"))
	}

	// GET /auth/dev-login renders form with CSRF token.
	resp, err = client.Get(baseURL + "/auth/dev-login")
	if err != nil {
		t.Fatalf("GET /auth/dev-login: %v", err)
	}
	var bodyBuf bytes.Buffer
	_, _ = bodyBuf.ReadFrom(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /auth/dev-login status = %d, want 200", resp.StatusCode)
	}
	re := regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)
	m := re.FindStringSubmatch(bodyBuf.String())
	if len(m) != 2 {
		t.Fatalf("missing csrf_token in dev-login page: %s", bodyBuf.String())
	}

	// POST /auth/dev-login signs in and redirects to /subscriptions.
	resp, err = client.PostForm(baseURL+"/auth/dev-login", url.Values{
		"csrf_token":   {m[1]},
		"email":        {"e2e@example.com"},
		"display_name": {"E2E User"},
	})
	if err != nil {
		t.Fatalf("POST /auth/dev-login: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/subscriptions" {
		t.Fatalf("POST /auth/dev-login = (%d, %q), want (303, /subscriptions)", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Authenticated GET /subscriptions returns 200 HTML with sign-out form.
	resp, err = client.Get(baseURL + "/subscriptions")
	if err != nil {
		t.Fatalf("authenticated GET /subscriptions: %v", err)
	}
	bodyBuf.Reset()
	_, _ = bodyBuf.ReadFrom(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(bodyBuf.String(), "E2E User") {
		t.Fatalf("authenticated /subscriptions = (%d, %s)", resp.StatusCode, bodyBuf.String())
	}
	logoutMatch := re.FindStringSubmatch(bodyBuf.String())
	if len(logoutMatch) != 2 {
		t.Fatalf("missing csrf_token in /subscriptions sign-out form")
	}

	// POST /auth/logout signs out and invalidates /auth/me.
	resp, err = client.PostForm(baseURL+"/auth/logout", url.Values{
		"csrf_token": {logoutMatch[1]},
	})
	if err != nil {
		t.Fatalf("POST /auth/logout: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Fatalf("POST /auth/logout = (%d, %q), want (303, /)", resp.StatusCode, resp.Header.Get("Location"))
	}

	req, _ := http.NewRequest(http.MethodGet, baseURL+"/auth/me", nil)
	req.Header.Set("Accept", "application/json")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("GET /auth/me after logout: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /auth/me after logout = %d, want 401", resp.StatusCode)
	}

	tr.CloseIdleConnections()
	serveCancel()
	if err := <-errCh; err != nil {
		t.Fatalf("srv.Serve returned error: %v", err)
	}
}
