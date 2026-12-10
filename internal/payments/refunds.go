package payments

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexaride-backend/internal/availability"
	"nexaride-backend/internal/notifications"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/pagination"
)

// Refunds are admin-reviewed (PRD §13.6, §32). eSewa refunds are
// issued from their merchant portals, so the flow is:
//   requested ──approve──▶ approved ──complete (with the portal's reference)──▶ completed
//        └──────reject──────┴──▶ rejected

type Refund struct {
	ID               string     `json:"id"`
	PaymentID        string     `json:"payment_id"`
	BookingID        string     `json:"booking_id"`
	BookingCode      string     `json:"booking_code"`
	PaymentProvider  string     `json:"payment_provider"`
	PaymentReference string     `json:"payment_reference"`
	GatewayTxnID     *string    `json:"gateway_transaction_id"`
	CustomerID       string     `json:"customer_id"`
	CustomerName     string     `json:"customer_name"`
	Amount           int        `json:"amount"`
	Reason           string     `json:"reason"`
	Status           string     `json:"status"`
	AdminNote        *string    `json:"admin_note"`
	GatewayReference *string    `json:"gateway_reference"`
	RequestedBy      *string    `json:"requested_by"`
	ReviewedBy       *string    `json:"reviewed_by"`
	ReviewedAt       *time.Time `json:"reviewed_at"`
	CompletedAt      *time.Time `json:"completed_at"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

type RefundRequest struct {
	Reason string `json:"reason" binding:"required,min=10,max=1000"`
	Amount *int   `json:"amount" binding:"omitempty,min=1"` // default: everything still refundable
}

type RefundDecision struct {
	Note             *string `json:"note" binding:"omitempty,max=1000"`
	GatewayReference *string `json:"gateway_reference" binding:"omitempty,max=100"` // required to complete
}

const selectRefund = `
	SELECT r.id, r.payment_id, r.booking_id, b.code, p.provider, p.reference, p.gateway_transaction_id,
	       b.customer_id, u.full_name, r.amount, r.reason, r.status, r.admin_note, r.gateway_reference,
	       r.requested_by::text, r.reviewed_by::text, r.reviewed_at, r.completed_at, r.created_at, r.updated_at
	FROM refunds r
	JOIN payments p ON p.id = r.payment_id
	JOIN bookings b ON b.id = r.booking_id
	JOIN users u ON u.id = b.customer_id`

var errRefundNotFound = apperror.NotFound("Refund not found")

func scanRefund(r pgx.Row) (*Refund, error) {
	var x Refund
	err := r.Scan(&x.ID, &x.PaymentID, &x.BookingID, &x.BookingCode, &x.PaymentProvider, &x.PaymentReference, &x.GatewayTxnID,
		&x.CustomerID, &x.CustomerName, &x.Amount, &x.Reason, &x.Status, &x.AdminNote, &x.GatewayReference,
		&x.RequestedBy, &x.ReviewedBy, &x.ReviewedAt, &x.CompletedAt, &x.CreatedAt, &x.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errRefundNotFound
	}
	return &x, err
}

// RequestRefund lets a customer ask for a refund on a paid booking, e.g. after
// a problem during the rental (PRD §21.8 refund-request). Cancelling a
// confirmed booking creates its refund request automatically instead.
func (s *Service) RequestRefund(ctx context.Context, p *middleware.Principal, paymentID string, req RefundRequest) (*Refund, error) {
	var refundID string
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		pay, err := getPayment(ctx, tx, "p.id = $1", paymentID, true)
		if err != nil {
			return err
		}
		if pay.customerID != p.UserID {
			return errNotFound
		}
		if pay.Status != StatusSuccessful && pay.Status != StatusPartiallyRefunded {
			return apperror.Conflict("Only successful payments can be refunded (status: " + pay.Status + ")")
		}
		var bookingStatus string
		if err := tx.QueryRow(ctx, `SELECT status FROM bookings WHERE id = $1`, pay.BookingID).Scan(&bookingStatus); err != nil {
			return err
		}
		if bookingStatus == "confirmed" {
			return apperror.Conflict("To get money back for an upcoming booking, cancel the booking; a refund request is created automatically")
		}
		refundable := pay.Amount - pay.RefundedAmount
		amount := refundable
		if req.Amount != nil {
			amount = *req.Amount
		}
		if amount > refundable {
			return apperror.Validation(map[string][]string{"amount": {fmt.Sprintf("At most NPR %d can be refunded", refundable)}})
		}
		err = tx.QueryRow(ctx, `INSERT INTO refunds (payment_id, booking_id, requested_by, amount, reason)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING RETURNING id`,
			pay.ID, pay.BookingID, p.UserID, amount, strings.TrimSpace(req.Reason)).Scan(&refundID)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperror.Conflict("A refund request for this payment is already open")
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE bookings SET payment_status = 'refund_pending', updated_at = now() WHERE id = $1`, pay.BookingID); err != nil {
			return err
		}
		return notifications.SendToAdmins(ctx, tx, notifications.Message{
			Type: notifications.TypeRefundUpdate, Title: "Refund request to review",
			Body:       fmt.Sprintf("NPR %d for booking %s — %s", amount, pay.BookingCode, strings.TrimSpace(req.Reason)),
			EntityType: notifications.EntityRefund, EntityID: refundID,
		})
	})
	if err != nil {
		return nil, err
	}
	return scanRefund(s.db.QueryRow(ctx, selectRefund+` WHERE r.id = $1`, refundID))
}

// ---------------------------------------------------------------- admin refunds

type RefundListQuery struct {
	Status string `form:"status" json:"status" binding:"omitempty,oneof=requested approved rejected completed"`
	pagination.Params
}

func (s *Service) ListRefunds(ctx context.Context, q RefundListQuery) (pagination.Page[Refund], error) {
	q.Normalize()
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM refunds r WHERE ($1 = '' OR r.status = $1)`, q.Status).Scan(&total); err != nil {
		return pagination.Page[Refund]{}, err
	}
	rows, err := s.db.Query(ctx, selectRefund+` WHERE ($1 = '' OR r.status = $1) ORDER BY r.created_at DESC LIMIT $2 OFFSET $3`,
		q.Status, q.Limit(), q.Offset())
	if err != nil {
		return pagination.Page[Refund]{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Refund, error) {
		x, err := scanRefund(r)
		if err != nil {
			return Refund{}, err
		}
		return *x, nil
	})
	return pagination.NewPage(items, q.Params, total), err
}

func (s *Service) GetRefund(ctx context.Context, id string) (*Refund, error) {
	return scanRefund(s.db.QueryRow(ctx, selectRefund+` WHERE r.id = $1`, id))
}

// DecideRefund moves a refund to approved, rejected or completed.
func (s *Service) DecideRefund(ctx context.Context, admin *middleware.Principal, id, to string, req RefundDecision) (*Refund, error) {
	from := map[string][]string{
		"approved":  {"requested"},
		"rejected":  {"requested", "approved"},
		"completed": {"requested", "approved"},
	}[to]
	note := trimPtr(req.Note)
	gwRef := trimPtr(req.GatewayReference)
	if to == "rejected" && note == nil {
		return nil, apperror.Validation(map[string][]string{"note": {"Tell the customer why the refund was rejected"}})
	}
	if to == "completed" && gwRef == nil {
		return nil, apperror.Validation(map[string][]string{"gateway_reference": {"Enter the refund reference from the eSewa merchant portal"}})
	}
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		r, err := scanRefund(tx.QueryRow(ctx, selectRefund+` WHERE r.id = $1 FOR UPDATE OF r`, id))
		if err != nil {
			return err
		}
		ok := false
		for _, f := range from {
			ok = ok || r.Status == f
		}
		if !ok {
			return apperror.Conflict(fmt.Sprintf("Cannot change a %s refund to %s", r.Status, to))
		}
		if _, err := tx.Exec(ctx, `UPDATE refunds SET status = $2, admin_note = COALESCE($3, admin_note),
			gateway_reference = COALESCE($4, gateway_reference), reviewed_by = $5, reviewed_at = now(),
			completed_at = CASE WHEN $2 = 'completed' THEN now() ELSE completed_at END, updated_at = now() WHERE id = $1`,
			id, to, note, gwRef, admin.UserID); err != nil {
			return err
		}
		var title, body string
		switch to {
		case "approved":
			title, body = "Refund approved", fmt.Sprintf("Your refund of NPR %d for booking %s was approved and is being processed.", r.Amount, r.BookingCode)
		case "rejected":
			title, body = "Refund request declined", fmt.Sprintf("Your refund request for booking %s was declined: %s", r.BookingCode, *note)
			if _, err := tx.Exec(ctx, `UPDATE bookings SET payment_status = CASE
					WHEN (SELECT refunded_amount FROM payments WHERE id = $2) > 0 THEN 'partially_refunded' ELSE 'paid' END,
				updated_at = now() WHERE id = $1 AND payment_status = 'refund_pending'`, r.BookingID, r.PaymentID); err != nil {
				return err
			}
		case "completed":
			title, body = "Refund completed", fmt.Sprintf("NPR %d has been refunded to your %s account for booking %s.", r.Amount, gatewayLabel(r.PaymentProvider), r.BookingCode)
			var newStatus string
			if err := tx.QueryRow(ctx, `UPDATE payments SET refunded_amount = refunded_amount + $2,
				status = CASE WHEN refunded_amount + $2 >= amount THEN 'refunded' ELSE 'partially_refunded' END, updated_at = now()
				WHERE id = $1 RETURNING status`, r.PaymentID, r.Amount).Scan(&newStatus); err != nil {
				return err
			}
			bookingStatus := "partially_refunded"
			if newStatus == StatusRefunded {
				bookingStatus = "refunded"
			}
			if _, err := tx.Exec(ctx, `UPDATE bookings SET payment_status = $2, updated_at = now() WHERE id = $1`, r.BookingID, bookingStatus); err != nil {
				return err
			}
			recordEvent(ctx, tx, &r.PaymentID, "admin", "refund_completed", map[string]any{"refund_id": id, "amount": r.Amount, "gateway_reference": *gwRef})
		}
		return notifications.Send(ctx, tx, notifications.Message{
			Type: notifications.TypeRefundUpdate, Title: title, Body: body,
			EntityType: notifications.EntityRefund, EntityID: id,
		}, r.CustomerID)
	})
	if err != nil {
		return nil, err
	}
	return s.GetRefund(ctx, id)
}

func trimPtr(s *string) *string {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil
	}
	v := strings.TrimSpace(*s)
	return &v
}

// ---------------------------------------------------------------- admin payments

type AdminPaymentQuery struct {
	Status   string `form:"status" json:"status" binding:"omitempty,oneof=initiated pending successful failed cancelled refunded partially_refunded"`
	Provider string `form:"provider" json:"provider" binding:"omitempty,oneof=esewa"`
	Q        string `form:"q" json:"q" binding:"omitempty,max=100"` // payment reference, gateway transaction ID or booking code
	From     string `form:"from" json:"from"`                       // YYYY-MM-DD
	To       string `form:"to" json:"to"`                           // YYYY-MM-DD inclusive
	pagination.Params
}

type AdminPayment struct {
	Payment
	CustomerID   string `json:"customer_id"`
	CustomerName string `json:"customer_name"`
}

type PaymentEvent struct {
	Source    string         `json:"source"`
	EventType string         `json:"event_type"`
	Payload   map[string]any `json:"payload"`
	CreatedAt time.Time      `json:"created_at"`
}

type AdminPaymentDetail struct {
	AdminPayment
	Events  []PaymentEvent `json:"events"`
	Refunds []Refund       `json:"refunds"`
}

func (q AdminPaymentQuery) where() (string, []any, error) {
	conds := []string{"($1 = '' OR p.status = $1)", "($2 = '' OR p.provider = $2)"}
	args := []any{q.Status, q.Provider}
	if t := strings.TrimSpace(q.Q); t != "" {
		args = append(args, t)
		n := "$" + strconv.Itoa(len(args))
		conds = append(conds, "(p.reference = "+n+" OR p.gateway_transaction_id = "+n+" OR b.code = upper("+n+"))")
	}
	fields := map[string][]string{}
	if q.From != "" {
		d, err := availability.ParseDate(q.From)
		if err != nil {
			fields["from"] = []string{"Must be a date in YYYY-MM-DD format"}
		}
		args = append(args, d)
		conds = append(conds, "p.created_at >= $"+strconv.Itoa(len(args)))
	}
	if q.To != "" {
		d, err := availability.ParseDate(q.To)
		if err != nil {
			fields["to"] = []string{"Must be a date in YYYY-MM-DD format"}
		}
		args = append(args, d.AddDate(0, 0, 1))
		conds = append(conds, "p.created_at < $"+strconv.Itoa(len(args)))
	}
	if len(fields) > 0 {
		return "", nil, apperror.Validation(fields)
	}
	return " WHERE " + strings.Join(conds, " AND "), args, nil
}

const selectAdminPayment = `
	SELECT p.id, p.booking_id, b.code, p.customer_id, p.provider, p.reference, p.amount, p.currency, p.status,
	       p.gateway_token, p.gateway_transaction_id, p.payment_url, p.failure_reason, p.refunded_amount,
	       p.verified_at, p.expires_at, p.created_at, p.updated_at, u.full_name
	FROM payments p JOIN bookings b ON b.id = p.booking_id JOIN users u ON u.id = p.customer_id`

func scanAdminPayment(r pgx.Row) (AdminPayment, error) {
	var a AdminPayment
	p := &a.Payment
	err := r.Scan(&p.ID, &p.BookingID, &p.BookingCode, &p.customerID, &p.Provider, &p.Reference, &p.Amount, &p.Currency, &p.Status,
		&p.gatewayToken, &p.GatewayTransactionID, &p.paymentURL, &p.FailureReason, &p.RefundedAmount,
		&p.VerifiedAt, &p.ExpiresAt, &p.CreatedAt, &p.UpdatedAt, &a.CustomerName)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, errNotFound
	}
	a.CustomerID = p.customerID
	return a, err
}

func (s *Service) AdminList(ctx context.Context, q AdminPaymentQuery) (pagination.Page[AdminPayment], error) {
	q.Normalize()
	where, args, err := q.where()
	if err != nil {
		return pagination.Page[AdminPayment]{}, err
	}
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM payments p JOIN bookings b ON b.id = p.booking_id`+where, args...).Scan(&total); err != nil {
		return pagination.Page[AdminPayment]{}, err
	}
	n := len(args)
	rows, err := s.db.Query(ctx, selectAdminPayment+where+` ORDER BY p.created_at DESC LIMIT $`+strconv.Itoa(n+1)+` OFFSET $`+strconv.Itoa(n+2),
		append(args, q.Limit(), q.Offset())...)
	if err != nil {
		return pagination.Page[AdminPayment]{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (AdminPayment, error) { return scanAdminPayment(r) })
	return pagination.NewPage(items, q.Params, total), err
}

func (s *Service) AdminGet(ctx context.Context, id string) (*AdminPaymentDetail, error) {
	a, err := scanAdminPayment(s.db.QueryRow(ctx, selectAdminPayment+` WHERE p.id = $1`, id))
	if err != nil {
		return nil, err
	}
	out := &AdminPaymentDetail{AdminPayment: a}
	rows, err := s.db.Query(ctx, `SELECT source, event_type, payload, created_at FROM payment_events WHERE payment_id = $1 ORDER BY created_at, id`, id)
	if err != nil {
		return nil, err
	}
	if out.Events, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (PaymentEvent, error) {
		var e PaymentEvent
		return e, r.Scan(&e.Source, &e.EventType, &e.Payload, &e.CreatedAt)
	}); err != nil {
		return nil, err
	}
	rows, err = s.db.Query(ctx, selectRefund+` WHERE r.payment_id = $1 ORDER BY r.created_at`, id)
	if err != nil {
		return nil, err
	}
	out.Refunds, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Refund, error) {
		x, err := scanRefund(r)
		if err != nil {
			return Refund{}, err
		}
		return *x, nil
	})
	if out.Events == nil {
		out.Events = []PaymentEvent{}
	}
	if out.Refunds == nil {
		out.Refunds = []Refund{}
	}
	return out, err
}

// ExportCSV writes matching payments as CSV (PRD §19.5 "export financial reports").
func (s *Service) ExportCSV(ctx context.Context, q AdminPaymentQuery, w io.Writer) error {
	where, args, err := q.where()
	if err != nil {
		return err
	}
	rows, err := s.db.Query(ctx, selectAdminPayment+where+` ORDER BY p.created_at LIMIT 100000`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"created_at_nepal", "payment_id", "reference", "provider", "gateway_transaction_id", "booking_code",
		"customer", "amount_npr", "refunded_npr", "net_npr", "status", "verified_at_nepal", "failure_reason"})
	for rows.Next() {
		a, err := scanAdminPayment(rows)
		if err != nil {
			return err
		}
		p := a.Payment
		verified, txn, failure := "", "", ""
		if p.VerifiedAt != nil {
			verified = p.VerifiedAt.In(availability.Nepal).Format("2006-01-02 15:04:05")
		}
		if p.GatewayTransactionID != nil {
			txn = *p.GatewayTransactionID
		}
		if p.FailureReason != nil {
			failure = *p.FailureReason
		}
		net := 0
		if p.Status == StatusSuccessful || p.Status == StatusRefunded || p.Status == StatusPartiallyRefunded {
			net = p.Amount - p.RefundedAmount
		}
		if err := cw.Write([]string{p.CreatedAt.In(availability.Nepal).Format("2006-01-02 15:04:05"), p.ID, p.Reference, p.Provider, txn,
			p.BookingCode, a.CustomerName, strconv.Itoa(p.Amount), strconv.Itoa(p.RefundedAmount), strconv.Itoa(net),
			p.Status, verified, failure}); err != nil {
			return err
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return err
	}
	return rows.Err()
}
