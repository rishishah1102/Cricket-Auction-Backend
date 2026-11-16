package auth

import (
	"github.com/gin-gonic/gin"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
)

// Routes serves the public /auth endpoints.
type Routes struct{ h *handler }

func NewRoutes(svc *Service) *Routes { return &Routes{h: &handler{svc: svc}} }

func (r *Routes) Register(api *gin.RouterGroup) {
	g := api.Group("/auth")
	g.POST("/otp/request", httpx.H(r.h.requestOTP))
	g.POST("/otp/verify", httpx.H(r.h.verify))
	g.POST("/refresh", httpx.H(r.h.refresh))
	g.POST("/logout", httpx.H(r.h.logout))
}
