package config

import (
	"fmt"
	"os"
	"strconv"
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

	// Pricing & booking policy (PRD §11, §12, §32). Amounts are whole NPR.
	PlatformFeePercent      float64       // service fee added to the customer's total
	TaxPercent              float64       // e.g. 13 for VAT; 0 = not charged
	BookingResponseTTL      time.Duration // provider must accept/reject within this
	PaymentWindow           time.Duration // customer must pay within this after acceptance
	MinBookingLeadTime      time.Duration // earliest pickup = now + this
	MaxBookingAdvance       time.Duration // latest pickup = now + this
	FreeCancellationWindow  time.Duration // customer cancels at least this long before pickup → full refund
	LateCancelRefundPercent int           // refund % when the customer cancels later than that
	RentalReminderBefore    time.Duration // reminder push this long before pickup

	// Payments (PRD §13). Defaults are the public eSewa sandbox (UAT) values.
	EsewaProductCode string
	EsewaSecretKey   string
	EsewaFormURL     string
	EsewaStatusURL   string

	// Push notifications (PRD §14): path to a Firebase service-account JSON key.
	FCMCredentialsFile string
	ResendAPIKey       string // HTTPS email (Resend); preferred over SMTP when set
	ClientIPHeader     string // header the hosting proxy sets to the real client IP (e.g. X-Real-IP on Railway)
	FCMCredentialsJSON string // service-account JSON or base64 of it; takes precedence over the file

	JobsEnabled bool // run background jobs (expiry, reminders, reconciliation) in this process
}

// EsewaEnabled reports whether eSewa can be offered.
func (c *Config) EsewaEnabled() bool { return c.EsewaProductCode != "" && c.EsewaSecretKey != "" }

func (c *Config) SMTPEnabled() bool { return c.SMTPHost != "" }

func (c *Config) IsProduction() bool { return c.AppEnv == "production" }

// Load reads configuration from the environment (and a .env file, if present).
func Load() (*Config, error) {
	_ = godotenv.Load() // .env is optional; real env vars take precedence

	cfg := &Config{
		AppName:          getEnv("APP_NAME", "NexaRide"),
		AppEnv:           getEnv("APP_ENV", "development"),
		AppPort:          getEnv("APP_PORT", getEnv("PORT", "8080")), // PORT is set by Railway/Render/Heroku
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

		EsewaProductCode:   getEnv("ESEWA_PRODUCT_CODE", "EPAYTEST"),
		EsewaSecretKey:     getEnv("ESEWA_SECRET_KEY", "8gBm/:&EnhH.1/q"), // public sandbox key
		EsewaFormURL:       getEnv("ESEWA_FORM_URL", "https://rc-epay.esewa.com.np/api/epay/main/v2/form"),
		EsewaStatusURL:     getEnv("ESEWA_STATUS_URL", "https://rc.esewa.com.np/api/epay/transaction/status/"),
		FCMCredentialsFile: os.Getenv("FCM_CREDENTIALS_FILE"),
		ResendAPIKey:       strings.TrimSpace(os.Getenv("RESEND_API_KEY")),
		ClientIPHeader:     strings.TrimSpace(os.Getenv("CLIENT_IP_HEADER")),
		FCMCredentialsJSON: os.Getenv("FCM_CREDENTIALS_JSON"),
		JobsEnabled:        getEnv("JOBS_ENABLED", "true") != "false",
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
		{"BOOKING_RESPONSE_TTL", "24h", &cfg.BookingResponseTTL},
		{"PAYMENT_WINDOW", "3h", &cfg.PaymentWindow},
		{"MIN_BOOKING_LEAD_TIME", "1h", &cfg.MinBookingLeadTime},
		{"MAX_BOOKING_ADVANCE", "4320h", &cfg.MaxBookingAdvance}, // 180 days
		{"FREE_CANCELLATION_WINDOW", "24h", &cfg.FreeCancellationWindow},
		{"RENTAL_REMINDER_BEFORE", "24h", &cfg.RentalReminderBefore},
	}
	for _, d := range durations {
		if *d.dest, err = time.ParseDuration(getEnv(d.key, d.def)); err != nil {
			return nil, fmt.Errorf("config: invalid %s: %w", d.key, err)
		}
	}

	numbers := []struct {
		key      string
		def      string
		dest     *float64
		min, max float64
	}{
		{"PLATFORM_FEE_PERCENT", "0", &cfg.PlatformFeePercent, 0, 50},
		{"TAX_PERCENT", "0", &cfg.TaxPercent, 0, 50},
	}
	for _, n := range numbers {
		v, perr := strconv.ParseFloat(getEnv(n.key, n.def), 64)
		if perr != nil || v < n.min || v > n.max {
			return nil, fmt.Errorf("config: %s must be a number between %g and %g", n.key, n.min, n.max)
		}
		*n.dest = v
	}
	refund, perr := strconv.Atoi(getEnv("LATE_CANCEL_REFUND_PERCENT", "50"))
	if perr != nil || refund < 0 || refund > 100 {
		return nil, fmt.Errorf("config: LATE_CANCEL_REFUND_PERCENT must be an integer between 0 and 100")
	}
	cfg.LateCancelRefundPercent = refund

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
	if c.IsProduction() && c.EsewaProductCode == "EPAYTEST" {
		return fmt.Errorf("config: set ESEWA_PRODUCT_CODE / ESEWA_SECRET_KEY / ESEWA_*_URL to your live eSewa merchant values in production")
	}
	if (c.SMTPHost != "" || c.ResendAPIKey != "") && c.SMTPFrom == "" {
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
