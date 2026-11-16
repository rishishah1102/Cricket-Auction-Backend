package httpx

import (
	"context"
	"net"
	"net/http"
	"runtime"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/config"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/middleware"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
)

// RouteRegistrar is implemented by every module that serves routes.
type RouteRegistrar interface {
	Register(api *gin.RouterGroup)
}

// Deps is everything the router needs.
type Deps struct {
	Log     *zap.Logger
	Cfg     config.Config
	Ready   func(context.Context) error
	Modules []RouteRegistrar
}

// NewRouter builds the engine: middleware, health routes and module routes.
func NewRouter(d Deps) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.HandleMethodNotAllowed = true
	_ = r.SetTrustedProxies(nil) // never trust X-Forwarded-* via gin; see middleware.ClientIP

	// Logger wraps Recover so a panic becomes a 500 that is still access-logged.
	r.Use(
		middleware.RequestID(d.Log),
		middleware.ClientIP(d.Cfg.TrustProxy),
		middleware.Logger(d.Log),
		middleware.Recover(d.Log),
		middleware.CORS(d.Cfg.CORSOrigins),
		middleware.BodyLimit(1<<20),
	)

	r.GET("/healthz", func(c *gin.Context) { respond.OK(c, gin.H{"status": "ok"}) })
	r.GET("/readyz", H(func(c *gin.Context) error {
		if d.Ready != nil {
			ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
			defer cancel()
			if err := d.Ready(ctx); err != nil {
				return apperr.New(http.StatusServiceUnavailable, apperr.UpstreamUnavailable, "The database is not responding.").WithCause(err)
			}
		}
		respond.OK(c, gin.H{"status": "ready"})
		return nil
	}))

	if d.Cfg.IsDev() {
		r.GET("/debug/goroutines", H(func(c *gin.Context) error {
			ip := net.ParseIP(c.RemoteIP())
			if ip == nil || !ip.IsLoopback() {
				return apperr.NotFound("route")
			}
			respond.OK(c, gin.H{"goroutines": runtime.NumGoroutine()})
			return nil
		}))
	}

	api := r.Group("/api/v1")
	for _, m := range d.Modules {
		m.Register(api)
	}

	r.NoRoute(func(c *gin.Context) { respond.Error(c, apperr.NotFound("route")) })
	r.NoMethod(func(c *gin.Context) {
		respond.Error(c, apperr.New(http.StatusMethodNotAllowed, apperr.MethodNotAllowedCode, "That method is not allowed here."))
	})
	return r
}
