// Package admin provides the admin dashboard and audit logging (PRD §19.1, §19.6).
package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/validator"
)

// auditTargets maps the first path segment of a route to the table holding
// the entity, so before/after snapshots can be stored with each action.
var auditTargets = map[string]struct{ table, key string }{
	"users":         {"users", "id"},
	"providers":     {"provider_profiles", "user_id"},
	"vehicles":      {"vehicles", "id"},
	"categories":    {"vehicle_categories", "id"},
	"bookings":      {"bookings", "id"},
	"payments":      {"payments", "id"},
	"refunds":       {"refunds", "id"},
	"reviews":       {"reviews", "id"},
	"support":       {"support_tickets", "id"},
	"announcements": {"announcements", "id"},
}

const maxAuditBody = 64 << 10

// Auditor records administrative actions.
type Auditor struct{ db *pgxpool.Pool }

func NewAuditor(db *pgxpool.Pool) *Auditor { return &Auditor{db: db} }

type captureWriter struct {
	gin.ResponseWriter
	buf bytes.Buffer
}

func (w *captureWriter) Write(b []byte) (int, error) {
	if w.buf.Len() < maxAuditBody {
		w.buf.Write(b[:min(len(b), maxAuditBody-w.buf.Len())])
	}
	return w.ResponseWriter.Write(b)
}

// Middleware audits every successful state-changing request made by an
// administrator. Mount it after the auth middleware.
func (a *Auditor) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		p := middleware.CurrentPrincipal(c)
		if p == nil || p.Role != middleware.RoleAdmin || c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead {
			c.Next()
			return
		}

		entityType, table, key := target(c.FullPath())
		entityID := c.Param("id")
		if entityID == "" {
			entityID = c.Param("vehicleId")
		}
		if !validator.IsUUID(entityID) {
			entityID = ""
		}
		before := a.snapshot(c.Request.Context(), table, key, entityID)
		reqBody := readBody(c)

		w := &captureWriter{ResponseWriter: c.Writer}
		c.Writer = w
		c.Next()

		status := c.Writer.Status()
		if status >= 400 {
			return
		}
		var after json.RawMessage
		if entityID == "" { // creations: take the new ID from the response
			var resp struct {
				Data json.RawMessage `json:"data"`
			}
			if json.Unmarshal(w.buf.Bytes(), &resp) == nil && len(resp.Data) > 0 && resp.Data[0] == '{' {
				var idOnly struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(resp.Data, &idOnly)
				entityID = idOnly.ID
				after = resp.Data
			}
		}
		if after == nil {
			after = a.snapshot(context.WithoutCancel(c.Request.Context()), table, key, entityID)
		}

		ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 5*time.Second)
		defer cancel()
		_, err := a.db.Exec(ctx, `INSERT INTO audit_logs (actor_id, actor_role, action, entity_type, entity_id, before, after,
			request, status_code, ip_address, user_agent) VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), $6, $7, $8, $9, $10, $11)`,
			p.UserID, p.Role, c.Request.Method+" "+strings.TrimPrefix(c.FullPath(), "/api/v1"), entityType, entityID,
			nullJSON(before), nullJSON(after), nullJSON(reqBody), status, c.ClientIP(), truncate(c.Request.UserAgent(), 512))
		if err != nil {
			slog.ErrorContext(ctx, "audit log not written", "action", c.FullPath(), "error", err)
		}
	}
}

// target returns the entity type and table for a route like /api/v1/admin/vehicles/:id/approve.
func target(fullPath string) (entityType, table, key string) {
	path := strings.TrimPrefix(fullPath, "/api/v1/")
	path = strings.TrimPrefix(path, "admin/")
	seg, _, _ := strings.Cut(path, "/")
	if t, ok := auditTargets[seg]; ok {
		return seg, t.table, t.key
	}
	return seg, "", ""
}

func (a *Auditor) snapshot(ctx context.Context, table, key, id string) json.RawMessage {
	if table == "" || id == "" {
		return nil
	}
	var out json.RawMessage
	// table and key come from the fixed auditTargets map, never from input.
	err := a.db.QueryRow(ctx, `SELECT to_jsonb(t) FROM `+table+` t WHERE t.`+key+`::text = $1`, id).Scan(&out)
	if err != nil {
		return nil
	}
	return out
}

// readBody returns the JSON request body with secrets removed, and restores it for the handler.
func readBody(c *gin.Context) json.RawMessage {
	if !strings.HasPrefix(c.ContentType(), "application/json") || c.Request.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, maxAuditBody+1))
	c.Request.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), c.Request.Body))
	if err != nil || len(raw) > maxAuditBody {
		return nil
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	out, _ := json.Marshal(redact(v))
	return out
}

func redact(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "password") || strings.Contains(lk, "token") || strings.Contains(lk, "secret") {
				t[k] = "[redacted]"
			} else {
				t[k] = redact(val)
			}
		}
	case []any:
		for i := range t {
			t[i] = redact(t[i])
		}
	}
	return v
}

func nullJSON(b json.RawMessage) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
