// Package payments integrates eSewa ePay v2 (PRD §13): payment initiation,
// server-side verification, callbacks, reconciliation, refunds and admin
// reporting. A payment is only ever marked successful after the gateway's own
// status API confirms it and the amount matches the booking total.
package payments

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/config"
	"nexaride-backend/internal/bookings"
	"nexaride-backend/internal/notifications"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/pagination"
)

const (
	StatusInitiated         = "initiated"
	StatusPending           = "pending"
	StatusSuccessful        = "successful"
	StatusFailed            = "failed"
	StatusCancelled         = "cancelled"
	StatusRefunded          = "refunded"
	StatusPartiallyRefunded = "partially_refunded"

	sessionTTL = 30 * time.Minute // how long a started payment may take
)

var (
	errNotFound = apperror.NotFound("Payment not found")
	errGateway  = apperror.New(502, "The payment provider could not be reached. Please try again in a moment.").WithCode("GATEWAY_UNAVAILABLE")
)

type Payment struct {
	ID                   string     `json:"id"`
	BookingID            string     `json:"booking_id"`
	BookingCode          string     `json:"booking_code"`
	Provider             string     `json:"provider"`
	Reference            string     `json:"reference"`
	Amount               int        `json:"amount"`
	Currency             string     `json:"currency"`
	Status               string     `json:"status"`
	GatewayTransactionID *string    `json:"gateway_transaction_id"`
	FailureReason        *string    `json:"failure_reason"`
	RefundedAmount       int        `json:"refunded_amount"`
	Checkout             *Checkout  `json:"checkout,omitempty"` // while the payment can still be completed
	VerifiedAt           *time.Time `json:"verified_at"`
	ExpiresAt            time.Time  `json:"expires_at"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`

	customerID   string
	gatewayToken *string
	paymentURL   *string
}

type InitiateRequest struct {
	BookingID string `json:"booking_id" binding:"required,uuid"`
	Provider  string `json:"provider" binding:"required,oneof=esewa"`
}

type VerifyRequest struct {
	PaymentID string `json:"payment_id" binding:"required,uuid"`
}

type Service struct {
	db       *pgxpool.Pool
	baseURL  string // public API origin for callbacks, e.g. https://api.nexaride.com
	gateways map[string]gateway
	esewa    *esewa
	now      func() time.Time
}

func NewService(db *pgxpool.Pool, cfg *config.Config) *Service {
	s := &Service{db: db, baseURL: cfg.AppBaseURL, gateways: map[string]gateway{}, now: time.Now}
	if cfg.EsewaEnabled() {
		s.esewa = &esewa{productCode: cfg.EsewaProductCode, secret: cfg.EsewaSecretKey, formURL: cfg.EsewaFormURL, statusURL: cfg.EsewaStatusURL}
		s.gateways["esewa"] = s.esewa
	}
	return s
}

// Providers lists the gateways that are configured.
func (s *Service) Providers() []string {
	out := []string{}
	for _, n := range []string{"esewa"} {
		if s.gateways[n] != nil {
			out = append(out, n)
		}
	}
	return out
}

const selectPayment = `
	SELECT p.id, p.booking_id, b.code, p.customer_id, p.provider, p.reference, p.amount, p.currency, p.status,
	       p.gateway_token, p.gateway_transaction_id, p.payment_url, p.failure_reason, p.refunded_amount,
	       p.verified_at, p.expires_at, p.created_at, p.updated_at
	FROM payments p JOIN bookings b ON b.id = p.booking_id`

func scanPayment(r pgx.Row) (*Payment, error) {
	var p Payment
	err := r.Scan(&p.ID, &p.BookingID, &p.BookingCode, &p.customerID, &p.Provider, &p.Reference, &p.Amount, &p.Currency, &p.Status,
		&p.gatewayToken, &p.GatewayTransactionID, &p.paymentURL, &p.FailureReason, &p.RefundedAmount,
		&p.VerifiedAt, &p.ExpiresAt, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	return &p, err
}

func getPayment(ctx context.Context, q database.DBTX, where string, arg any, lock bool) (*Payment, error) {
	sql := selectPayment + " WHERE " + where
	if lock {
		sql += " FOR UPDATE OF p"
	}
	return scanPayment(q.QueryRow(ctx, sql, arg))
}

func inFlight(status string) bool { return status == StatusInitiated || status == StatusPending }

// withCheckout adds the checkout instructions while the payment is still open.
func (s *Service) withCheckout(p *Payment) *Payment {
	if !inFlight(p.Status) || !s.now().Before(p.ExpiresAt) {
		return p
	}
	switch p.Provider {
	case "esewa":
		if s.esewa != nil {
			c, _, _ := s.esewa.initiate(context.Background(), s.esewaInput(p))
			c.PaymentURL = s.baseURL + "/api/v1/payments/checkout/" + p.Reference
			c.ExpiresAt = p.ExpiresAt
			p.Checkout = &c
		}
	}
	return p
}

func (s *Service) esewaInput(p *Payment) initiateInput {
	return initiateInput{
		Reference: p.Reference, Amount: p.Amount, BookingCode: p.BookingCode,
		ReturnURL:  s.baseURL + "/api/v1/payments/webhooks/esewa",
		FailureURL: s.baseURL + "/api/v1/payments/webhooks/esewa?result=failure&ref=" + p.Reference,
	}
}

func newReference() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "NRP-" + hex.EncodeToString(b) // letters, digits and hyphen only (eSewa rule)
}

func recordEvent(ctx context.Context, q database.DBTX, paymentID *string, source, eventType string, payload any) {
	if payload == nil {
		payload = map[string]any{}
	}
	if _, err := q.Exec(ctx, `INSERT INTO payment_events (payment_id, source, event_type, payload) VALUES ($1, $2, $3, $4)`,
		paymentID, source, eventType, payload); err != nil {
		slog.ErrorContext(ctx, "payment event not recorded", "error", err)
	}
}

// ---------------------------------------------------------------- initiate

// Initiate starts (or resumes) a payment for a booking awaiting payment (PRD §13.3 steps 3-4).
func (s *Service) Initiate(ctx context.Context, p *middleware.Principal, req InitiateRequest) (*Payment, error) {
	gw := s.gateways[req.Provider]
	if gw == nil {
		return nil, apperror.Validation(map[string][]string{"provider": {fmt.Sprintf("%s is not available. Available: %v", req.Provider, s.Providers())}})
	}
	var (
		pay      *Payment
		existing bool
	)
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		var (
			customerID, status, code string
			total                    int
			due                      *time.Time
		)
		err := tx.QueryRow(ctx, `SELECT customer_id, status, code, total_amount, payment_due_at
			FROM bookings WHERE id = $1 FOR UPDATE`, req.BookingID).
			Scan(&customerID, &status, &code, &total, &due)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && customerID != p.UserID) {
			return apperror.NotFound("Booking not found")
		}
		if err != nil {
			return err
		}
		if status != bookings.StatusAwaitingPayment {
			return apperror.Conflict("This booking is not awaiting payment (status: " + status + ")").WithCode("INVALID_BOOKING_STATUS")
		}
		if due == nil || !s.now().Before(*due) {
			return apperror.Conflict("The payment deadline for this booking has passed").WithCode("PAYMENT_DEADLINE_PASSED")
		}
		// Idempotency: resume an open payment with the same gateway instead of creating another.
		pay, err = getPayment(ctx, tx, `p.booking_id = $1 AND p.provider = '`+gw.name()+`' AND p.status IN ('initiated', 'pending')
			AND p.expires_at > now() ORDER BY p.created_at DESC LIMIT 1`, req.BookingID, false)
		if err == nil {
			existing = true
			return nil
		}
		if !errors.Is(err, errNotFound) {
			return err
		}
		var id string
		if err := tx.QueryRow(ctx, `INSERT INTO payments (booking_id, customer_id, provider, reference, amount, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
			req.BookingID, p.UserID, gw.name(), newReference(), total, s.now().Add(sessionTTL)).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE bookings SET payment_status = 'pending', updated_at = now() WHERE id = $1`, req.BookingID); err != nil {
			return err
		}
		pay, err = getPayment(ctx, tx, "p.id = $1", id, false)
		return err
	})
	if err != nil {
		return nil, err
	}
	if existing {
		return s.withCheckout(pay), nil
	}

	// Call the gateway outside the transaction (network I/O).
	in := s.esewaInput(pay)
	checkout, token, gerr := gw.initiate(ctx, in)
	if gerr != nil {
		msg := "Could not start payment: " + gerr.Error()
		_, _ = s.db.Exec(ctx, `UPDATE payments SET status = 'failed', failure_reason = $2, updated_at = now() WHERE id = $1`, pay.ID, msg)
		_, _ = s.db.Exec(ctx, `UPDATE bookings SET payment_status = 'unpaid' WHERE id = $1 AND payment_status = 'pending'
			AND NOT EXISTS (SELECT 1 FROM payments WHERE booking_id = $1 AND status IN ('initiated', 'pending'))`, pay.BookingID)
		recordEvent(ctx, s.db, &pay.ID, "initiate", "initiate_failed", map[string]string{"error": gerr.Error()})
		slog.ErrorContext(ctx, "payment initiate failed", "provider", gw.name(), "error", gerr)
		return nil, errGateway
	}
	var url *string
	if checkout.PaymentURL != "" {
		url = &checkout.PaymentURL
	}
	if _, err := s.db.Exec(ctx, `UPDATE payments SET gateway_token = $2, payment_url = $3, updated_at = now() WHERE id = $1`,
		pay.ID, nullIfEmpty(token), url); err != nil {
		return nil, err
	}
	recordEvent(ctx, s.db, &pay.ID, "initiate", "initiated", map[string]any{"provider": gw.name(), "amount": pay.Amount, "token": token})
	pay.gatewayToken, pay.paymentURL = nullIfEmpty(token), url
	return s.withCheckout(pay), nil
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ---------------------------------------------------------------- verification

// Verify asks the gateway for the payment's status (PRD §13.3 step 6-8).
func (s *Service) Verify(ctx context.Context, p *middleware.Principal, req VerifyRequest) (*Payment, error) {
	pay, err := s.Get(ctx, p, req.PaymentID)
	if err != nil {
		return nil, err
	}
	return s.reconcile(ctx, pay.ID, "verify", false)
}

// reconcile looks the payment up at the gateway and applies the answer.
// abort = the customer came back from the gateway without paying.
func (s *Service) reconcile(ctx context.Context, paymentID, source string, abort bool) (*Payment, error) {
	pay, err := getPayment(ctx, s.db, "p.id = $1", paymentID, false)
	if err != nil {
		return nil, err
	}
	if !inFlight(pay.Status) {
		return s.withCheckout(pay), nil // already final: idempotent
	}
	gw := s.gateways[pay.Provider]
	if gw == nil {
		return nil, apperror.Conflict(pay.Provider + " is not configured on this server")
	}
	token := ""
	if pay.gatewayToken != nil {
		token = *pay.gatewayToken
	}
	l, err := gw.lookup(ctx, pay.Reference, token, pay.Amount)
	if err != nil {
		recordEvent(ctx, s.db, &pay.ID, source, "lookup_error", map[string]string{"error": err.Error()})
		slog.WarnContext(ctx, "payment lookup failed", "payment", pay.ID, "error", err)
		return nil, errGateway
	}
	if err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error { return s.apply(ctx, tx, pay.ID, l, source, abort) }); err != nil {
		return nil, err
	}
	pay, err = getPayment(ctx, s.db, "p.id = $1", paymentID, false)
	if err != nil {
		return nil, err
	}
	return s.withCheckout(pay), nil
}

func (s *Service) apply(ctx context.Context, tx pgx.Tx, paymentID string, l *Lookup, source string, abort bool) error {
	pay, err := getPayment(ctx, tx, "p.id = $1", paymentID, true)
	if err != nil {
		return err
	}
	recordEvent(ctx, tx, &pay.ID, source, "lookup:"+l.State, l.Raw)
	if !inFlight(pay.Status) {
		return nil // a concurrent callback already finished it
	}

	switch l.State {
	case gwCompleted:
		if l.Amount != pay.Amount {
			reason := fmt.Sprintf("Amount mismatch: gateway reports NPR %d, expected NPR %d", l.Amount, pay.Amount)
			if err := s.fail(ctx, tx, pay, StatusFailed, reason); err != nil {
				return err
			}
			return notifications.SendToAdmins(ctx, tx, notifications.Message{
				Type: notifications.TypePaymentFailed, Title: "Payment amount mismatch",
				Body:       fmt.Sprintf("%s payment %s for booking %s: %s.", pay.Provider, pay.Reference, pay.BookingCode, reason),
				EntityType: notifications.EntityPayment, EntityID: pay.ID,
			})
		}
		return s.succeed(ctx, tx, pay, l)
	case gwPending:
		_, err := tx.Exec(ctx, `UPDATE payments SET status = 'pending', updated_at = now() WHERE id = $1`, pay.ID)
		return err
	case gwNotFound:
		if abort || !s.now().Before(pay.ExpiresAt) {
			return s.fail(ctx, tx, pay, StatusCancelled, "Payment was not completed")
		}
		_, err := tx.Exec(ctx, `UPDATE payments SET updated_at = now() WHERE id = $1`, pay.ID)
		return err
	case gwCancelled:
		return s.fail(ctx, tx, pay, StatusCancelled, "Payment was cancelled")
	case gwExpired:
		return s.fail(ctx, tx, pay, StatusCancelled, "Payment session expired")
	default: // failed / refunded before we ever saw it complete
		return s.fail(ctx, tx, pay, StatusFailed, "Gateway reported status "+l.State)
	}
}

func (s *Service) succeed(ctx context.Context, tx pgx.Tx, pay *Payment, l *Lookup) error {
	sp, err := tx.Begin(ctx) // savepoint: the one-success-per-booking index may reject a double payment
	if err != nil {
		return err
	}
	_, err = sp.Exec(ctx, `UPDATE payments SET status = 'successful', gateway_transaction_id = $2, verified_at = now(),
		failure_reason = NULL, updated_at = now() WHERE id = $1`, pay.ID, nullIfEmpty(l.TransactionID))
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		_ = sp.Rollback(ctx)
		reason := "Duplicate payment: this booking was already paid. Refund this transaction from the " + pay.Provider + " merchant portal."
		if _, err := tx.Exec(ctx, `UPDATE payments SET status = 'failed', failure_reason = $2, gateway_transaction_id = $3, updated_at = now()
			WHERE id = $1`, pay.ID, reason, nullIfEmpty(l.TransactionID)); err != nil {
			return err
		}
		return notifications.SendToAdmins(ctx, tx, notifications.Message{
			Type: notifications.TypePaymentFailed, Title: "Duplicate payment received",
			Body:       fmt.Sprintf("Booking %s was paid twice (%s %s). Refund the duplicate manually.", pay.BookingCode, pay.Provider, l.TransactionID),
			EntityType: notifications.EntityPayment, EntityID: pay.ID,
		})
	}
	if err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	if err := sp.Commit(ctx); err != nil {
		return err
	}
	outcome, err := bookings.ConfirmPayment(ctx, tx, pay.BookingID, pay.Amount)
	if err != nil {
		return err
	}
	if outcome != bookings.OutcomeConfirmed {
		return nil // customer already told about the automatic refund
	}
	return notifications.Send(ctx, tx, notifications.Message{
		Type: notifications.TypePaymentSuccessful, Title: "Payment successful",
		Body:       fmt.Sprintf("NPR %d paid with %s for booking %s.", pay.Amount, gatewayLabel(pay.Provider), pay.BookingCode),
		EntityType: notifications.EntityPayment, EntityID: pay.ID,
	}, pay.customerID)
}

func (s *Service) fail(ctx context.Context, tx pgx.Tx, pay *Payment, status, reason string) error {
	if _, err := tx.Exec(ctx, `UPDATE payments SET status = $2, failure_reason = $3, updated_at = now() WHERE id = $1`,
		pay.ID, status, reason); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE bookings SET payment_status = 'unpaid', updated_at = now()
		WHERE id = $1 AND payment_status = 'pending'
		  AND NOT EXISTS (SELECT 1 FROM payments WHERE booking_id = $1 AND status IN ('initiated', 'pending'))`, pay.BookingID); err != nil {
		return err
	}
	return notifications.Send(ctx, tx, notifications.Message{
		Type: notifications.TypePaymentFailed, Title: "Payment not completed",
		Body:       fmt.Sprintf("Your %s payment for booking %s was not completed (%s). You can try again before the payment deadline.", gatewayLabel(pay.Provider), pay.BookingCode, reason),
		EntityType: notifications.EntityBooking, EntityID: pay.BookingID,
	}, pay.customerID)
}

func gatewayLabel(p string) string {
	if p == "esewa" {
		return "eSewa"
	}
	return p
}

// ReconcilePending re-checks open payments with the gateway (PRD §26 payment
// reconciliation; covers lost callbacks and closed apps).
func (s *Service) ReconcilePending(ctx context.Context) error {
	rows, err := s.db.Query(ctx, `SELECT id FROM payments
		WHERE status IN ('initiated', 'pending') AND created_at < now() - interval '1 minute'
		  AND updated_at < now() - interval '1 minute'
		ORDER BY updated_at LIMIT 50`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := s.reconcile(ctx, id, "reconcile", false); err != nil && !errors.Is(err, errGateway) {
			slog.Error("payment reconcile failed", "payment", id, "error", err)
		}
	}
	return nil
}

// ---------------------------------------------------------------- reads

func (s *Service) Get(ctx context.Context, p *middleware.Principal, id string) (*Payment, error) {
	pay, err := getPayment(ctx, s.db, "p.id = $1", id, false)
	if err != nil {
		return nil, err
	}
	if pay.customerID != p.UserID && p.Role != middleware.RoleAdmin {
		return nil, errNotFound
	}
	return s.withCheckout(pay), nil
}

type HistoryQuery struct {
	Status string `form:"status" json:"status" binding:"omitempty,oneof=initiated pending successful failed cancelled refunded partially_refunded"`
	pagination.Params
}

// History lists the caller's payments (PRD §21.8 GET /payments/history).
func (s *Service) History(ctx context.Context, p *middleware.Principal, q HistoryQuery) (pagination.Page[Payment], error) {
	q.Normalize()
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM payments p WHERE p.customer_id = $1 AND ($2 = '' OR p.status = $2)`,
		p.UserID, q.Status).Scan(&total); err != nil {
		return pagination.Page[Payment]{}, err
	}
	rows, err := s.db.Query(ctx, selectPayment+` WHERE p.customer_id = $1 AND ($2 = '' OR p.status = $2)
		ORDER BY p.created_at DESC LIMIT $3 OFFSET $4`, p.UserID, q.Status, q.Limit(), q.Offset())
	if err != nil {
		return pagination.Page[Payment]{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Payment, error) {
		pay, err := scanPayment(r)
		if err != nil {
			return Payment{}, err
		}
		return *pay, nil
	})
	return pagination.NewPage(items, q.Params, total), err
}
