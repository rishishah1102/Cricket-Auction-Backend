package workspace

import (
	"github.com/gin-gonic/gin"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
)

type handler struct{ svc *Service }

func (h *handler) get(c *gin.Context) error {
	hub, err := h.svc.Get(c.Request.Context(), auction.AuctionID(c))
	if err != nil {
		return err
	}
	respond.OK(c, hub)
	return nil
}
