package player

import (
	"github.com/gin-gonic/gin"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/middleware"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
)

// Routes mounts the player endpoints under the scoped auction group.
type Routes struct {
	h     *handler
	scope func(*gin.RouterGroup) *gin.RouterGroup
}

// NewRoutes returns the player routes; scope is auction.Module.Scoped.
func NewRoutes(svc *Service, scope func(*gin.RouterGroup) *gin.RouterGroup) *Routes {
	return &Routes{h: &handler{svc: svc}, scope: scope}
}

// Register mounts the routes.
func (r *Routes) Register(api *gin.RouterGroup) {
	admin := auction.RequireRole(auction.RoleAdmin)
	s := r.scope(api)
	s.GET("/players", httpx.H(r.h.list))
	s.GET("/players/:playerId", httpx.H(r.h.get))
	s.POST("/players", admin, httpx.H(r.h.create))
	s.PATCH("/players/:playerId", admin, httpx.H(r.h.update))
	s.DELETE("/players/:playerId", admin, httpx.H(r.h.delete))
	s.POST("/players/import", admin, middleware.RouteBodyLimit(importMaxBytes), httpx.H(r.h.importPlayers))
	s.GET("/players/import/template", admin, httpx.H(r.h.template))
	s.POST("/players/cricbuzz", admin, httpx.H(r.h.importCricbuzz))
	s.POST("/players/:playerId/release", admin, httpx.H(r.h.release))
}
