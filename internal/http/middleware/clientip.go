package middleware

import (
	"net"
	"strings"

	"github.com/gin-gonic/gin"
)

// ClientIPKey is the context key holding the resolved client IP.
const ClientIPKey = "clientIP"

// ClientIP resolves the caller's IP once per request. By default it is the
// connection's remote address. With trustProxy it is the first
// X-Forwarded-For hop (the proxy platform overwrites that header), falling
// back to the remote address when the header is absent or malformed.
func ClientIP(trustProxy bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ip := c.RemoteIP()
		if trustProxy {
			first, _, _ := strings.Cut(c.GetHeader("X-Forwarded-For"), ",")
			if parsed := net.ParseIP(strings.TrimSpace(first)); parsed != nil {
				ip = parsed.String()
			}
		}
		c.Set(ClientIPKey, ip)
		c.Next()
	}
}
