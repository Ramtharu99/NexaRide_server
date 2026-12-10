package vehicles

import (
	"context"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/validator"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterRoutes mounts PRD §21.4 and the §21.12 vehicle admin endpoints.
//   - public:   optional auth (anyone can browse; owners/admins see more)
//   - provider: authenticated, verified, role provider or admin
//   - admin:    role admin
func (h *Handler) RegisterRoutes(public, provider, admin *gin.RouterGroup) {
	public.GET("/vehicles", h.search)
	public.GET("/vehicles/:id", h.get)

	provider.GET("/providers/me/vehicles", h.listMine)
	provider.POST("/vehicles", h.create)
	provider.PATCH("/vehicles/:id", h.update)
	provider.DELETE("/vehicles/:id", h.delete)
	provider.POST("/vehicles/:id/submit", h.lifecycle(h.svc.Submit, "Listing submitted for approval"))
	provider.POST("/vehicles/:id/deactivate", h.lifecycle(h.svc.Deactivate, "Listing deactivated"))
	provider.POST("/vehicles/:id/reactivate", h.lifecycle(h.svc.Reactivate, "Listing reactivated"))
	provider.GET("/vehicles/:id/history", h.history)

	uploads := provider.Group("", middleware.BodyLimit((maxImagesPerVehicle*maxImageBytes)+(1<<20)))
	uploads.POST("/vehicles/:id/images", h.uploadImages)
	uploads.POST("/vehicles/:id/documents", h.uploadDocument)
	provider.DELETE("/vehicles/:id/images/:imageId", h.deleteImage)
	provider.POST("/vehicles/:id/images/:imageId/primary", h.setPrimary)
	provider.GET("/vehicles/:id/documents", h.listDocuments)
	provider.GET("/vehicles/:id/documents/:docId/download", h.downloadDocument)
	provider.DELETE("/vehicles/:id/documents/:docId", h.deleteDocument)

	admin.GET("/vehicles", h.adminList)
	admin.GET("/vehicles/pending", h.adminPending)
	admin.POST("/vehicles/:id/approve", h.lifecycle(h.svc.Approve, "Listing approved"))
	admin.POST("/vehicles/:id/reject", h.withReason(h.svc.Reject, "Listing rejected"))
	admin.POST("/vehicles/:id/suspend", h.withReason(h.svc.Suspend, "Listing suspended"))
	admin.POST("/vehicles/:id/unsuspend", h.lifecycle(h.svc.Unsuspend, "Listing reinstated"))
}

// ids validates the UUID path params named; invalid IDs are plain 404s.
func ids(c *gin.Context, names ...string) bool {
	for _, n := range names {
		if !validator.IsUUID(c.Param(n)) {
			response.Error(c, apperror.NotFound("Not found"))
			return false
		}
	}
	return true
}

func principal(c *gin.Context) *middleware.Principal { return middleware.CurrentPrincipal(c) }

func (h *Handler) search(c *gin.Context) {
	var q SearchQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	page, err := h.svc.Search(c.Request.Context(), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Vehicles", page)
}

func (h *Handler) get(c *gin.Context) {
	if !ids(c, "id") {
		return
	}
	v, err := h.svc.Get(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Vehicle", v)
}

func (h *Handler) create(c *gin.Context) {
	var req CreateRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	v, err := h.svc.Create(c.Request.Context(), principal(c), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Vehicle created as draft. Add images and the registration document, then submit it for approval.", v)
}

func (h *Handler) update(c *gin.Context) {
	if !ids(c, "id") {
		return
	}
	var req UpdateRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	v, err := h.svc.Update(c.Request.Context(), principal(c), c.Param("id"), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Vehicle updated", v)
}

func (h *Handler) delete(c *gin.Context) {
	if !ids(c, "id") {
		return
	}
	if err := h.svc.Delete(c.Request.Context(), principal(c), c.Param("id")); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Vehicle deleted", nil)
}

func (h *Handler) lifecycle(fn func(ctx context.Context, p *middleware.Principal, id string) (*VehicleResponse, error), msg string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !ids(c, "id") {
			return
		}
		v, err := fn(c.Request.Context(), principal(c), c.Param("id"))
		if err != nil {
			response.Error(c, err)
			return
		}
		response.OK(c, msg, v)
	}
}

func (h *Handler) withReason(fn func(ctx context.Context, p *middleware.Principal, id, reason string) (*VehicleResponse, error), msg string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !ids(c, "id") {
			return
		}
		var req ReasonRequest
		if err := validator.BindJSON(c, &req); err != nil {
			response.Error(c, err)
			return
		}
		v, err := fn(c.Request.Context(), principal(c), c.Param("id"), req.Reason)
		if err != nil {
			response.Error(c, err)
			return
		}
		response.OK(c, msg, v)
	}
}

func (h *Handler) history(c *gin.Context) {
	if !ids(c, "id") {
		return
	}
	hist, err := h.svc.History(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Status history", hist)
}

func (h *Handler) listMine(c *gin.Context) {
	var q ListQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	page, err := h.svc.ListMine(c.Request.Context(), principal(c), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "My vehicles", page)
}

func (h *Handler) adminList(c *gin.Context) {
	var q ListQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	page, err := h.svc.AdminList(c.Request.Context(), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Vehicles", page)
}

func (h *Handler) adminPending(c *gin.Context) {
	var q ListQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	q.Status = StatusPendingApproval
	page, err := h.svc.AdminList(c.Request.Context(), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Vehicles pending approval", page)
}

// ---- media ----

func (h *Handler) uploadImages(c *gin.Context) {
	if !ids(c, "id") {
		return
	}
	form, err := c.MultipartForm()
	if err != nil {
		response.Error(c, apperror.BadRequest("Send images as multipart/form-data in the \"images\" field"))
		return
	}
	images, err := h.svc.UploadImages(c.Request.Context(), principal(c), c.Param("id"), form.File["images"])
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Images uploaded", images)
}

func (h *Handler) deleteImage(c *gin.Context) {
	if !ids(c, "id", "imageId") {
		return
	}
	if err := h.svc.DeleteImage(c.Request.Context(), principal(c), c.Param("id"), c.Param("imageId")); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Image deleted", nil)
}

func (h *Handler) setPrimary(c *gin.Context) {
	if !ids(c, "id", "imageId") {
		return
	}
	images, err := h.svc.SetPrimaryImage(c.Request.Context(), principal(c), c.Param("id"), c.Param("imageId"))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Main image updated", images)
}

func (h *Handler) uploadDocument(c *gin.Context) {
	if !ids(c, "id") {
		return
	}
	fh, err := c.FormFile("file")
	if err != nil && err != http.ErrMissingFile {
		response.Error(c, apperror.BadRequest("Send the document as multipart/form-data in the \"file\" field"))
		return
	}
	doc, err := h.svc.UploadDocument(c.Request.Context(), principal(c), c.Param("id"), c.PostForm("document_type"), fh)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Document uploaded", doc)
}

func (h *Handler) listDocuments(c *gin.Context) {
	if !ids(c, "id") {
		return
	}
	docs, err := h.svc.ListDocuments(c.Request.Context(), principal(c), c.Param("id"))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Documents", docs)
}

func (h *Handler) downloadDocument(c *gin.Context) {
	if !ids(c, "id", "docId") {
		return
	}
	doc, rc, err := h.svc.OpenDocument(c.Request.Context(), principal(c), c.Param("id"), c.Param("docId"))
	if err != nil {
		response.Error(c, err)
		return
	}
	defer rc.Close()
	c.Header("Content-Type", doc.ContentType)
	c.Header("Content-Length", strconv.FormatInt(doc.SizeBytes, 10))
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": doc.OriginalFilename}))
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Status(http.StatusOK)
	if _, err := io.Copy(c.Writer, rc); err != nil {
		slog.WarnContext(c.Request.Context(), "document download interrupted", "error", err)
	}
}

func (h *Handler) deleteDocument(c *gin.Context) {
	if !ids(c, "id", "docId") {
		return
	}
	if err := h.svc.DeleteDocument(c.Request.Context(), principal(c), c.Param("id"), c.Param("docId")); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Document deleted", nil)
}
