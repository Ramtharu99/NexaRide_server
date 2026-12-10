package bookings

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexaride-backend/internal/availability"
	"nexaride-backend/internal/notifications"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
)

// cancellable lists the statuses each party may cancel from (PRD §11.4).
// Providers turn down new requests with reject, not cancel.
var cancellable = map[string][]string{
	asCustomer: {StatusPending, StatusAccepted, StatusAwaitingPayment, StatusConfirmed},
	asProvider: {StatusAccepted, StatusAwaitingPayment, StatusConfirmed},
	asAdmin:    {StatusPending, StatusAccepted, StatusAwaitingPayment, StatusConfirmed, StatusActive},
}

type vehicleInfo struct {
	ID, ProviderID, Name, Brand, Model, Registration, Location, City string
	PricePerDay                                                      int
	Published                                                        bool
}

func lockVehicle(ctx context.Context, q database.DBTX, id string, lock bool) (*vehicleInfo, error) {
	sql := `SELECT v.id, v.provider_id, v.name, v.brand, v.model, v.registration_number, v.location, v.city,
	               v.price_per_day, (` + availability.PublishedSQL + `)
		FROM vehicles v
		JOIN provider_profiles pp ON pp.user_id = v.provider_id
		JOIN users pu ON pu.id = v.provider_id
		WHERE v.id = $1 AND v.deleted_at IS NULL`
	if lock {
		sql += ` FOR UPDATE OF v` // serializes bookings of one vehicle
	}
	var v vehicleInfo
	err := q.QueryRow(ctx, sql, id).Scan(&v.ID, &v.ProviderID, &v.Name, &v.Brand, &v.Model, &v.Registration,
		&v.Location, &v.City, &v.PricePerDay, &v.Published)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errVehicleNotFound
	}
	return &v, err
}

func isFree(ctx context.Context, q database.DBTX, vehicleID string, start, end time.Time) (bool, error) {
	var free bool
	err := q.QueryRow(ctx, `SELECT `+availability.FreeSQL("$2", "$3")+` FROM vehicles v WHERE v.id = $1`,
		vehicleID, start, end).Scan(&free)
	return free, err
}

func isOverlapViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23P01" // exclusion_violation
}

// period parses and checks the requested rental period (PRD §23.3).
func (s *Service) period(pickup, ret string) (time.Time, time.Time, error) {
	start, end, err := availability.ParseRange(pickup, ret)
	if err != nil {
		return start, end, renameFields(err)
	}
	now := s.now()
	switch {
	case start.Before(now.Add(s.cfg.MinLeadTime - time.Minute)):
		return start, end, apperror.Validation(map[string][]string{"pickup_at": {
			fmt.Sprintf("Pickup must be at least %s from now", humanDuration(s.cfg.MinLeadTime))}})
	case start.After(now.Add(s.cfg.MaxAdvance)):
		return start, end, apperror.Validation(map[string][]string{"pickup_at": {
			fmt.Sprintf("Bookings can be made at most %d days in advance", int(s.cfg.MaxAdvance.Hours()/24))}})
	}
	return start, end, nil
}

// renameFields maps availability's start_at/end_at errors to pickup_at/return_at.
func renameFields(err error) error {
	ae, ok := apperror.As(err)
	if !ok || ae.Fields == nil {
		return err
	}
	fields := map[string][]string{}
	for k, v := range ae.Fields {
		switch k {
		case "start_at":
			k = "pickup_at"
		case "end_at":
			k = "return_at"
		}
		for i := range v {
			v[i] = strings.ReplaceAll(v[i], "start_at", "pickup_at")
		}
		fields[k] = v
	}
	return apperror.Validation(fields)
}

func humanDuration(d time.Duration) string {
	if d >= time.Hour && d%time.Hour == 0 {
		h := int(d.Hours())
		if h == 1 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", h)
	}
	return fmt.Sprintf("%d minutes", int(d.Minutes()))
}

func (s *Service) cancellationPolicy() CancellationPolicy {
	return CancellationPolicy{
		FreeCancellationHours:   int(s.cfg.FreeCancellationWindow.Hours()),
		LateCancelRefundPercent: s.cfg.LateCancelRefundPercent,
	}
}

// ---------------------------------------------------------------- quote & create

// Quote prices a rental without creating anything (PRD §21.7 /bookings/quote).
func (s *Service) Quote(ctx context.Context, p *middleware.Principal, req QuoteRequest) (*QuoteResponse, error) {
	start, end, err := s.period(req.PickupAt, req.ReturnAt)
	if err != nil {
		return nil, err
	}
	v, err := lockVehicle(ctx, s.db, req.VehicleID, false)
	if err != nil {
		return nil, err
	}
	owner := p != nil && (p.UserID == v.ProviderID || p.Role == middleware.RoleAdmin)
	if !v.Published && !owner {
		return nil, errVehicleNotFound
	}
	free, err := isFree(ctx, s.db, v.ID, start, end)
	if err != nil {
		return nil, err
	}
	return &QuoteResponse{
		VehicleID: v.ID, VehicleName: v.Name, PickupAt: start, ReturnAt: end,
		Available: free && v.Published, Price: Calculate(v.PricePerDay, start, end, s.cfg.Policy),
		Policy: s.cancellationPolicy(),
	}, nil
}

// Create places a booking request (PRD §11.2 steps 1-4). The vehicle row is
// locked so two customers cannot both pass the availability check.
func (s *Service) Create(ctx context.Context, p *middleware.Principal, req CreateRequest) (*Booking, error) {
	start, end, err := s.period(req.PickupAt, req.ReturnAt)
	if err != nil {
		return nil, err
	}
	var id string
	err = database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM users WHERE id = $1`, p.UserID).Scan(&status); err != nil {
			return err
		}
		if status != "active" {
			return apperror.Forbidden("Your account cannot make bookings (status: " + status + ")")
		}
		v, err := lockVehicle(ctx, tx, req.VehicleID, true)
		if err != nil {
			return err
		}
		if !v.Published {
			return errVehicleNotFound
		}
		if v.ProviderID == p.UserID {
			return apperror.Forbidden("You cannot book your own vehicle")
		}
		free, err := isFree(ctx, tx, v.ID, start, end)
		if err != nil {
			return err
		}
		if !free {
			return errUnavailable
		}
		var duplicate bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bookings
			WHERE customer_id = $1 AND vehicle_id = $2 AND status IN ('pending', 'accepted', 'awaiting_payment')
			  AND pickup_at < $4 AND return_at > $3)`, p.UserID, v.ID, start, end).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return apperror.Conflict("You already have an open request for this vehicle on these dates").WithCode("DUPLICATE_BOOKING")
		}

		price := Calculate(v.PricePerDay, start, end, s.cfg.Policy)
		pickupLoc := v.Location + ", " + v.City
		if req.PickupLocation != nil && strings.TrimSpace(*req.PickupLocation) != "" {
			pickupLoc = strings.TrimSpace(*req.PickupLocation)
		}
		var returnLoc, note *string
		if req.ReturnLocation != nil && strings.TrimSpace(*req.ReturnLocation) != "" && strings.TrimSpace(*req.ReturnLocation) != pickupLoc {
			returnLoc = strPtr(strings.TrimSpace(*req.ReturnLocation))
		}
		if req.Note != nil && strings.TrimSpace(*req.Note) != "" {
			note = strPtr(strings.TrimSpace(*req.Note))
		}
		responseDue := s.now().Add(s.cfg.ResponseTTL)
		if start.Before(responseDue) {
			responseDue = start
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO bookings (code, customer_id, provider_id, vehicle_id, pickup_at, return_at, pickup_location,
				return_location, customer_note, rental_days, price_per_day, base_amount, extra_fees, discount_amount,
				service_fee, tax_amount, total_amount, provider_payout, currency, response_due_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)
			RETURNING id`,
			newCode(), p.UserID, v.ProviderID, v.ID, start, end, pickupLoc, returnLoc, note,
			price.RentalDays, price.PricePerDay, price.BaseAmount, price.ExtraFees, price.DiscountAmount,
			price.ServiceFee, price.TaxAmount, price.TotalAmount, price.ProviderPayout, price.Currency, responseDue).Scan(&id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO booking_quotes (booking_id, vehicle_snapshot, line_items, pricing_policy)
			VALUES ($1, $2, $3, $4)`, id,
			map[string]any{"id": v.ID, "name": v.Name, "brand": v.Brand, "model": v.Model,
				"registration_number": v.Registration, "price_per_day": v.PricePerDay, "location": v.Location, "city": v.City},
			price.LineItems, s.cfg.Policy); err != nil {
			return err
		}
		if err := recordHistory(ctx, tx, id, nil, StatusPending, nil, &p.UserID, asCustomer); err != nil {
			return err
		}
		return notifications.Send(ctx, tx, notifications.Message{
			Type: notifications.TypeBookingRequest, Title: "New booking request",
			Body: fmt.Sprintf("%s requested from %s to %s. Please accept or reject by %s.",
				v.Name, fmtNepal(start), fmtNepal(end), fmtNepal(responseDue)),
			EntityType: notifications.EntityBooking, EntityID: id,
		}, v.ProviderID)
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, p, id)
}

// Get returns a booking with its status history to the customer, provider or an admin.
func (s *Service) Get(ctx context.Context, p *middleware.Principal, id string) (*Booking, error) {
	b, err := getRow(ctx, s.db, id, false)
	if err != nil {
		return nil, err
	}
	rel := relation(p, b)
	if rel == "" {
		return nil, errNotFound
	}
	out := s.view(b, rel)
	out.History, err = listHistory(ctx, s.db, id)
	return out, err
}

// ---------------------------------------------------------------- lifecycle

// act runs a lifecycle action on a locked booking.
func (s *Service) act(ctx context.Context, p *middleware.Principal, id string, fn func(tx pgx.Tx, b *row, rel string) error) (*Booking, error) {
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		b, err := getRow(ctx, tx, id, true)
		if err != nil {
			return err
		}
		rel := relation(p, b)
		if rel == "" {
			return errNotFound
		}
		return fn(tx, b, rel)
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, p, id)
}

func wrongStatus(action, status string) error {
	return apperror.Conflict(fmt.Sprintf("Cannot %s a booking that is %s", action, strings.ReplaceAll(status, "_", " "))).
		WithCode("INVALID_BOOKING_STATUS")
}

func ownerOnly(rel string) error {
	if rel != asProvider && rel != asAdmin {
		return apperror.Forbidden("Only the vehicle's provider can do this")
	}
	return nil
}

func cleanReason(r *string) *string {
	if r == nil || strings.TrimSpace(*r) == "" {
		return nil
	}
	return strPtr(strings.TrimSpace(*r))
}

// Accept approves a pending request and holds the vehicle until the payment
// deadline (PRD §32: provider approval, then full payment).
func (s *Service) Accept(ctx context.Context, p *middleware.Principal, id string) (*Booking, error) {
	return s.act(ctx, p, id, func(tx pgx.Tx, b *row, rel string) error {
		if err := ownerOnly(rel); err != nil {
			return err
		}
		if b.Status != StatusPending {
			return wrongStatus("accept", b.Status)
		}
		now := s.now()
		if !now.Before(b.PickupAt) {
			return apperror.Conflict("The pickup time has already passed")
		}
		v, err := lockVehicle(ctx, tx, b.VehicleID, true)
		if err != nil {
			return err
		}
		if !v.Published {
			return apperror.Conflict("This listing is not published, so the booking cannot be accepted")
		}
		if err := expireStale(ctx, tx, &b.VehicleID); err != nil { // release lapsed payment holds first
			return err
		}
		free, err := isFree(ctx, tx, b.VehicleID, b.PickupAt, b.ReturnAt)
		if err != nil {
			return err
		}
		if !free {
			return apperror.Conflict("The vehicle is no longer free for these dates (another booking or a blocked period)").WithCode("VEHICLE_UNAVAILABLE")
		}
		due := now.Add(s.cfg.PaymentWindow)
		if b.PickupAt.Before(due) {
			due = b.PickupAt
		}
		_, err = tx.Exec(ctx, `UPDATE bookings SET status = $2, accepted_at = now(), payment_due_at = $3, status_reason = NULL, updated_at = now()
			WHERE id = $1`, b.ID, StatusAwaitingPayment, due)
		if isOverlapViolation(err) {
			return errUnavailable
		}
		if err != nil {
			return err
		}
		if err := recordHistory(ctx, tx, b.ID, strPtr(StatusPending), StatusAccepted, nil, &p.UserID, rel); err != nil {
			return err
		}
		if err := recordHistory(ctx, tx, b.ID, strPtr(StatusAccepted), StatusAwaitingPayment, nil, nil, asSystem); err != nil {
			return err
		}
		return notifications.Send(ctx, tx, notifications.Message{
			Type: notifications.TypeBookingAccepted, Title: "Booking accepted",
			Body: fmt.Sprintf("%s accepted your booking %s. Pay NPR %d by %s to confirm it.",
				b.Provider.BusinessName, b.Code, b.TotalAmount, fmtNepal(due)),
			EntityType: notifications.EntityBooking, EntityID: b.ID,
		}, b.CustomerID)
	})
}

func (s *Service) Reject(ctx context.Context, p *middleware.Principal, id string, req ReasonRequest) (*Booking, error) {
	return s.act(ctx, p, id, func(tx pgx.Tx, b *row, rel string) error {
		if err := ownerOnly(rel); err != nil {
			return err
		}
		if b.Status != StatusPending {
			return wrongStatus("reject", b.Status)
		}
		reason := cleanReason(req.Reason)
		if _, err := tx.Exec(ctx, `UPDATE bookings SET status = $2, status_reason = $3, updated_at = now() WHERE id = $1`,
			b.ID, StatusRejected, reason); err != nil {
			return err
		}
		if err := recordHistory(ctx, tx, b.ID, strPtr(b.Status), StatusRejected, reason, &p.UserID, rel); err != nil {
			return err
		}
		body := fmt.Sprintf("Your request %s for %s was declined.", b.Code, b.Vehicle.Name)
		if reason != nil {
			body += " Reason: " + *reason
		}
		return notifications.Send(ctx, tx, notifications.Message{
			Type: notifications.TypeBookingRejected, Title: "Booking request declined", Body: body,
			EntityType: notifications.EntityBooking, EntityID: b.ID,
		}, b.CustomerID)
	})
}

// Cancel cancels a booking under the cancellation policy. If it was paid, a
// refund request is created for an administrator to review (PRD §13.6, §32).
func (s *Service) Cancel(ctx context.Context, p *middleware.Principal, id string, req ReasonRequest) (*Booking, error) {
	return s.act(ctx, p, id, func(tx pgx.Tx, b *row, rel string) error {
		if !contains(cancellable[rel], b.Status) {
			return wrongStatus("cancel", b.Status)
		}
		reason := cleanReason(req.Reason)
		if rel != asCustomer && reason == nil {
			return apperror.Validation(map[string][]string{"reason": {"Please give the customer a reason"}})
		}
		if _, err := tx.Exec(ctx, `UPDATE bookings SET status = $2, status_reason = $3, cancelled_at = now(), cancelled_by = $4,
			updated_at = now() WHERE id = $1`, b.ID, StatusCancelled, reason, p.UserID); err != nil {
			return err
		}
		if err := recordHistory(ctx, tx, b.ID, strPtr(b.Status), StatusCancelled, reason, &p.UserID, rel); err != nil {
			return err
		}

		refundNote := ""
		if b.PaymentStatus == PaymentPaid {
			pct := 100
			if rel == asCustomer && s.now().After(b.PickupAt.Add(-s.cfg.FreeCancellationWindow)) {
				pct = s.cfg.LateCancelRefundPercent
			}
			amount := b.TotalAmount * pct / 100
			if amount > 0 {
				why := fmt.Sprintf("Booking %s cancelled by %s (%d%% refund under the cancellation policy)", b.Code, rel, pct)
				if err := createRefund(ctx, tx, b.ID, amount, why, &p.UserID); err != nil {
					return err
				}
				refundNote = fmt.Sprintf(" A refund of NPR %d has been requested and will be reviewed.", amount)
			} else {
				refundNote = " This late cancellation is not eligible for a refund."
			}
		}

		var recipients []string
		if rel != asCustomer {
			recipients = append(recipients, b.CustomerID)
		}
		if rel != asProvider {
			recipients = append(recipients, b.ProviderID)
		}
		body := fmt.Sprintf("Booking %s for %s (%s) was cancelled by the %s.", b.Code, b.Vehicle.Name, fmtNepal(b.PickupAt), rel)
		if reason != nil {
			body += " Reason: " + *reason + "."
		}
		return notifications.Send(ctx, tx, notifications.Message{
			Type: notifications.TypeBookingCancelled, Title: "Booking cancelled", Body: body + refundNote,
			EntityType: notifications.EntityBooking, EntityID: b.ID,
		}, recipients...)
	})
}

// Start marks the vehicle as handed over (PRD §11.2 step 8).
func (s *Service) Start(ctx context.Context, p *middleware.Principal, id string) (*Booking, error) {
	return s.act(ctx, p, id, func(tx pgx.Tx, b *row, rel string) error {
		if err := ownerOnly(rel); err != nil {
			return err
		}
		if b.Status != StatusConfirmed {
			return wrongStatus("start", b.Status)
		}
		if s.now().Before(b.PickupAt.Add(-startEarliest)) {
			return apperror.Conflict(fmt.Sprintf("The rental can be started from %s", fmtNepal(b.PickupAt.Add(-startEarliest))))
		}
		if _, err := tx.Exec(ctx, `UPDATE bookings SET status = $2, started_at = now(), updated_at = now() WHERE id = $1`,
			b.ID, StatusActive); err != nil {
			return err
		}
		if err := recordHistory(ctx, tx, b.ID, strPtr(b.Status), StatusActive, nil, &p.UserID, rel); err != nil {
			return err
		}
		return notifications.Send(ctx, tx, notifications.Message{
			Type: notifications.TypeBookingStarted, Title: "Rental started",
			Body:       fmt.Sprintf("Enjoy your ride! Please return %s by %s.", b.Vehicle.Name, fmtNepal(b.ReturnAt)),
			EntityType: notifications.EntityBooking, EntityID: b.ID,
		}, b.CustomerID)
	})
}

// Complete marks the vehicle as returned (PRD §11.2 step 9).
func (s *Service) Complete(ctx context.Context, p *middleware.Principal, id string) (*Booking, error) {
	return s.act(ctx, p, id, func(tx pgx.Tx, b *row, rel string) error {
		if err := ownerOnly(rel); err != nil {
			return err
		}
		if b.Status != StatusActive {
			return wrongStatus("complete", b.Status)
		}
		if _, err := tx.Exec(ctx, `UPDATE bookings SET status = $2, completed_at = now(), updated_at = now() WHERE id = $1`,
			b.ID, StatusCompleted); err != nil {
			return err
		}
		if err := recordHistory(ctx, tx, b.ID, strPtr(b.Status), StatusCompleted, nil, &p.UserID, rel); err != nil {
			return err
		}
		return notifications.Send(ctx, tx, notifications.Message{
			Type: notifications.TypeBookingCompleted, Title: "Rental completed",
			Body:       fmt.Sprintf("Thanks for riding with %s! How was %s? Leave a review.", b.Provider.BusinessName, b.Vehicle.Name),
			EntityType: notifications.EntityBooking, EntityID: b.ID,
		}, b.CustomerID)
	})
}

// ---------------------------------------------------------------- payments hooks

// PaymentOutcome tells the payments module what a verified payment did.
type PaymentOutcome string

const (
	OutcomeConfirmed      PaymentOutcome = "confirmed"       // booking confirmed
	OutcomeRefundRequired PaymentOutcome = "refund_required" // booking can no longer be honoured; refund request created
)

// ConfirmPayment is called (inside the payments transaction) after a payment
// was verified with the gateway. It confirms the booking, or — if the booking
// was cancelled or its hold lapsed and the dates are gone — creates a refund
// request so the customer is never charged for nothing (PRD §13.3 step 9).
func ConfirmPayment(ctx context.Context, tx pgx.Tx, bookingID string, amount int) (PaymentOutcome, error) {
	b, err := getRow(ctx, tx, bookingID, true)
	if err != nil {
		return "", err
	}
	if b.Status == StatusConfirmed || b.Status == StatusActive || b.Status == StatusCompleted {
		return OutcomeConfirmed, nil // already applied (idempotent)
	}

	refund := func(why string) (PaymentOutcome, error) {
		if _, err := tx.Exec(ctx, `UPDATE bookings SET payment_status = 'paid', updated_at = now() WHERE id = $1`, b.ID); err != nil {
			return "", err
		}
		if err := createRefund(ctx, tx, b.ID, amount, why, nil); err != nil {
			return "", err
		}
		return OutcomeRefundRequired, notifications.Send(ctx, tx, notifications.Message{
			Type: notifications.TypeRefundUpdate, Title: "Payment received — refund requested",
			Body:       fmt.Sprintf("We received NPR %d for booking %s, but %s. A full refund has been requested.", amount, b.Code, why),
			EntityType: notifications.EntityBooking, EntityID: b.ID,
		}, b.CustomerID)
	}

	switch b.Status {
	case StatusAwaitingPayment, StatusExpired:
		if b.Status == StatusExpired {
			free, err := isFree(ctx, tx, b.VehicleID, b.PickupAt, b.ReturnAt)
			if err != nil {
				return "", err
			}
			if !free || !time.Now().Before(b.PickupAt) {
				return refund("the booking expired before payment completed")
			}
		}
	default:
		return refund("the booking is " + strings.ReplaceAll(b.Status, "_", " "))
	}

	// Savepoint so an exclusion-constraint conflict can fall back to a refund.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return "", err
	}
	_, err = sp.Exec(ctx, `UPDATE bookings SET status = 'confirmed', payment_status = 'paid', confirmed_at = now(),
		status_reason = NULL, updated_at = now() WHERE id = $1`, b.ID)
	if isOverlapViolation(err) {
		_ = sp.Rollback(ctx)
		return refund("the vehicle was booked by someone else after the payment deadline")
	}
	if err != nil {
		_ = sp.Rollback(ctx)
		return "", err
	}
	if err := sp.Commit(ctx); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE vehicles SET booking_count = booking_count + 1 WHERE id = $1`, b.VehicleID); err != nil {
		return "", err
	}
	if err := recordHistory(ctx, tx, b.ID, strPtr(b.Status), StatusConfirmed, strPtr("Payment verified"), nil, asSystem); err != nil {
		return "", err
	}
	if err := notifications.Send(ctx, tx, notifications.Message{
		Type: notifications.TypeBookingConfirmed, Title: "Booking confirmed",
		Body: fmt.Sprintf("Payment received. %s is booked for you from %s. Pickup: %s.",
			b.Vehicle.Name, fmtNepal(b.PickupAt), b.PickupLocation),
		EntityType: notifications.EntityBooking, EntityID: b.ID,
	}, b.CustomerID); err != nil {
		return "", err
	}
	return OutcomeConfirmed, notifications.Send(ctx, tx, notifications.Message{
		Type: notifications.TypeBookingConfirmed, Title: "Booking confirmed",
		Body:       fmt.Sprintf("%s paid for booking %s (%s, from %s).", b.Customer.FullName, b.Code, b.Vehicle.Name, fmtNepal(b.PickupAt)),
		EntityType: notifications.EntityBooking, EntityID: b.ID,
	}, b.ProviderID)
}

// createRefund opens a refund request on the booking's successful payment.
func createRefund(ctx context.Context, tx database.DBTX, bookingID string, amount int, reason string, requestedBy *string) error {
	var paymentID string
	var refundable int
	err := tx.QueryRow(ctx, `SELECT id, amount - refunded_amount FROM payments
		WHERE booking_id = $1 AND status IN ('successful', 'partially_refunded') LIMIT 1`, bookingID).Scan(&paymentID, &refundable)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // nothing was paid
	}
	if err != nil {
		return err
	}
	if amount > refundable {
		amount = refundable
	}
	if amount <= 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO refunds (payment_id, booking_id, requested_by, amount, reason)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`, paymentID, bookingID, requestedBy, amount, reason); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE bookings SET payment_status = 'refund_pending', updated_at = now() WHERE id = $1`, bookingID); err != nil {
		return err
	}
	return notifications.SendToAdmins(ctx, tx, notifications.Message{
		Type: notifications.TypeRefundUpdate, Title: "Refund request to review",
		Body: fmt.Sprintf("NPR %d — %s", amount, reason), EntityType: notifications.EntityBooking, EntityID: bookingID,
	})
}
