// Package respond writes the JSON response envelope.
package respond

import (
	"context"
	"errors"
	"net/http"
	"reflect"

	"github.com/gin-gonic/gin"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
)

// StatusClientClosed is the (nginx) status logged when the client aborted.
const StatusClientClosed = 499

type dataBody struct {
	Data any `json:"data"`
}

type listBody struct {
	Data any     `json:"data"`
	Next *string `json:"next"`
}

type errBody struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

type errEnvelope struct {
	Error     errBody `json:"error"`
	RequestID string  `json:"requestId"`
}

func OK(c *gin.Context, data any)      { c.JSON(http.StatusOK, dataBody{Data: data}) }
func Created(c *gin.Context, data any) { c.JSON(http.StatusCreated, dataBody{Data: data}) }
func NoContent(c *gin.Context)         { c.Status(http.StatusNoContent) }

// List writes a page. An empty next serialises as null; a nil slice as [].
func List(c *gin.Context, data any, next string) {
	if data == nil {
		data = []any{}
	} else if v := reflect.ValueOf(data); v.Kind() == reflect.Slice && v.IsNil() {
		data = reflect.MakeSlice(v.Type(), 0, 0).Interface()
	}
	body := listBody{Data: data}
	if next != "" {
		body.Next = &next
	}
	c.JSON(http.StatusOK, body)
}

// Error writes the error envelope and records err on the context so the
// request logger sees the cause. The cause is never sent to the client.
func Error(c *gin.Context, err error) {
	if err == nil {
		return
	}
	_ = c.Error(err)
	if c.Request.Context().Err() != nil && errors.Is(err, context.Canceled) {
		// The client went away; nobody reads the body and it is not a 500.
		c.AbortWithStatus(StatusClientClosed)
		return
	}
	ae := apperr.As(err)
	c.AbortWithStatusJSON(ae.Status, errEnvelope{
		Error:     errBody{Code: ae.Code, Message: ae.Message, Fields: ae.Fields},
		RequestID: c.GetString("requestId"),
	})
}
