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
	Service  *Service

	Syncer     *Syncer
	CronSecret []byte // empty: the cron endpoint is not registered
}

// Routes mounts the season endpoints under the auction-scoped group.
type Routes struct {
	h        *handler
	auctions *auction.Service
	scoped   func(*gin.RouterGroup) *gin.RouterGroup
}

// NewRoutes returns the registrar; scoped is auction.Module.Scoped.
func NewRoutes(d Deps, scoped func(*gin.RouterGroup) *gin.RouterGroup) *Routes {
	return &Routes{h: &handler{cb: d.Cricbuzz, meter: d.Meter, repo: newRepo(d.DB), svc: d.Service, syncer: d.Syncer, cronSecret: d.CronSecret}, auctions: d.Auctions, scoped: scoped}
}

// Register mounts the routes: admin-only, fantasy auctions only.
func (r *Routes) Register(api *gin.RouterGroup) {
	admin := auction.RequireRole(auction.RoleAdmin)
	fantasy := requireFantasy(r.auctions)
	s := r.scoped(api)
	if len(r.h.cronSecret) > 0 && r.h.syncer != nil {
		api.POST("/internal/season/sync", httpx.H(r.h.cron))
	}
	s.GET("/cricbuzz/matches", admin, fantasy, httpx.H(r.h.matches))
	s.GET("/cricbuzz/usage", admin, fantasy, httpx.H(r.h.usage))
	s.GET("/cricbuzz/series/:seriesId/squads", admin, fantasy, httpx.H(r.h.seriesSquads))
	s.GET("/cricbuzz/series/:seriesId/squads/:squadId", admin, fantasy, httpx.H(r.h.squadPlayers))

	s.GET("/rounds", fantasy, httpx.H(r.h.listRounds))
	s.POST("/rounds", admin, fantasy, httpx.H(r.h.createRound))
	s.PATCH("/rounds/:roundId", admin, fantasy, httpx.H(r.h.updateRound))
	s.DELETE("/rounds/:roundId", admin, fantasy, httpx.H(r.h.deleteRound))
	s.GET("/rounds/:roundId/lineups", fantasy, httpx.H(r.h.listLineups))
	s.PUT("/rounds/:roundId/lineups/:teamId", auction.RequireRole(auction.RoleAdmin, auction.RoleOwner), fantasy, httpx.H(r.h.saveLineup))
	s.GET("/fixtures", fantasy, httpx.H(r.h.listFixtures))
	s.POST("/fixtures", admin, fantasy, httpx.H(r.h.createFixture))
	s.PATCH("/fixtures/:fixtureId", admin, fantasy, httpx.H(r.h.updateFixture))
	s.DELETE("/fixtures/:fixtureId", admin, fantasy, httpx.H(r.h.deleteFixture))
	s.PUT("/fixtures/:fixtureId/points", admin, fantasy, httpx.H(r.h.putPoints))
	s.GET("/fixtures/:fixtureId/points", fantasy, httpx.H(r.h.getPoints))
	s.POST("/fixtures/:fixtureId/points/cricbuzz", admin, fantasy, httpx.H(r.h.cricbuzzPoints))
	s.PUT("/cricbuzz/mappings", admin, fantasy, httpx.H(r.h.putMappings))
	s.POST("/season/sync", admin, fantasy, httpx.H(r.h.sync))
	s.GET("/season/status", admin, fantasy, httpx.H(r.h.syncStatus))
	s.GET("/standings", fantasy, httpx.H(r.h.standings))
	s.GET("/standings/players", fantasy, httpx.H(r.h.playerStandings))
	s.GET("/points/players", fantasy, httpx.H(r.h.pointsGrid))
}
