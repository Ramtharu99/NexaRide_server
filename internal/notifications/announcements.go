package notifications

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/pagination"
)

// Platform announcements (PRD §14.1 "Platform announcement → selected users",
// §26 "scheduled announcements").

type AnnouncementRequest struct {
	Title       string     `json:"title" binding:"required,min=3,max=120"`
	Body        string     `json:"body" binding:"required,min=3,max=1000"`
	Audience    string     `json:"audience" binding:"required,oneof=all customers providers users"`
	UserIDs     []string   `json:"user_ids" binding:"omitempty,max=1000,dive,uuid"`
	ScheduledAt *time.Time `json:"scheduled_at"` // omitted = send now
}

type Announcement struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	Audience    string     `json:"audience"`
	UserIDs     []string   `json:"user_ids,omitempty"`
	ScheduledAt time.Time  `json:"scheduled_at"`
	Status      string     `json:"status"`
	Recipients  int        `json:"recipients"`
	CreatedBy   *string    `json:"created_by"`
	SentAt      *time.Time `json:"sent_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

const announcementColumns = `id, title, body, audience, user_ids::text[], scheduled_at, status, recipients, created_by::text, sent_at, created_at`

func scanAnnouncement(row pgx.Row) (Announcement, error) {
	var a Announcement
	err := row.Scan(&a.ID, &a.Title, &a.Body, &a.Audience, &a.UserIDs, &a.ScheduledAt, &a.Status, &a.Recipients, &a.CreatedBy, &a.SentAt, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, apperror.NotFound("Announcement not found")
	}
	return a, err
}

func (s *Service) CreateAnnouncement(ctx context.Context, admin *middleware.Principal, req AnnouncementRequest) (Announcement, error) {
	if req.Audience == "users" && len(req.UserIDs) == 0 {
		return Announcement{}, apperror.Validation(map[string][]string{"user_ids": {"Required when audience is \"users\""}})
	}
	if req.Audience != "users" {
		req.UserIDs = nil
	}
	at := time.Now()
	if req.ScheduledAt != nil {
		if req.ScheduledAt.Before(time.Now().Add(-time.Minute)) {
			return Announcement{}, apperror.Validation(map[string][]string{"scheduled_at": {"Cannot be in the past"}})
		}
		at = *req.ScheduledAt
	}
	a, err := scanAnnouncement(s.db.QueryRow(ctx, `
		INSERT INTO announcements (title, body, audience, user_ids, scheduled_at, created_by)
		VALUES ($1, $2, $3, $4::uuid[], $5, $6) RETURNING `+announcementColumns,
		strings.TrimSpace(req.Title), strings.TrimSpace(req.Body), req.Audience, req.UserIDs, at, admin.UserID))
	if err != nil {
		return a, err
	}
	if !at.After(time.Now()) {
		if _, err := DeliverDueAnnouncements(ctx, s); err != nil {
			return a, err
		}
		return s.GetAnnouncement(ctx, a.ID)
	}
	return a, nil
}

func (s *Service) GetAnnouncement(ctx context.Context, id string) (Announcement, error) {
	return scanAnnouncement(s.db.QueryRow(ctx, `SELECT `+announcementColumns+` FROM announcements WHERE id = $1`, id))
}

func (s *Service) ListAnnouncements(ctx context.Context, p pagination.Params) (pagination.Page[Announcement], error) {
	p.Normalize()
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM announcements`).Scan(&total); err != nil {
		return pagination.Page[Announcement]{}, err
	}
	rows, err := s.db.Query(ctx, `SELECT `+announcementColumns+` FROM announcements ORDER BY created_at DESC LIMIT $1 OFFSET $2`, p.Limit(), p.Offset())
	if err != nil {
		return pagination.Page[Announcement]{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Announcement, error) { return scanAnnouncement(r) })
	return pagination.NewPage(items, p, total), err
}

func (s *Service) CancelAnnouncement(ctx context.Context, id string) (Announcement, error) {
	cur, err := s.GetAnnouncement(ctx, id)
	if err != nil {
		return cur, err
	}
	a, err := scanAnnouncement(s.db.QueryRow(ctx, `UPDATE announcements SET status = 'cancelled'
		WHERE id = $1 AND status = 'scheduled' RETURNING `+announcementColumns, id))
	if err != nil {
		if _, ok := apperror.As(err); ok { // not scheduled any more (already sent or cancelled)
			return cur, apperror.Conflict("Only scheduled announcements can be cancelled (status: " + cur.Status + ")")
		}
		return a, err
	}
	return a, nil
}

// DeliverDueAnnouncements fans out every due announcement into per-user
// notifications (which the dispatcher then pushes). Safe to run concurrently.
func DeliverDueAnnouncements(ctx context.Context, s *Service) (int, error) {
	delivered := 0
	for {
		done := false
		err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
			var a Announcement
			err := tx.QueryRow(ctx, `SELECT id, title, body, audience, user_ids::text[] FROM announcements
				WHERE status = 'scheduled' AND scheduled_at <= now()
				ORDER BY scheduled_at LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&a.ID, &a.Title, &a.Body, &a.Audience, &a.UserIDs)
			if errors.Is(err, pgx.ErrNoRows) {
				done = true
				return nil
			}
			if err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `
				INSERT INTO notifications (user_id, type, title, body)
				SELECT u.id, $1, $2, $3 FROM users u
				WHERE u.status = 'active' AND u.deleted_at IS NULL
				  AND ($4 = 'all'
				       OR ($4 = 'customers' AND u.role = 'customer')
				       OR ($4 = 'providers' AND u.role = 'provider')
				       OR ($4 = 'users' AND u.id = ANY($5::uuid[])))`,
				TypeAnnouncement, a.Title, a.Body, a.Audience, a.UserIDs)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE announcements SET status = 'sent', sent_at = now(), recipients = $2 WHERE id = $1`,
				a.ID, tag.RowsAffected())
			delivered++
			return err
		})
		if err != nil || done {
			if delivered > 0 {
				kick()
			}
			return delivered, err
		}
	}
}
