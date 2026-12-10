package app

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	adminpkg "nexaride-backend/internal/admin"
	"nexaride-backend/internal/auth"
	"nexaride-backend/internal/availability"
	"nexaride-backend/internal/bookings"
	"nexaride-backend/internal/categories"
	"nexaride-backend/internal/favorites"
	"nexaride-backend/internal/notifications"
	"nexaride-backend/internal/payments"
	"nexaride-backend/internal/providers"
	"nexaride-backend/internal/reviews"
	"nexaride-backend/internal/support"
	"nexaride-backend/internal/users"
	"nexaride-backend/internal/vehicles"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/storage"
)

func (a *App) routes(authSvc *auth.Service, store *storage.Local, svc services) *gin.Engine {
	if a.cfg.IsProduction() {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	r.Use(gin.Recovery(), gin.Logger(), middleware.DefaultBodyLimit(1<<20))
	// Trust no proxy headers by default; set the real proxy CIDRs (e.g. Nginx) in production
	// so ClientIP() — used for rate limiting — cannot be spoofed via X-Forwarded-For.
	_ = r.SetTrustedProxies(nil)
	// Behind a platform proxy that overwrites a client-IP header (Railway: X-Real-IP),
	// read the client IP from that header instead. Only set this when the app is
	// reachable solely through that proxy, otherwise the header can be forged.
	if a.cfg.ClientIPHeader != "" {
		r.TrustedPlatform = a.cfg.ClientIPHeader
	}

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

	// Public vehicle images. Private documents are never served from here.
	r.Static("/media", store.PublicDir())

	api := r.Group("/api/v1")
	requireAuth := middleware.RequireAuth(authSvc)
	auth.NewHandler(authSvc).RegisterRoutes(api, requireAuth)

	// Access levels (PRD §5.7 RBAC).
	signedIn := api.Group("", requireAuth)                    // any valid session
	public := api.Group("", middleware.OptionalAuth(authSvc)) // guests can browse (PRD §32)
	authed := api.Group("", requireAuth, middleware.RequireVerifiedEmail())
	provider := api.Group("", requireAuth, middleware.RequireVerifiedEmail(),
		middleware.RequireRoles(middleware.RoleProvider, middleware.RoleAdmin))
	admin := api.Group("/admin", requireAuth, middleware.RequireRoles(middleware.RoleAdmin))

	// Audit every change an administrator makes (PRD §19.6), including admin
	// actions on provider routes (e.g. creating a listing for a provider).
	auditor := adminpkg.NewAuditor(a.db)
	provider.Use(auditor.Middleware())
	admin.Use(auditor.Middleware())

	categories.NewHandler(categories.NewService(a.db)).RegisterRoutes(public, admin)
	providers.NewHandler(providers.NewService(a.db)).RegisterRoutes(authed, admin)
	vehicles.NewHandler(vehicles.NewService(a.db, store)).RegisterRoutes(public, provider, admin)
	availability.NewHandler(availability.NewService(a.db)).RegisterRoutes(public, provider)
	users.NewHandler(users.NewService(a.db)).RegisterAdminRoutes(admin)
	users.NewProfileHandler(users.NewProfileService(a.db, store)).RegisterRoutes(signedIn)

	bookings.NewHandler(svc.bookings).RegisterRoutes(public, authed, provider, admin)
	callbackLimit := middleware.NewRateLimiter(120, time.Minute).Middleware()
	payments.NewHandler(svc.payments).RegisterRoutes(api, authed, admin, callbackLimit)
	notifications.NewHandler(svc.notifications).RegisterRoutes(signedIn, admin)
	reviews.NewHandler(reviews.NewService(a.db)).RegisterRoutes(public, authed, admin)
	favorites.NewHandler(favorites.NewService(a.db, store)).RegisterRoutes(authed)
	support.NewHandler(support.NewService(a.db, store)).RegisterRoutes(authed, admin)
	adminpkg.NewHandler(adminpkg.NewService(a.db)).RegisterRoutes(admin)

	return r
}
