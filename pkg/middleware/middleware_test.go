package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"nexaride-backend/pkg/apperror"
)

type fakeAuth map[string]*Principal

func (f fakeAuth) Authenticate(_ context.Context, tok string) (*Principal, error) {
	if p, ok := f[tok]; ok {
		return p, nil
	}
	return nil, apperror.Unauthorized("bad token")
}

func do(r *gin.Engine, auth string) int {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	r.ServeHTTP(w, req)
	return w.Code
}

func TestAuthAndRoles(t *testing.T) {
	gin.SetMode(gin.TestMode)
	a := fakeAuth{
		"cust":       {UserID: "1", Role: RoleCustomer, EmailVerified: true},
		"prov":       {UserID: "2", Role: RoleProvider, EmailVerified: true},
		"unverified": {UserID: "3", Role: RoleProvider},
	}
	r := gin.New()
	r.GET("/x", RequireAuth(a), RequireVerifiedEmail(), RequireRoles(RoleProvider, RoleAdmin),
		func(c *gin.Context) { c.Status(http.StatusOK) })

	cases := map[string]int{
		"":                  http.StatusUnauthorized,
		"Basic abc":         http.StatusUnauthorized,
		"Bearer nope":       http.StatusUnauthorized,
		"Bearer cust":       http.StatusForbidden,
		"Bearer unverified": http.StatusForbidden,
		"Bearer prov":       http.StatusOK,
		"bearer prov":       http.StatusOK,
	}
	for header, want := range cases {
		if got := do(r, header); got != want {
			t.Errorf("%q: got %d, want %d", header, got, want)
		}
	}
}

func TestRateLimiter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/x", NewRateLimiter(2, time.Minute).Middleware(), func(c *gin.Context) { c.Status(http.StatusOK) })
	for i, want := range []int{200, 200, 429} {
		if got := do(r, ""); got != want {
			t.Fatalf("request %d: got %d, want %d", i+1, got, want)
		}
	}
}
