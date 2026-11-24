package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func clearConfigEnv(t *testing.T) {
	t.Helper()
	keys := []string{
		"APP_BASE_URL",
		"PORT",
		"SESSION_SECRET",
		"DATABASE_URL",
		"YOUTUBE_API_KEY",
		"GOOGLE_CLIENT_ID",
		"GOOGLE_CLIENT_SECRET",
		"SMTP_HOST",
		"SMTP_PORT",
		"SMTP_USER",
		"SMTP_PASS",
		"MAIL_FROM",
		"MAIL_PROVIDER",
		"AWS_REGION",
		"SELF_HOSTED",
		"MAX_BACKFILL_PAGES",
		"MAX_CHANNEL_VIDEOS",
		"DAILY_QUOTA_LIMIT",
	}
	for _, k := range keys {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatalf("unset %s: %v", k, err)
		}
	}
}

func TestLoadDefaultsWithoutDotenv(t *testing.T) {
	clearConfigEnv(t)

	missingEnv := filepath.Join(t.TempDir(), "does-not-exist.env")
	cfg, err := Load(missingEnv)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if cfg.AppBaseURL != "http://localhost:8080" {
		t.Errorf("AppBaseURL = %q, want http://localhost:8080", cfg.AppBaseURL)
	}
	if cfg.Port != 8080 {
		t.Errorf("Port = %d, want 8080", cfg.Port)
	}
	if cfg.ListenAddr() != ":8080" {
		t.Errorf("ListenAddr() = %q, want :8080", cfg.ListenAddr())
	}
	if cfg.MaxBackfillPages != 200 {
		t.Errorf("MaxBackfillPages = %d, want 200", cfg.MaxBackfillPages)
	}
	if cfg.MaxChannelVideos != 10000 {
		t.Errorf("MaxChannelVideos = %d, want 10000", cfg.MaxChannelVideos)
	}
	if cfg.DailyQuotaLimit != 10000 {
		t.Errorf("DailyQuotaLimit = %d, want 10000", cfg.DailyQuotaLimit)
	}
	if cfg.MailProvider != "smtp" {
		t.Errorf("MailProvider = %q, want smtp", cfg.MailProvider)
	}
	if cfg.SMTPPort != 587 {
		t.Errorf("SMTPPort = %d, want 587", cfg.SMTPPort)
	}
	if cfg.SelfHosted {
		t.Errorf("SelfHosted = true, want false")
	}
	if cfg.CookieSecure {
		t.Errorf("CookieSecure = true, want false for http://")
	}
}

func TestLoadDotenvAndOSPrecedence(t *testing.T) {
	clearConfigEnv(t)

	envPath := filepath.Join(t.TempDir(), ".env")
	content := `
# Comment line
APP_BASE_URL="https://viewthen.example.com"
PORT=9090
export SESSION_SECRET='secret-from-dotenv'
DATABASE_URL=postgres://user:pass@db:5432/viewthen # inline comment
MAIL_PROVIDER=SES
SELF_HOSTED=true
MAX_BACKFILL_PAGES=50
`
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}

	// OS env must take precedence over .env values.
	t.Setenv("PORT", "7070")
	t.Setenv("SESSION_SECRET", "os-secret")

	cfg, err := Load(envPath)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if cfg.AppBaseURL != "https://viewthen.example.com" {
		t.Errorf("AppBaseURL = %q, want https://viewthen.example.com", cfg.AppBaseURL)
	}
	if !cfg.CookieSecure {
		t.Errorf("CookieSecure = false, want true for https://")
	}
	if cfg.Port != 7070 {
		t.Errorf("Port = %d, want 7070 from OS env", cfg.Port)
	}
	if cfg.SessionSecret != "os-secret" {
		t.Errorf("SessionSecret = %q, want os-secret from OS env", cfg.SessionSecret)
	}
	if cfg.DatabaseURL != "postgres://user:pass@db:5432/viewthen" {
		t.Errorf("DatabaseURL = %q, want postgres://user:pass@db:5432/viewthen", cfg.DatabaseURL)
	}
	if cfg.MailProvider != "ses" {
		t.Errorf("MailProvider = %q, want ses", cfg.MailProvider)
	}
	if !cfg.SelfHosted {
		t.Errorf("SelfHosted = false, want true")
	}
	if cfg.MaxBackfillPages != 50 {
		t.Errorf("MaxBackfillPages = %d, want 50", cfg.MaxBackfillPages)
	}
}

func TestLoadAndValidateGoogleOAuthTrimming(t *testing.T) {
	clearConfigEnv(t)

	t.Setenv("GOOGLE_CLIENT_ID", "  client-id-123  ")
	t.Setenv("GOOGLE_CLIENT_SECRET", " \tclient-secret-456\n ")

	missingEnv := filepath.Join(t.TempDir(), "does-not-exist.env")
	cfg, err := Load(missingEnv)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.GoogleClientID != "client-id-123" {
		t.Errorf("GoogleClientID = %q, want %q", cfg.GoogleClientID, "client-id-123")
	}
	if cfg.GoogleClientSecret != "client-secret-456" {
		t.Errorf("GoogleClientSecret = %q, want %q", cfg.GoogleClientSecret, "client-secret-456")
	}

	t.Setenv("GOOGLE_CLIENT_ID", "   ")
	t.Setenv("GOOGLE_CLIENT_SECRET", "   ")
	cfg, err = Load(missingEnv)
	if err != nil {
		t.Fatalf("Load() whitespace-only unexpected error: %v", err)
	}
	if cfg.GoogleClientID != "" || cfg.GoogleClientSecret != "" {
		t.Errorf("expected whitespace-only Google OAuth values to trim to empty, got (%q, %q)", cfg.GoogleClientID, cfg.GoogleClientSecret)
	}

	cfg.AppBaseURL = "https://viewthen.com"
	cfg.Port = 8080
	cfg.SessionSecret = "secret"
	cfg.DatabaseURL = "postgres://viewthen:viewthen@localhost:5432/viewthen"
	cfg.MaxBackfillPages = 200
	cfg.MaxChannelVideos = 10000
	cfg.DailyQuotaLimit = 10000
	cfg.GoogleClientID = "   "
	cfg.GoogleClientSecret = "secret-only"
	if err := cfg.Validate("serve"); err == nil || !strings.Contains(err.Error(), "GOOGLE_CLIENT_ID") {
		t.Fatalf("Validate(serve) = %v, want GOOGLE_CLIENT_ID parity error for whitespace-only ID", err)
	}
}

func TestLoadParseErrors(t *testing.T) {
	tests := []struct {
		name    string
		envVars map[string]string
		dotenv  string
		wantErr string
	}{
		{
			name:    "invalid port",
			envVars: map[string]string{"PORT": "not-a-number"},
			wantErr: "PORT must be an integer",
		},
		{
			name:    "invalid smtp port",
			envVars: map[string]string{"SMTP_PORT": "abc"},
			wantErr: "SMTP_PORT must be an integer",
		},
		{
			name:    "invalid self hosted bool",
			envVars: map[string]string{"SELF_HOSTED": "maybe"},
			wantErr: "SELF_HOSTED must be a boolean",
		},
		{
			name:    "invalid max backfill pages",
			envVars: map[string]string{"MAX_BACKFILL_PAGES": "ten"},
			wantErr: "MAX_BACKFILL_PAGES must be an integer",
		},
		{
			name:    "malformed dotenv line",
			dotenv:  "NOT_A_KEY_VALUE_PAIR\n",
			wantErr: "missing '='",
		},
		{
			name:    "empty dotenv key",
			dotenv:  "=value\n",
			wantErr: "empty key",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigEnv(t)
			for k, v := range tc.envVars {
				t.Setenv(k, v)
			}

			envPath := filepath.Join(t.TempDir(), ".env")
			if tc.dotenv != "" {
				if err := os.WriteFile(envPath, []byte(tc.dotenv), 0o600); err != nil {
					t.Fatalf("write dotenv: %v", err)
				}
			}

			_, err := Load(envPath)
			if err == nil {
				t.Fatalf("Load() expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Load() error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	validBase := func() Config {
		return Config{
			AppBaseURL:       "https://viewthen.com",
			Port:             8080,
			SessionSecret:    "a-secret",
			DatabaseURL:      "postgres://viewthen:viewthen@localhost:5432/viewthen",
			YouTubeAPIKey:    "yt-key",
			SMTPHost:         "localhost",
			SMTPPort:         1025,
			MailFrom:         "noreply@viewthen.com",
			MailProvider:     "smtp",
			AWSRegion:        "us-east-1",
			MaxBackfillPages: 200,
			MaxChannelVideos: 10000,
			DailyQuotaLimit:  10000,
			CookieSecure:     true,
		}
	}

	t.Run("valid commands", func(t *testing.T) {
		for _, cmd := range []string{"serve", "worker", "digest", "prewarm"} {
			cfg := validBase()
			if err := cfg.Validate(cmd); err != nil {
				t.Errorf("Validate(%q) unexpected error: %v", cmd, err)
			}
		}
	})

	t.Run("unknown command", func(t *testing.T) {
		cfg := validBase()
		if err := cfg.Validate("migrate"); err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Fatalf("Validate(migrate) = %v, want unknown command error", err)
		}
	})

	t.Run("serve validation errors", func(t *testing.T) {
		cfg := validBase()
		cfg.Port = 70000
		cfg.SessionSecret = ""
		cfg.DatabaseURL = ""
		cfg.AppBaseURL = "ftp://viewthen.com"
		cfg.GoogleClientID = "only-id"

		err := cfg.Validate("serve")
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		for _, want := range []string{"PORT", "SESSION_SECRET", "DATABASE_URL", "APP_BASE_URL", "GOOGLE_CLIENT_ID"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Validate(serve) error %q missing %q", err.Error(), want)
			}
		}
	})

	t.Run("worker and prewarm require youtube api key", func(t *testing.T) {
		for _, cmd := range []string{"worker", "prewarm"} {
			cfg := validBase()
			cfg.YouTubeAPIKey = ""
			err := cfg.Validate(cmd)
			if err == nil || !strings.Contains(err.Error(), "YOUTUBE_API_KEY") {
				t.Errorf("Validate(%q) = %v, want YOUTUBE_API_KEY error", cmd, err)
			}
		}
	})

	t.Run("digest validation for smtp and ses", func(t *testing.T) {
		cfg := validBase()
		cfg.SessionSecret = ""
		cfg.MailFrom = ""
		cfg.SMTPHost = ""
		cfg.SMTPPort = 0
		err := cfg.Validate("digest")
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		for _, want := range []string{"SESSION_SECRET", "MAIL_FROM", "SMTP_HOST", "SMTP_PORT"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Validate(digest) error %q missing %q", err.Error(), want)
			}
		}

		sesCfg := validBase()
		sesCfg.MailProvider = "ses"
		sesCfg.AWSRegion = ""
		if err := sesCfg.Validate("digest"); err == nil || !strings.Contains(err.Error(), "AWS_REGION") {
			t.Errorf("Validate(digest ses) = %v, want AWS_REGION error", err)
		}

		sesCfg.AWSRegion = "us-west-2"
		if err := sesCfg.Validate("digest"); err != nil {
			t.Errorf("Validate(digest ses valid) unexpected error: %v", err)
		}

		badProvider := validBase()
		badProvider.MailProvider = "postmark"
		if err := badProvider.Validate("digest"); err == nil || !strings.Contains(err.Error(), "unsupported MAIL_PROVIDER") {
			t.Errorf("Validate(digest bad provider) = %v, want unsupported MAIL_PROVIDER", err)
		}
	})

	t.Run("limits must be positive", func(t *testing.T) {
		cfg := validBase()
		cfg.MaxBackfillPages = 0
		cfg.MaxChannelVideos = -1
		cfg.DailyQuotaLimit = 0
		err := cfg.Validate("worker")
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		for _, want := range []string{"MAX_BACKFILL_PAGES", "MAX_CHANNEL_VIDEOS", "DAILY_QUOTA_LIMIT"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q missing %q", err.Error(), want)
			}
		}
	})
}
