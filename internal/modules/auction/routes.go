package auction

import (
	"github.com/gin-gonic/gin"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
)

// Module wires the auction services and routes.
type Module struct {
	Service     *Service
	Members     *MembersService
	h           *handler
	requireAuth gin.HandlerFunc
}

// NewModule builds the module. requireAuth is the shared auth middleware.
func NewModule(d Deps, requireAuth gin.HandlerFunc) *Module {
	r, m := newRepo(d.DB), newMembersRepo(d.DB)
	svc := newService(d, r, m)
	ms := newMembersService(d, r, m)
	return &Module{Service: svc, Members: ms, h: &handler{svc: svc, members: ms}, requireAuth: requireAuth}
}

// Scoped returns /auctions/:auctionId with authentication and membership
// applied. Later modules mount their routes on it.
func (m *Module) Scoped(api *gin.RouterGroup) *gin.RouterGroup {
	return api.Group("/auctions/:auctionId", m.requireAuth, RequireMember(m.Members))
}

// Register mounts the auction and member routes.
func (m *Module) Register(api *gin.RouterGroup) {
	authed := api.Group("", m.requireAuth)
	authed.POST("/auctions", httpx.H(m.h.create))
	authed.POST("/auctions/join", httpx.H(m.h.join))
	authed.GET("/me/auctions", httpx.H(m.h.listMine))

	admin := RequireRole(RoleAdmin)
	s := m.Scoped(api)
	s.GET("", httpx.H(m.h.get))
	s.PATCH("", admin, httpx.H(m.h.update))
	s.DELETE("", admin, httpx.H(m.h.delete))
	s.GET("/members", httpx.H(m.h.listMembers))
	s.POST("/members", admin, httpx.H(m.h.invite))
	s.PATCH("/members/:memberId", admin, httpx.H(m.h.updateMember))
	s.DELETE("/members/:memberId", admin, httpx.H(m.h.removeMember))
	s.GET("/registration", httpx.H(m.h.getRegistration))
	s.PUT("/registration/form", admin, httpx.H(m.h.saveForm))
	s.PUT("/registration/link", admin, httpx.H(m.h.setLink))
	s.POST("/registration/link/rotate", admin, httpx.H(m.h.rotateLink))
}
