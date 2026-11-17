package live

import (
	"github.com/gin-gonic/gin"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auth"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
)

type handler struct{ hub *realtime.Hub }

// snapshot returns the same state a WebSocket client gets on join, for
// clients that have not opened a socket yet.
func (h *handler) snapshot(c *gin.Context) error {
	m := auction.CurrentMember(c)
	b, err := h.hub.Snapshot(c.Request.Context(), m.AuctionID, realtime.Peer{
		UserID: auth.UserID(c), Role: string(m.Role), TeamID: m.TeamID,
	})
	if err != nil {
		return err
	}
	respond.OK(c, b)
	return nil
}
