package bookings

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"nexaride-backend/internal/notifications"
	"nexaride-backend/pkg/database"
)

// expireStale expires pending requests the provider did not answer in time and
// payment holds whose deadline passed with no payment in progress (PRD §26
// "expired reservation cleanup"). vehicleID limits it to one vehicle.
func expireStale(ctx context.Context, tx database.DBTX, vehicleID *string) error {
	rows, err := tx.Query(ctx, `
		WITH due AS (
			SELECT b.id, b.status FROM bookings b
			WHERE ($1::uuid IS NULL OR b.vehicle_id = $1)
			  AND ((b.status = 'pending' AND b.response_due_at <= now())
			    OR (b.status = 'awaiting_payment' AND b.payment_due_at <= now()
			        AND NOT EXISTS (SELECT 1 FROM payments p WHERE p.booking_id = b.id
			                        AND p.status IN ('initiated', 'pending') AND p.expires_at > now())))
			ORDER BY b.created_at
			LIMIT 200
			FOR UPDATE SKIP LOCKED)
		UPDATE bookings b SET status = 'expired', updated_at = now(),
			status_reason = CASE WHEN due.status = 'pending' THEN 'The provider did not respond in time'
			                     ELSE 'Payment was not completed before the deadline' END,
			payment_status = CASE WHEN b.payment_status = 'pending' THEN 'unpaid' ELSE b.payment_status END
		FROM due WHERE b.id = due.id
		RETURNING b.id, due.status, b.code, b.customer_id, b.provider_id`, vehicleID)
	if err != nil {
		return err
	}
	type expired struct{ id, from, code, customer, provider string }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (expired, error) {
		var e expired
		return e, r.Scan(&e.id, &e.from, &e.code, &e.customer, &e.provider)
	})
	if err != nil {
		return err
	}
	for _, e := range list {
		reason := "Payment was not completed before the deadline"
		body := fmt.Sprintf("Booking %s expired because payment was not completed in time. The dates have been released.", e.code)
		recipients := []string{e.customer, e.provider}
		if e.from == StatusPending {
			reason = "The provider did not respond in time"
			body = fmt.Sprintf("Your request %s expired because the provider did not respond in time. Please try another vehicle or dates.", e.code)
			recipients = []string{e.customer}
		}
		if err := recordHistory(ctx, tx, e.id, strPtr(e.from), StatusExpired, &reason, nil, asSystem); err != nil {
			return err
		}
		if err := notifications.Send(ctx, tx, notifications.Message{
			Type: notifications.TypeBookingExpired, Title: "Booking expired", Body: body,
			EntityType: notifications.EntityBooking, EntityID: e.id,
		}, recipients...); err != nil {
			return err
		}
	}
	return nil
}

// ExpireStale runs expiry for all vehicles (background job).
func (s *Service) ExpireStale(ctx context.Context) error {
	return database.WithTx(ctx, s.db, func(tx pgx.Tx) error { return expireStale(ctx, tx, nil) })
}

// SendReminders notifies customers before pickup (PRD §14.1 "Rental reminder").
func (s *Service) SendReminders(ctx context.Context) error {
	return database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			UPDATE bookings b SET reminder_sent_at = now()
			FROM vehicles v
			WHERE v.id = b.vehicle_id AND b.status = 'confirmed' AND b.reminder_sent_at IS NULL
			  AND b.pickup_at > now() AND b.pickup_at <= now() + $1::interval
			RETURNING b.id, b.code, b.customer_id, v.name, b.pickup_at, b.pickup_location`, s.cfg.ReminderBefore.String())
		if err != nil {
			return err
		}
		type due struct {
			id, code, customer, vehicle, location string
			pickup                                time.Time
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
			var d due
			return d, r.Scan(&d.id, &d.code, &d.customer, &d.vehicle, &d.pickup, &d.location)
		})
		if err != nil {
			return err
		}
		for _, d := range list {
			if err := notifications.Send(ctx, tx, notifications.Message{
				Type: notifications.TypeRentalReminder, Title: "Upcoming rental",
				Body:       fmt.Sprintf("Reminder: pick up %s on %s at %s (booking %s).", d.vehicle, fmtNepal(d.pickup), d.location, d.code),
				EntityType: notifications.EntityBooking, EntityID: d.id,
			}, d.customer); err != nil {
				return err
			}
		}
		return nil
	})
}
