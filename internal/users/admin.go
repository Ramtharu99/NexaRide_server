// Package users holds account administration (PRD §19.2, §21.12):
// list, search, view and change the status of user accounts.
package users

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/pagination"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/validator"
)

type User struct {
	ID             string     `json:"id"`
	FullName       string     `json:"full_name"`
	Email          *string    `json:"email"`
	Phone          *string    `json:"phone"`
	Role           string     `json:"role"`
	Status         string     `json:"status"`
	AuthProvider   string     `json:"auth_provider"`
	EmailVerified  bool       `json:"email_verified"`
	ProviderStatus *string    `json:"provider_status"` // provider application status, if any
	ActiveSessions int        `json:"active_sessions"`
	LastActiveAt   *time.Time `json:"last_active_at"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

type ListQuery struct {
	Q      string `form:"q" json:"q" binding:"omitempty,max=100"` // name or email contains
	Role   string `form:"role" json:"role" binding:"omitempty,oneof=customer provider admin"`
	Status string `form:"status" json:"status" binding:"omitempty,oneof=active pending_verification suspended deactivated deletion_requested"`
	pagination.Params
}

type StatusRequest struct {
	Status string  `json:"status" binding:"required,oneof=active suspended deactivated"`
	Reason *string `json:"reason" binding:"omitempty,max=500"`
}

var errNotFound = apperror.NotFound("User not found")

type Service struct{ db *pgxpool.Pool }

func NewService(db *pgxpool.Pool) *Service { return &Service{db: db} }

const selectUser = `
	SELECT u.id, u.full_name, u.email, u.phone, u.role, u.status, u.auth_provider,
	       u.email_verified_at IS NOT NULL, pp.status,
	       (SELECT count(*) FROM user_sessions s WHERE s.user_id = u.id AND s.revoked_at IS NULL AND s.expires_at > now()),
	       (SELECT max(s.last_used_at) FROM user_sessions s WHERE s.user_id = u.id),
	       u.created_at, u.updated_at
	FROM users u
	LEFT JOIN provider_profiles pp ON pp.user_id = u.id`

func scan(row pgx.Row) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.FullName, &u.Email, &u.Phone, &u.Role, &u.Status, &u.AuthProvider,
		&u.EmailVerified, &u.ProviderStatus, &u.ActiveSessions, &u.LastActiveAt, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, errNotFound
	}
	return u, err
}

func (s *Service) List(ctx context.Context, q ListQuery) (pagination.Page[User], error) {
	q.Normalize()
	where := `WHERE u.deleted_at IS NULL
		AND ($1 = '' OR u.full_name ILIKE '%' || $1 || '%' OR u.email ILIKE '%' || $1 || '%')
		AND ($2 = '' OR u.role = $2) AND ($3 = '' OR u.status = $3)`
	search := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSpace(q.Q))

	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM users u `+where, search, q.Role, q.Status).Scan(&total); err != nil {
		return pagination.Page[User]{}, err
	}
	rows, err := s.db.Query(ctx, selectUser+` `+where+` ORDER BY u.created_at DESC, u.id LIMIT $4 OFFSET $5`,
		search, q.Role, q.Status, q.Limit(), q.Offset())
	if err != nil {
		return pagination.Page[User]{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (User, error) { return scan(r) })
	return pagination.NewPage(items, q.Params, total), err
}

func (s *Service) Get(ctx context.Context, id string) (User, error) {
	return scan(s.db.QueryRow(ctx, selectUser+` WHERE u.id = $1 AND u.deleted_at IS NULL`, id))
}

// SetStatus suspends, deactivates or reactivates an account (PRD §6.3, §19.2).
// Suspending or deactivating signs the user out of every device immediately.
func (s *Service) SetStatus(ctx context.Context, admin *middleware.Principal, id string, req StatusRequest) (User, error) {
	if id == admin.UserID {
		return User{}, apperror.Forbidden("You cannot change the status of your own account")
	}
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		var current string
		err := tx.QueryRow(ctx, `SELECT status FROM users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, id).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		if req.Status == "active" && current == "pending_verification" {
			return apperror.Conflict("This account has not verified its email yet")
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET status = $2, updated_at = now() WHERE id = $1`, id, req.Status); err != nil {
			return err
		}
		if req.Status != "active" {
			_, err = tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = now(), revoked_reason = $2
				WHERE user_id = $1 AND revoked_at IS NULL`, id, "account_"+req.Status)
		}
		return err
	})
	if err != nil {
		return User{}, err
	}
	return s.Get(ctx, id)
}

// ---- HTTP ----

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) RegisterAdminRoutes(admin *gin.RouterGroup) {
	admin.GET("/users", h.list)
	admin.GET("/users/:id", h.get)
	admin.PATCH("/users/:id/status", h.setStatus)
}

func (h *Handler) list(c *gin.Context) {
	var q ListQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	page, err := h.svc.List(c.Request.Context(), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Users", page)
}

func (h *Handler) get(c *gin.Context) {
	if !validator.IsUUID(c.Param("id")) {
		response.Error(c, errNotFound)
		return
	}
	u, err := h.svc.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "User", u)
}

func (h *Handler) setStatus(c *gin.Context) {
	if !validator.IsUUID(c.Param("id")) {
		response.Error(c, errNotFound)
		return
	}
	var req StatusRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	u, err := h.svc.SetStatus(c.Request.Context(), middleware.CurrentPrincipal(c), c.Param("id"), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "User status updated to "+req.Status, u)
}
