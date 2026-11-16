package middleware

import (
	"net"
	"strings"

	"github.com/gin-gonic/gin"
)

// ClientIPKey is the context key holding the resolved client IP.
const ClientIPKey = "clientIP"

// ClientIP resolves the caller's IP once per request.
//
// With proxyHops == 0 it is the connection's remote address. Behind proxies,
// each proxy appends the address it received the connection from to
// X-Forwarded-For, so everything left of the trusted hops is client-supplied
// and spoofable. proxyHops is the number of trusted proxies in front of the
// server; the client IP is the hop that many entries from the right. If the
// header is shorter than that or the hop is not an IP, the remote address is
// used.
func ClientIP(proxyHops int) gin.HandlerFunc {
	return func(c *gin.Context) {
		ip := c.RemoteIP()
		if proxyHops > 0 {
			if hop, ok := hopFromRight(c.GetHeader("X-Forwarded-For"), proxyHops); ok {
				ip = hop
			}
		}
		c.Set(ClientIPKey, ip)
		c.Next()
	}
}

// hopFromRight returns the n-th comma-separated entry counted from the right
// (n >= 1) without allocating the split slice.
func hopFromRight(header string, n int) (string, bool) {
	for header != "" {
		i := strings.LastIndexByte(header, ',')
		part := header[i+1:]
		if n--; n == 0 {
			if parsed := net.ParseIP(strings.TrimSpace(part)); parsed != nil {
				return parsed.String(), true
			}
			return "", false
		}
		if i < 0 {
			break
		}
		header = header[:i]
	}
	return "", false
}
