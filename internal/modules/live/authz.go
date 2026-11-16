package live

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auth"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/user"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
)

// TokenVerifier checks an access token (implemented by auth.Issuer).
type TokenVerifier interface {
	Verify(token string) (auth.Claims, error)
}

// MemberGetter reads a user's membership; it returns 404 when absent.
type MemberGetter interface {
	GetMember(ctx context.Context, auctionID, userID bson.ObjectID) (auction.Member, error)
}

// UserGetter reads a user's profile.
type UserGetter interface {
	Get(ctx context.Context, id bson.ObjectID) (user.User, error)
}

// Authorizer turns the first WebSocket message's token into a room Peer.
type Authorizer struct {
	tokens  TokenVerifier
	members MemberGetter
	users   UserGetter
}

var _ realtime.Authorizer = (*Authorizer)(nil)

// NewAuthorizer builds the authorizer. All dependencies are required.
func NewAuthorizer(t TokenVerifier, m MemberGetter, u UserGetter) *Authorizer {
	if t == nil || m == nil || u == nil {
		panic("live: NewAuthorizer is missing a required dependency")
	}
	return &Authorizer{tokens: t, members: m, users: u}
}

// Authorize verifies the token (UNAUTHENTICATED / TOKEN_EXPIRED) and the
// membership (NOT_FOUND for outsiders). A pending invite has no userId, so it
// never matches.
func (a *Authorizer) Authorize(ctx context.Context, token string, auctionID bson.ObjectID) (realtime.Peer, error) {
	c, err := a.tokens.Verify(token)
	if err != nil {
		return realtime.Peer{}, err
	}
	m, err := a.members.GetMember(ctx, auctionID, c.UserID)
	if err != nil {
		return realtime.Peer{}, err
	}
	u, err := a.users.Get(ctx, c.UserID)
	if err != nil {
		return realtime.Peer{}, err
	}
	return realtime.Peer{UserID: c.UserID, Name: u.Name, Role: string(m.Role), TeamID: m.TeamID}, nil
}
