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

	if ve := validationError(err); ve != nil {
		return ve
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

// BindJSONOrForm binds a JSON body, or a multipart / URL-encoded form (for
// endpoints that optionally take file attachments). Form structs need `form` tags.
func BindJSONOrForm(c *gin.Context, dst any) error {
	ct := c.ContentType()
	if ct != "multipart/form-data" && ct != "application/x-www-form-urlencoded" {
		return BindJSON(c, dst)
	}
	err := c.ShouldBindWith(dst, binding.FormMultipart)
	if err == nil {
		return nil
	}
	if ve := validationError(err); ve != nil {
		return ve
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return apperror.New(http.StatusRequestEntityTooLarge, "Request body is too large")
	}
	return apperror.BadRequest("Invalid form data")
}

// BindQuery binds and validates URL query parameters into dst. Query structs
// should carry matching `form` and `json` tags so errors use the parameter name.
func BindQuery(c *gin.Context, dst any) error {
	err := c.ShouldBindQuery(dst)
	if err == nil {
		return nil
	}
	if ve := validationError(err); ve != nil {
		return ve
	}
	return apperror.BadRequest("Invalid query parameters: " + err.Error())
}

func validationError(err error) *apperror.Error {
	var verrs gpv.ValidationErrors
	if !errors.As(err, &verrs) {
		return nil
	}
	fields := make(map[string][]string, len(verrs))
	for _, fe := range verrs {
		fields[fe.Field()] = append(fields[fe.Field()], message(fe))
	}
	return apperror.Validation(fields)
}

// IsUUID reports whether s is a canonical UUID string.
func IsUUID(s string) bool {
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

func isNumberKind(k reflect.Kind) bool {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

func message(fe gpv.FieldError) string {
	switch fe.Tag() {
	case "required":
		return "This field is required"
	case "email":
		return "A valid email address is required"
	case "uuid", "uuid4":
		return "Must be a valid ID"
	case "oneof":
		return "Must be one of: " + strings.ReplaceAll(fe.Param(), " ", ", ")
	case "gte", "min":
		if isNumberKind(fe.Kind()) {
			return "Must be at least " + fe.Param()
		}
		return fmt.Sprintf("Must be at least %s characters", fe.Param())
	case "lte", "max":
		if isNumberKind(fe.Kind()) {
			return "Must be at most " + fe.Param()
		}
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
