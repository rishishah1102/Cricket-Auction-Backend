package auction

import (
	"context"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auth"
)

const memberKey = "auction.member"

// MemberReader loads the caller's membership; it returns a 404 error when absent.
type MemberReader interface {
	GetMember(ctx context.Context, auctionID, userID bson.ObjectID) (Member, error)
}

// RequireMember resolves :auctionId and the caller's membership. Outsiders
// and malformed ids both get 404 "Auction not found." so ids cannot be probed.
func RequireMember(reader MemberReader) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := bson.ObjectIDFromHex(c.Param("auctionId"))
		if err != nil {
			respond.Error(c, apperr.NotFound("auction"))
			return
		}
		m, err := reader.GetMember(c.Request.Context(), id, auth.UserID(c))
		if err != nil {
			respond.Error(c, err)
			return
		}
		c.Set(memberKey, m)
		c.Next()
	}
}

// RequireRole allows only members holding one of roles (403 otherwise).
// It must run after RequireMember.
func RequireRole(roles ...Role) gin.HandlerFunc {
	return func(c *gin.Context) {
		m := CurrentMember(c)
		for _, r := range roles {
			if m.Role == r {
				c.Next()
				return
			}
		}
		respond.Error(c, apperr.Forbidden())
	}
}

// CurrentMember returns the member RequireMember stored (zero value if none).
func CurrentMember(c *gin.Context) Member {
	m, _ := c.Get(memberKey)
	mem, _ := m.(Member)
	return mem
}

// AuctionID returns the :auctionId of a scoped request.
func AuctionID(c *gin.Context) bson.ObjectID { return CurrentMember(c).AuctionID }
