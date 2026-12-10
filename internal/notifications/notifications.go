// Package notifications stores in-app notifications, registers push devices
// and delivers pushes through Firebase Cloud Messaging (PRD §14).
//
// Other modules call Send inside their own database transaction, so a
// notification exists exactly when the business change that caused it was
// committed (outbox pattern). The Dispatcher then delivers pending pushes in
// the background with retries; a push failure never rolls back a booking or
// payment.
package notifications

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/pagination"
)

// Notification types (PRD §14.1).
const (
	TypeRegistration       = "registration_successful"
	TypeEmailVerified      = "email_verified"
	TypeBookingRequest     = "booking_request"
	TypeBookingAccepted    = "booking_accepted"
	TypeBookingRejected    = "booking_rejected"
	TypeBookingConfirmed   = "booking_confirmed"
	TypeBookingCancelled   = "booking_cancelled"
	TypeBookingExpired     = "booking_expired"
	TypeBookingStarted     = "booking_started"
	TypeBookingCompleted   = "booking_completed"
	TypePaymentSuccessful  = "payment_successful"
	TypePaymentFailed      = "payment_failed"
	TypeRefundUpdate       = "refund_update"
	TypeRentalReminder     = "rental_reminder"
	TypeReviewReceived     = "review_received"
	TypeProviderApproved   = "provider_approved"
	TypeProviderRejected   = "provider_rejected"
	TypeProviderSuspended  = "provider_suspended"
	TypeVehicleReviewed    = "vehicle_reviewed"
	TypeSupportReply       = "support_reply"
	TypeAnnouncement       = "announcement"
	TypeAdminVerifyPending = "admin_verification_pending"
)

// Entity types used for deep links into the iOS app.
const (
	EntityBooking  = "booking"
	EntityVehicle  = "vehicle"
	EntityPayment  = "payment"
	EntityRefund   = "refund"
	EntityReview   = "review"
	EntityTicket   = "support_ticket"
	EntityProvider = "provider"
)

// DeepLinkScheme is the iOS URL scheme; links look like nexaride://bookings/<id>.
const DeepLinkScheme = "nexaride://"

// Message is a notification to store and push.
type Message struct {
	Type       string
	Title      string
	Body       string
	EntityType string // optional
	EntityID   string // optional UUID
}

// wake nudges the dispatcher so pushes go out quickly instead of on the next poll.
var wake = make(chan struct{}, 1)

func kick() {
	select {
	case wake <- struct{}{}:
	default:
	}
}

// Send stores a notification for each user in the caller's transaction (or pool).
// Duplicate or empty user IDs are ignored.
func Send(ctx context.Context, q database.DBTX, m Message, userIDs ...string) error {
	seen := map[string]bool{}
	for _, uid := range userIDs {
		if uid == "" || seen[uid] {
			continue
		}
		seen[uid] = true
		if _, err := q.Exec(ctx, `
			INSERT INTO notifications (user_id, type, title, body, entity_type, entity_id, created_at)
			VALUES ($1, $2, $3, $4, NULLIF($5, ''), NULLIF($6, '')::uuid, clock_timestamp())`,
			uid, m.Type, m.Title, m.Body, m.EntityType, m.EntityID); err != nil {
			return err
		}
	}
	if len(seen) > 0 {
		kick()
	}
	return nil
}

// SendToAdmins notifies every active administrator.
func SendToAdmins(ctx context.Context, q database.DBTX, m Message) error {
	_, err := q.Exec(ctx, `
		INSERT INTO notifications (user_id, type, title, body, entity_type, entity_id)
		SELECT id, $1, $2, $3, NULLIF($4, ''), NULLIF($5, '')::uuid
		FROM users WHERE role = 'admin' AND status = 'active' AND deleted_at IS NULL`,
		m.Type, m.Title, m.Body, m.EntityType, m.EntityID)
	kick()
	return err
}

// DeepLink builds the iOS deep link for an entity.
func DeepLink(entityType, entityID *string) string {
	if entityType == nil {
		return DeepLinkScheme + "notifications"
	}
	id := ""
	if entityID != nil {
		id = *entityID
	}
	switch *entityType {
	case EntityBooking:
		return DeepLinkScheme + "bookings/" + id
	case EntityVehicle:
		return DeepLinkScheme + "vehicles/" + id
	case EntityPayment:
		return DeepLinkScheme + "payments/" + id
	case EntityRefund:
		return DeepLinkScheme + "refunds/" + id
	case EntityReview:
		return DeepLinkScheme + "reviews/" + id
	case EntityTicket:
		return DeepLinkScheme + "support/tickets/" + id
	case EntityProvider:
		return DeepLinkScheme + "provider"
	}
	return DeepLinkScheme + "notifications"
}

// ---------------------------------------------------------------- API types

type Notification struct {
	ID         string     `json:"id"`
	Type       string     `json:"type"`
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	EntityType *string    `json:"entity_type"`
	EntityID   *string    `json:"entity_id"`
	DeepLink   string     `json:"deep_link"`
	IsRead     bool       `json:"is_read"`
	ReadAt     *time.Time `json:"read_at"`
	CreatedAt  time.Time  `json:"created_at"`
}

type ListQuery struct {
	UnreadOnly bool `form:"unread" json:"unread"`
	pagination.Params
}

type ListResponse struct {
	pagination.Page[Notification]
	UnreadCount int `json:"unread_count"`
}

type DeviceRequest struct {
	Token      string  `json:"token" binding:"required,min=20,max=4096"`
	Platform   string  `json:"platform" binding:"required,oneof=ios android web"`
	DeviceName *string `json:"device_name" binding:"omitempty,max=100"`
	AppVersion *string `json:"app_version" binding:"omitempty,max=30"`
}

type Device struct {
	ID         string    `json:"id"`
	Platform   string    `json:"platform"`
	DeviceName *string   `json:"device_name"`
	AppVersion *string   `json:"app_version"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

const maxDevicesPerUser = 10

var (
	errNotFound       = apperror.NotFound("Notification not found")
	errDeviceNotFound = apperror.NotFound("Device not found")
)

type Service struct{ db *pgxpool.Pool }

func NewService(db *pgxpool.Pool) *Service { return &Service{db: db} }

const notificationColumns = `id, type, title, body, entity_type, entity_id::text, read_at, created_at`

func scanNotification(row pgx.Row) (Notification, error) {
	var n Notification
	err := row.Scan(&n.ID, &n.Type, &n.Title, &n.Body, &n.EntityType, &n.EntityID, &n.ReadAt, &n.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return n, errNotFound
	}
	n.IsRead = n.ReadAt != nil
	n.DeepLink = DeepLink(n.EntityType, n.EntityID)
	return n, err
}

func (s *Service) List(ctx context.Context, p *middleware.Principal, q ListQuery) (*ListResponse, error) {
	q.Normalize()
	var total, unread int
	if err := s.db.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE NOT $2 OR read_at IS NULL), count(*) FILTER (WHERE read_at IS NULL)
		FROM notifications WHERE user_id = $1`, p.UserID, q.UnreadOnly).Scan(&total, &unread); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT `+notificationColumns+` FROM notifications
		WHERE user_id = $1 AND (NOT $2 OR read_at IS NULL)
		ORDER BY created_at DESC, id LIMIT $3 OFFSET $4`, p.UserID, q.UnreadOnly, q.Limit(), q.Offset())
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Notification, error) { return scanNotification(r) })
	if err != nil {
		return nil, err
	}
	return &ListResponse{Page: pagination.NewPage(items, q.Params, total), UnreadCount: unread}, nil
}

func (s *Service) MarkRead(ctx context.Context, p *middleware.Principal, id string) (Notification, error) {
	return scanNotification(s.db.QueryRow(ctx, `
		UPDATE notifications SET read_at = COALESCE(read_at, now())
		WHERE id = $1 AND user_id = $2 RETURNING `+notificationColumns, id, p.UserID))
}

func (s *Service) MarkAllRead(ctx context.Context, p *middleware.Principal) (int64, error) {
	tag, err := s.db.Exec(ctx, `UPDATE notifications SET read_at = now() WHERE user_id = $1 AND read_at IS NULL`, p.UserID)
	return tag.RowsAffected(), err
}

// RegisterDevice stores (or moves to this user) an FCM registration token.
// Re-registering the same token only refreshes it, so the app can call this on
// every launch and whenever FCM rotates the token.
func (s *Service) RegisterDevice(ctx context.Context, p *middleware.Principal, req DeviceRequest) (Device, error) {
	var d Device
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			INSERT INTO device_tokens (user_id, token, platform, device_name, app_version)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (token) DO UPDATE SET user_id = EXCLUDED.user_id, platform = EXCLUDED.platform,
				device_name = EXCLUDED.device_name, app_version = EXCLUDED.app_version, last_seen_at = now()
			RETURNING id, platform, device_name, app_version, created_at, last_seen_at`,
			p.UserID, strings.TrimSpace(req.Token), req.Platform, req.DeviceName, req.AppVersion).
			Scan(&d.ID, &d.Platform, &d.DeviceName, &d.AppVersion, &d.CreatedAt, &d.LastSeenAt)
		if err != nil {
			return err
		}
		// Keep only the most recently seen devices.
		_, err = tx.Exec(ctx, `DELETE FROM device_tokens WHERE user_id = $1 AND id NOT IN (
			SELECT id FROM device_tokens WHERE user_id = $1 ORDER BY last_seen_at DESC LIMIT $2)`, p.UserID, maxDevicesPerUser)
		return err
	})
	return d, err
}

func (s *Service) ListDevices(ctx context.Context, p *middleware.Principal) ([]Device, error) {
	rows, err := s.db.Query(ctx, `SELECT id, platform, device_name, app_version, created_at, last_seen_at
		FROM device_tokens WHERE user_id = $1 ORDER BY last_seen_at DESC`, p.UserID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Device, error) {
		var d Device
		return d, r.Scan(&d.ID, &d.Platform, &d.DeviceName, &d.AppVersion, &d.CreatedAt, &d.LastSeenAt)
	})
	if out == nil {
		out = []Device{}
	}
	return out, err
}

func (s *Service) RemoveDevice(ctx context.Context, p *middleware.Principal, id string) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM device_tokens WHERE id = $1 AND user_id = $2`, id, p.UserID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errDeviceNotFound
	}
	return nil
}
