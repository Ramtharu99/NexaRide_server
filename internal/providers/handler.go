package providers

import (
	"github.com/gin-gonic/gin"

	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/validator"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterRoutes mounts PRD §21.3 provider endpoints (authed) and §21.12 admin review.
func (h *Handler) RegisterRoutes(authed *gin.RouterGroup, admin *gin.RouterGroup) {
	authed.POST("/providers/apply", h.apply)
	authed.GET("/providers/me", h.me)
	authed.PATCH("/providers/me", h.update)
	authed.GET("/providers/me/verification", h.verification)

	admin.GET("/providers", h.adminList)
	admin.GET("/providers/:id", h.adminGet)
	admin.POST("/providers/:id/review", h.review(StatusUnderReview, false))
	admin.POST("/providers/:id/approve", h.review(StatusApproved, false))
	admin.POST("/providers/:id/reject", h.review(StatusRejected, true))
	admin.POST("/providers/:id/suspend", h.review(StatusSuspended, true))
}

func (h *Handler) apply(c *gin.Context) {
	var req ApplyRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	prof, err := h.svc.Apply(c.Request.Context(), middleware.CurrentPrincipal(c), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Provider application submitted for review", prof)
}

func (h *Handler) me(c *gin.Context) {
	prof, err := h.svc.Me(c.Request.Context(), middleware.CurrentPrincipal(c).UserID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Provider profile", prof)
}

func (h *Handler) update(c *gin.Context) {
	var req UpdateRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	prof, err := h.svc.Update(c.Request.Context(), middleware.CurrentPrincipal(c).UserID, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Provider profile updated", prof)
}

func (h *Handler) verification(c *gin.Context) {
	v, err := h.svc.Verification(c.Request.Context(), middleware.CurrentPrincipal(c).UserID)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Verification status", v)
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
	response.OK(c, "Providers", page)
}

func (h *Handler) adminGet(c *gin.Context) {
	if !validator.IsUUID(c.Param("id")) {
		response.Error(c, errNotFound)
		return
	}
	prof, err := h.svc.AdminGet(c.Request.Context(), c.Param("id"))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Provider", prof)
}

func (h *Handler) review(to string, needsReason bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !validator.IsUUID(c.Param("id")) {
			response.Error(c, errNotFound)
			return
		}
		var reason *string
		if needsReason {
			var req ReasonRequest
			if err := validator.BindJSON(c, &req); err != nil {
				response.Error(c, err)
				return
			}
			reason = &req.Reason
		}
		prof, err := h.svc.Review(c.Request.Context(), middleware.CurrentPrincipal(c), c.Param("id"), to, reason)
		if err != nil {
			response.Error(c, err)
			return
		}
		response.OK(c, "Provider status updated to "+to, prof)
	}
}
