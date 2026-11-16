package user

import (
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/v2/bson"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
)

// Routes serves /me. Authentication is injected so this package does not
// depend on auth (auth depends on user).
type Routes struct {
	h           *handler
	requireAuth gin.HandlerFunc
}

func NewRoutes(svc *Service, requireAuth gin.HandlerFunc, userID func(*gin.Context) bson.ObjectID) *Routes {
	return &Routes{h: &handler{svc: svc, userID: userID}, requireAuth: requireAuth}
}

func (r *Routes) Register(api *gin.RouterGroup) {
	g := api.Group("", r.requireAuth)
	g.GET("/me", httpx.H(r.h.me))
	g.PATCH("/me", httpx.H(r.h.updateMe))
}
