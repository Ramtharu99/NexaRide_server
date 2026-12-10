package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/config"
	"nexaride-backend/internal/auth"
	"nexaride-backend/internal/bookings"
	"nexaride-backend/internal/jobs"
	"nexaride-backend/internal/notifications"
	"nexaride-backend/internal/payments"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/mail"
	"nexaride-backend/pkg/storage"
)

type App struct {
	cfg    *config.Config
	db     *pgxpool.Pool
	router *gin.Engine
	jobs   *jobs.Runner
}

// services shared between HTTP handlers and background jobs.
type services struct {
	bookings      *bookings.Service
	payments      *payments.Service
	notifications *notifications.Service
}

func New(ctx context.Context, cfg *config.Config) (*App, error) {
	setupLogger(cfg)

	db, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}

	var sender mail.Sender = mail.LogSender{ExposeBody: !cfg.IsProduction()}
	if cfg.EmailStaticOTP != "" {
		// Dummy verification for development: fixed code, nothing is emailed.
		slog.Warn("STATIC OTP MODE: emails are not sent; every verification code is "+cfg.EmailStaticOTP,
			"setting", "EMAIL_STATIC_OTP")
	} else if cfg.ResendAPIKey != "" {
		if sender, err = mail.NewResendSender(cfg.ResendAPIKey, cfg.SMTPFrom); err != nil {
			db.Close()
			return nil, err
		}
		slog.Info("email delivery via Resend (HTTPS)")
	} else if cfg.SMTPEnabled() {
		if sender, err = mail.NewSMTPSender(mail.SMTPConfig{
			Host: cfg.SMTPHost, Port: cfg.SMTPPort,
			Username: cfg.SMTPUsername, Password: cfg.SMTPPassword, From: cfg.SMTPFrom,
		}); err != nil {
			db.Close()
			return nil, err
		}
		slog.Info("email delivery via SMTP", "host", cfg.SMTPHost)
	} else {
		slog.Warn("email not configured (RESEND_API_KEY or SMTP_HOST): emails are written to the log instead of being sent")
	}

	tokens := auth.NewTokenManager(cfg.JWTAccessSecret, cfg.AppName, cfg.AccessTokenExpiry)
	authSvc := auth.NewService(
		auth.NewRepository(db),
		tokens,
		auth.NewGoogleVerifier(cfg.GoogleClientIDs),
		auth.NewAppleVerifier(cfg.AppleClientIDs),
		auth.NewMailer(sender, cfg.AppName),
		cfg,
	)

	store, err := storage.NewLocal(cfg.StorageDir, cfg.MediaBaseURL)
	if err != nil {
		db.Close()
		return nil, err
	}

	// Push notifications through Firebase Cloud Messaging (free). Without
	// credentials, notifications are still stored and listed in the app.
	var pusher notifications.Pusher
	if cfg.FCMCredentialsFile != "" || cfg.FCMCredentialsJSON != "" {
		var (
			fcm *notifications.FCM
			err error
		)
		if cfg.FCMCredentialsJSON != "" {
			fcm, err = notifications.NewFCMFromEnv(cfg.FCMCredentialsJSON)
		} else {
			fcm, err = notifications.NewFCMFromFile(cfg.FCMCredentialsFile)
		}
		if err != nil {
			db.Close()
			return nil, err
		}
		pusher = fcm
		slog.Info("push notifications via FCM", "project", fcm.ProjectID())
	} else {
		slog.Warn("FCM credentials not set (FCM_CREDENTIALS_FILE or FCM_CREDENTIALS_JSON): notifications are stored but not pushed to devices")
	}

	svc := services{
		bookings: bookings.NewService(db, store, bookings.Config{
			Policy:                  bookings.Policy{PlatformFeePercent: cfg.PlatformFeePercent, TaxPercent: cfg.TaxPercent},
			ResponseTTL:             cfg.BookingResponseTTL,
			PaymentWindow:           cfg.PaymentWindow,
			MinLeadTime:             cfg.MinBookingLeadTime,
			MaxAdvance:              cfg.MaxBookingAdvance,
			FreeCancellationWindow:  cfg.FreeCancellationWindow,
			LateCancelRefundPercent: cfg.LateCancelRefundPercent,
			ReminderBefore:          cfg.RentalReminderBefore,
		}),
		payments:      payments.NewService(db, cfg),
		notifications: notifications.NewService(db),
	}
	if !cfg.EsewaEnabled() {
		slog.Warn("no payment gateway configured")
	}
	slog.Info("payment gateways", "available", svc.payments.Providers())

	a := &App{cfg: cfg, db: db}
	if cfg.JobsEnabled {
		a.jobs = jobs.NewRunner(db, svc.bookings, svc.payments, svc.notifications, notifications.NewDispatcher(db, pusher))
	}
	a.router = a.routes(authSvc, store, svc)
	return a, nil
}

// Run serves HTTP until SIGINT/SIGTERM, then shuts down gracefully.
func (a *App) Run() error {
	defer a.db.Close()

	srv := &http.Server{
		Addr:              ":" + a.cfg.AppPort,
		Handler:           a.router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute, // allows image uploads over slow mobile networks
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       120 * time.Second,
	}

	jobsCtx, stopJobs := context.WithCancel(context.Background())
	defer stopJobs()
	if a.jobs != nil {
		go a.jobs.Run(jobsCtx)
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("server starting", "addr", srv.Addr, "env", a.cfg.AppEnv)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	select {
	case err := <-errCh:
		return err
	case <-stop:
	}

	slog.Info("shutting down")
	stopJobs()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

func setupLogger(cfg *config.Config) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler = slog.NewJSONHandler(os.Stdout, opts)
	if !cfg.IsProduction() {
		h = slog.NewTextHandler(os.Stdout, opts)
	}
	slog.SetDefault(slog.New(h))
}
