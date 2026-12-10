package notifications

import (
	"github.com/gin-gonic/gin"

	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/pagination"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/validator"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterRoutes mounts PRD §21.9 plus admin announcements.
// signedIn only requires a valid session (devices may be registered before
// email verification); admin requires the admin role.
func (h *Handler) RegisterRoutes(signedIn, admin *gin.RouterGroup) {
	signedIn.POST("/devices/register", h.registerDevice)
	signedIn.GET("/devices", h.listDevices)
	signedIn.DELETE("/devices/:id", h.removeDevice)
	signedIn.GET("/notifications", h.list)
	signedIn.PATCH("/notifications/:id/read", h.markRead)
	signedIn.POST("/notifications/read-all", h.markAllRead)

	admin.POST("/announcements", h.createAnnouncement)
	admin.GET("/announcements", h.listAnnouncements)
	admin.GET("/announcements/:id", h.getAnnouncement)
	admin.POST("/announcements/:id/cancel", h.cancelAnnouncement)
}

func uuidParam(c *gin.Context, notFound error) (string, bool) {
	id := c.Param("id")
	if !validator.IsUUID(id) {
		response.Error(c, notFound)
		return "", false
	}
	return id, true
}

func (h *Handler) registerDevice(c *gin.Context) {
	var req DeviceRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	d, err := h.svc.RegisterDevice(c.Request.Context(), middleware.CurrentPrincipal(c), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Device registered for push notifications", d)
}

func (h *Handler) listDevices(c *gin.Context) {
	out, err := h.svc.ListDevices(c.Request.Context(), middleware.CurrentPrincipal(c))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Devices", out)
}

func (h *Handler) removeDevice(c *gin.Context) {
	id, ok := uuidParam(c, errDeviceNotFound)
	if !ok {
		return
	}
	if err := h.svc.RemoveDevice(c.Request.Context(), middleware.CurrentPrincipal(c), id); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Device removed", nil)
}

func (h *Handler) list(c *gin.Context) {
	var q ListQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	out, err := h.svc.List(c.Request.Context(), middleware.CurrentPrincipal(c), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Notifications", out)
}

func (h *Handler) markRead(c *gin.Context) {
	id, ok := uuidParam(c, errNotFound)
	if !ok {
		return
	}
	n, err := h.svc.MarkRead(c.Request.Context(), middleware.CurrentPrincipal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Notification marked as read", n)
}

func (h *Handler) markAllRead(c *gin.Context) {
	n, err := h.svc.MarkAllRead(c.Request.Context(), middleware.CurrentPrincipal(c))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "All notifications marked as read", gin.H{"updated": n})
}

func (h *Handler) createAnnouncement(c *gin.Context) {
	var req AnnouncementRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	a, err := h.svc.CreateAnnouncement(c.Request.Context(), middleware.CurrentPrincipal(c), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	msg := "Announcement scheduled"
	if a.Status == "sent" {
		msg = "Announcement sent"
	}
	response.Created(c, msg, a)
}

func (h *Handler) listAnnouncements(c *gin.Context) {
	var p pagination.Params
	if err := validator.BindQuery(c, &p); err != nil {
		response.Error(c, err)
		return
	}
	out, err := h.svc.ListAnnouncements(c.Request.Context(), p)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Announcements", out)
}

func (h *Handler) getAnnouncement(c *gin.Context) {
	id, ok := uuidParam(c, apperror.NotFound("Announcement not found"))
	if !ok {
		return
	}
	a, err := h.svc.GetAnnouncement(c.Request.Context(), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Announcement", a)
}

func (h *Handler) cancelAnnouncement(c *gin.Context) {
	id, ok := uuidParam(c, apperror.NotFound("Announcement not found"))
	if !ok {
		return
	}
	a, err := h.svc.CancelAnnouncement(c.Request.Context(), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Announcement cancelled", a)
}
