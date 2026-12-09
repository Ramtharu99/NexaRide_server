// Package validator binds JSON request bodies and converts validation failures
// into the per-field error map used by the API's error envelope.
package validator

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	gpv "github.com/go-playground/validator/v10"

	"nexaride-backend/pkg/apperror"
)

func init() {
	// PRD §23.5: reject unexpected fields.
	binding.EnableDecoderDisallowUnknownFields = true

	if v, ok := binding.Validator.Engine().(*gpv.Validate); ok {
		// Report JSON field names rather than Go struct field names.
		v.RegisterTagNameFunc(func(f reflect.StructField) string {
			name := strings.SplitN(f.Tag.Get("json"), ",", 2)[0]
			if name == "-" {
				return ""
			}
			return name
		})
	}
}

// BindJSON decodes and validates the body into dst, returning an *apperror.Error on failure.
func BindJSON(c *gin.Context, dst any) error {
	err := c.ShouldBindWith(dst, binding.JSON)
	if err == nil {
		return nil
	}

	var verrs gpv.ValidationErrors
	if errors.As(err, &verrs) {
		fields := make(map[string][]string, len(verrs))
		for _, fe := range verrs {
			fields[fe.Field()] = append(fields[fe.Field()], message(fe))
		}
		return apperror.Validation(fields)
	}

	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	var maxErr *http.MaxBytesError
	switch {
	case errors.Is(err, io.EOF):
		return apperror.BadRequest("Request body is required")
	case errors.As(err, &maxErr):
		return apperror.New(http.StatusRequestEntityTooLarge, "Request body is too large")
	case errors.As(err, &syntaxErr):
		return apperror.BadRequest("Malformed JSON")
	case errors.As(err, &typeErr):
		return apperror.Validation(map[string][]string{typeErr.Field: {"Has an invalid type"}})
	case strings.HasPrefix(err.Error(), "json: unknown field"):
		field := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
		return apperror.Validation(map[string][]string{field: {"Unknown field"}})
	default:
		return apperror.BadRequest("Invalid request body")
	}
}

func message(fe gpv.FieldError) string {
	switch fe.Tag() {
	case "required":
		return "This field is required"
	case "email":
		return "A valid email address is required"
	case "min":
		return fmt.Sprintf("Must be at least %s characters", fe.Param())
	case "max":
		return fmt.Sprintf("Must be at most %s characters", fe.Param())
	case "len":
		return fmt.Sprintf("Must be exactly %s characters", fe.Param())
	case "numeric":
		return "Must contain only digits"
	case "eqfield":
		return "Does not match " + toJSONName(fe.Param())
	default:
		return "Is invalid"
	}
}

// toJSONName is a best-effort conversion of a Go field name used in eqfield params.
func toJSONName(goName string) string {
	var b strings.Builder
	for i, r := range goName {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte('_')
		}
		b.WriteRune(r)
	}
	return strings.ToLower(b.String())
}
