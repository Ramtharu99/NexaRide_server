// Package bookings implements rental quotations, booking requests and the
// booking lifecycle (PRD §11, §12):
//
//	pending ──accept──▶ awaiting_payment ──paid──▶ confirmed ──start──▶ active ──complete──▶ completed
//	   │                     │                         │
//	   ├─reject─▶ rejected   ├─(deadline)─▶ expired    └─cancel─▶ cancelled (+ refund request if paid)
//	   └─(no answer)─▶ expired
//
// Clients never set a status directly; every change is a named action that
// checks who is acting and what the current status allows, and is recorded in
// booking_status_history.
package bookings

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/internal/availability"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/storage"
)

const (
	StatusPending         = "pending"
	StatusAccepted        = "accepted"
	StatusRejected        = "rejected"
	StatusAwaitingPayment = "awaiting_payment"
	StatusConfirmed       = "confirmed"
	StatusActive          = "active"
	StatusCompleted       = "completed"
	StatusCancelled       = "cancelled"
	StatusExpired         = "expired"

	PaymentUnpaid            = "unpaid"
	PaymentPending           = "pending"
	PaymentPaid              = "paid"
	PaymentRefundPending     = "refund_pending"
	PaymentRefunded          = "refunded"
	PaymentPartiallyRefunded = "partially_refunded"
)

// Relation of the caller to a booking.
const (
	asCustomer = "customer"
	asProvider = "provider"
	asAdmin    = "admin"
	asSystem   = "system"
)

var (
	errNotFound        = apperror.NotFound("Booking not found")
	errVehicleNotFound = apperror.NotFound("Vehicle not found")
	errUnavailable     = apperror.Conflict("This vehicle is not available for the selected dates").WithCode("VEHICLE_UNAVAILABLE")
)

// Config is the booking policy, from config.Config.
type Config struct {
	Policy
	ResponseTTL             time.Duration
	PaymentWindow           time.Duration
	MinLeadTime             time.Duration
	MaxAdvance              time.Duration
	FreeCancellationWindow  time.Duration
	LateCancelRefundPercent int
	ReminderBefore          time.Duration
}

// startEarliest is how long before pickup the provider may hand over the vehicle.
const startEarliest = 12 * time.Hour

type Service struct {
	db    *pgxpool.Pool
	store storage.Storage
	cfg   Config
	now   func() time.Time
}

func NewService(db *pgxpool.Pool, store storage.Storage, cfg Config) *Service {
	return &Service{db: db, store: store, cfg: cfg, now: time.Now}
}

// ---------------------------------------------------------------- API types

type QuoteRequest struct {
	VehicleID string `json:"vehicle_id" binding:"required,uuid"`
	PickupAt  string `json:"pickup_at" binding:"required"` // RFC 3339 or YYYY-MM-DD (Nepal time)
	ReturnAt  string `json:"return_at" binding:"required"` // date-only is inclusive
}

type CreateRequest struct {
	QuoteRequest
	PickupLocation *string `json:"pickup_location" binding:"omitempty,min=3,max=255"` // default: vehicle location
	ReturnLocation *string `json:"return_location" binding:"omitempty,min=3,max=255"` // default: same as pickup
	Note           *string `json:"note" binding:"omitempty,max=500"`
}

type ReasonRequest struct {
	Reason *string `json:"reason" binding:"omitempty,max=500"`
}

type QuoteResponse struct {
	VehicleID   string    `json:"vehicle_id"`
	VehicleName string    `json:"vehicle_name"`
	PickupAt    time.Time `json:"pickup_at"`
	ReturnAt    time.Time `json:"return_at"`
	Available   bool      `json:"available"`
	Price
	Policy CancellationPolicy `json:"cancellation_policy"`
}

type CancellationPolicy struct {
	FreeCancellationHours   int `json:"free_cancellation_hours"`    // cancel at least this long before pickup → full refund
	LateCancelRefundPercent int `json:"late_cancel_refund_percent"` // refund % for later cancellations
}

type VehicleRef struct {
	ID                 string  `json:"id"`
	Name               string  `json:"name"`
	Brand              string  `json:"brand"`
	Model              string  `json:"model"`
	RegistrationNumber string  `json:"registration_number"`
	Location           string  `json:"location"`
	City               string  `json:"city"`
	ImageURL           *string `json:"image_url"`
}

type CustomerRef struct {
	ID       string  `json:"id"`
	FullName string  `json:"full_name"`
	Phone    *string `json:"phone,omitempty"` // shared with the provider once the request is accepted
	Email    *string `json:"email,omitempty"`
}

type ProviderRef struct {
	ID           string  `json:"id"`
	BusinessName string  `json:"business_name"`
	ContactPhone *string `json:"contact_phone,omitempty"` // shared with the customer once confirmed
	ContactEmail *string `json:"contact_email,omitempty"`
}

type StatusChange struct {
	FromStatus *string   `json:"from_status"`
	ToStatus   string    `json:"to_status"`
	Reason     *string   `json:"reason"`
	ActorRole  *string   `json:"actor_role"`
	CreatedAt  time.Time `json:"created_at"`
}

type Booking struct {
	ID             string         `json:"id"`
	Code           string         `json:"code"`
	Status         string         `json:"status"`
	PaymentStatus  string         `json:"payment_status"`
	Vehicle        VehicleRef     `json:"vehicle"`
	Customer       CustomerRef    `json:"customer"`
	Provider       ProviderRef    `json:"provider"`
	PickupAt       time.Time      `json:"pickup_at"`
	ReturnAt       time.Time      `json:"return_at"`
	PickupLocation string         `json:"pickup_location"`
	ReturnLocation string         `json:"return_location"`
	Note           *string        `json:"note"`
	RentalDays     int            `json:"rental_days"`
	PricePerDay    int            `json:"price_per_day"`
	BaseAmount     int            `json:"base_amount"`
	ExtraFees      int            `json:"extra_fees"`
	DiscountAmount int            `json:"discount_amount"`
	ServiceFee     int            `json:"service_fee"`
	TaxAmount      int            `json:"tax_amount"`
	TotalAmount    int            `json:"total_amount"`
	ProviderPayout *int           `json:"provider_payout,omitempty"` // provider / admin only
	Currency       string         `json:"currency"`
	StatusReason   *string        `json:"status_reason"`
	ResponseDueAt  time.Time      `json:"response_due_at"`
	PaymentDueAt   *time.Time     `json:"payment_due_at"`
	AcceptedAt     *time.Time     `json:"accepted_at"`
	ConfirmedAt    *time.Time     `json:"confirmed_at"`
	StartedAt      *time.Time     `json:"started_at"`
	CompletedAt    *time.Time     `json:"completed_at"`
	CancelledAt    *time.Time     `json:"cancelled_at"`
	Reviewed       bool           `json:"reviewed"`
	Actions        []string       `json:"actions"` // what the caller can do now
	History        []StatusChange `json:"history,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

// ---------------------------------------------------------------- persistence

type row struct {
	Booking
	CustomerID, ProviderID string
	VehicleID              string
	PickupLocation         string
	ReturnLocation         *string
	ProviderPayout         int
	ImageKey               *string
	CustomerPhone          *string
	CustomerEmail          *string
	ProviderPhone          string
	ProviderEmail          string
}

const selectBooking = `
	SELECT b.id, b.code, b.customer_id, b.provider_id, b.vehicle_id, b.pickup_at, b.return_at,
	       b.pickup_location, b.return_location, b.customer_note, b.rental_days, b.price_per_day,
	       b.base_amount, b.extra_fees, b.discount_amount, b.service_fee, b.tax_amount, b.total_amount,
	       b.provider_payout, b.currency, b.status, b.payment_status, b.status_reason, b.response_due_at,
	       b.payment_due_at, b.accepted_at, b.confirmed_at, b.started_at, b.completed_at, b.cancelled_at,
	       b.created_at, b.updated_at,
	       v.name, v.brand, v.model, v.registration_number, v.location, v.city,
	       (SELECT vi.storage_key FROM vehicle_images vi WHERE vi.vehicle_id = v.id
	        ORDER BY vi.is_primary DESC, vi.sort_order LIMIT 1),
	       cu.full_name, cu.phone, cu.email, pp.business_name, pp.contact_phone, pp.contact_email,
	       EXISTS (SELECT 1 FROM reviews r WHERE r.booking_id = b.id)
	FROM bookings b
	JOIN vehicles v ON v.id = b.vehicle_id
	JOIN users cu ON cu.id = b.customer_id
	JOIN provider_profiles pp ON pp.user_id = b.provider_id`

func scanRow(r pgx.Row) (*row, error) {
	var b row
	err := r.Scan(&b.ID, &b.Code, &b.CustomerID, &b.ProviderID, &b.VehicleID, &b.PickupAt, &b.ReturnAt,
		&b.PickupLocation, &b.ReturnLocation, &b.Note, &b.RentalDays, &b.PricePerDay,
		&b.BaseAmount, &b.ExtraFees, &b.DiscountAmount, &b.ServiceFee, &b.TaxAmount, &b.TotalAmount,
		&b.ProviderPayout, &b.Currency, &b.Status, &b.PaymentStatus, &b.StatusReason, &b.ResponseDueAt,
		&b.PaymentDueAt, &b.AcceptedAt, &b.ConfirmedAt, &b.StartedAt, &b.CompletedAt, &b.CancelledAt,
		&b.CreatedAt, &b.UpdatedAt,
		&b.Vehicle.Name, &b.Vehicle.Brand, &b.Vehicle.Model, &b.Vehicle.RegistrationNumber, &b.Vehicle.Location, &b.Vehicle.City,
		&b.ImageKey,
		&b.Customer.FullName, &b.CustomerPhone, &b.CustomerEmail, &b.Provider.BusinessName, &b.ProviderPhone, &b.ProviderEmail,
		&b.Reviewed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	return &b, err
}

func getRow(ctx context.Context, q database.DBTX, id string, lock bool) (*row, error) {
	sql := selectBooking + ` WHERE b.id = $1`
	if lock {
		sql += ` FOR UPDATE OF b`
	}
	return scanRow(q.QueryRow(ctx, sql, id))
}

// relation returns how the caller relates to the booking ("" = no access).
func relation(p *middleware.Principal, b *row) string {
	switch {
	case p == nil:
		return ""
	case p.UserID == b.CustomerID:
		return asCustomer
	case p.Role == middleware.RoleAdmin:
		return asAdmin
	case p.UserID == b.ProviderID:
		return asProvider
	}
	return ""
}

// view shapes a booking for the caller, hiding contact details until the
// relationship needs them (PRD §24.5 privacy).
func (s *Service) view(b *row, rel string) *Booking {
	out := b.Booking
	out.Vehicle.ID = b.VehicleID
	out.Customer.ID = b.CustomerID
	out.Provider.ID = b.ProviderID
	out.PickupLocation = b.PickupLocation
	out.ReturnLocation = b.PickupLocation
	if b.ReturnLocation != nil {
		out.ReturnLocation = *b.ReturnLocation
	}
	if b.ImageKey != nil {
		u := s.store.PublicURL(*b.ImageKey)
		out.Vehicle.ImageURL = &u
	}
	accepted := b.Status == StatusAccepted || b.Status == StatusAwaitingPayment || b.Status == StatusConfirmed ||
		b.Status == StatusActive || b.Status == StatusCompleted
	confirmed := b.Status == StatusConfirmed || b.Status == StatusActive || b.Status == StatusCompleted
	if rel == asAdmin || (rel == asProvider && accepted) {
		out.Customer.Phone, out.Customer.Email = b.CustomerPhone, b.CustomerEmail
	}
	if rel == asAdmin || (rel == asCustomer && confirmed) {
		out.Provider.ContactPhone, out.Provider.ContactEmail = &b.ProviderPhone, &b.ProviderEmail
	}
	if rel == asAdmin || rel == asProvider {
		payout := b.ProviderPayout
		out.ProviderPayout = &payout
	}
	out.Actions = s.actions(b, rel)
	return &out
}

func (s *Service) actions(b *row, rel string) []string {
	acts := []string{}
	now := s.now()
	add := func(ok bool, a string) {
		if ok {
			acts = append(acts, a)
		}
	}
	owner := rel == asProvider || rel == asAdmin
	switch rel {
	case asCustomer:
		add(b.Status == StatusAwaitingPayment && b.PaymentDueAt != nil && now.Before(*b.PaymentDueAt), "pay")
		add(contains(cancellable[asCustomer], b.Status), "cancel")
		add(b.Status == StatusCompleted && !b.Reviewed, "review")
	case asProvider, asAdmin:
		add(b.Status == StatusPending, "accept")
		add(b.Status == StatusPending, "reject")
		add(contains(cancellable[rel], b.Status), "cancel")
	}
	add(owner && b.Status == StatusConfirmed && !now.Before(b.PickupAt.Add(-startEarliest)), "start")
	add(owner && b.Status == StatusActive, "complete")
	return acts
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func recordHistory(ctx context.Context, q database.DBTX, bookingID string, from *string, to string, reason *string, actorID *string, actorRole string) error {
	_, err := q.Exec(ctx, `INSERT INTO booking_status_history (booking_id, from_status, to_status, reason, actor_id, actor_role)
		VALUES ($1, $2, $3, $4, $5, $6)`, bookingID, from, to, reason, actorID, actorRole)
	return err
}

func listHistory(ctx context.Context, q database.DBTX, bookingID string) ([]StatusChange, error) {
	rows, err := q.Query(ctx, `SELECT from_status, to_status, reason, actor_role, created_at
		FROM booking_status_history WHERE booking_id = $1 ORDER BY created_at, id`, bookingID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (StatusChange, error) {
		var h StatusChange
		return h, r.Scan(&h.FromStatus, &h.ToStatus, &h.Reason, &h.ActorRole, &h.CreatedAt)
	})
	if out == nil {
		out = []StatusChange{}
	}
	return out, err
}

const codeAlphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ" // no 0/O, 1/I

// newCode returns a booking reference such as NR-7KQ2M9XD (40 random bits).
func newCode() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = codeAlphabet[int(b[i])%len(codeAlphabet)]
	}
	return "NR-" + string(b)
}

func strPtr(s string) *string { return &s }

func fmtNepal(t time.Time) string { return t.In(availability.Nepal).Format("2 Jan 2006, 15:04") }
