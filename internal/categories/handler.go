package categories

import (
	"github.com/gin-gonic/gin"

	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/validator"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterRoutes mounts public reads (PRD §21.5) and admin management (§19.3).
func (h *Handler) RegisterRoutes(api *gin.RouterGroup, admin *gin.RouterGroup) {
	api.GET("/categories", h.list)
	api.GET("/categories/:id", h.get)

	admin.GET("/categories", h.adminList)
	admin.POST("/categories", h.create)
	admin.PATCH("/categories/:id", h.update)
	admin.DELETE("/categories/:id", h.delete)
}

func (h *Handler) list(c *gin.Context) {
	items, err := h.svc.List(c.Request.Context(), false)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Categories", items)
}

func (h *Handler) get(c *gin.Context) {
	cat, err := h.svc.Get(c.Request.Context(), c.Param("id"), false)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Category", cat)
}

func (h *Handler) adminList(c *gin.Context) {
	items, err := h.svc.List(c.Request.Context(), true)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Categories", items)
}

func (h *Handler) create(c *gin.Context) {
	var req CreateRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	cat, err := h.svc.Create(c.Request.Context(), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Category created", cat)
}

func (h *Handler) update(c *gin.Context) {
	if !validator.IsUUID(c.Param("id")) {
		response.Error(c, errNotFound)
		return
	}
	var req UpdateRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	cat, err := h.svc.Update(c.Request.Context(), c.Param("id"), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Category updated", cat)
}

func (h *Handler) delete(c *gin.Context) {
	if !validator.IsUUID(c.Param("id")) {
		response.Error(c, errNotFound)
		return
	}
	if err := h.svc.Delete(c.Request.Context(), c.Param("id")); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Category deleted", nil)
}
