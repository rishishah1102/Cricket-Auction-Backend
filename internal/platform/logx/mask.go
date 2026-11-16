package logx

import (
	"strings"

	"go.uber.org/zap"
)

// MaskEmail turns "rishi@gmail.com" into "r***@gmail.com". Without an "@"
// (or with an empty local part) it returns "***".
func MaskEmail(v string) string {
	at := strings.LastIndex(v, "@")
	if at <= 0 {
		return "***"
	}
	local := []rune(v[:at])
	return string(local[:1]) + "***" + v[at:]
}

// MaskMobile stars all but the last 4 characters ("9876543210" -> "******3210").
func MaskMobile(v string) string {
	r := []rune(v)
	if len(r) <= 4 {
		return strings.Repeat("*", len(r))
	}
	return strings.Repeat("*", len(r)-4) + string(r[len(r)-4:])
}

func Email(key, v string) zap.Field  { return zap.String(key, MaskEmail(v)) }
func Mobile(key, v string) zap.Field { return zap.String(key, MaskMobile(v)) }
func Secret(key string) zap.Field    { return zap.String(key, "[REDACTED]") }

// URI logs v with any userinfo replaced by "***".
func URI(key, v string) zap.Field { return zap.String(key, maskURI(v)) }

func maskURI(v string) string {
	scheme := strings.Index(v, "://")
	if scheme < 0 {
		return v
	}
	start := scheme + 3
	rest := v[start:]
	// Userinfo may hold unescaped '/' or '@'; search up to the query only.
	end := len(rest)
	if q := strings.IndexByte(rest, '?'); q >= 0 {
		end = q
	}
	at := strings.LastIndexByte(rest[:end], '@')
	if at < 0 {
		return v
	}
	return v[:start] + "***@" + rest[at+1:]
}
