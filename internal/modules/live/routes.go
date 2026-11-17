package live

import (
	"github.com/gin-gonic/gin"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
)

// Routes mounts the live REST endpoints under the auction-scoped group.
type Routes struct {
	h      *handler
	scoped func(*gin.RouterGroup) *gin.RouterGroup
}

// NewRoutes returns the registrar; scoped is auction.Module.Scoped.
func NewRoutes(hub *realtime.Hub, scoped func(*gin.RouterGroup) *gin.RouterGroup) *Routes {
	return &Routes{h: &handler{hub: hub}, scoped: scoped}
}

// Register mounts the routes.
func (r *Routes) Register(api *gin.RouterGroup) {
	r.scoped(api).GET("/live", httpx.H(r.h.snapshot))
}
