package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
)

var validate *validator.Validate

func init() {
	v, ok := binding.Validator.Engine().(*validator.Validate)
	if !ok {
		panic("httpx: gin validator engine is not validator/v10")
	}
	v.RegisterTagNameFunc(func(f reflect.StructField) string {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			return ""
		}
		return name
	})
	validate = v
}

const unknownFieldPrefix = "json: unknown field "

// BindJSON strictly decodes the request body into dst and validates it.
// It returns an *apperr.Error (422 VALIDATION_FAILED) on any problem.
// Validation rules go in the `binding:"..."` struct tag (Gin's default).
func BindJSON(c *gin.Context, dst any) error {
	dec := json.NewDecoder(c.Request.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return decodeError(err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return decodeError(err)
		}
		return apperr.Validation(map[string]string{"body": "invalid JSON"})
	}
	if err := validate.Struct(dst); err != nil {
		var ve validator.ValidationErrors
		if errors.As(err, &ve) {
			fields := make(map[string]string, len(ve))
			for _, fe := range ve {
				fields[fieldName(fe)] = message(fe)
			}
			return apperr.Validation(fields)
		}
		return apperr.Internal(err)
	}
	return nil
}

func decodeError(err error) error {
	var te *json.UnmarshalTypeError
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe):
		return apperr.New(http.StatusRequestEntityTooLarge, apperr.ValidationFailed, "Some fields need fixing.").
			WithFields(map[string]string{"body": "is too large"})
	case errors.As(err, &te):
		name := te.Field
		if name == "" {
			name = "body"
		}
		return apperr.Validation(map[string]string{name: "has the wrong type"})
	case strings.HasPrefix(err.Error(), unknownFieldPrefix):
		name := strings.Trim(strings.TrimPrefix(err.Error(), unknownFieldPrefix), `"`)
		return apperr.Validation(map[string]string{name: "unknown field"})
	}
	return apperr.Validation(map[string]string{"body": "invalid JSON"})
}

// fieldName drops the root struct name from the namespace ("Req.a.b" -> "a.b").
func fieldName(fe validator.FieldError) string {
	ns := fe.Namespace()
	if _, rest, ok := strings.Cut(ns, "."); ok {
		return rest
	}
	return ns
}

func message(fe validator.FieldError) string {
	switch fe.Tag() {
	case "required":
		return "is required"
	case "min", "gte":
		return "must be at least " + bound(fe)
	case "max", "lte":
		return "must be at most " + bound(fe)
	case "len":
		return "must be exactly " + bound(fe)
	case "oneof":
		return "must be one of: " + strings.ReplaceAll(fe.Param(), " ", ", ")
	case "email":
		return "must be a valid email"
	case "url":
		return "must be a valid URL"
	case "hexcolor":
		return "must be a hex color like #1a2b3c"
	}
	return "is invalid"
}

func bound(fe validator.FieldError) string {
	switch fe.Kind() {
	case reflect.String:
		return fe.Param() + " characters"
	case reflect.Slice, reflect.Array, reflect.Map:
		return fe.Param() + " items"
	}
	return fe.Param()
}
