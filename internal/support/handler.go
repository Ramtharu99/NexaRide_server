package support

import (
	"io"
	"mime/multipart"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/validator"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterRoutes mounts PRD §21.11 plus admin ticket management (§18).
// Create and reply accept JSON, or multipart with up to 3 "attachments" files.
func (h *Handler) RegisterRoutes(authed, admin *gin.RouterGroup) {
	uploads := middleware.BodyLimit(MaxUploadBytes)
	authed.POST("/support/tickets", uploads, h.create)
	authed.GET("/support/tickets", h.listMine)
	authed.GET("/support/tickets/:id", h.get)
	authed.POST("/support/tickets/:id/messages", uploads, h.reply)
	authed.POST("/support/tickets/:id/close", h.close)
	authed.GET("/support/tickets/:id/attachments/:attachmentId", h.download)

	admin.GET("/support/tickets", h.adminList)
	admin.GET("/support/tickets/:id", h.get)
	admin.POST("/support/tickets/:id/messages", uploads, h.reply)
	admin.PATCH("/support/tickets/:id/status", h.setStatus)
}

func ticketID(c *gin.Context) (string, bool) {
	id := c.Param("id")
	if !validator.IsUUID(id) {
		response.Error(c, errNotFound)
		return "", false
	}
	return id, true
}

func attachments(c *gin.Context) []*multipart.FileHeader {
	if c.Request.MultipartForm == nil {
		return nil
	}
	return c.Request.MultipartForm.File["attachments"]
}

func (h *Handler) create(c *gin.Context) {
	var req CreateRequest
	if err := validator.BindJSONOrForm(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	t, err := h.svc.Create(c.Request.Context(), middleware.CurrentPrincipal(c), req, attachments(c))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Support ticket created", t)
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
	response.OK(c, "Support tickets", page)
}

func (h *Handler) get(c *gin.Context) {
	id, ok := ticketID(c)
	if !ok {
		return
	}
	t, err := h.svc.Get(c.Request.Context(), middleware.CurrentPrincipal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Support ticket", t)
}

func (h *Handler) reply(c *gin.Context) {
	id, ok := ticketID(c)
	if !ok {
		return
	}
	var req MessageRequest
	if err := validator.BindJSONOrForm(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	t, err := h.svc.Reply(c.Request.Context(), middleware.CurrentPrincipal(c), id, req, attachments(c))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Reply added", t)
}

func (h *Handler) close(c *gin.Context) {
	id, ok := ticketID(c)
	if !ok {
		return
	}
	t, err := h.svc.Close(c.Request.Context(), middleware.CurrentPrincipal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Support ticket closed", t)
}

func (h *Handler) download(c *gin.Context) {
	id, ok := ticketID(c)
	if !ok {
		return
	}
	if !validator.IsUUID(c.Param("attachmentId")) {
		response.Error(c, errAttachmentNotFound)
		return
	}
	a, rc, err := h.svc.OpenAttachment(c.Request.Context(), middleware.CurrentPrincipal(c), id, c.Param("attachmentId"))
	if err != nil {
		response.Error(c, err)
		return
	}
	defer rc.Close()
	c.Header("Content-Type", a.ContentType)
	c.Header("Content-Length", strconv.FormatInt(a.SizeBytes, 10))
	c.Header("Content-Disposition", `attachment; filename="`+a.Filename+`"`)
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, rc)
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
	response.OK(c, "Support tickets", page)
}

func (h *Handler) setStatus(c *gin.Context) {
	id, ok := ticketID(c)
	if !ok {
		return
	}
	var req StatusRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	t, err := h.svc.SetStatus(c.Request.Context(), middleware.CurrentPrincipal(c), id, req.Status)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Ticket status updated", t)
}
