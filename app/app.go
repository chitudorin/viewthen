// Package app exposes the ViewThen CLI runner and open-core extension hooks.
package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/chitudorin/viewthen/internal/auth"
	"github.com/chitudorin/viewthen/internal/config"
	"github.com/chitudorin/viewthen/internal/db"
	"github.com/chitudorin/viewthen/internal/digest"
	"github.com/chitudorin/viewthen/internal/discovery"
	"github.com/chitudorin/viewthen/internal/entitlements"
	"github.com/chitudorin/viewthen/internal/indexer"
	"github.com/chitudorin/viewthen/internal/store"
	"github.com/chitudorin/viewthen/internal/subscriptions"
	"github.com/chitudorin/viewthen/internal/web"
	"github.com/chitudorin/viewthen/internal/youtube"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	workerPollInterval    = 30 * time.Second
	workerRefreshInterval = 1 * time.Hour
	digestPollInterval    = 5 * time.Minute
	staleRefreshAge       = 25 * 24 * time.Hour
	stalePurgeAge         = 30 * 24 * time.Hour
	minSimilarityUsers    = 5
)

// UserInfo holds the authenticated user attributes exposed to extension hooks.
type UserInfo struct {
	ID          int64
	Email       string
	DisplayName string
	Plan        string
}

// Entitlement describes the effective feature flags and quota limits for a user.
type Entitlement struct {
	PlanLabel       string
	IsPaid          bool
	ChannelCap      int
	CanUseRSS       bool
	CanUseDigest    bool
	JobPriority     int16
	RSSDeniedMsg    string
	DigestDeniedMsg string
	UpgradeURL      string
}

// Policy resolves per-user entitlements.
type Policy interface {
	ForUser(ctx context.Context, user UserInfo) Entitlement
}

// PolicyFunc adapts a function to the Policy interface.
type PolicyFunc func(ctx context.Context, user UserInfo) Entitlement

// ForUser implements Policy.
func (f PolicyFunc) ForUser(ctx context.Context, user UserInfo) Entitlement {
	return f(ctx, user)
}

// UnlimitedPolicy returns the default open-source policy enabling RSS and daily
// digests with an optional channel cap (<= 0 means unlimited).
func UnlimitedPolicy(defaultCap int) Policy {
	if defaultCap < 0 {
		defaultCap = 0
	}
	return PolicyFunc(func(context.Context, UserInfo) Entitlement {
		return Entitlement{
			ChannelCap:   defaultCap,
			CanUseRSS:    true,
			CanUseDigest: true,
			JobPriority:  2,
		}
	})
}

// FooterLink represents an extra link rendered in the sidebar footer.
type FooterLink struct {
	Label    string
	Href     string
	Page     string
	External bool
}

// RouteRegistrar provides extension helpers for mounting custom routes onto the ViewThen server.
type RouteRegistrar struct {
	AppMux          *http.ServeMux
	RootMux         *http.ServeMux
	RequireAuth     func(http.Handler) http.Handler
	UserFromRequest func(*http.Request) (UserInfo, bool)
	CSRFToken       func(*http.Request) string
	RenderPage      func(w http.ResponseWriter, r *http.Request, page, title string, bodyHTML template.HTML)
	Pool            *pgxpool.Pool
	UpdateUserPlan  func(ctx context.Context, userID int64, plan string) error
	AppBaseURL      string
	Logger          *slog.Logger
}

// Hooks customizes ViewThen behavior when embedding it from an external binary.
type Hooks struct {
	Policy         Policy
	Logger         *slog.Logger
	Migrate        func(ctx context.Context, pool *pgxpool.Pool) error
	RegisterRoutes func(r RouteRegistrar)
	SettingsPanel  func(ctx context.Context, r *http.Request, user UserInfo) template.HTML
	AboutHandler   http.Handler
	PrivacyHandler http.Handler
	TermsHandler   http.Handler
	FooterLinks    []FooterLink
	HeadExtraHTML  template.HTML
}

type workerOptions struct {
	Once bool
}

type digestOptions struct {
	Once bool
}

type runner struct {
	loadConfig func() (config.Config, error)
	runServer  func(ctx context.Context, cfg config.Config, hooks Hooks) error
	runWorker  func(ctx context.Context, cfg config.Config, opts workerOptions, hooks Hooks, stdout io.Writer) error
	runDigest  func(ctx context.Context, cfg config.Config, opts digestOptions, hooks Hooks, stdout io.Writer) error
	runPrewarm func(ctx context.Context, cfg config.Config, opts indexer.PrewarmOptions, stdout io.Writer) error
}

func defaultRunner() runner {
	return runner{
		loadConfig: func() (config.Config, error) {
			return config.Load()
		},
		runServer:  runServe,
		runWorker:  runWorkerCmd,
		runDigest:  runDigestCmd,
		runPrewarm: runPrewarmCmd,
	}
}

// RunCLI parses args, loads and validates configuration, and executes the requested ViewThen subcommand.
func RunCLI(ctx context.Context, args []string, stdout, stderr io.Writer, hooks Hooks) int {
	return run(ctx, args, stdout, stderr, hooks, defaultRunner())
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, hooks Hooks, r runner) int {
	if hooks.Logger == nil {
		hooks.Logger = slog.Default()
	}
	if len(args) == 0 {
		writeUsage(stderr)
		return 2
	}

	cmd := args[0]
	var wOpts workerOptions
	var dOpts digestOptions
	var pOpts indexer.PrewarmOptions

	switch cmd {
	case "-h", "--help", "help":
		writeUsage(stdout)
		return 0
	case "serve":
		if len(args) > 1 {
			if args[1] == "-h" || args[1] == "--help" {
				writeUsage(stdout)
				return 0
			}
			fmt.Fprintf(stderr, "unexpected arguments for %s: %v\n\n", cmd, args[1:])
			writeUsage(stderr)
			return 2
		}
	case "digest":
		var exitCode int
		var done bool
		dOpts, exitCode, done = parseDigestArgs(args[1:], stdout, stderr)
		if done {
			return exitCode
		}
	case "worker":
		var exitCode int
		var done bool
		wOpts, exitCode, done = parseWorkerArgs(args[1:], stdout, stderr)
		if done {
			return exitCode
		}
	case "prewarm":
		var exitCode int
		var done bool
		pOpts, exitCode, done = parsePrewarmArgs(args[1:], stdout, stderr)
		if done {
			return exitCode
		}
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n", cmd)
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
		if err := r.runServer(ctx, cfg, hooks); err != nil {
			fmt.Fprintf(stderr, "serve error: %v\n", err)
			return 1
		}
		return 0
	case "worker":
		if err := r.runWorker(ctx, cfg, wOpts, hooks, stdout); err != nil {
			fmt.Fprintf(stderr, "worker error: %v\n", err)
			return 1
		}
		return 0
	case "digest":
		if err := r.runDigest(ctx, cfg, dOpts, hooks, stdout); err != nil {
			fmt.Fprintf(stderr, "digest error: %v\n", err)
			return 1
		}
		return 0
	case "prewarm":
		if err := r.runPrewarm(ctx, cfg, pOpts, stdout); err != nil {
			fmt.Fprintf(stderr, "prewarm error: %v\n", err)
			return 1
		}
		return 0
	default:
		return 2
	}
}

func runServe(ctx context.Context, cfg config.Config, hooks Hooks) error {
	pool, err := openAndMigrate(ctx, cfg.DatabaseURL, hooks.Migrate)
	if err != nil {
		return err
	}
	defer pool.Close()

	srv, err := newServeServer(cfg, pool, hooks)
	if err != nil {
		return err
	}
	return srv.Run(ctx)
}

func runWorkerCmd(ctx context.Context, cfg config.Config, opts workerOptions, hooks Hooks, stdout io.Writer) error {
	pool, err := openAndMigrate(ctx, cfg.DatabaseURL, hooks.Migrate)
	if err != nil {
		return err
	}
	defer pool.Close()

	logger := hooks.Logger
	if logger == nil {
		logger = slog.Default()
	}

	st := store.New(pool)
	yt := youtube.NewClient(youtube.Config{APIKey: cfg.YouTubeAPIKey})
	w := indexer.NewWorker(indexer.WorkerConfig{
		Store:              st,
		YouTube:            yt,
		MaxBackfillPages:   cfg.MaxBackfillPages,
		MaxChannelVideos:   cfg.MaxChannelVideos,
		DailyQuotaLimit:    cfg.DailyQuotaLimit,
		StaggerSeedRefresh: true,
		Logger:             logger,
	})
	refresher := indexer.NewRefresher(indexer.RefreshConfig{
		Store:           st,
		YouTube:         yt,
		DailyQuotaLimit: cfg.DailyQuotaLimit,
		Logger:          logger,
	})

	runCycle := func(withRefresh bool) error {
		processed, err := w.RunOnce(ctx)
		if errors.Is(err, indexer.ErrQuotaExhausted) {
			fmt.Fprintf(stdout, "viewthen worker: processed %d job(s); daily YouTube quota exhausted, paused until Pacific midnight\n", processed)
			return nil
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "viewthen worker: processed %d backfill job(s)\n", processed)

		if !withRefresh {
			return nil
		}

		stats, err := refresher.RefreshStaleMetadata(ctx, staleRefreshAge, stalePurgeAge)
		if errors.Is(err, indexer.ErrQuotaExhausted) {
			fmt.Fprintf(stdout, "viewthen worker: refresh paused on quota (purged=%d channels=%d videos=%d deleted=%d)\n",
				stats.PurgedChannels, stats.RefreshedChannels, stats.RefreshedVideos, stats.DeletedVideos)
		} else if err != nil {
			return err
		} else {
			fmt.Fprintf(stdout, "viewthen worker: refresh complete (purged=%d channels=%d videos=%d deleted=%d)\n",
				stats.PurgedChannels, stats.RefreshedChannels, stats.RefreshedVideos, stats.DeletedVideos)
		}

		pairs, err := refresher.ComputeSimilarities(ctx, minSimilarityUsers)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "viewthen worker: computed %d channel similarity pair(s)\n", pairs)
		return nil
	}

	if opts.Once {
		return runCycle(true)
	}

	if err := runCycle(true); err != nil && ctx.Err() == nil {
		logger.Error("worker initial cycle failed; continuing", "err", err)
	}

	pollTicker := time.NewTicker(workerPollInterval)
	defer pollTicker.Stop()
	refreshTicker := time.NewTicker(workerRefreshInterval)
	defer refreshTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-refreshTicker.C:
			if err := runCycle(true); err != nil && ctx.Err() == nil {
				logger.Error("worker refresh cycle failed; continuing", "err", err)
			}
		case <-pollTicker.C:
			if err := runCycle(false); err != nil && ctx.Err() == nil {
				logger.Error("worker poll cycle failed; continuing", "err", err)
			}
		}
	}
}

func runPrewarmCmd(ctx context.Context, cfg config.Config, opts indexer.PrewarmOptions, stdout io.Writer) error {
	if opts.DryRun {
		prewarmer := indexer.NewPrewarmer(indexer.PrewarmConfig{
			DailyQuotaLimit: cfg.DailyQuotaLimit,
		})
		res, err := prewarmer.Run(ctx, opts)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "viewthen prewarm (dry-run): %d curated seed channel(s)\n", len(res.SelectedSeeds))
		for _, s := range res.SelectedSeeds {
			fmt.Fprintf(stdout, "  %s  %s\n", s.ID, s.Label)
		}
		return nil
	}

	pool, err := openAndMigrate(ctx, cfg.DatabaseURL, nil)
	if err != nil {
		return err
	}
	defer pool.Close()

	st := store.New(pool)
	yt := youtube.NewClient(youtube.Config{APIKey: cfg.YouTubeAPIKey})
	prewarmer := indexer.NewPrewarmer(indexer.PrewarmConfig{
		Store:           st,
		YouTube:         yt,
		DailyQuotaLimit: cfg.DailyQuotaLimit,
	})
	res, err := prewarmer.Run(ctx, opts)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "viewthen prewarm: seeded %d channel(s), queued %d backfill job(s)\n", res.SeededCount, res.EnqueuedCount)
	return nil
}

func runDigestCmd(ctx context.Context, cfg config.Config, opts digestOptions, hooks Hooks, stdout io.Writer) error {
	mailer, err := newConfiguredMailer(ctx, cfg)
	if err != nil {
		return err
	}
	if mailer == nil {
		return errors.New("digest mailer is not configured")
	}

	pool, err := openAndMigrate(ctx, cfg.DatabaseURL, hooks.Migrate)
	if err != nil {
		return err
	}
	defer pool.Close()

	logger := hooks.Logger
	if logger == nil {
		logger = slog.Default()
	}

	st := store.New(pool)
	discSvc, err := discovery.NewService(discovery.Config{Pool: pool})
	if err != nil {
		return err
	}

	digestRunner := digest.NewRunner(digest.RunnerConfig{
		Store:         st,
		Discovery:     discSvc,
		Mailer:        mailer,
		AppBaseURL:    cfg.AppBaseURL,
		SessionSecret: cfg.SessionSecret,
		Policy:        adaptPolicy(hooks.Policy, cfg.MaxUserChannels),
		Logger:        logger,
	})

	runCycle := func() error {
		stats, runErr := digestRunner.RunOnce(ctx)
		if runErr != nil {
			return runErr
		}
		fmt.Fprintf(stdout, "viewthen digest: sent=%d skipped_empty=%d skipped_hour=%d skipped_logged=%d paused=%d failed=%d\n",
			stats.Sent, stats.SkippedEmpty, stats.SkippedHour, stats.SkippedAlreadyLogged, stats.PausedUsers, stats.Failed)
		return nil
	}

	if opts.Once {
		return runCycle()
	}

	if err := runCycle(); err != nil && ctx.Err() == nil {
		return err
	}

	ticker := time.NewTicker(digestPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := runCycle(); err != nil && ctx.Err() == nil {
				return err
			}
		}
	}
}

func newConfiguredMailer(ctx context.Context, cfg config.Config) (digest.Mailer, error) {
	from := strings.TrimSpace(cfg.MailFrom)
	if from == "" {
		return nil, nil
	}
	provider := strings.ToLower(strings.TrimSpace(cfg.MailProvider))
	if provider == "" {
		provider = "smtp"
	}
	switch provider {
	case "smtp":
		if strings.TrimSpace(cfg.SMTPHost) == "" {
			return nil, nil
		}
		return &digest.SMTPMailer{
			Host:     strings.TrimSpace(cfg.SMTPHost),
			Port:     cfg.SMTPPort,
			Username: cfg.SMTPUser,
			Password: cfg.SMTPPass,
			From:     from,
		}, nil
	case "ses":
		if strings.TrimSpace(cfg.AWSRegion) == "" {
			return nil, nil
		}
		return digest.NewSESv2Mailer(ctx, cfg.AWSRegion, from)
	default:
		return nil, fmt.Errorf("unsupported MAIL_PROVIDER %q", cfg.MailProvider)
	}
}

func openAndMigrate(ctx context.Context, databaseURL string, extraMigrate func(context.Context, *pgxpool.Pool) error) (*pgxpool.Pool, error) {
	pool, err := db.Open(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	if err := db.Migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	if extraMigrate != nil {
		if err := extraMigrate(ctx, pool); err != nil {
			pool.Close()
			return nil, err
		}
	}
	return pool, nil
}

func newServeServer(cfg config.Config, pool *pgxpool.Pool, hooks Hooks) (*web.Server, error) {
	logger := hooks.Logger
	if logger == nil {
		logger = slog.Default()
	}
	policy := adaptPolicy(hooks.Policy, cfg.MaxUserChannels)

	st := store.New(pool)
	subSvc := subscriptions.NewService(subscriptions.Config{
		Store:  st,
		Policy: policy,
	})
	discSvc, err := discovery.NewService(discovery.Config{
		Pool: pool,
	})
	if err != nil {
		logger.Error("failed to initialize discovery service", "err", err)
		return nil, fmt.Errorf("initialize discovery service: %w", err)
	}
	mailer, err := newConfiguredMailer(context.Background(), cfg)
	if err != nil {
		logger.Error("failed to configure mailer", "err", err)
		return nil, fmt.Errorf("configure mailer: %w", err)
	}

	var settingsPanel func(ctx context.Context, r *http.Request, user store.User) template.HTML
	if hooks.SettingsPanel != nil {
		settingsPanel = func(ctx context.Context, r *http.Request, user store.User) template.HTML {
			return hooks.SettingsPanel(ctx, r, toUserInfo(user))
		}
	}

	var appRoutes func(mux *http.ServeMux, requireAuth func(http.Handler) http.Handler, renderPage func(http.ResponseWriter, *http.Request, string, string, template.HTML))
	var rootRoutes func(mux *http.ServeMux)
	if hooks.RegisterRoutes != nil {
		var capturedAppMux, capturedRootMux *http.ServeMux
		var capturedRequireAuth func(http.Handler) http.Handler
		var capturedRenderPage func(http.ResponseWriter, *http.Request, string, string, template.HTML)
		registerOnceReady := func() {
			if capturedAppMux == nil || capturedRootMux == nil {
				return
			}
			hooks.RegisterRoutes(RouteRegistrar{
				AppMux:      capturedAppMux,
				RootMux:     capturedRootMux,
				RequireAuth: capturedRequireAuth,
				UserFromRequest: func(r *http.Request) (UserInfo, bool) {
					u, ok := auth.UserFromContext(r.Context())
					if !ok {
						return UserInfo{}, false
					}
					return toUserInfo(u), true
				},
				CSRFToken: func(r *http.Request) string {
					return auth.CSRFToken(r, cfg.SessionSecret)
				},
				RenderPage: capturedRenderPage,
				Pool:       pool,
				UpdateUserPlan: func(ctx context.Context, userID int64, plan string) error {
					_, err := st.UpdateUserPlan(ctx, userID, plan)
					return err
				},
				AppBaseURL: cfg.AppBaseURL,
				Logger:     logger,
			})
		}
		appRoutes = func(mux *http.ServeMux, requireAuth func(http.Handler) http.Handler, renderPage func(http.ResponseWriter, *http.Request, string, string, template.HTML)) {
			capturedAppMux = mux
			capturedRequireAuth = requireAuth
			capturedRenderPage = renderPage
			registerOnceReady()
		}
		rootRoutes = func(mux *http.ServeMux) {
			capturedRootMux = mux
			registerOnceReady()
		}
	}

	footerLinks := make([]web.FooterLink, len(hooks.FooterLinks))
	for i, fl := range hooks.FooterLinks {
		footerLinks[i] = web.FooterLink{
			Label:    fl.Label,
			Href:     fl.Href,
			Page:     fl.Page,
			External: fl.External,
		}
	}

	return web.NewServer(web.ServerConfig{
		Addr:               cfg.ListenAddr(),
		AppBaseURL:         cfg.AppBaseURL,
		Store:              st,
		FeedStore:          st,
		RSSStore:           st,
		DigestStore:        st,
		Mailer:             mailer,
		Discovery:          discSvc,
		Subscriptions:      subSvc,
		SessionSecret:      cfg.SessionSecret,
		CookieSecure:       cfg.CookieSecure,
		DevLogin:           cfg.DevLogin,
		Policy:             policy,
		Logger:             logger,
		SettingsPanel:      settingsPanel,
		RegisterAppRoutes:  appRoutes,
		RegisterRootRoutes: rootRoutes,
		AboutHandler:       hooks.AboutHandler,
		PrivacyHandler:     hooks.PrivacyHandler,
		TermsHandler:       hooks.TermsHandler,
		FooterLinks:        footerLinks,
		HeadExtraHTML:      hooks.HeadExtraHTML,
		GoogleOAuth:        auth.GoogleConfigFromAppConfig(cfg),
		ReadinessCheck: func(checkCtx context.Context) error {
			pingCtx, cancel := context.WithTimeout(checkCtx, 2*time.Second)
			defer cancel()
			return st.Ping(pingCtx)
		},
	}), nil
}

func adaptPolicy(policy Policy, defaultCap int) entitlements.Policy {
	if policy == nil {
		return entitlements.UnlimitedPolicy(defaultCap)
	}
	return entitlements.PolicyFunc(func(ctx context.Context, u entitlements.UserInfo) entitlements.Entitlement {
		ent := policy.ForUser(ctx, UserInfo{
			ID:          u.ID,
			Email:       u.Email,
			DisplayName: u.DisplayName,
			Plan:        u.Plan,
		})
		return entitlements.Entitlement{
			PlanLabel:       ent.PlanLabel,
			IsPaid:          ent.IsPaid,
			ChannelCap:      ent.ChannelCap,
			CanUseRSS:       ent.CanUseRSS,
			CanUseDigest:    ent.CanUseDigest,
			JobPriority:     ent.JobPriority,
			RSSDeniedMsg:    ent.RSSDeniedMsg,
			DigestDeniedMsg: ent.DigestDeniedMsg,
			UpgradeURL:      ent.UpgradeURL,
		}
	})
}

func toUserInfo(u store.User) UserInfo {
	return UserInfo{
		ID:          u.ID,
		Email:       u.Email,
		DisplayName: u.DisplayName,
		Plan:        u.Plan,
	}
}

func parseWorkerArgs(args []string, stdout, stderr io.Writer) (workerOptions, int, bool) {
	var opts workerOptions
	fs := flag.NewFlagSet("worker", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&opts.Once, "once", false, "process ready jobs once and exit")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			writeUsage(stdout)
			return opts, 0, true
		}
		fmt.Fprintf(stderr, "unexpected arguments for worker: %v\n\n", err)
		writeUsage(stderr)
		return opts, 2, true
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments for worker: %v\n\n", fs.Args())
		writeUsage(stderr)
		return opts, 2, true
	}
	return opts, 0, false
}

func parseDigestArgs(args []string, stdout, stderr io.Writer) (digestOptions, int, bool) {
	var opts digestOptions
	fs := flag.NewFlagSet("digest", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&opts.Once, "once", false, "run one digest cycle and exit")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			writeUsage(stdout)
			return opts, 0, true
		}
		fmt.Fprintf(stderr, "unexpected arguments for digest: %v\n\n", err)
		writeUsage(stderr)
		return opts, 2, true
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments for digest: %v\n\n", fs.Args())
		writeUsage(stderr)
		return opts, 2, true
	}
	return opts, 0, false
}

func parsePrewarmArgs(args []string, stdout, stderr io.Writer) (indexer.PrewarmOptions, int, bool) {
	var opts indexer.PrewarmOptions
	fs := flag.NewFlagSet("prewarm", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.IntVar(&opts.Limit, "limit", 0, "maximum number of curated seed channels to prewarm (0 = all)")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "print curated seed channels without calling YouTube or writing to Postgres")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			writeUsage(stdout)
			return opts, 0, true
		}
		fmt.Fprintf(stderr, "unexpected arguments for prewarm: %v\n\n", err)
		writeUsage(stderr)
		return opts, 2, true
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments for prewarm: %v\n\n", fs.Args())
		writeUsage(stderr)
		return opts, 2, true
	}
	if opts.Limit < 0 {
		fmt.Fprintf(stderr, "invalid --limit for prewarm: must be >= 0, got %d\n\n", opts.Limit)
		writeUsage(stderr)
		return opts, 2, true
	}
	return opts, 0, false
}

func writeUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: viewthen <command> [flags]

Commands:
  serve     Start the ViewThen HTTP server
  worker    Run the channel ingestion worker (--once)
  digest    Send scheduled email digests (--once)
  prewarm   Prewarm curated seed channel metadata (--limit N, --dry-run)
`)
}
