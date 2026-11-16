package user

import (
	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/v2/bson"

	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
)

type handler struct {
	svc    *Service
	userID func(*gin.Context) bson.ObjectID
}

func (h *handler) me(c *gin.Context) error {
	u, err := h.svc.Get(c.Request.Context(), h.userID(c))
	if err != nil {
		return err
	}
	respond.OK(c, u)
	return nil
}

func (h *handler) updateMe(c *gin.Context) error {
	var in UpdateInput
	if err := httpx.BindJSON(c, &in); err != nil {
		return err
	}
	u, err := h.svc.UpdateProfile(c.Request.Context(), h.userID(c), in)
	if err != nil {
		return err
	}
	respond.OK(c, u)
	return nil
}
