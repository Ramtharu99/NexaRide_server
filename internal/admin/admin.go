package admin

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/internal/availability"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/pagination"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/validator"
)

type Service struct{ db *pgxpool.Pool }

func NewService(db *pgxpool.Pool) *Service { return &Service{db: db} }

// ---------------------------------------------------------------- dashboard (PRD §19.1)

type DashboardQuery struct {
	From string `form:"from" json:"from"` // YYYY-MM-DD; limits bookings and money figures by creation date
	To   string `form:"to" json:"to"`     // YYYY-MM-DD inclusive
}

type Dashboard struct {
	Period struct {
		From *string `json:"from"`
		To   *string `json:"to"`
	} `json:"period"`
	Users struct {
		Customers int `json:"customers"`
		Providers int `json:"providers"`
		Suspended int `json:"suspended"`
	} `json:"users"`
	Vehicles struct {
		Total            int `json:"total"`
		Published        int `json:"published"`
		PendingApprovals int `json:"pending_approvals"`
		PendingProviders int `json:"pending_provider_verifications"`
	} `json:"vehicles"`
	Bookings struct {
		Total           int `json:"total"`
		PendingRequests int `json:"pending_requests"`
		AwaitingPayment int `json:"awaiting_payment"`
		Upcoming        int `json:"upcoming_confirmed"`
		Active          int `json:"active"`
		Completed       int `json:"completed"`
		Cancelled       int `json:"cancelled"`
	} `json:"bookings"`
	Payments struct {
		Volume          int `json:"payment_volume"` // verified payments, NPR
		RefundVolume    int `json:"refund_volume"`  // completed refunds, NPR
		NetVolume       int `json:"net_volume"`
		PlatformFees    int `json:"platform_fees"` // service fees of paid bookings
		SuccessfulCount int `json:"successful_count"`
		FailedCount     int `json:"failed_count"`
		PendingRefunds  int `json:"pending_refunds"`
	} `json:"payments"`
	Support struct {
		OpenTickets int `json:"open_tickets"`
	} `json:"support"`
	Currency string `json:"currency"`
}

func dateRange(from, to string) (*time.Time, *time.Time, error) {
	fields := map[string][]string{}
	var f, t *time.Time
	if from != "" {
		d, err := availability.ParseDate(from)
		if err != nil {
			fields["from"] = []string{"Must be a date in YYYY-MM-DD format"}
		}
		f = &d
	}
	if to != "" {
		d, err := availability.ParseDate(to)
		if err != nil {
			fields["to"] = []string{"Must be a date in YYYY-MM-DD format"}
		}
		d = d.AddDate(0, 0, 1)
		t = &d
	}
	if len(fields) > 0 {
		return nil, nil, apperror.Validation(fields)
	}
	return f, t, nil
}

func (s *Service) Dashboard(ctx context.Context, q DashboardQuery) (*Dashboard, error) {
	from, to, err := dateRange(q.From, q.To)
	if err != nil {
		return nil, err
	}
	d := &Dashboard{Currency: "NPR"}
	if q.From != "" {
		d.Period.From = &q.From
	}
	if q.To != "" {
		d.Period.To = &q.To
	}
	inRange := `($1::timestamptz IS NULL OR %s >= $1) AND ($2::timestamptz IS NULL OR %s < $2)`
	rng := func(col string) string { return strings.ReplaceAll(inRange, "%s", col) }

	err = s.db.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM users WHERE role = 'customer' AND deleted_at IS NULL),
			(SELECT count(*) FROM users WHERE role = 'provider' AND deleted_at IS NULL),
			(SELECT count(*) FROM users WHERE status = 'suspended' AND deleted_at IS NULL),
			(SELECT count(*) FROM vehicles WHERE deleted_at IS NULL),
			(SELECT count(*) FROM vehicles v JOIN provider_profiles pp ON pp.user_id = v.provider_id
				JOIN users pu ON pu.id = v.provider_id WHERE `+availability.PublishedSQL+`),
			(SELECT count(*) FROM vehicles WHERE status = 'pending_approval' AND deleted_at IS NULL),
			(SELECT count(*) FROM provider_profiles WHERE status IN ('pending', 'under_review')),
			(SELECT count(*) FROM support_tickets WHERE status IN ('open', 'in_progress')),
			(SELECT count(*) FROM refunds WHERE status IN ('requested', 'approved'))`).
		Scan(&d.Users.Customers, &d.Users.Providers, &d.Users.Suspended, &d.Vehicles.Total, &d.Vehicles.Published,
			&d.Vehicles.PendingApprovals, &d.Vehicles.PendingProviders, &d.Support.OpenTickets, &d.Payments.PendingRefunds)
	if err != nil {
		return nil, err
	}
	err = s.db.QueryRow(ctx, `
		SELECT count(*),
			count(*) FILTER (WHERE status = 'pending'),
			count(*) FILTER (WHERE status = 'awaiting_payment'),
			count(*) FILTER (WHERE status = 'confirmed'),
			count(*) FILTER (WHERE status = 'active'),
			count(*) FILTER (WHERE status = 'completed'),
			count(*) FILTER (WHERE status = 'cancelled'),
			COALESCE(sum(service_fee) FILTER (WHERE payment_status IN ('paid', 'partially_refunded') AND status <> 'cancelled'), 0)
		FROM bookings WHERE `+rng("created_at"), from, to).
		Scan(&d.Bookings.Total, &d.Bookings.PendingRequests, &d.Bookings.AwaitingPayment, &d.Bookings.Upcoming,
			&d.Bookings.Active, &d.Bookings.Completed, &d.Bookings.Cancelled, &d.Payments.PlatformFees)
	if err != nil {
		return nil, err
	}
	err = s.db.QueryRow(ctx, `
		SELECT COALESCE(sum(amount) FILTER (WHERE status IN ('successful', 'refunded', 'partially_refunded')), 0),
			count(*) FILTER (WHERE status IN ('successful', 'refunded', 'partially_refunded')),
			count(*) FILTER (WHERE status = 'failed'),
			(SELECT COALESCE(sum(amount), 0) FROM refunds WHERE status = 'completed' AND `+rng("completed_at")+`)
		FROM payments WHERE `+rng("created_at"), from, to).
		Scan(&d.Payments.Volume, &d.Payments.SuccessfulCount, &d.Payments.FailedCount, &d.Payments.RefundVolume)
	d.Payments.NetVolume = d.Payments.Volume - d.Payments.RefundVolume
	return d, err
}

// ---------------------------------------------------------------- audit logs (PRD §19.6)

type AuditQuery struct {
	ActorID    string `form:"actor_id" json:"actor_id" binding:"omitempty,uuid"`
	EntityType string `form:"entity_type" json:"entity_type" binding:"omitempty,max=50"`
	EntityID   string `form:"entity_id" json:"entity_id" binding:"omitempty,max=64"`
	Action     string `form:"action" json:"action" binding:"omitempty,max=100"` // substring, e.g. "approve"
	From       string `form:"from" json:"from"`
	To         string `form:"to" json:"to"`
	pagination.Params
}

type AuditLog struct {
	ID         string          `json:"id"`
	ActorID    *string         `json:"actor_id"`
	ActorName  *string         `json:"actor_name"`
	ActorRole  *string         `json:"actor_role"`
	Action     string          `json:"action"`
	EntityType *string         `json:"entity_type"`
	EntityID   *string         `json:"entity_id"`
	Before     json.RawMessage `json:"before"`
	After      json.RawMessage `json:"after"`
	Request    json.RawMessage `json:"request"`
	StatusCode int             `json:"status_code"`
	IPAddress  *string         `json:"ip_address"`
	UserAgent  *string         `json:"user_agent"`
	CreatedAt  time.Time       `json:"created_at"`
}

func (s *Service) AuditLogs(ctx context.Context, q AuditQuery) (pagination.Page[AuditLog], error) {
	q.Normalize()
	from, to, err := dateRange(q.From, q.To)
	if err != nil {
		return pagination.Page[AuditLog]{}, err
	}
	where := ` WHERE ($1 = '' OR a.actor_id::text = $1) AND ($2 = '' OR a.entity_type = $2) AND ($3 = '' OR a.entity_id = $3)
		AND ($4 = '' OR a.action ILIKE '%' || $4 || '%')
		AND ($5::timestamptz IS NULL OR a.created_at >= $5) AND ($6::timestamptz IS NULL OR a.created_at < $6)`
	action := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q.Action)
	args := []any{q.ActorID, q.EntityType, q.EntityID, action, from, to}
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM audit_logs a`+where, args...).Scan(&total); err != nil {
		return pagination.Page[AuditLog]{}, err
	}
	rows, err := s.db.Query(ctx, `SELECT a.id, a.actor_id::text, u.full_name, a.actor_role, a.action, a.entity_type, a.entity_id,
			a.before, a.after, a.request, a.status_code, a.ip_address, a.user_agent, a.created_at
		FROM audit_logs a LEFT JOIN users u ON u.id = a.actor_id`+where+
		` ORDER BY a.created_at DESC, a.id LIMIT $7 OFFSET $8`, append(args, q.Limit(), q.Offset())...)
	if err != nil {
		return pagination.Page[AuditLog]{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (AuditLog, error) {
		var l AuditLog
		return l, r.Scan(&l.ID, &l.ActorID, &l.ActorName, &l.ActorRole, &l.Action, &l.EntityType, &l.EntityID,
			&l.Before, &l.After, &l.Request, &l.StatusCode, &l.IPAddress, &l.UserAgent, &l.CreatedAt)
	})
	return pagination.NewPage(items, q.Params, total), err
}

// ---------------------------------------------------------------- HTTP

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) RegisterRoutes(admin *gin.RouterGroup) {
	admin.GET("/dashboard", h.dashboard)
	admin.GET("/audit-logs", h.auditLogs)
}

func (h *Handler) dashboard(c *gin.Context) {
	var q DashboardQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	d, err := h.svc.Dashboard(c.Request.Context(), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Admin dashboard", d)
}

func (h *Handler) auditLogs(c *gin.Context) {
	var q AuditQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	page, err := h.svc.AuditLogs(c.Request.Context(), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Audit logs", page)
}
