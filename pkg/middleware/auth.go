package middleware

import (
	"context"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/response"
)

// Roles (PRD §2). Admin is never assignable through public registration.
const (
	RoleCustomer = "customer"
	RoleProvider = "provider"
	RoleAdmin    = "admin"
)

// Principal is the authenticated caller attached to the request context.
type Principal struct {
	UserID        string
	SessionID     string
	Role          string
	EmailVerified bool
}

// Authenticator validates a bearer access token and returns its principal.
// Implementations must reject revoked sessions and inactive accounts.
type Authenticator interface {
	Authenticate(ctx context.Context, accessToken string) (*Principal, error)
}

const principalKey = "nexaride.principal"

// RequireAuth rejects requests without a valid "Authorization: Bearer <token>" header.
func RequireAuth(a Authenticator) gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.GetHeader("Authorization")
		scheme, token, ok := strings.Cut(header, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
			response.Error(c, apperror.Unauthorized("Missing or invalid authorization header"))
			return
		}
		p, err := a.Authenticate(c.Request.Context(), strings.TrimSpace(token))
		if err != nil {
			response.Error(c, err)
			return
		}
		c.Set(principalKey, p)
		c.Next()
	}
}

// OptionalAuth authenticates the caller when an Authorization header is sent
// and lets anonymous requests through (e.g. public browsing where owners and
// admins see more). An invalid token is still rejected.
func OptionalAuth(a Authenticator) gin.HandlerFunc {
	required := RequireAuth(a)
	return func(c *gin.Context) {
		if c.GetHeader("Authorization") == "" {
			c.Next()
			return
		}
		required(c)
	}
}

// RequireRoles must run after RequireAuth.
func RequireRoles(roles ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		p := CurrentPrincipal(c)
		if p == nil || !slices.Contains(roles, p.Role) {
			response.Error(c, apperror.Forbidden("You do not have permission to perform this action"))
			return
		}
		c.Next()
	}
}

// RequireVerifiedEmail restricts unverified accounts (PRD §5.2). Must run after RequireAuth.
func RequireVerifiedEmail() gin.HandlerFunc {
	return func(c *gin.Context) {
		p := CurrentPrincipal(c)
		if p == nil || !p.EmailVerified {
			response.Error(c, apperror.Forbidden("Please verify your email address to continue"))
			return
		}
		c.Next()
	}
}

// CurrentPrincipal returns the authenticated caller, or nil.
func CurrentPrincipal(c *gin.Context) *Principal {
	if v, ok := c.Get(principalKey); ok {
		if p, ok := v.(*Principal); ok {
			return p
		}
	}
	return nil
}
