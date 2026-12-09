package validator

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"nexaride-backend/pkg/apperror"
)

type req struct {
	Email           string `json:"email" binding:"required,email"`
	Password        string `json:"password" binding:"required"`
	ConfirmPassword string `json:"confirm_password" binding:"required,eqfield=Password"`
}

func bind(t *testing.T, body string) *apperror.Error {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	var r req
	err := BindJSON(c, &r)
	if err == nil {
		return nil
	}
	ae, ok := apperror.As(err)
	if !ok {
		t.Fatalf("expected *apperror.Error, got %T", err)
	}
	return ae
}

func TestBindJSON(t *testing.T) {
	if err := bind(t, `{"email":"a@b.co","password":"x","confirm_password":"x"}`); err != nil {
		t.Fatalf("valid body rejected: %v", err)
	}

	err := bind(t, `{"email":"nope","password":"x","confirm_password":"y"}`)
	if err == nil || err.Status != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %+v", err)
	}
	if _, ok := err.Fields["email"]; !ok {
		t.Errorf("expected email error keyed by JSON name, got %v", err.Fields)
	}
	if _, ok := err.Fields["confirm_password"]; !ok {
		t.Errorf("expected confirm_password error, got %v", err.Fields)
	}

	if err := bind(t, `{"email":"a@b.co","password":"x","confirm_password":"x","role":"admin"}`); err == nil || err.Fields["role"] == nil {
		t.Errorf("expected unknown field rejection, got %+v", err)
	}
	if err := bind(t, `{bad json`); err == nil || err.Status != http.StatusBadRequest {
		t.Errorf("expected 400 for malformed JSON, got %+v", err)
	}
	if err := bind(t, ``); err == nil || err.Status != http.StatusBadRequest {
		t.Errorf("expected 400 for empty body, got %+v", err)
	}
}
