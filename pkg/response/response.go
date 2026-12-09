// Package response writes the standard API envelope defined in PRD §20.2/§20.3.
package response

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"nexaride-backend/pkg/apperror"
)

type envelope struct {
	Success bool                `json:"success"`
	Code    string              `json:"code,omitempty"`
	Message string              `json:"message"`
	Data    any                 `json:"data,omitempty"`
	Errors  map[string][]string `json:"errors,omitempty"`
}

func OK(c *gin.Context, msg string, data any) {
	c.JSON(http.StatusOK, envelope{Success: true, Message: msg, Data: data})
}

func Created(c *gin.Context, msg string, data any) {
	c.JSON(http.StatusCreated, envelope{Success: true, Message: msg, Data: data})
}

// Error writes err as an error envelope. Unknown errors become a 500 and are logged.
func Error(c *gin.Context, err error) {
	ae, ok := apperror.As(err)
	if !ok {
		ae = apperror.Internal(err)
	}
	if ae.Status >= 500 {
		slog.ErrorContext(c.Request.Context(), "request failed",
			"method", c.Request.Method, "path", c.FullPath(), "error", err)
	}
	c.AbortWithStatusJSON(ae.Status, envelope{Success: false, Code: ae.Code, Message: ae.Message, Errors: ae.Fields})
}
