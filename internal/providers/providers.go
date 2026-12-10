// Package providers handles provider applications and admin verification (PRD §7).
// Approval promotes the user's role to "provider"; only approved providers can
// publish vehicle listings.
package providers

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/internal/notifications"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/pagination"
)

const (
	StatusPending     = "pending"
	StatusUnderReview = "under_review"
	StatusApproved    = "approved"
	StatusRejected    = "rejected"
	StatusSuspended   = "suspended"
)

type Profile struct {
	UserID                     string     `json:"user_id"`
	BusinessName               string     `json:"business_name"`
	ContactPhone               string     `json:"contact_phone"`
	ContactEmail               string     `json:"contact_email"`
	Address                    string     `json:"address"`
	City                       string     `json:"city"`
	BusinessRegistrationNumber *string    `json:"business_registration_number"`
	Status                     string     `json:"status"`
	StatusReason               *string    `json:"status_reason"`
	ReviewedAt                 *time.Time `json:"reviewed_at"`
	CreatedAt                  time.Time  `json:"created_at"`
	UpdatedAt                  time.Time  `json:"updated_at"`
}

type ApplyRequest struct {
	BusinessName               string  `json:"business_name" binding:"required,min=2,max=150"`
	ContactPhone               string  `json:"contact_phone" binding:"required,max=20"`
	ContactEmail               string  `json:"contact_email" binding:"omitempty,email,max=254"` // defaults to account email
	Address                    string  `json:"address" binding:"required,min=3,max=255"`
	City                       string  `json:"city" binding:"required,min=2,max=100"`
	BusinessRegistrationNumber *string `json:"business_registration_number" binding:"omitempty,max=50"`
}

type UpdateRequest struct {
	BusinessName               *string `json:"business_name" binding:"omitempty,min=2,max=150"`
	ContactPhone               *string `json:"contact_phone" binding:"omitempty,max=20"`
	ContactEmail               *string `json:"contact_email" binding:"omitempty,email,max=254"`
	Address                    *string `json:"address" binding:"omitempty,min=3,max=255"`
	City                       *string `json:"city" binding:"omitempty,min=2,max=100"`
	BusinessRegistrationNumber *string `json:"business_registration_number" binding:"omitempty,max=50"`
}

type ReasonRequest struct {
	Reason string `json:"reason" binding:"required,min=3,max=500"`
}

type AdminListQuery struct {
	Status string `form:"status" json:"status" binding:"omitempty,oneof=pending under_review approved rejected suspended"`
	pagination.Params
}

type VerificationResponse struct {
	Status       string     `json:"status"`
	StatusReason *string    `json:"status_reason"`
	ReviewedAt   *time.Time `json:"reviewed_at"`
	CanPublish   bool       `json:"can_publish"`
}

var (
	errNotFound   = apperror.NotFound("Provider profile not found")
	errNotApplied = apperror.NotFound("You have not applied to become a provider")
	phonePattern  = regexp.MustCompile(`^\+?[0-9]{7,15}$`)
)

type Service struct{ db *pgxpool.Pool }

func NewService(db *pgxpool.Pool) *Service { return &Service{db: db} }

const columns = `user_id, business_name, contact_phone, contact_email, address, city,
	business_registration_number, status, status_reason, reviewed_at, created_at, updated_at`

func scan(row pgx.Row) (*Profile, error) {
	var p Profile
	err := row.Scan(&p.UserID, &p.BusinessName, &p.ContactPhone, &p.ContactEmail, &p.Address, &p.City,
		&p.BusinessRegistrationNumber, &p.Status, &p.StatusReason, &p.ReviewedAt, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	return &p, err
}

func normalizePhone(p string) (string, bool) {
	p = strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(p))
	return p, phonePattern.MatchString(p)
}

// Apply creates (or, after a rejection, resubmits) a provider application.
func (s *Service) Apply(ctx context.Context, p *middleware.Principal, req ApplyRequest) (*Profile, error) {
	if p.Role == middleware.RoleAdmin {
		return nil, apperror.Forbidden("Administrators cannot apply as providers")
	}
	phone, ok := normalizePhone(req.ContactPhone)
	if !ok {
		return nil, apperror.Validation(map[string][]string{"contact_phone": {"Must be a valid phone number"}})
	}
	email := strings.ToLower(strings.TrimSpace(req.ContactEmail))

	var out *Profile
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		existing, err := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM provider_profiles WHERE user_id = $1 FOR UPDATE`, p.UserID))
		if err != nil && !errors.Is(err, errNotFound) {
			return err
		}
		if existing != nil && existing.Status != StatusRejected {
			return apperror.Conflict("You already have a provider application (status: " + existing.Status + ")")
		}
		if email == "" {
			if err := tx.QueryRow(ctx, `SELECT COALESCE(email, '') FROM users WHERE id = $1`, p.UserID).Scan(&email); err != nil {
				return err
			}
			if email == "" {
				return apperror.Validation(map[string][]string{"contact_email": {"This field is required"}})
			}
		}
		out, err = scan(tx.QueryRow(ctx, `
			INSERT INTO provider_profiles (user_id, business_name, contact_phone, contact_email, address, city, business_registration_number)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (user_id) DO UPDATE SET
				business_name = EXCLUDED.business_name, contact_phone = EXCLUDED.contact_phone,
				contact_email = EXCLUDED.contact_email, address = EXCLUDED.address, city = EXCLUDED.city,
				business_registration_number = EXCLUDED.business_registration_number,
				status = 'pending', status_reason = NULL, reviewed_by = NULL, reviewed_at = NULL, updated_at = now()
			RETURNING `+columns,
			p.UserID, strings.TrimSpace(req.BusinessName), phone, email,
			strings.TrimSpace(req.Address), strings.TrimSpace(req.City), req.BusinessRegistrationNumber))
		if err != nil {
			return err
		}
		return notifications.SendToAdmins(ctx, tx, notifications.Message{
			Type: notifications.TypeAdminVerifyPending, Title: "New provider application",
			Body:       strings.TrimSpace(req.BusinessName) + " (" + strings.TrimSpace(req.City) + ") applied to become a provider.",
			EntityType: notifications.EntityProvider, EntityID: p.UserID,
		})
	})
	return out, err
}

func (s *Service) Me(ctx context.Context, userID string) (*Profile, error) {
	prof, err := scan(s.db.QueryRow(ctx, `SELECT `+columns+` FROM provider_profiles WHERE user_id = $1`, userID))
	if errors.Is(err, errNotFound) {
		return nil, errNotApplied
	}
	return prof, err
}

func (s *Service) Verification(ctx context.Context, userID string) (*VerificationResponse, error) {
	prof, err := s.Me(ctx, userID)
	if err != nil {
		return nil, err
	}
	return &VerificationResponse{
		Status: prof.Status, StatusReason: prof.StatusReason, ReviewedAt: prof.ReviewedAt,
		CanPublish: prof.Status == StatusApproved,
	}, nil
}

func (s *Service) Update(ctx context.Context, userID string, req UpdateRequest) (*Profile, error) {
	if req.ContactPhone != nil {
		phone, ok := normalizePhone(*req.ContactPhone)
		if !ok {
			return nil, apperror.Validation(map[string][]string{"contact_phone": {"Must be a valid phone number"}})
		}
		req.ContactPhone = &phone
	}
	if req.ContactEmail != nil {
		e := strings.ToLower(strings.TrimSpace(*req.ContactEmail))
		req.ContactEmail = &e
	}
	prof, err := scan(s.db.QueryRow(ctx, `
		UPDATE provider_profiles SET
			business_name = COALESCE($2, business_name),
			contact_phone = COALESCE($3, contact_phone),
			contact_email = COALESCE($4, contact_email),
			address       = COALESCE($5, address),
			city          = COALESCE($6, city),
			business_registration_number = COALESCE($7, business_registration_number),
			updated_at = now()
		WHERE user_id = $1 RETURNING `+columns,
		userID, trimPtr(req.BusinessName), req.ContactPhone, req.ContactEmail,
		trimPtr(req.Address), trimPtr(req.City), trimPtr(req.BusinessRegistrationNumber)))
	if errors.Is(err, errNotFound) {
		return nil, errNotApplied
	}
	return prof, err
}

func trimPtr(s *string) *string {
	if s == nil {
		return nil
	}
	v := strings.TrimSpace(*s)
	return &v
}

// ---- admin ----

func (s *Service) AdminList(ctx context.Context, q AdminListQuery) (pagination.Page[Profile], error) {
	q.Normalize()
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM provider_profiles WHERE ($1 = '' OR status = $1)`, q.Status).Scan(&total); err != nil {
		return pagination.Page[Profile]{}, err
	}
	rows, err := s.db.Query(ctx, `SELECT `+columns+` FROM provider_profiles
		WHERE ($1 = '' OR status = $1) ORDER BY created_at DESC, user_id LIMIT $2 OFFSET $3`,
		q.Status, q.Limit(), q.Offset())
	if err != nil {
		return pagination.Page[Profile]{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Profile, error) {
		p, err := scan(r)
		if err != nil {
			return Profile{}, err
		}
		return *p, nil
	})
	return pagination.NewPage(items, q.Params, total), err
}

func (s *Service) AdminGet(ctx context.Context, userID string) (*Profile, error) {
	return scan(s.db.QueryRow(ctx, `SELECT `+columns+` FROM provider_profiles WHERE user_id = $1`, userID))
}

// Review moves an application to a new status. Approval also grants the
// provider role (customers only; an admin's role is never changed).
func (s *Service) Review(ctx context.Context, admin *middleware.Principal, userID, to string, reason *string) (*Profile, error) {
	allowedFrom := map[string][]string{
		StatusUnderReview: {StatusPending},
		StatusApproved:    {StatusPending, StatusUnderReview, StatusSuspended},
		StatusRejected:    {StatusPending, StatusUnderReview},
		StatusSuspended:   {StatusApproved},
	}[to]

	var out *Profile
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		cur, err := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM provider_profiles WHERE user_id = $1 FOR UPDATE`, userID))
		if err != nil {
			return err
		}
		ok := false
		for _, st := range allowedFrom {
			ok = ok || cur.Status == st
		}
		if !ok {
			return apperror.Conflict("Cannot change provider status from " + cur.Status + " to " + to)
		}
		out, err = scan(tx.QueryRow(ctx, `
			UPDATE provider_profiles SET status = $2, status_reason = $3, reviewed_by = $4, reviewed_at = now(), updated_at = now()
			WHERE user_id = $1 RETURNING `+columns, userID, to, reason, admin.UserID))
		if err != nil {
			return err
		}
		if to == StatusApproved {
			if _, err = tx.Exec(ctx, `UPDATE users SET role = 'provider', updated_at = now() WHERE id = $1 AND role = 'customer'`, userID); err != nil {
				return err
			}
		}
		msg := notifications.Message{EntityType: notifications.EntityProvider, EntityID: userID}
		why := ""
		if reason != nil {
			why = " Reason: " + *reason
		}
		switch to {
		case StatusApproved:
			msg.Type, msg.Title, msg.Body = notifications.TypeProviderApproved, "You're a NexaRide provider",
				"Your provider application was approved. You can now list vehicles."
		case StatusRejected:
			msg.Type, msg.Title, msg.Body = notifications.TypeProviderRejected, "Provider application not approved",
				"Your provider application was not approved."+why+" You can update your details and apply again."
		case StatusSuspended:
			msg.Type, msg.Title, msg.Body = notifications.TypeProviderSuspended, "Provider account suspended",
				"Your provider account was suspended; your listings are hidden."+why
		default:
			return nil
		}
		return notifications.Send(ctx, tx, msg, userID)
	})
	return out, err
}
