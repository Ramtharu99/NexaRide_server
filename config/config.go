package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

type Config struct {
	AppName            string
	AppEnv             string
	AppPort            string
	AppBaseURL         string // used to build links in verification / reset emails
	DatabaseURL        string
	JWTAccessSecret    string
	JWTRefreshSecret   string // HMAC pepper for hashing refresh tokens at rest
	AccessTokenExpiry  time.Duration
	RefreshTokenExpiry time.Duration
	LogLevel           string

	// OAuth audiences accepted when verifying identity tokens.
	GoogleClientIDs []string // iOS / web OAuth client IDs
	AppleClientIDs  []string // iOS bundle ID and/or Services ID

	EmailOTPTTL      time.Duration // lifetime of the 6-digit email verification code
	EmailOTPCooldown time.Duration // minimum gap between codes sent to one user
	// EmailStaticOTP (development only): when set, every verification code is this
	// value and no verification email is sent. Never allowed in production.
	EmailStaticOTP   string
	PasswordResetTTL time.Duration

	// File storage (PRD §15). Local disk for now; public files are served at MediaBaseURL.
	StorageDir   string
	MediaBaseURL string

	// SMTP. When SMTPHost is empty, emails are logged instead of sent (dev only).
	SMTPHost     string
	SMTPPort     string
	SMTPUsername string
	SMTPPassword string
	SMTPFrom     string
}

func (c *Config) SMTPEnabled() bool { return c.SMTPHost != "" }

func (c *Config) IsProduction() bool { return c.AppEnv == "production" }

// Load reads configuration from the environment (and a .env file, if present).
func Load() (*Config, error) {
	_ = godotenv.Load() // .env is optional; real env vars take precedence

	cfg := &Config{
		AppName:          getEnv("APP_NAME", "NexaRide"),
		AppEnv:           getEnv("APP_ENV", "development"),
		AppPort:          getEnv("APP_PORT", "8080"),
		AppBaseURL:       strings.TrimRight(getEnv("APP_BASE_URL", "http://localhost:8080"), "/"),
		DatabaseURL:      os.Getenv("DATABASE_URL"),
		JWTAccessSecret:  os.Getenv("JWT_ACCESS_SECRET"),
		JWTRefreshSecret: os.Getenv("JWT_REFRESH_SECRET"),
		LogLevel:         getEnv("LOG_LEVEL", "info"),
		GoogleClientIDs:  splitList(os.Getenv("GOOGLE_CLIENT_IDS")),
		AppleClientIDs:   splitList(os.Getenv("APPLE_CLIENT_IDS")),
		StorageDir:       getEnv("STORAGE_DIR", "./storage"),
		EmailStaticOTP:   strings.TrimSpace(os.Getenv("EMAIL_STATIC_OTP")),
		SMTPHost:         os.Getenv("SMTP_HOST"),
		SMTPPort:         getEnv("SMTP_PORT", "587"),
		SMTPUsername:     os.Getenv("SMTP_USERNAME"),
		SMTPPassword:     os.Getenv("SMTP_PASSWORD"),
		SMTPFrom:         os.Getenv("SMTP_FROM"),
	}

	cfg.MediaBaseURL = strings.TrimRight(getEnv("MEDIA_BASE_URL", cfg.AppBaseURL+"/media"), "/")

	var err error
	durations := []struct {
		key  string
		def  string
		dest *time.Duration
	}{
		{"ACCESS_TOKEN_EXPIRY", "15m", &cfg.AccessTokenExpiry},
		{"REFRESH_TOKEN_EXPIRY", "720h", &cfg.RefreshTokenExpiry},
		{"EMAIL_OTP_TTL", "10m", &cfg.EmailOTPTTL},
		{"EMAIL_OTP_COOLDOWN", "60s", &cfg.EmailOTPCooldown},
		{"PASSWORD_RESET_TTL", "1h", &cfg.PasswordResetTTL},
	}
	for _, d := range durations {
		if *d.dest, err = time.ParseDuration(getEnv(d.key, d.def)); err != nil {
			return nil, fmt.Errorf("config: invalid %s: %w", d.key, err)
		}
	}

	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) validate() error {
	var missing []string
	if c.DatabaseURL == "" {
		missing = append(missing, "DATABASE_URL")
	}
	if c.JWTAccessSecret == "" {
		missing = append(missing, "JWT_ACCESS_SECRET")
	}
	if c.JWTRefreshSecret == "" {
		missing = append(missing, "JWT_REFRESH_SECRET")
	}
	if c.EmailStaticOTP != "" {
		if c.IsProduction() {
			return fmt.Errorf("config: EMAIL_STATIC_OTP must not be set in production")
		}
		if len(c.EmailStaticOTP) != 6 || strings.Trim(c.EmailStaticOTP, "0123456789") != "" {
			return fmt.Errorf("config: EMAIL_STATIC_OTP must be exactly 6 digits")
		}
	}
	if c.SMTPHost != "" && c.SMTPFrom == "" {
		missing = append(missing, "SMTP_FROM")
	}
	if len(missing) > 0 {
		return fmt.Errorf("config: missing required variables: %s", strings.Join(missing, ", "))
	}
	if len(c.JWTAccessSecret) < 32 || len(c.JWTRefreshSecret) < 32 {
		return fmt.Errorf("config: JWT_ACCESS_SECRET and JWT_REFRESH_SECRET must be at least 32 characters")
	}
	if c.JWTAccessSecret == c.JWTRefreshSecret {
		return fmt.Errorf("config: JWT_ACCESS_SECRET and JWT_REFRESH_SECRET must differ")
	}
	return nil
}

func getEnv(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func splitList(s string) []string {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
