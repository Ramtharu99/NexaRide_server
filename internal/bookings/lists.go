package bookings

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexaride-backend/internal/availability"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/pagination"
)

type ListQuery struct {
	Status string `form:"status" json:"status" binding:"omitempty,oneof=pending accepted rejected awaiting_payment confirmed active completed cancelled expired"`
	// upcoming = not finished yet; past = finished (completed, cancelled, rejected, expired)
	Scope     string `form:"scope" json:"scope" binding:"omitempty,oneof=upcoming past"`
	VehicleID string `form:"vehicle_id" json:"vehicle_id" binding:"omitempty,uuid"`
	pagination.Params
}

type AdminListQuery struct {
	ListQuery
	Q          string `form:"q" json:"q" binding:"omitempty,max=100"` // booking code, customer name or email
	ProviderID string `form:"provider_id" json:"provider_id" binding:"omitempty,uuid"`
	CustomerID string `form:"customer_id" json:"customer_id" binding:"omitempty,uuid"`
	From       string `form:"from" json:"from"` // created on/after (YYYY-MM-DD)
	To         string `form:"to" json:"to"`     // created on/before (YYYY-MM-DD, inclusive)
}

type listFilter struct {
	where []string
	args  []any
}

func (f *listFilter) arg(v any) string {
	f.args = append(f.args, v)
	return "$" + strconv.Itoa(len(f.args))
}

func (f *listFilter) add(q ListQuery) {
	if q.Status != "" {
		f.where = append(f.where, "b.status = "+f.arg(q.Status))
	}
	switch q.Scope {
	case "upcoming":
		f.where = append(f.where, "b.status IN ('pending', 'accepted', 'awaiting_payment', 'confirmed', 'active')")
	case "past":
		f.where = append(f.where, "b.status IN ('completed', 'cancelled', 'rejected', 'expired')")
	}
	if q.VehicleID != "" {
		f.where = append(f.where, "b.vehicle_id = "+f.arg(q.VehicleID))
	}
}

func (s *Service) list(ctx context.Context, f *listFilter, p pagination.Params, rel string) (pagination.Page[Booking], error) {
	p.Normalize()
	where := ""
	if len(f.where) > 0 {
		where = " WHERE " + strings.Join(f.where, " AND ")
	}
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM bookings b JOIN users cu ON cu.id = b.customer_id`+where, f.args...).Scan(&total); err != nil {
		return pagination.Page[Booking]{}, err
	}
	args := append(f.args, p.Limit(), p.Offset())
	rows, err := s.db.Query(ctx, selectBooking+where+` ORDER BY b.created_at DESC, b.id
		LIMIT $`+strconv.Itoa(len(args)-1)+` OFFSET $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return pagination.Page[Booking]{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Booking, error) {
		b, err := scanRow(r)
		if err != nil {
			return Booking{}, err
		}
		return *s.view(b, rel), nil
	})
	return pagination.NewPage(items, p, total), err
}

// ListMine lists the caller's bookings as a customer (PRD §21.7 GET /bookings).
func (s *Service) ListMine(ctx context.Context, p *middleware.Principal, q ListQuery) (pagination.Page[Booking], error) {
	f := &listFilter{}
	f.where = append(f.where, "b.customer_id = "+f.arg(p.UserID))
	f.add(q)
	return s.list(ctx, f, q.Params, asCustomer)
}

// ListProvider lists bookings of the caller's vehicles (GET /providers/me/bookings).
func (s *Service) ListProvider(ctx context.Context, p *middleware.Principal, q ListQuery) (pagination.Page[Booking], error) {
	f := &listFilter{}
	f.where = append(f.where, "b.provider_id = "+f.arg(p.UserID))
	f.add(q)
	return s.list(ctx, f, q.Params, asProvider)
}

// AdminList searches all bookings (PRD §19.4).
func (s *Service) AdminList(ctx context.Context, q AdminListQuery) (pagination.Page[Booking], error) {
	f := &listFilter{}
	f.add(q.ListQuery)
	if term := strings.TrimSpace(q.Q); term != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(term) + "%"
		a := f.arg(like)
		f.where = append(f.where, "(b.code ILIKE "+a+" OR cu.full_name ILIKE "+a+" OR cu.email ILIKE "+a+")")
	}
	if q.ProviderID != "" {
		f.where = append(f.where, "b.provider_id = "+f.arg(q.ProviderID))
	}
	if q.CustomerID != "" {
		f.where = append(f.where, "b.customer_id = "+f.arg(q.CustomerID))
	}
	fields := map[string][]string{}
	if q.From != "" {
		if d, err := availability.ParseDate(q.From); err != nil {
			fields["from"] = []string{"Must be a date in YYYY-MM-DD format"}
		} else {
			f.where = append(f.where, "b.created_at >= "+f.arg(d))
		}
	}
	if q.To != "" {
		if d, err := availability.ParseDate(q.To); err != nil {
			fields["to"] = []string{"Must be a date in YYYY-MM-DD format"}
		} else {
			f.where = append(f.where, "b.created_at < "+f.arg(d.AddDate(0, 0, 1)))
		}
	}
	if len(fields) > 0 {
		return pagination.Page[Booking]{}, apperror.Validation(fields)
	}
	return s.list(ctx, f, q.Params, asAdmin)
}

// ---------------------------------------------------------------- admin detail

type PaymentSummary struct {
	ID                   string     `json:"id"`
	Provider             string     `json:"provider"`
	Reference            string     `json:"reference"`
	Amount               int        `json:"amount"`
	RefundedAmount       int        `json:"refunded_amount"`
	Status               string     `json:"status"`
	GatewayTransactionID *string    `json:"gateway_transaction_id"`
	FailureReason        *string    `json:"failure_reason"`
	VerifiedAt           *time.Time `json:"verified_at"`
	CreatedAt            time.Time  `json:"created_at"`
}

type RefundSummary struct {
	ID               string     `json:"id"`
	PaymentID        string     `json:"payment_id"`
	Amount           int        `json:"amount"`
	Reason           string     `json:"reason"`
	Status           string     `json:"status"`
	AdminNote        *string    `json:"admin_note"`
	GatewayReference *string    `json:"gateway_reference"`
	ReviewedAt       *time.Time `json:"reviewed_at"`
	CompletedAt      *time.Time `json:"completed_at"`
	CreatedAt        time.Time  `json:"created_at"`
}

type AdminBooking struct {
	*Booking
	CancelledBy *string          `json:"cancelled_by"`
	Quote       map[string]any   `json:"quote_snapshot"`
	Payments    []PaymentSummary `json:"payments"`
	Refunds     []RefundSummary  `json:"refunds"`
}

// AdminGet returns everything needed to investigate a dispute (PRD §19.4).
func (s *Service) AdminGet(ctx context.Context, p *middleware.Principal, id string) (*AdminBooking, error) {
	b, err := getRow(ctx, s.db, id, false)
	if err != nil {
		return nil, err
	}
	out := &AdminBooking{Booking: s.view(b, asAdmin)}
	if out.History, err = listHistory(ctx, s.db, id); err != nil {
		return nil, err
	}
	var vehicle, policy map[string]any
	var lineItems []any
	err = s.db.QueryRow(ctx, `SELECT b.cancelled_by::text, q.vehicle_snapshot, q.line_items, q.pricing_policy
		FROM bookings b LEFT JOIN booking_quotes q ON q.booking_id = b.id WHERE b.id = $1`, id).
		Scan(&out.CancelledBy, &vehicle, &lineItems, &policy)
	if err != nil {
		return nil, err
	}
	out.Quote = map[string]any{"vehicle": vehicle, "line_items": lineItems, "pricing_policy": policy}

	rows, err := s.db.Query(ctx, `SELECT id, provider, reference, amount, refunded_amount, status, gateway_transaction_id,
		failure_reason, verified_at, created_at FROM payments WHERE booking_id = $1 ORDER BY created_at`, id)
	if err != nil {
		return nil, err
	}
	if out.Payments, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (PaymentSummary, error) {
		var x PaymentSummary
		return x, r.Scan(&x.ID, &x.Provider, &x.Reference, &x.Amount, &x.RefundedAmount, &x.Status, &x.GatewayTransactionID,
			&x.FailureReason, &x.VerifiedAt, &x.CreatedAt)
	}); err != nil {
		return nil, err
	}
	rows, err = s.db.Query(ctx, `SELECT id, payment_id, amount, reason, status, admin_note, gateway_reference, reviewed_at,
		completed_at, created_at FROM refunds WHERE booking_id = $1 ORDER BY created_at`, id)
	if err != nil {
		return nil, err
	}
	out.Refunds, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (RefundSummary, error) {
		var x RefundSummary
		return x, r.Scan(&x.ID, &x.PaymentID, &x.Amount, &x.Reason, &x.Status, &x.AdminNote, &x.GatewayReference,
			&x.ReviewedAt, &x.CompletedAt, &x.CreatedAt)
	})
	if out.Payments == nil {
		out.Payments = []PaymentSummary{}
	}
	if out.Refunds == nil {
		out.Refunds = []RefundSummary{}
	}
	return out, err
}

// ---------------------------------------------------------------- provider dashboard

type Activity struct {
	BookingID   string    `json:"booking_id"`
	Code        string    `json:"code"`
	VehicleName string    `json:"vehicle_name"`
	FromStatus  *string   `json:"from_status"`
	ToStatus    string    `json:"to_status"`
	ActorRole   *string   `json:"actor_role"`
	CreatedAt   time.Time `json:"created_at"`
}

type ProviderDashboard struct {
	TotalVehicles     int        `json:"total_vehicles"`
	ActiveListings    int        `json:"active_listings"`
	PendingRequests   int        `json:"pending_booking_requests"`
	AwaitingPayment   int        `json:"awaiting_payment"`
	ConfirmedBookings int        `json:"confirmed_bookings"`
	ActiveRentals     int        `json:"active_rentals"`
	CompletedRentals  int        `json:"completed_rentals"`
	CancelledBookings int        `json:"cancelled_bookings"`
	TotalEarnings     int        `json:"total_earnings"`    // completed rentals with verified payment
	UpcomingEarnings  int        `json:"upcoming_earnings"` // paid, not yet completed
	Currency          string     `json:"currency"`
	RecentActivity    []Activity `json:"recent_activity"`
}

// ProviderDashboard summarises a provider's business (PRD §7.3). Earnings use
// only bookings whose payment was verified with the gateway.
func (s *Service) ProviderDashboard(ctx context.Context, p *middleware.Principal) (*ProviderDashboard, error) {
	d := &ProviderDashboard{Currency: "NPR"}
	err := s.db.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM vehicles WHERE provider_id = $1 AND deleted_at IS NULL),
			(SELECT count(*) FROM vehicles WHERE provider_id = $1 AND deleted_at IS NULL AND status = 'approved'),
			count(*) FILTER (WHERE status = 'pending'),
			count(*) FILTER (WHERE status = 'awaiting_payment'),
			count(*) FILTER (WHERE status = 'confirmed'),
			count(*) FILTER (WHERE status = 'active'),
			count(*) FILTER (WHERE status = 'completed'),
			count(*) FILTER (WHERE status = 'cancelled'),
			COALESCE(sum(provider_payout) FILTER (WHERE status = 'completed' AND payment_status = 'paid'), 0),
			COALESCE(sum(provider_payout) FILTER (WHERE status IN ('confirmed', 'active') AND payment_status = 'paid'), 0)
		FROM bookings WHERE provider_id = $1`, p.UserID).
		Scan(&d.TotalVehicles, &d.ActiveListings, &d.PendingRequests, &d.AwaitingPayment, &d.ConfirmedBookings,
			&d.ActiveRentals, &d.CompletedRentals, &d.CancelledBookings, &d.TotalEarnings, &d.UpcomingEarnings)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `
		SELECT b.id, b.code, v.name, h.from_status, h.to_status, h.actor_role, h.created_at
		FROM booking_status_history h
		JOIN bookings b ON b.id = h.booking_id
		JOIN vehicles v ON v.id = b.vehicle_id
		WHERE b.provider_id = $1
		ORDER BY h.created_at DESC LIMIT 10`, p.UserID)
	if err != nil {
		return nil, err
	}
	d.RecentActivity, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Activity, error) {
		var a Activity
		return a, r.Scan(&a.BookingID, &a.Code, &a.VehicleName, &a.FromStatus, &a.ToStatus, &a.ActorRole, &a.CreatedAt)
	})
	if d.RecentActivity == nil {
		d.RecentActivity = []Activity{}
	}
	return d, err
}
