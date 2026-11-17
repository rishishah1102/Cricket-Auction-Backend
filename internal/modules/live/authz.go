package live

import (
	"context"
	"sync"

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
	// Both reads in parallel: a reconnect storm after a restart pays one
	// round trip per handshake, not two. The membership error wins, so an
	// outsider always gets NOT_FOUND.
	var (
		u    user.User
		uErr error
		wg   sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		u, uErr = a.users.Get(ctx, c.UserID)
	}()
	m, err := a.members.GetMember(ctx, auctionID, c.UserID)
	wg.Wait()
	if err != nil {
		return realtime.Peer{}, err
	}
	if uErr != nil {
		return realtime.Peer{}, uErr
	}
	return realtime.Peer{UserID: c.UserID, Name: u.Name, Role: string(m.Role), TeamID: m.TeamID}, nil
}
