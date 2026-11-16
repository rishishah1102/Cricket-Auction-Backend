package middleware

import (
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

const rawBodyKey = "middleware.rawBody"

// BodyLimit caps request bodies at n bytes. Reading past the cap yields
// *http.MaxBytesError, which httpx.BindJSON maps to 413.
func BodyLimit(n int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(rawBodyKey, c.Request.Body)
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, n)
		c.Next()
	}
}

// RouteBodyLimit replaces the global cap on one route (for uploads) with n bytes.
func RouteBodyLimit(n int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		body := c.Request.Body
		if raw, ok := c.Get(rawBodyKey); ok {
			if rc, ok := raw.(io.ReadCloser); ok {
				body = rc
			}
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, body, n)
		c.Next()
	}
}
