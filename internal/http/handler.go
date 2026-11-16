// Package httpx holds HTTP plumbing shared by every module.
package httpx

import (
	"github.com/gin-gonic/gin"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/middleware"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
)

// HandlerFunc is a handler that reports failure by returning an error.
type HandlerFunc func(*gin.Context) error

// H adapts a HandlerFunc to gin, writing any returned error as the envelope.
func H(fn HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := fn(c); err != nil {
			respond.Error(c, err)
		}
	}
}

// ClientIP returns the client IP resolved by middleware.ClientIP.
func ClientIP(c *gin.Context) string {
	if ip := c.GetString(middleware.ClientIPKey); ip != "" {
		return ip
	}
	return c.RemoteIP()
}
