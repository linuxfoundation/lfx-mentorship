// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Package main is the entrypoint for the LFX Mentorship API.
package main

import (
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/auth"
)

// A create waits up to defaultAccessWaitTimeout for its creator's FGA relation.
// The cap keeps the wait well inside the request timeout (80% of the 30s write
// timeout), which also covers the create's own work and upstream lookups.
const (
	defaultAccessWaitTimeout = 10 * time.Second
	maxAccessWaitTimeout     = 15 * time.Second
)

// Config holds all runtime configuration for the service.
type Config struct {
	Server       ServerConfig
	Database     DatabaseConfig
	JWT          JWTConfig
	FGA          FGAConfig
	Indexer      IndexerConfig
	Audit        audit.Settings
	Email        EmailConfig
	Crowdfunding CrowdfundingConfig
	Storage      StorageConfig
	OTel         OTelConfig
	Local        LocalConfig
}

// StorageConfig holds the per-class buckets. A bucket left unset disables its upload
// and download routes; the env names follow the platform's multi-bucket namespacing.
type StorageConfig struct {
	Region string
	// Logos is the public, CDN-fronted bucket for program and profile logos.
	Logos BucketConfig
	// Attachments is the private bucket for task submissions.
	Attachments BucketConfig
}

// BucketConfig holds one bucket's settings.
type BucketConfig struct {
	Bucket              string
	EndpointURL         string
	CreateMissingBucket bool
	// CDNURLPrefix is set for the public bucket only.
	CDNURLPrefix string
}

// ServerConfig holds HTTP server settings.
type ServerConfig struct {
	Port            int
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	IdleTimeout     time.Duration
	ShutdownTimeout time.Duration
}

// DatabaseConfig holds PostgreSQL pool settings. Connection details come from
// the environment via db.ConnConfigFromEnv, not from a DSN assembled here.
type DatabaseConfig struct {
	MaxConns        int
	MinConns        int
	ConnMaxLifetime time.Duration
}

// JWTConfig holds Heimdall JWKS settings.
type JWTConfig struct {
	ClockSkew        time.Duration
	HeimdallJWKSURL  string
	HeimdallAudience string
	HeimdallIssuer   string
}

// FGAConfig configures the optional transactional outbox relay.
type FGAConfig struct {
	NATSURL          string
	RelayBatch       int
	RelayInterval    time.Duration
	RelayRetryDelay  time.Duration
	RelayMaxAttempts int
	// AccessWaitTimeout bounds how long a create waits for its creator's
	// relation to reach OpenFGA; zero disables the wait.
	AccessWaitTimeout time.Duration
}

// IndexerConfig configures authenticated index publishing and retry behavior.
type IndexerConfig struct {
	// ServiceToken is stamped on every index message; without it the relay idles.
	ServiceToken string
	RetryDelay   time.Duration
	MaxAttempts  int
}

// EmailConfig configures notification email, which is sent over the FGA NATS connection whenever it is set.
type EmailConfig struct {
	// PublicSiteURL is the public Mentorship site that user-facing links point at.
	PublicSiteURL string
	// SelfServeURL is LFX Self Serve, where program management pages live.
	SelfServeURL string
	// ReviewInboxes are the LF staff inboxes told about every program submitted for review.
	ReviewInboxes []string
	// AllowedRecipients, when set, are the only addresses mail goes to, so testing on real data cannot reach real users.
	AllowedRecipients []string
	// CopyInbox is the LF staff inbox sent every mentee acceptance and a copy of every other email.
	CopyInbox string
	// SendRate caps notification sends per second; see email.NotifierConfig.SendRate.
	SendRate float64
}

// CrowdfundingConfig holds outbound crowdfunding API settings.
type CrowdfundingConfig struct {
	BaseURL string
	Timeout time.Duration
}

// IsConfigured reports whether the crowdfunding client has a base URL.
func (c CrowdfundingConfig) IsConfigured() bool {
	return c.BaseURL != ""
}

// OTelConfig holds OpenTelemetry settings.
type OTelConfig struct {
	ServiceName    string
	ServiceVersion string
	Endpoint       string
}

// LocalConfig holds development-only settings.
type LocalConfig struct {
	// AllowMockLocalPrincipalBypass must be true to enable bypass mode.
	AllowMockLocalPrincipalBypass bool
	// DisabledMockLocalPrincipal sets a static principal for local dev.
	// Leave empty in all non-local environments.
	DisabledMockLocalPrincipal string
	// InviteSecret is the HMAC secret used to sign mentor invite tokens.
	InviteSecret string
}

func loadConfig() (*Config, error) {
	heimdallJWKSURL := os.Getenv("HEIMDALL_JWKS_URL")
	heimdallAudience := os.Getenv("HEIMDALL_JWT_AUDIENCE")
	heimdallIssuer := os.Getenv("HEIMDALL_JWT_ISSUER")
	heimdallConfigured := heimdallJWKSURL != "" || heimdallAudience != "" || heimdallIssuer != ""
	if heimdallConfigured && (heimdallJWKSURL == "" || heimdallAudience == "" || heimdallIssuer == "") {
		return nil, fmt.Errorf("HEIMDALL_JWKS_URL, HEIMDALL_JWT_AUDIENCE, and HEIMDALL_JWT_ISSUER must be set together")
	}
	if !heimdallConfigured && os.Getenv("DISABLED_MOCK_LOCAL_PRINCIPAL") == "" {
		return nil, fmt.Errorf("HEIMDALL_JWKS_URL, HEIMDALL_JWT_AUDIENCE, and HEIMDALL_JWT_ISSUER are required")
	}
	serverPort, err := parseInt(getEnv("PORT", "8080"))
	if err != nil {
		return nil, fmt.Errorf("PORT: %w", err)
	}
	maxConns, err := parseInt(getEnv("DB_MAX_CONNS", "10"))
	if err != nil {
		return nil, fmt.Errorf("DB_MAX_CONNS: %w", err)
	}
	minConns, err := parseInt(getEnv("DB_MIN_CONNS", "2"))
	if err != nil {
		return nil, fmt.Errorf("DB_MIN_CONNS: %w", err)
	}

	clockSkew := 5 * time.Second
	if v := os.Getenv("JWT_CLOCK_SKEW"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, fmt.Errorf("JWT_CLOCK_SKEW: %w", err)
		}
		clockSkew = d
	}

	relayBatch, err := parseInt(getEnv("FGA_RELAY_BATCH_SIZE", "50"))
	if err != nil || relayBatch <= 0 {
		return nil, fmt.Errorf("FGA_RELAY_BATCH_SIZE: must be a positive integer")
	}
	relayMaxAttempts, err := parseInt(getEnv("FGA_RELAY_MAX_ATTEMPTS", "10"))
	if err != nil || relayMaxAttempts <= 0 {
		return nil, fmt.Errorf("FGA_RELAY_MAX_ATTEMPTS: must be a positive integer")
	}
	relayInterval := time.Second
	if v := os.Getenv("FGA_RELAY_INTERVAL"); v != "" {
		relayInterval, err = time.ParseDuration(v)
		if err != nil || relayInterval <= 0 {
			return nil, fmt.Errorf("FGA_RELAY_INTERVAL: must be a positive duration")
		}
	}
	relayRetryDelay := time.Minute
	if v := os.Getenv("FGA_RELAY_RETRY_DELAY"); v != "" {
		relayRetryDelay, err = time.ParseDuration(v)
		if err != nil || relayRetryDelay <= 0 {
			return nil, fmt.Errorf("FGA_RELAY_RETRY_DELAY: must be a positive duration")
		}
	}
	accessWaitTimeout := defaultAccessWaitTimeout
	if v := os.Getenv("FGA_ACCESS_WAIT_TIMEOUT"); v != "" {
		accessWaitTimeout, err = time.ParseDuration(v)
		if err != nil || accessWaitTimeout < 0 || accessWaitTimeout > maxAccessWaitTimeout {
			return nil, fmt.Errorf("FGA_ACCESS_WAIT_TIMEOUT: must be a duration from 0 (off) to %s", maxAccessWaitTimeout)
		}
	}
	indexRetryDelay := time.Minute
	if v := os.Getenv("INDEX_RELAY_RETRY_DELAY"); v != "" {
		indexRetryDelay, err = time.ParseDuration(v)
		if err != nil || indexRetryDelay <= 0 {
			return nil, fmt.Errorf("INDEX_RELAY_RETRY_DELAY: must be a positive duration")
		}
	}
	indexMaxAttempts, err := parseInt(getEnv("INDEX_RELAY_MAX_ATTEMPTS", "10"))
	if err != nil || indexMaxAttempts <= 0 {
		return nil, fmt.Errorf("INDEX_RELAY_MAX_ATTEMPTS: must be a positive integer")
	}
	crowdfundingTimeout := 10 * time.Second
	if v := os.Getenv("CROWDFUNDING_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, fmt.Errorf("CROWDFUNDING_TIMEOUT: %w", err)
		}
		if d <= 0 {
			return nil, fmt.Errorf("CROWDFUNDING_TIMEOUT: must be greater than 0")
		}
		crowdfundingTimeout = d
	}
	emailCfg, err := loadEmailConfig(os.Getenv("FGA_NATS_URL") != "")
	if err != nil {
		return nil, err
	}
	storageCfg, err := loadStorageConfig()
	if err != nil {
		return nil, err
	}
	auditCfg, err := audit.SettingsFromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	if auditCfg.DispatchEnabled() && os.Getenv("FGA_NATS_URL") == "" {
		return nil, fmt.Errorf("audit dispatch requires FGA_NATS_URL")
	}

	return &Config{
		Server: ServerConfig{
			Port:            serverPort,
			ReadTimeout:     15 * time.Second,
			WriteTimeout:    30 * time.Second,
			IdleTimeout:     120 * time.Second,
			ShutdownTimeout: 10 * time.Second,
		},
		Database: DatabaseConfig{
			MaxConns:        maxConns,
			MinConns:        minConns,
			ConnMaxLifetime: 30 * time.Minute,
		},
		JWT: JWTConfig{
			ClockSkew:        clockSkew,
			HeimdallJWKSURL:  heimdallJWKSURL,
			HeimdallAudience: heimdallAudience,
			HeimdallIssuer:   heimdallIssuer,
		},
		FGA: FGAConfig{
			NATSURL:           os.Getenv("FGA_NATS_URL"),
			RelayBatch:        relayBatch,
			RelayInterval:     relayInterval,
			RelayRetryDelay:   relayRetryDelay,
			RelayMaxAttempts:  relayMaxAttempts,
			AccessWaitTimeout: accessWaitTimeout,
		},
		Indexer: IndexerConfig{
			ServiceToken: os.Getenv("INDEXER_SERVICE_TOKEN"),
			RetryDelay:   indexRetryDelay,
			MaxAttempts:  indexMaxAttempts,
		},
		Audit: auditCfg,
		Email: emailCfg,
		Crowdfunding: CrowdfundingConfig{
			BaseURL: strings.TrimRight(os.Getenv("CROWDFUNDING_BASE_URL"), "/"),
			Timeout: crowdfundingTimeout,
		},
		Storage: storageCfg,
		OTel: OTelConfig{
			ServiceName:    getEnv("OTEL_SERVICE_NAME", "lfx-mentorship-api"),
			ServiceVersion: getEnv("OTEL_SERVICE_VERSION", "dev"),
			Endpoint:       os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"),
		},
		Local: LocalConfig{
			AllowMockLocalPrincipalBypass: os.Getenv("ALLOW_MOCK_LOCAL_PRINCIPAL_BYPASS") == "true",
			DisabledMockLocalPrincipal:    os.Getenv("DISABLED_MOCK_LOCAL_PRINCIPAL"),
			InviteSecret:                  requireEnv("MENTOR_INVITE_SECRET"),
		},
	}, nil
}

// loadEmailConfig reads notification email settings, which are required once NATS is configured.
func loadEmailConfig(natsConfigured bool) (EmailConfig, error) {
	cfg := EmailConfig{
		PublicSiteURL: strings.TrimRight(os.Getenv("PUBLIC_SITE_URL"), "/"),
		SelfServeURL:  strings.TrimRight(os.Getenv("SELF_SERVE_URL"), "/"),
		CopyInbox:     strings.TrimSpace(os.Getenv("EMAIL_COPY_INBOX")),
	}
	if !natsConfigured {
		return cfg, nil
	}
	var err error
	if cfg.SendRate, err = parseSendRate(); err != nil {
		return EmailConfig{}, err
	}
	for _, kv := range [][2]string{{"PUBLIC_SITE_URL", cfg.PublicSiteURL}, {"SELF_SERVE_URL", cfg.SelfServeURL}} {
		if u, err := url.Parse(kv[1]); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return EmailConfig{}, fmt.Errorf("%s must be an absolute http(s) URL with no query or fragment when FGA_NATS_URL is set", kv[0])
		}
	}
	if addr, err := mail.ParseAddress(cfg.CopyInbox); err != nil || addr.Address != cfg.CopyInbox {
		return EmailConfig{}, fmt.Errorf("EMAIL_COPY_INBOX must be a bare email address when FGA_NATS_URL is set")
	}
	if cfg.ReviewInboxes, err = addressList("EMAIL_REVIEW_INBOX"); err != nil {
		return EmailConfig{}, err
	}
	if len(cfg.ReviewInboxes) == 0 {
		return EmailConfig{}, fmt.Errorf("EMAIL_REVIEW_INBOX must list at least one email address when FGA_NATS_URL is set")
	}
	if cfg.AllowedRecipients, err = addressList("EMAIL_ALLOWED_RECIPIENTS"); err != nil {
		return EmailConfig{}, err
	}
	// A set value with no addresses would mean "send to everyone"; fail closed instead.
	if os.Getenv("EMAIL_ALLOWED_RECIPIENTS") != "" && len(cfg.AllowedRecipients) == 0 {
		return EmailConfig{}, fmt.Errorf("EMAIL_ALLOWED_RECIPIENTS is set but lists no addresses")
	}
	return cfg, nil
}

// defaultEmailSendRate is per API pod. With the chart's ten-pod ceiling and the reminder job's
// own rate (4/s), the defaults total 14 per second, the lowest SES rate any environment runs at.
const defaultEmailSendRate = "1"

// parseSendRate reads EMAIL_SEND_RATE, the notification sends allowed per second.
func parseSendRate() (float64, error) {
	r, err := strconv.ParseFloat(getEnv("EMAIL_SEND_RATE", defaultEmailSendRate), 64)
	if err != nil || math.IsNaN(r) || math.IsInf(r, 0) || r <= 0 {
		return 0, fmt.Errorf("EMAIL_SEND_RATE: must be a positive number of sends per second")
	}
	return r, nil
}

// addressList reads key as comma-separated bare email addresses, skipping blank entries.
func addressList(key string) ([]string, error) {
	var addrs []string
	for r := range strings.SplitSeq(os.Getenv(key), ",") {
		if r = strings.TrimSpace(r); r == "" {
			continue
		}
		if addr, err := mail.ParseAddress(r); err != nil || addr.Address != r {
			return nil, fmt.Errorf("%s must be a comma-separated list of bare email addresses", key)
		}
		addrs = append(addrs, r)
	}
	return addrs, nil
}

// loadStorageConfig reads the logos and attachments buckets.
func loadStorageConfig() (StorageConfig, error) {
	cfg := StorageConfig{Region: strings.TrimSpace(os.Getenv("AWS_REGION"))}
	var err error
	if cfg.Logos, err = loadBucketConfig("LOGOS"); err != nil {
		return StorageConfig{}, err
	}
	if cfg.Attachments, err = loadBucketConfig("ATTACHMENTS"); err != nil {
		return StorageConfig{}, err
	}
	if (cfg.Logos.Bucket != "" || cfg.Attachments.Bucket != "") && cfg.Region == "" {
		return StorageConfig{}, fmt.Errorf("AWS_REGION is required when an S3 bucket is configured")
	}
	// The logos bucket is CDN-fronted, so sharing it would make private attachments public.
	if cfg.Logos.Bucket != "" && cfg.Logos.Bucket == cfg.Attachments.Bucket {
		return StorageConfig{}, fmt.Errorf("ATTACHMENTS_S3_BUCKET must differ from LOGOS_S3_BUCKET")
	}
	if cfg.Logos.Bucket != "" {
		// Stored logo columns hold the full CDN URL, so the prefix is required, not optional.
		if u, err := url.Parse(cfg.Logos.CDNURLPrefix); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return StorageConfig{}, fmt.Errorf("LOGOS_CDN_URL_PREFIX must be an absolute http(s) URL with no query or fragment when LOGOS_S3_BUCKET is set")
		}
	}
	return cfg, nil
}

// loadBucketConfig reads the {PREFIX}_S3_* and {PREFIX}_CDN_URL_PREFIX variables.
func loadBucketConfig(prefix string) (BucketConfig, error) {
	cfg := BucketConfig{
		Bucket:       strings.TrimSpace(os.Getenv(prefix + "_S3_BUCKET")),
		EndpointURL:  strings.TrimSpace(os.Getenv(prefix + "_S3_ENDPOINT_URL")),
		CDNURLPrefix: strings.TrimRight(strings.TrimSpace(os.Getenv(prefix+"_CDN_URL_PREFIX")), "/"),
	}
	if v := os.Getenv(prefix + "_S3_CREATE_MISSING_BUCKET"); v != "" {
		create, err := strconv.ParseBool(v)
		if err != nil {
			return BucketConfig{}, fmt.Errorf("%s_S3_CREATE_MISSING_BUCKET: must be a boolean", prefix)
		}
		cfg.CreateMissingBucket = create
	}
	return cfg, nil
}

// jwtAuthConfig converts JWTConfig into an auth.JWTAuthConfig.
func (c *Config) jwtAuthConfig() auth.JWTAuthConfig {
	return auth.JWTAuthConfig{
		ClockSkew:                  c.JWT.ClockSkew,
		HeimdallJWKSURL:            c.JWT.HeimdallJWKSURL,
		HeimdallAudience:           c.JWT.HeimdallAudience,
		HeimdallIssuer:             c.JWT.HeimdallIssuer,
		AllowMockPrincipalBypass:   c.Local.AllowMockLocalPrincipalBypass,
		DisabledMockLocalPrincipal: c.Local.DisabledMockLocalPrincipal,
	}
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func requireEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		fmt.Fprintf(os.Stderr, "fatal: required environment variable %q is not set\n", key)
		os.Exit(1)
	}
	return v
}

func parseInt(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("must be an integer, got %q", s)
	}
	return n, nil
}
