// Package config loads and validates runtime configuration for ViewThen.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const (
	defaultAppBaseURL       = "http://localhost:8080"
	defaultPort             = 8080
	defaultSMTPPort         = 587
	defaultMailProvider     = "smtp"
	defaultMaxBackfillPages = 200
	defaultMaxChannelVideos = 10000
	defaultDailyQuotaLimit  = 10000
)

// Config holds the runtime configuration loaded from OS environment and optional .env files.
type Config struct {
	AppBaseURL         string
	Port               int
	SessionSecret      string
	DatabaseURL        string
	YouTubeAPIKey      string
	GoogleClientID     string
	GoogleClientSecret string
	SMTPHost           string
	SMTPPort           int
	SMTPUser           string
	SMTPPass           string
	MailFrom           string
	MailProvider       string
	AWSRegion          string
	DevLogin           bool
	MaxUserChannels    int
	MaxBackfillPages   int
	MaxChannelVideos   int
	DailyQuotaLimit    int
	CookieSecure       bool
}

// ListenAddr returns the TCP address formatted for http.Server.
func (c Config) ListenAddr() string {
	return fmt.Sprintf(":%d", c.Port)
}

// Load reads configuration from OS environment variables, falling back to optional
// dotenv files (defaulting to ".env") without ever overriding OS environment values.
func Load(envFiles ...string) (Config, error) {
	if len(envFiles) == 0 {
		envFiles = []string{".env"}
	}

	dotenv := make(map[string]string)
	for _, path := range envFiles {
		if path == "" {
			continue
		}
		if err := loadDotenvFile(path, dotenv); err != nil {
			return Config{}, err
		}
	}

	lookup := func(key string) string {
		if val, ok := os.LookupEnv(key); ok {
			return val
		}
		return dotenv[key]
	}

	cfg := Config{
		AppBaseURL:         defaultIfEmpty(lookup("APP_BASE_URL"), defaultAppBaseURL),
		SessionSecret:      lookup("SESSION_SECRET"),
		DatabaseURL:        lookup("DATABASE_URL"),
		YouTubeAPIKey:      lookup("YOUTUBE_API_KEY"),
		GoogleClientID:     strings.TrimSpace(lookup("GOOGLE_CLIENT_ID")),
		GoogleClientSecret: strings.TrimSpace(lookup("GOOGLE_CLIENT_SECRET")),
		SMTPHost:           lookup("SMTP_HOST"),
		SMTPUser:           lookup("SMTP_USER"),
		SMTPPass:           lookup("SMTP_PASS"),
		MailFrom:           lookup("MAIL_FROM"),
		MailProvider:       strings.ToLower(strings.TrimSpace(defaultIfEmpty(lookup("MAIL_PROVIDER"), defaultMailProvider))),
		AWSRegion:          lookup("AWS_REGION"),
	}

	var parseErrs []error

	port, err := parseIntOrDefault("PORT", lookup("PORT"), defaultPort)
	if err != nil {
		parseErrs = append(parseErrs, err)
	}
	cfg.Port = port

	smtpPort, err := parseIntOrDefault("SMTP_PORT", lookup("SMTP_PORT"), defaultSMTPPort)
	if err != nil {
		parseErrs = append(parseErrs, err)
	}
	cfg.SMTPPort = smtpPort

	devLogin, err := parseBoolOrDefault("DEV_LOGIN", lookup("DEV_LOGIN"), false)
	if err != nil {
		parseErrs = append(parseErrs, err)
	}
	cfg.DevLogin = devLogin

	maxUserChannels, err := parseIntOrDefault("MAX_USER_CHANNELS", lookup("MAX_USER_CHANNELS"), 0)
	if err != nil {
		parseErrs = append(parseErrs, err)
	}
	cfg.MaxUserChannels = maxUserChannels

	maxBackfill, err := parseIntOrDefault("MAX_BACKFILL_PAGES", lookup("MAX_BACKFILL_PAGES"), defaultMaxBackfillPages)
	if err != nil {
		parseErrs = append(parseErrs, err)
	}
	cfg.MaxBackfillPages = maxBackfill

	maxVideos, err := parseIntOrDefault("MAX_CHANNEL_VIDEOS", lookup("MAX_CHANNEL_VIDEOS"), defaultMaxChannelVideos)
	if err != nil {
		parseErrs = append(parseErrs, err)
	}
	cfg.MaxChannelVideos = maxVideos

	quotaLimit, err := parseIntOrDefault("DAILY_QUOTA_LIMIT", lookup("DAILY_QUOTA_LIMIT"), defaultDailyQuotaLimit)
	if err != nil {
		parseErrs = append(parseErrs, err)
	}
	cfg.DailyQuotaLimit = quotaLimit

	if len(parseErrs) > 0 {
		return Config{}, errors.Join(parseErrs...)
	}

	cfg.AppBaseURL = strings.TrimSpace(cfg.AppBaseURL)
	if u, err := url.Parse(cfg.AppBaseURL); err == nil {
		cfg.CookieSecure = strings.EqualFold(u.Scheme, "https")
	}

	return cfg, nil
}

// Validate checks that required configuration is present and valid for the given subcommand.
func (c Config) Validate(cmd string) error {
	switch cmd {
	case "serve", "worker", "digest", "prewarm":
	default:
		return fmt.Errorf("unknown command %q", cmd)
	}

	var errs []error

	if err := validateBaseURL(c.AppBaseURL); err != nil {
		errs = append(errs, err)
	}
	if strings.TrimSpace(c.DatabaseURL) == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}
	if c.MaxUserChannels < 0 {
		errs = append(errs, fmt.Errorf("MAX_USER_CHANNELS must be non-negative, got %d", c.MaxUserChannels))
	}
	if c.MaxBackfillPages <= 0 {
		errs = append(errs, fmt.Errorf("MAX_BACKFILL_PAGES must be positive, got %d", c.MaxBackfillPages))
	}
	if c.MaxChannelVideos <= 0 {
		errs = append(errs, fmt.Errorf("MAX_CHANNEL_VIDEOS must be positive, got %d", c.MaxChannelVideos))
	}
	if c.DailyQuotaLimit <= 0 {
		errs = append(errs, fmt.Errorf("DAILY_QUOTA_LIMIT must be positive, got %d", c.DailyQuotaLimit))
	}

	switch cmd {
	case "serve":
		if c.Port < 1 || c.Port > 65535 {
			errs = append(errs, fmt.Errorf("PORT must be between 1 and 65535, got %d", c.Port))
		}
		if err := validateSessionSecret(c.SessionSecret, c.DevLogin); err != nil {
			errs = append(errs, err)
		}
		if c.DevLogin {
			if err := validateDevLoginBaseURL(c.AppBaseURL); err != nil {
				errs = append(errs, err)
			}
		}
		if (strings.TrimSpace(c.GoogleClientID) != "") != (strings.TrimSpace(c.GoogleClientSecret) != "") {
			errs = append(errs, errors.New("GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET must both be set when configuring Google OAuth"))
		}
	case "worker", "prewarm":
		if strings.TrimSpace(c.YouTubeAPIKey) == "" {
			errs = append(errs, errors.New("YOUTUBE_API_KEY is required"))
		}
	case "digest":
		if err := validateSessionSecret(c.SessionSecret, c.DevLogin); err != nil {
			errs = append(errs, err)
		}
		if strings.TrimSpace(c.MailFrom) == "" {
			errs = append(errs, errors.New("MAIL_FROM is required"))
		}
		switch c.MailProvider {
		case "smtp":
			if strings.TrimSpace(c.SMTPHost) == "" {
				errs = append(errs, errors.New("SMTP_HOST is required when MAIL_PROVIDER=smtp"))
			}
			if c.SMTPPort < 1 || c.SMTPPort > 65535 {
				errs = append(errs, fmt.Errorf("SMTP_PORT must be between 1 and 65535, got %d", c.SMTPPort))
			}
		case "ses":
			if strings.TrimSpace(c.AWSRegion) == "" {
				errs = append(errs, errors.New("AWS_REGION is required when MAIL_PROVIDER=ses"))
			}
		default:
			errs = append(errs, fmt.Errorf("unsupported MAIL_PROVIDER %q (must be \"smtp\" or \"ses\")", c.MailProvider))
		}
	}

	return errors.Join(errs...)
}

func validateSessionSecret(secret string, allowDevDefault bool) error {
	trimmed := strings.TrimSpace(secret)
	if trimmed == "" {
		return errors.New("SESSION_SECRET is required")
	}
	if len(trimmed) < 32 {
		return errors.New("SESSION_SECRET must be at least 32 characters")
	}
	if trimmed == "replace-with-a-long-random-secret" {
		return errors.New("SESSION_SECRET must not use the placeholder value")
	}
	if !allowDevDefault && trimmed == "dev-session-secret-change-in-production" {
		return errors.New("SESSION_SECRET must not use the default development secret")
	}
	return nil
}

func validateDevLoginBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("DEV_LOGIN=true requires a valid APP_BASE_URL: %w", err)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	switch host {
	case "localhost", "127.0.0.1", "::1":
		return nil
	default:
		return fmt.Errorf("DEV_LOGIN=true is only allowed on localhost/127.0.0.1/::1, got host %q", host)
	}
}

func validateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("APP_BASE_URL is invalid: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return fmt.Errorf("APP_BASE_URL must be an http or https URL with a host, got %q", raw)
	}
	return nil
}

func loadDotenvFile(path string, dst map[string]string) error {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open env file %q: %w", path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "\xef\xbb\xbf"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}

		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			return fmt.Errorf("env file %q line %d: missing '='", path, lineNum)
		}

		key := strings.TrimSpace(line[:eq])
		if key == "" {
			return fmt.Errorf("env file %q line %d: empty key", path, lineNum)
		}

		val := parseDotenvValue(strings.TrimSpace(line[eq+1:]))
		if _, exists := dst[key]; !exists {
			dst[key] = val
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read env file %q: %w", path, err)
	}
	return nil
}

func parseDotenvValue(raw string) string {
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		inner := raw[1 : len(raw)-1]
		replacer := strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\n`, "\n", `\r`, "\r", `\t`, "\t")
		return replacer.Replace(inner)
	}
	if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		return raw[1 : len(raw)-1]
	}
	if idx := strings.Index(raw, " #"); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.TrimSpace(raw)
}

func defaultIfEmpty(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}

func parseIntOrDefault(name, raw string, fallback int) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer, got %q", name, raw)
	}
	return v, nil
}

func parseBoolOrDefault(name, raw string, fallback bool) (bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback, nil
	}
	v, err := strconv.ParseBool(trimmed)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean, got %q", name, raw)
	}
	return v, nil
}
