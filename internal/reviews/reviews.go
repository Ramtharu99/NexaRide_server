// Package reviews implements vehicle ratings and reviews (PRD §16).
// Only the customer of a completed booking can review it, once. The vehicle's
// rating_avg / rating_count are recalculated in the same transaction as every
// change, from visible reviews only.
package reviews

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/internal/availability"
	"nexaride-backend/internal/notifications"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/pagination"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/validator"
)

// editWindow is how long after posting a customer may edit a review (PRD §16.2 "platform policy").
const editWindow = 30 * 24 * time.Hour

var errNotFound = apperror.NotFound("Review not found")

type Review struct {
	ID           string    `json:"id"`
	BookingID    string    `json:"booking_id,omitempty"`
	VehicleID    string    `json:"vehicle_id"`
	CustomerID   string    `json:"customer_id,omitempty"`
	CustomerName string    `json:"customer_name"`
	Rating       int       `json:"rating"`
	Comment      string    `json:"comment"`
	IsHidden     bool      `json:"is_hidden,omitempty"`
	HiddenReason *string   `json:"hidden_reason,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type CreateRequest struct {
	BookingID string `json:"booking_id" binding:"required,uuid"`
	Rating    int    `json:"rating" binding:"required,min=1,max=5"`
	Comment   string `json:"comment" binding:"omitempty,max=2000"`
}

type UpdateRequest struct {
	Rating  *int    `json:"rating" binding:"omitempty,min=1,max=5"`
	Comment *string `json:"comment" binding:"omitempty,max=2000"`
}

type HideRequest struct {
	Reason string `json:"reason" binding:"required,min=3,max=500"`
}

type VehicleReviews struct {
	VehicleID    string                  `json:"vehicle_id"`
	RatingAvg    float64                 `json:"rating_avg"`
	RatingCount  int                     `json:"rating_count"`
	Distribution map[string]int          `json:"distribution"` // "1".."5" → count
	Reviews      pagination.Page[Review] `json:"reviews"`
}

type AdminListQuery struct {
	Hidden    *bool  `form:"hidden" json:"hidden"`
	VehicleID string `form:"vehicle_id" json:"vehicle_id" binding:"omitempty,uuid"`
	MaxRating int    `form:"max_rating" json:"max_rating" binding:"omitempty,min=1,max=5"` // e.g. 2 = low ratings to moderate
	pagination.Params
}

type Service struct{ db *pgxpool.Pool }

func NewService(db *pgxpool.Pool) *Service { return &Service{db: db} }

const selectReview = `SELECT r.id, r.booking_id, r.vehicle_id, r.customer_id, u.full_name, r.rating, r.comment,
	r.is_hidden, r.hidden_reason, r.created_at, r.updated_at
	FROM reviews r JOIN users u ON u.id = r.customer_id`

func scan(row pgx.Row) (*Review, error) {
	var r Review
	err := row.Scan(&r.ID, &r.BookingID, &r.VehicleID, &r.CustomerID, &r.CustomerName, &r.Rating, &r.Comment,
		&r.IsHidden, &r.HiddenReason, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	return &r, err
}

// public hides who wrote it beyond the first name and drops internal fields.
func public(r Review) Review {
	name := strings.TrimSpace(r.CustomerName)
	if parts := strings.Fields(name); len(parts) > 1 {
		name = parts[0] + " " + string([]rune(parts[len(parts)-1])[:1]) + "."
	}
	return Review{ID: r.ID, VehicleID: r.VehicleID, CustomerName: name, Rating: r.Rating, Comment: r.Comment,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

// recalc keeps vehicles.rating_avg / rating_count consistent (PRD §16.2).
func recalc(ctx context.Context, q database.DBTX, vehicleID string) error {
	_, err := q.Exec(ctx, `UPDATE vehicles SET
		rating_avg = COALESCE((SELECT round(avg(rating)::numeric, 2) FROM reviews WHERE vehicle_id = $1 AND NOT is_hidden), 0),
		rating_count = (SELECT count(*) FROM reviews WHERE vehicle_id = $1 AND NOT is_hidden)
		WHERE id = $1`, vehicleID)
	return err
}

func (s *Service) Create(ctx context.Context, p *middleware.Principal, req CreateRequest) (*Review, error) {
	var id string
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		var customerID, providerID, vehicleID, status, vehicleName string
		err := tx.QueryRow(ctx, `SELECT b.customer_id, b.provider_id, b.vehicle_id, b.status, v.name
			FROM bookings b JOIN vehicles v ON v.id = b.vehicle_id WHERE b.id = $1 FOR UPDATE OF b`, req.BookingID).
			Scan(&customerID, &providerID, &vehicleID, &status, &vehicleName)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && customerID != p.UserID) {
			return apperror.NotFound("Booking not found")
		}
		if err != nil {
			return err
		}
		if status != "completed" {
			return apperror.Conflict("You can review a vehicle after the rental is completed").WithCode("BOOKING_NOT_COMPLETED")
		}
		err = tx.QueryRow(ctx, `INSERT INTO reviews (booking_id, vehicle_id, customer_id, rating, comment)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (booking_id) DO NOTHING RETURNING id`,
			req.BookingID, vehicleID, p.UserID, req.Rating, strings.TrimSpace(req.Comment)).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperror.Conflict("You have already reviewed this booking").WithCode("ALREADY_REVIEWED")
		}
		if err != nil {
			return err
		}
		if err := recalc(ctx, tx, vehicleID); err != nil {
			return err
		}
		return notifications.Send(ctx, tx, notifications.Message{
			Type: notifications.TypeReviewReceived, Title: "New review",
			Body:       fmt.Sprintf("%s received a %d★ review.", vehicleName, req.Rating),
			EntityType: notifications.EntityVehicle, EntityID: vehicleID,
		}, providerID)
	})
	if err != nil {
		return nil, err
	}
	return scan(s.db.QueryRow(ctx, selectReview+` WHERE r.id = $1`, id))
}

func (s *Service) mine(ctx context.Context, tx pgx.Tx, p *middleware.Principal, id string) (*Review, error) {
	r, err := scan(tx.QueryRow(ctx, selectReview+` WHERE r.id = $1 FOR UPDATE OF r`, id))
	if err != nil {
		return nil, err
	}
	if r.CustomerID != p.UserID {
		return nil, errNotFound
	}
	return r, nil
}

func (s *Service) Update(ctx context.Context, p *middleware.Principal, id string, req UpdateRequest) (*Review, error) {
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		r, err := s.mine(ctx, tx, p, id)
		if err != nil {
			return err
		}
		if time.Since(r.CreatedAt) > editWindow {
			return apperror.Conflict("Reviews can only be edited within 30 days of posting")
		}
		if r.IsHidden {
			return apperror.Conflict("This review was hidden by a moderator and cannot be edited")
		}
		if req.Rating != nil {
			r.Rating = *req.Rating
		}
		if req.Comment != nil {
			r.Comment = strings.TrimSpace(*req.Comment)
		}
		if _, err := tx.Exec(ctx, `UPDATE reviews SET rating = $2, comment = $3, updated_at = now() WHERE id = $1`, id, r.Rating, r.Comment); err != nil {
			return err
		}
		return recalc(ctx, tx, r.VehicleID)
	})
	if err != nil {
		return nil, err
	}
	return scan(s.db.QueryRow(ctx, selectReview+` WHERE r.id = $1`, id))
}

func (s *Service) Delete(ctx context.Context, p *middleware.Principal, id string) error {
	return database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		r, err := s.mine(ctx, tx, p, id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM reviews WHERE id = $1`, id); err != nil {
			return err
		}
		return recalc(ctx, tx, r.VehicleID)
	})
}

// ForVehicle lists visible reviews of a published vehicle.
func (s *Service) ForVehicle(ctx context.Context, vehicleID string, pp pagination.Params) (*VehicleReviews, error) {
	pp.Normalize()
	out := &VehicleReviews{VehicleID: vehicleID, Distribution: map[string]int{"1": 0, "2": 0, "3": 0, "4": 0, "5": 0}}
	err := s.db.QueryRow(ctx, `SELECT v.rating_avg, v.rating_count FROM vehicles v
		JOIN provider_profiles pp ON pp.user_id = v.provider_id JOIN users pu ON pu.id = v.provider_id
		WHERE v.id = $1 AND `+availability.PublishedSQL, vehicleID).Scan(&out.RatingAvg, &out.RatingCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperror.NotFound("Vehicle not found")
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT rating, count(*) FROM reviews WHERE vehicle_id = $1 AND NOT is_hidden GROUP BY rating`, vehicleID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var rating, n int
		if err := rows.Scan(&rating, &n); err != nil {
			rows.Close()
			return nil, err
		}
		out.Distribution[fmt.Sprint(rating)] = n
	}
	rows.Close()
	rows, err = s.db.Query(ctx, selectReview+` WHERE r.vehicle_id = $1 AND NOT r.is_hidden
		ORDER BY r.created_at DESC LIMIT $2 OFFSET $3`, vehicleID, pp.Limit(), pp.Offset())
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Review, error) {
		x, err := scan(r)
		if err != nil {
			return Review{}, err
		}
		return public(*x), nil
	})
	out.Reviews = pagination.NewPage(items, pp, out.RatingCount)
	return out, err
}

func (s *Service) ListMine(ctx context.Context, p *middleware.Principal, pp pagination.Params) (pagination.Page[Review], error) {
	pp.Normalize()
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM reviews WHERE customer_id = $1`, p.UserID).Scan(&total); err != nil {
		return pagination.Page[Review]{}, err
	}
	rows, err := s.db.Query(ctx, selectReview+` WHERE r.customer_id = $1 ORDER BY r.created_at DESC LIMIT $2 OFFSET $3`,
		p.UserID, pp.Limit(), pp.Offset())
	if err != nil {
		return pagination.Page[Review]{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Review, error) {
		x, err := scan(r)
		if err != nil {
			return Review{}, err
		}
		return *x, nil
	})
	return pagination.NewPage(items, pp, total), err
}

// ---------------------------------------------------------------- admin moderation

func (s *Service) AdminList(ctx context.Context, q AdminListQuery) (pagination.Page[Review], error) {
	q.Normalize()
	where := ` WHERE ($1::boolean IS NULL OR r.is_hidden = $1) AND ($2 = '' OR r.vehicle_id::text = $2) AND ($3 = 0 OR r.rating <= $3)`
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM reviews r`+where, q.Hidden, q.VehicleID, q.MaxRating).Scan(&total); err != nil {
		return pagination.Page[Review]{}, err
	}
	rows, err := s.db.Query(ctx, selectReview+where+` ORDER BY r.created_at DESC LIMIT $4 OFFSET $5`,
		q.Hidden, q.VehicleID, q.MaxRating, q.Limit(), q.Offset())
	if err != nil {
		return pagination.Page[Review]{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Review, error) {
		x, err := scan(r)
		if err != nil {
			return Review{}, err
		}
		return *x, nil
	})
	return pagination.NewPage(items, q.Params, total), err
}

// SetHidden hides or restores an inappropriate review (PRD §16.2).
func (s *Service) SetHidden(ctx context.Context, id string, hidden bool, reason *string) (*Review, error) {
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		var vehicleID string
		err := tx.QueryRow(ctx, `UPDATE reviews SET is_hidden = $2, hidden_reason = $3, updated_at = now()
			WHERE id = $1 RETURNING vehicle_id`, id, hidden, reason).Scan(&vehicleID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		return recalc(ctx, tx, vehicleID)
	})
	if err != nil {
		return nil, err
	}
	return scan(s.db.QueryRow(ctx, selectReview+` WHERE r.id = $1`, id))
}

// ---------------------------------------------------------------- HTTP

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) RegisterRoutes(public, authed, admin *gin.RouterGroup) {
	public.GET("/vehicles/:id/reviews", h.forVehicle)
	authed.POST("/reviews", h.create)
	authed.GET("/reviews/mine", h.mine)
	authed.PATCH("/reviews/:id", h.update)
	authed.DELETE("/reviews/:id", h.delete)
	admin.GET("/reviews", h.adminList)
	admin.POST("/reviews/:id/hide", h.hide)
	admin.POST("/reviews/:id/unhide", h.unhide)
}

func id(c *gin.Context, notFound error) (string, bool) {
	v := c.Param("id")
	if !validator.IsUUID(v) {
		response.Error(c, notFound)
		return "", false
	}
	return v, true
}

func (h *Handler) forVehicle(c *gin.Context) {
	vid, ok := id(c, apperror.NotFound("Vehicle not found"))
	if !ok {
		return
	}
	var pp pagination.Params
	if err := validator.BindQuery(c, &pp); err != nil {
		response.Error(c, err)
		return
	}
	out, err := h.svc.ForVehicle(c.Request.Context(), vid, pp)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Vehicle reviews", out)
}

func (h *Handler) create(c *gin.Context) {
	var req CreateRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	r, err := h.svc.Create(c.Request.Context(), middleware.CurrentPrincipal(c), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Thanks for your review", r)
}

func (h *Handler) mine(c *gin.Context) {
	var pp pagination.Params
	if err := validator.BindQuery(c, &pp); err != nil {
		response.Error(c, err)
		return
	}
	out, err := h.svc.ListMine(c.Request.Context(), middleware.CurrentPrincipal(c), pp)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Your reviews", out)
}

func (h *Handler) update(c *gin.Context) {
	rid, ok := id(c, errNotFound)
	if !ok {
		return
	}
	var req UpdateRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	r, err := h.svc.Update(c.Request.Context(), middleware.CurrentPrincipal(c), rid, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Review updated", r)
}

func (h *Handler) delete(c *gin.Context) {
	rid, ok := id(c, errNotFound)
	if !ok {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), middleware.CurrentPrincipal(c), rid); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Review deleted", nil)
}

func (h *Handler) adminList(c *gin.Context) {
	var q AdminListQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	out, err := h.svc.AdminList(c.Request.Context(), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Reviews", out)
}

func (h *Handler) hide(c *gin.Context) {
	rid, ok := id(c, errNotFound)
	if !ok {
		return
	}
	var req HideRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	reason := strings.TrimSpace(req.Reason)
	r, err := h.svc.SetHidden(c.Request.Context(), rid, true, &reason)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Review hidden", r)
}

func (h *Handler) unhide(c *gin.Context) {
	rid, ok := id(c, errNotFound)
	if !ok {
		return
	}
	r, err := h.svc.SetHidden(c.Request.Context(), rid, false, nil)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Review restored", r)
}
