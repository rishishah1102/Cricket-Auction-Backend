package auth

import (
	"strings"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
)

// RequireAuth rejects requests without a valid Bearer access token.
func RequireAuth(iss *Issuer) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.GetHeader("Authorization")
		scheme, token, ok := strings.Cut(h, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
			respond.Error(c, apperr.Unauthenticated(apperr.UnauthenticatedCode))
			return
		}
		claims, err := iss.Verify(strings.TrimSpace(token))
		if err != nil {
			respond.Error(c, err)
			return
		}
		c.Set("userId", claims.UserID.Hex())
		c.Next()
	}
}

// UserID returns the authenticated user's id, or the zero id when absent.
func UserID(c *gin.Context) bson.ObjectID {
	id, _ := bson.ObjectIDFromHex(c.GetString("userId"))
	return id
}
