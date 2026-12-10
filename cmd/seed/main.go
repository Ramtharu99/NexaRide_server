// Command seed creates (or updates) the platform administrator from environment
// variables, so the credentials never live in the code or migrations:
//
//	ADMIN_EMAIL=admin@nexaride.com
//	ADMIN_PASSWORD=<strong password>
//	ADMIN_NAME="NexaRide Admin"           (optional)
//	ADMIN_BUSINESS_NAME="NexaRide"        (optional)
//
//	go run ./cmd/seed
//
// The admin account is verified and active, and gets an approved provider
// profile so it can own vehicle listings and upload images/documents. Running
// it again is safe: it updates the same account and resets its password.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"

	"nexaride-backend/config"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/security"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "seed failed:", err)
		os.Exit(1)
	}
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func run() error {
	cfg, err := config.Load() // also loads .env
	if err != nil {
		return err
	}
	email := strings.ToLower(env("ADMIN_EMAIL", ""))
	password := os.Getenv("ADMIN_PASSWORD")
	name := env("ADMIN_NAME", "NexaRide Admin")
	business := env("ADMIN_BUSINESS_NAME", cfg.AppName)
	if email == "" || password == "" {
		return errors.New("set ADMIN_EMAIL and ADMIN_PASSWORD (e.g. in .env)")
	}
	if problems := security.ValidatePasswordStrength(password); len(problems) > 0 {
		return fmt.Errorf("ADMIN_PASSWORD is too weak: %s", strings.Join(problems, "; "))
	}
	hash, err := security.HashPassword(password)
	if err != nil {
		return err
	}

	ctx := context.Background()
	db, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	var userID string
	var created bool
	err = database.WithTx(ctx, db, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			INSERT INTO users (full_name, email, role, status, auth_provider, email_verified_at, terms_accepted_at)
			VALUES ($1, $2, 'admin', 'active', 'email', now(), now())
			ON CONFLICT (email) WHERE email IS NOT NULL AND deleted_at IS NULL DO UPDATE SET
				role = 'admin', status = 'active',
				email_verified_at = COALESCE(users.email_verified_at, now()), updated_at = now()
			RETURNING id, (xmax = 0)`, name, email).Scan(&userID, &created)
		if err != nil {
			return fmt.Errorf("upsert admin user: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO user_credentials (user_id, password_hash) VALUES ($1, $2)
			ON CONFLICT (user_id) DO UPDATE SET password_hash = EXCLUDED.password_hash, password_changed_at = now()`,
			userID, hash); err != nil {
			return fmt.Errorf("set admin password: %w", err)
		}
		// Approved provider profile: lets the admin own platform listings.
		_, err = tx.Exec(ctx, `
			INSERT INTO provider_profiles (user_id, business_name, contact_phone, contact_email, address, city,
				status, reviewed_by, reviewed_at)
			VALUES ($1, $2, '+9770000000000', $3, 'Kathmandu', 'Kathmandu', 'approved', $1, now())
			ON CONFLICT (user_id) DO UPDATE SET status = 'approved', updated_at = now()`,
			userID, business, email)
		if err != nil {
			return fmt.Errorf("create admin provider profile: %w", err)
		}
		// A password change signs the admin out of old sessions.
		_, err = tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = now(), revoked_reason = 'admin_seed'
			WHERE user_id = $1 AND revoked_at IS NULL`, userID)
		return err
	})
	if err != nil {
		return err
	}

	action := "updated"
	if created {
		action = "created"
	}
	fmt.Printf("Admin %s: %s (id %s)\n", action, email, userID)
	fmt.Println("Sign in with POST /api/v1/auth/login using ADMIN_EMAIL and ADMIN_PASSWORD.")
	return nil
}
