package app

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"nexaride-backend/internal/auth"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/response"
)

func (a *App) routes(authSvc *auth.Service) *gin.Engine {
	if a.cfg.IsProduction() {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	r.Use(gin.Recovery(), gin.Logger(), middleware.BodyLimit(1<<20))
	// Trust no proxy headers by default; set the real proxy CIDRs (e.g. Nginx) in production
	// so ClientIP() — used for rate limiting — cannot be spoofed via X-Forwarded-For.
	_ = r.SetTrustedProxies(nil)

	r.NoRoute(func(c *gin.Context) { response.Error(c, apperror.NotFound("Route not found")) })

	// Health endpoints (PRD §27.3).
	r.GET("/health", func(c *gin.Context) { response.OK(c, "ok", nil) })
	r.GET("/ready", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		if err := a.db.Ping(ctx); err != nil {
			response.Error(c, apperror.New(http.StatusServiceUnavailable, "Database unavailable"))
			return
		}
		response.OK(c, "ready", nil)
	})

	api := r.Group("/api/v1")
	requireAuth := middleware.RequireAuth(authSvc)
	auth.NewHandler(authSvc).RegisterRoutes(api, requireAuth)

	// Later modules protect routes like:
	//   api.POST("/vehicles", requireAuth, middleware.RequireVerifiedEmail(),
	//            middleware.RequireRoles(middleware.RoleProvider, middleware.RoleAdmin), h.create)

	return r
}
