package auth

import (
	"time"

	"github.com/gin-gonic/gin"

	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/validator"
)

type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterRoutes mounts the PRD §21.1 auth endpoints and the session endpoints of §21.2.
func (h *Handler) RegisterRoutes(api *gin.RouterGroup, requireAuth gin.HandlerFunc) {
	strict := middleware.NewRateLimiter(10, time.Minute).Middleware()    // credential-guessing endpoints
	emailRL := middleware.NewRateLimiter(5, 15*time.Minute).Middleware() // endpoints that send email
	refreshRL := middleware.NewRateLimiter(30, time.Minute).Middleware()

	a := api.Group("/auth")
	a.POST("/register", emailRL, h.register)
	a.POST("/login", strict, h.login)
	a.POST("/google", strict, h.google)
	a.POST("/apple", strict, h.apple)
	a.POST("/refresh", refreshRL, h.refresh)
	a.POST("/logout", requireAuth, h.logout)
	a.POST("/logout-all", requireAuth, h.logoutAll)
	a.POST("/forgot-password", emailRL, h.forgotPassword)
	a.POST("/reset-password", strict, h.resetPassword)
	a.POST("/verify-email", strict, h.verifyEmail)
	a.POST("/resend-verification", emailRL, h.resendVerification)

	me := api.Group("/users/me", requireAuth)
	me.GET("/sessions", h.listSessions)
	me.DELETE("/sessions/:id", h.revokeSession)
}

func sessionMeta(c *gin.Context, device string) SessionMeta {
	ua := c.Request.UserAgent()
	if len(ua) > 512 {
		ua = ua[:512]
	}
	return SessionMeta{DeviceName: device, UserAgent: ua, IPAddress: c.ClientIP()}
}

func (h *Handler) register(c *gin.Context) {
	var req RegisterRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	res, err := h.svc.Register(c.Request.Context(), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Registration successful. We've sent a 6-digit verification code to your email.", res)
}

func (h *Handler) login(c *gin.Context) {
	var req LoginRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	res, err := h.svc.Login(c.Request.Context(), req, sessionMeta(c, req.DeviceName))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Login successful", res)
}

func (h *Handler) google(c *gin.Context) {
	var req GoogleAuthRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	res, err := h.svc.GoogleLogin(c.Request.Context(), req, sessionMeta(c, req.DeviceName))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Login successful", res)
}

func (h *Handler) apple(c *gin.Context) {
	var req AppleAuthRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	res, err := h.svc.AppleLogin(c.Request.Context(), req, sessionMeta(c, req.DeviceName))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Login successful", res)
}

func (h *Handler) refresh(c *gin.Context) {
	var req RefreshRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	tokens, err := h.svc.Refresh(c.Request.Context(), req.RefreshToken)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Token refreshed", tokens)
}

func (h *Handler) logout(c *gin.Context) {
	if err := h.svc.Logout(c.Request.Context(), middleware.CurrentPrincipal(c)); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Logged out", nil)
}

func (h *Handler) logoutAll(c *gin.Context) {
	if err := h.svc.LogoutAll(c.Request.Context(), middleware.CurrentPrincipal(c)); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Logged out from all devices", nil)
}

func (h *Handler) forgotPassword(c *gin.Context) {
	var req EmailRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	if err := h.svc.ForgotPassword(c.Request.Context(), string(req.Email)); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "If an account exists for this email, a password reset link has been sent", nil)
}

func (h *Handler) resetPassword(c *gin.Context) {
	var req ResetPasswordRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	if err := h.svc.ResetPassword(c.Request.Context(), req); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Password has been reset. Please sign in again.", nil)
}

func (h *Handler) verifyEmail(c *gin.Context) {
	var req VerifyEmailRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	res, err := h.svc.VerifyEmail(c.Request.Context(), req, sessionMeta(c, req.DeviceName))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Email verified", res)
}

func (h *Handler) resendVerification(c *gin.Context) {
	var req EmailRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	if err := h.svc.ResendVerification(c.Request.Context(), string(req.Email)); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "If the account exists and is unverified, a new verification code has been sent", nil)
}

func (h *Handler) listSessions(c *gin.Context) {
	sessions, err := h.svc.ListSessions(c.Request.Context(), middleware.CurrentPrincipal(c))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Active sessions", sessions)
}

func (h *Handler) revokeSession(c *gin.Context) {
	id := c.Param("id")
	if !isUUID(id) {
		response.Error(c, apperror.NotFound("Session not found"))
		return
	}
	if err := h.svc.RevokeSession(c.Request.Context(), middleware.CurrentPrincipal(c), id); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Session revoked", nil)
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
				return false
			}
		}
	}
	return true
}
