package live

import (
	"github.com/gin-gonic/gin"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
)

// Routes mounts the live REST endpoints under the auction-scoped group.
type Routes struct {
	h      *handler
	scoped func(*gin.RouterGroup) *gin.RouterGroup
}

// NewRoutes returns the registrar; scoped is auction.Module.Scoped.
func NewRoutes(hub *realtime.Hub, media *MediaService, scoped func(*gin.RouterGroup) *gin.RouterGroup) *Routes {
	return &Routes{h: &handler{hub: hub, media: media}, scoped: scoped}
}

// Register mounts the routes.
func (r *Routes) Register(api *gin.RouterGroup) {
	s := r.scoped(api)
	admin := auction.RequireRole(auction.RoleAdmin)
	s.GET("/live", httpx.H(r.h.snapshot))
	calls := r.h.media.RequireCalls()
	s.POST("/live/media-token", calls, httpx.H(r.h.mediaToken))
	s.POST("/live/media/mute-all", admin, calls, httpx.H(r.h.muteAll))
	s.POST("/live/media/mics", admin, calls, httpx.H(r.h.mics))
	s.GET("/live/media/usage", admin, calls, httpx.H(r.h.usage))
	s.POST("/live/media/project", admin, calls, httpx.H(r.h.project))
}
