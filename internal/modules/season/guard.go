package season

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
)

// requireFantasy allows only fantasy auctions; it must run after RequireMember.
func requireFantasy(auctions *auction.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		a, err := auctions.Get(c.Request.Context(), auction.AuctionID(c))
		if err != nil {
			respond.Error(c, err)
			return
		}
		if a.Kind != auction.KindFantasy {
			respond.Error(c, apperr.New(http.StatusConflict, apperr.NotFantasy, "Season points are for fantasy auctions only."))
			return
		}
		c.Next()
	}
}
