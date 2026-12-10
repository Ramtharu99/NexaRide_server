// Package favorites lets customers save vehicles for later (PRD §17).
package favorites

import (
	"context"
	"errors"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/internal/availability"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/pagination"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/storage"
	"nexaride-backend/pkg/validator"
)

var errVehicleNotFound = apperror.NotFound("Vehicle not found")

type Favorite struct {
	VehicleID   string    `json:"vehicle_id"`
	Name        string    `json:"name"`
	Brand       string    `json:"brand"`
	Model       string    `json:"model"`
	Category    string    `json:"category"`
	PricePerDay int       `json:"price_per_day"`
	City        string    `json:"city"`
	RatingAvg   float64   `json:"rating_avg"`
	RatingCount int       `json:"rating_count"`
	ImageURL    *string   `json:"image_url"`
	Available   bool      `json:"available"` // false when the listing is no longer published
	SavedAt     time.Time `json:"saved_at"`
}

type Service struct {
	db    *pgxpool.Pool
	store storage.Storage
}

func NewService(db *pgxpool.Pool, store storage.Storage) *Service {
	return &Service{db: db, store: store}
}

// List returns the caller's favorites only (PRD §17 "users can only access their own").
func (s *Service) List(ctx context.Context, p *middleware.Principal, pp pagination.Params) (pagination.Page[Favorite], error) {
	pp.Normalize()
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM favorites f JOIN vehicles v ON v.id = f.vehicle_id
		WHERE f.user_id = $1 AND v.deleted_at IS NULL`, p.UserID).Scan(&total); err != nil {
		return pagination.Page[Favorite]{}, err
	}
	rows, err := s.db.Query(ctx, `
		SELECT v.id, v.name, v.brand, v.model, c.name, v.price_per_day, v.city, v.rating_avg, v.rating_count,
		       (SELECT vi.storage_key FROM vehicle_images vi WHERE vi.vehicle_id = v.id ORDER BY vi.is_primary DESC, vi.sort_order LIMIT 1),
		       (`+availability.PublishedSQL+`), f.created_at
		FROM favorites f
		JOIN vehicles v ON v.id = f.vehicle_id
		JOIN vehicle_categories c ON c.id = v.category_id
		JOIN provider_profiles pp ON pp.user_id = v.provider_id
		JOIN users pu ON pu.id = v.provider_id
		WHERE f.user_id = $1 AND v.deleted_at IS NULL
		ORDER BY f.created_at DESC LIMIT $2 OFFSET $3`, p.UserID, pp.Limit(), pp.Offset())
	if err != nil {
		return pagination.Page[Favorite]{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Favorite, error) {
		var f Favorite
		var key *string
		err := r.Scan(&f.VehicleID, &f.Name, &f.Brand, &f.Model, &f.Category, &f.PricePerDay, &f.City, &f.RatingAvg,
			&f.RatingCount, &key, &f.Available, &f.SavedAt)
		if key != nil {
			u := s.store.PublicURL(*key)
			f.ImageURL = &u
		}
		return f, err
	})
	return pagination.NewPage(items, pp, total), err
}

// Add saves a published vehicle. Saving it again is a no-op (no duplicates).
func (s *Service) Add(ctx context.Context, p *middleware.Principal, vehicleID string) (created bool, err error) {
	var published bool
	err = s.db.QueryRow(ctx, `SELECT `+availability.PublishedSQL+` FROM vehicles v
		JOIN provider_profiles pp ON pp.user_id = v.provider_id JOIN users pu ON pu.id = v.provider_id
		WHERE v.id = $1 AND v.deleted_at IS NULL`, vehicleID).Scan(&published)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !published) {
		return false, errVehicleNotFound
	}
	if err != nil {
		return false, err
	}
	tag, err := s.db.Exec(ctx, `INSERT INTO favorites (user_id, vehicle_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, p.UserID, vehicleID)
	return tag.RowsAffected() == 1, err
}

func (s *Service) Remove(ctx context.Context, p *middleware.Principal, vehicleID string) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM favorites WHERE user_id = $1 AND vehicle_id = $2`, p.UserID, vehicleID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperror.NotFound("This vehicle is not in your favorites")
	}
	return nil
}

// ---------------------------------------------------------------- HTTP

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) RegisterRoutes(authed *gin.RouterGroup) {
	authed.GET("/favorites", h.list)
	authed.POST("/favorites/:vehicleId", h.add)
	authed.DELETE("/favorites/:vehicleId", h.remove)
}

func vehicleID(c *gin.Context) (string, bool) {
	id := c.Param("vehicleId")
	if !validator.IsUUID(id) {
		response.Error(c, errVehicleNotFound)
		return "", false
	}
	return id, true
}

func (h *Handler) list(c *gin.Context) {
	var pp pagination.Params
	if err := validator.BindQuery(c, &pp); err != nil {
		response.Error(c, err)
		return
	}
	page, err := h.svc.List(c.Request.Context(), middleware.CurrentPrincipal(c), pp)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Favorites", page)
}

func (h *Handler) add(c *gin.Context) {
	id, ok := vehicleID(c)
	if !ok {
		return
	}
	created, err := h.svc.Add(c.Request.Context(), middleware.CurrentPrincipal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	if created {
		response.Created(c, "Added to favorites", gin.H{"vehicle_id": id})
		return
	}
	response.OK(c, "Already in favorites", gin.H{"vehicle_id": id})
}

func (h *Handler) remove(c *gin.Context) {
	id, ok := vehicleID(c)
	if !ok {
		return
	}
	if err := h.svc.Remove(c.Request.Context(), middleware.CurrentPrincipal(c), id); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Removed from favorites", nil)
}
