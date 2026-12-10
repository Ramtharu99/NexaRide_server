// Package categories manages vehicle categories (PRD §8.1). Admins can add,
// edit, deactivate or delete categories at runtime, without a deployment.
package categories

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/pkg/apperror"
)

type Category struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Slug        string    `json:"slug"`
	Description *string   `json:"description"`
	SortOrder   int       `json:"sort_order"`
	IsActive    bool      `json:"is_active"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type CreateRequest struct {
	Name        string  `json:"name" binding:"required,min=2,max=60"`
	Slug        string  `json:"slug" binding:"omitempty,min=2,max=60"`
	Description *string `json:"description" binding:"omitempty,max=500"`
	SortOrder   int     `json:"sort_order" binding:"min=0,max=10000"`
}

type UpdateRequest struct {
	Name        *string `json:"name" binding:"omitempty,min=2,max=60"`
	Slug        *string `json:"slug" binding:"omitempty,min=2,max=60"`
	Description *string `json:"description" binding:"omitempty,max=500"`
	SortOrder   *int    `json:"sort_order" binding:"omitempty,min=0,max=10000"`
	IsActive    *bool   `json:"is_active"`
}

var (
	errNotFound  = apperror.NotFound("Category not found")
	errSlugTaken = apperror.Conflict("A category with this slug already exists")
	nonSlug      = regexp.MustCompile(`[^a-z0-9]+`)
)

func slugify(s string) string {
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "-"), "-")
}

type Service struct{ db *pgxpool.Pool }

func NewService(db *pgxpool.Pool) *Service { return &Service{db: db} }

const columns = `id, name, slug, description, sort_order, is_active, created_at, updated_at`

func scan(row pgx.Row) (*Category, error) {
	var c Category
	err := row.Scan(&c.ID, &c.Name, &c.Slug, &c.Description, &c.SortOrder, &c.IsActive, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	return &c, err
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// List returns categories ordered for display; inactive ones only for admins.
func (s *Service) List(ctx context.Context, includeInactive bool) ([]Category, error) {
	rows, err := s.db.Query(ctx, `SELECT `+columns+` FROM vehicle_categories
		WHERE is_active OR $1 ORDER BY sort_order, name`, includeInactive)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Category, error) {
		c, err := scan(r)
		if err != nil {
			return Category{}, err
		}
		return *c, nil
	})
}

// Get looks a category up by ID or slug.
func (s *Service) Get(ctx context.Context, idOrSlug string, includeInactive bool) (*Category, error) {
	c, err := scan(s.db.QueryRow(ctx, `SELECT `+columns+` FROM vehicle_categories
		WHERE (id::text = $1 OR slug = $1) AND (is_active OR $2)`, idOrSlug, includeInactive))
	return c, err
}

func (s *Service) Create(ctx context.Context, req CreateRequest) (*Category, error) {
	slug := slugify(req.Slug)
	if slug == "" {
		slug = slugify(req.Name)
	}
	if slug == "" {
		return nil, apperror.Validation(map[string][]string{"slug": {"Is invalid"}})
	}
	c, err := scan(s.db.QueryRow(ctx, `
		INSERT INTO vehicle_categories (name, slug, description, sort_order)
		VALUES ($1, $2, $3, $4) RETURNING `+columns,
		strings.TrimSpace(req.Name), slug, req.Description, req.SortOrder))
	if isUnique(err) {
		return nil, errSlugTaken
	}
	return c, err
}

func (s *Service) Update(ctx context.Context, id string, req UpdateRequest) (*Category, error) {
	var slug *string
	if req.Slug != nil {
		v := slugify(*req.Slug)
		if v == "" {
			return nil, apperror.Validation(map[string][]string{"slug": {"Is invalid"}})
		}
		slug = &v
	}
	if req.Name != nil {
		v := strings.TrimSpace(*req.Name)
		req.Name = &v
	}
	c, err := scan(s.db.QueryRow(ctx, `
		UPDATE vehicle_categories SET
			name        = COALESCE($2, name),
			slug        = COALESCE($3, slug),
			description = COALESCE($4, description),
			sort_order  = COALESCE($5, sort_order),
			is_active   = COALESCE($6, is_active),
			updated_at  = now()
		WHERE id = $1 RETURNING `+columns,
		id, req.Name, slug, req.Description, req.SortOrder, req.IsActive))
	if isUnique(err) {
		return nil, errSlugTaken
	}
	return c, err
}

// Delete removes an unused category. Categories referenced by vehicles must be
// deactivated instead, so existing listings keep their category.
func (s *Service) Delete(ctx context.Context, id string) error {
	var inUse bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM vehicles WHERE category_id = $1)`, id).Scan(&inUse); err != nil {
		return err
	}
	if inUse {
		return apperror.Conflict("Category is used by vehicles; deactivate it instead (is_active: false)")
	}
	tag, err := s.db.Exec(ctx, `DELETE FROM vehicle_categories WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errNotFound
	}
	return nil
}
