package availability

import (
	"github.com/gin-gonic/gin"

	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/validator"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterRoutes mounts PRD §21.6. public uses optional auth (owners also see
// unpublished vehicles); provider routes require the provider/admin role.
func (h *Handler) RegisterRoutes(public *gin.RouterGroup, provider *gin.RouterGroup) {
	public.GET("/vehicles/:id/availability", h.check)

	provider.GET("/providers/me/availability", h.providerCalendar)
	provider.POST("/vehicles/:id/availability", h.setWindow)
	provider.POST("/vehicles/:id/blocked-dates", h.block)
	provider.DELETE("/vehicles/:id/blocked-dates/:blockId", h.unblock)
}

func vehicleID(c *gin.Context) (string, bool) {
	id := c.Param("id")
	if !validator.IsUUID(id) {
		response.Error(c, errVehicleNotFound)
		return "", false
	}
	return id, true
}

func (h *Handler) check(c *gin.Context) {
	id, ok := vehicleID(c)
	if !ok {
		return
	}
	var q CheckQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	res, err := h.svc.Check(c.Request.Context(), middleware.CurrentPrincipal(c), id, q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Availability", res)
}

func (h *Handler) setWindow(c *gin.Context) {
	id, ok := vehicleID(c)
	if !ok {
		return
	}
	var req WindowRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	res, err := h.svc.SetWindow(c.Request.Context(), middleware.CurrentPrincipal(c), id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Availability updated", res)
}

func (h *Handler) block(c *gin.Context) {
	id, ok := vehicleID(c)
	if !ok {
		return
	}
	var req BlockRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	res, err := h.svc.Block(c.Request.Context(), middleware.CurrentPrincipal(c), id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Dates blocked", res)
}

func (h *Handler) unblock(c *gin.Context) {
	id, ok := vehicleID(c)
	if !ok {
		return
	}
	if !validator.IsUUID(c.Param("blockId")) {
		response.Error(c, errVehicleNotFound)
		return
	}
	if err := h.svc.Unblock(c.Request.Context(), middleware.CurrentPrincipal(c), id, c.Param("blockId")); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Blocked period removed", nil)
}

func (h *Handler) providerCalendar(c *gin.Context) {
	var q CheckQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	res, err := h.svc.ProviderCalendar(c.Request.Context(), middleware.CurrentPrincipal(c), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Provider availability", res)
}
