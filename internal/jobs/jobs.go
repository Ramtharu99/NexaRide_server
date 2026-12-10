package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/internal/bookings"
	"nexaride-backend/internal/notifications"
	"nexaride-backend/internal/payments"
)

type Runner struct {
	db            *pgxpool.Pool
	bookings      *bookings.Service
	payments      *payments.Service
	notifications *notifications.Service
	dispatcher    *notifications.Dispatcher
	interval      time.Duration
}

func NewRunner(db *pgxpool.Pool, b *bookings.Service, p *payments.Service, n *notifications.Service, d *notifications.Dispatcher) *Runner {
	return &Runner{db: db, bookings: b, payments: p, notifications: n, dispatcher: d, interval: time.Minute}
}

type job struct {
	name  string
	every time.Duration // 0 = every tick
	run   func(context.Context) error
}

func (r *Runner) jobs() []job {
	return []job{
		// Order matters: reconcile payments before expiring unpaid bookings, so a
		// booking whose payment just went through is confirmed, not expired.
		{name: "payment_reconciliation", run: r.payments.ReconcilePending},
		{name: "booking_expiry", run: r.bookings.ExpireStale},
		{name: "rental_reminders", run: r.bookings.SendReminders},
		{name: "scheduled_announcements", run: func(ctx context.Context) error {
			_, err := notifications.DeliverDueAnnouncements(ctx, r.notifications)
			return err
		}},
		{name: "verification_reminders", every: 24 * time.Hour, run: r.verificationReminder},
	}
}

// Run starts the push dispatcher and the job loop; it returns when ctx ends.
func (r *Runner) Run(ctx context.Context) {
	go r.dispatcher.Run(ctx)
	slog.Info("background jobs started", "interval", r.interval.String())
	t := time.NewTicker(r.interval)
	defer t.Stop()
	for {
		r.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (r *Runner) tick(ctx context.Context) {
	for _, j := range r.jobs() {
		if ctx.Err() != nil {
			return
		}
		if err := r.runLocked(ctx, j); err != nil && ctx.Err() == nil {
			slog.Error("background job failed", "job", j.name, "error", err)
		}
	}
}

// runLocked runs a job only if no other instance is running it, and (for
// periodic jobs) only if its interval has passed since the last run.
func (r *Runner) runLocked(ctx context.Context, j job) error {
	conn, err := r.db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext('nexaride_job_' || $1))`, j.name).Scan(&got); err != nil {
		return err
	}
	if !got {
		return nil
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext('nexaride_job_' || $1))`, j.name)
	}()
	if j.every > 0 {
		tag, err := conn.Exec(ctx, `INSERT INTO job_runs (name, last_run_at) VALUES ($1, now())
			ON CONFLICT (name) DO UPDATE SET last_run_at = now() WHERE job_runs.last_run_at <= now() - $2::interval`,
			j.name, j.every.String())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil // ran recently
		}
	}
	jctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return j.run(jctx)
}

// verificationReminder reminds admins of providers and listings waiting for
// review for more than a day (PRD §26 "provider verification reminders").
func (r *Runner) verificationReminder(ctx context.Context) error {
	var providers, vehicles int
	if err := r.db.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM provider_profiles WHERE status IN ('pending', 'under_review') AND updated_at < now() - interval '24 hours'),
		(SELECT count(*) FROM vehicles WHERE status = 'pending_approval' AND deleted_at IS NULL AND submitted_at < now() - interval '24 hours')`).
		Scan(&providers, &vehicles); err != nil {
		return err
	}
	if providers == 0 && vehicles == 0 {
		return nil
	}
	return notifications.SendToAdmins(ctx, r.db, notifications.Message{
		Type: notifications.TypeAdminVerifyPending, Title: "Reviews waiting",
		Body: fmt.Sprintf("%d provider application(s) and %d listing(s) have been waiting more than a day for review.", providers, vehicles),
	})
}
