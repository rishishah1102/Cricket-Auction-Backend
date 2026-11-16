package season

import (
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/v2/mongo"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
)

// Deps are the season module's dependencies.
type Deps struct {
	DB       *mongo.Database
	Auctions *auction.Service
	Cricbuzz *cricbuzz.Client
	Meter    *Meter
}

// Routes mounts the season endpoints under the auction-scoped group.
type Routes struct {
	h        *handler
	auctions *auction.Service
	scoped   func(*gin.RouterGroup) *gin.RouterGroup
}

// NewRoutes returns the registrar; scoped is auction.Module.Scoped.
func NewRoutes(d Deps, scoped func(*gin.RouterGroup) *gin.RouterGroup) *Routes {
	return &Routes{h: &handler{cb: d.Cricbuzz, meter: d.Meter, repo: newRepo(d.DB)}, auctions: d.Auctions, scoped: scoped}
}

// Register mounts the routes: admin-only, fantasy auctions only.
func (r *Routes) Register(api *gin.RouterGroup) {
	admin := auction.RequireRole(auction.RoleAdmin)
	fantasy := requireFantasy(r.auctions)
	s := r.scoped(api)
	s.GET("/cricbuzz/matches", admin, fantasy, httpx.H(r.h.matches))
	s.GET("/cricbuzz/usage", admin, fantasy, httpx.H(r.h.usage))
}
