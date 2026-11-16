package team

import (
	"github.com/gin-gonic/gin"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
)

// Routes mounts team endpoints under the auction-scoped group.
type Routes struct {
	h      *handler
	scoped func(*gin.RouterGroup) *gin.RouterGroup
}

// NewRoutes returns the registrar; scoped is auction.Module.Scoped.
func NewRoutes(svc *Service, scoped func(*gin.RouterGroup) *gin.RouterGroup) *Routes {
	return &Routes{h: &handler{svc: svc}, scoped: scoped}
}

// Register mounts the routes.
func (r *Routes) Register(api *gin.RouterGroup) {
	admin := auction.RequireRole(auction.RoleAdmin)
	s := r.scoped(api)
	s.GET("/teams", httpx.H(r.h.list))
	s.GET("/teams/:teamId", httpx.H(r.h.get))
	s.POST("/teams", admin, httpx.H(r.h.create))
	s.PATCH("/teams/:teamId", admin, httpx.H(r.h.update))
	s.DELETE("/teams/:teamId", admin, httpx.H(r.h.delete))
}
