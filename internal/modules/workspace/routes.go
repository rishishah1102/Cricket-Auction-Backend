package workspace

import (
	"github.com/gin-gonic/gin"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
)

// Routes mounts the hub under the auction-scoped group (any member).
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
	r.scoped(api).GET("/hub", httpx.H(r.h.get))
}
