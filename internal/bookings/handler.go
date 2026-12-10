package bookings

import (
	"context"

	"github.com/gin-gonic/gin"

	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/validator"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterRoutes mounts PRD §21.7, the provider dashboard (§21.3) and admin
// booking management (§19.4). Customers and providers share /bookings/:id;
// access is decided per booking.
func (h *Handler) RegisterRoutes(public, authed, provider, admin *gin.RouterGroup) {
	public.POST("/bookings/quote", h.quote)

	authed.POST("/bookings", h.create)
	authed.GET("/bookings", h.listMine)
	authed.GET("/bookings/:id", h.get)
	authed.POST("/bookings/:id/cancel", h.cancel)

	provider.POST("/bookings/:id/accept", h.action(h.svc.Accept, "Booking accepted; waiting for the customer's payment"))
	provider.POST("/bookings/:id/reject", h.reject)
	provider.POST("/bookings/:id/start", h.action(h.svc.Start, "Rental started"))
	provider.POST("/bookings/:id/complete", h.action(h.svc.Complete, "Rental completed"))
	provider.GET("/providers/me/bookings", h.listProvider)
	provider.GET("/providers/me/dashboard", h.dashboard)

	admin.GET("/bookings", h.adminList)
	admin.GET("/bookings/:id", h.adminGet)
	admin.POST("/bookings/:id/cancel", h.cancel)
}

func bookingID(c *gin.Context) (string, bool) {
	id := c.Param("id")
	if !validator.IsUUID(id) {
		response.Error(c, errNotFound)
		return "", false
	}
	return id, true
}

func (h *Handler) quote(c *gin.Context) {
	var req QuoteRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	q, err := h.svc.Quote(c.Request.Context(), middleware.CurrentPrincipal(c), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Rental quotation", q)
}

func (h *Handler) create(c *gin.Context) {
	var req CreateRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	b, err := h.svc.Create(c.Request.Context(), middleware.CurrentPrincipal(c), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Booking request sent to the provider", b)
}

func (h *Handler) get(c *gin.Context) {
	id, ok := bookingID(c)
	if !ok {
		return
	}
	b, err := h.svc.Get(c.Request.Context(), middleware.CurrentPrincipal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Booking", b)
}

func (h *Handler) listMine(c *gin.Context) {
	var q ListQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	page, err := h.svc.ListMine(c.Request.Context(), middleware.CurrentPrincipal(c), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Bookings", page)
}

func (h *Handler) listProvider(c *gin.Context) {
	var q ListQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	page, err := h.svc.ListProvider(c.Request.Context(), middleware.CurrentPrincipal(c), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Bookings for your vehicles", page)
}

func (h *Handler) dashboard(c *gin.Context) {
	d, err := h.svc.ProviderDashboard(c.Request.Context(), middleware.CurrentPrincipal(c))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Provider dashboard", d)
}

func (h *Handler) action(fn func(context.Context, *middleware.Principal, string) (*Booking, error), msg string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := bookingID(c)
		if !ok {
			return
		}
		b, err := fn(c.Request.Context(), middleware.CurrentPrincipal(c), id)
		if err != nil {
			response.Error(c, err)
			return
		}
		response.OK(c, msg, b)
	}
}

// bindReason accepts an empty body as "no reason".
func bindReason(c *gin.Context) (ReasonRequest, bool) {
	var req ReasonRequest
	if c.Request.ContentLength != 0 {
		if err := validator.BindJSON(c, &req); err != nil {
			response.Error(c, err)
			return req, false
		}
	}
	return req, true
}

func (h *Handler) reject(c *gin.Context) {
	id, ok := bookingID(c)
	if !ok {
		return
	}
	req, ok := bindReason(c)
	if !ok {
		return
	}
	b, err := h.svc.Reject(c.Request.Context(), middleware.CurrentPrincipal(c), id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Booking request rejected", b)
}

func (h *Handler) cancel(c *gin.Context) {
	id, ok := bookingID(c)
	if !ok {
		return
	}
	req, ok := bindReason(c)
	if !ok {
		return
	}
	b, err := h.svc.Cancel(c.Request.Context(), middleware.CurrentPrincipal(c), id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Booking cancelled", b)
}

func (h *Handler) adminList(c *gin.Context) {
	var q AdminListQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	page, err := h.svc.AdminList(c.Request.Context(), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Bookings", page)
}

func (h *Handler) adminGet(c *gin.Context) {
	id, ok := bookingID(c)
	if !ok {
		return
	}
	b, err := h.svc.AdminGet(c.Request.Context(), middleware.CurrentPrincipal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Booking", b)
}
