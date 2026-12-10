// Package activity is the per-auction workspace activity log.
package activity

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Activity types.
const (
	TypeAuctionCreated      = "auction.created"
	TypeAuctionUpdated      = "auction.updated"
	TypeMemberJoined        = "member.joined"
	TypeMemberInvited       = "member.invited"
	TypeMemberRoleChanged   = "member.role_changed"
	TypeMemberRemoved       = "member.removed"
	TypeTeamCreated         = "team.created"
	TypeTeamUpdated         = "team.updated"
	TypeTeamDeleted         = "team.deleted"
	TypePlayerCreated       = "player.created"
	TypePlayerUpdated       = "player.updated"
	TypePlayerDeleted       = "player.deleted"
	TypePlayerReleased      = "player.released"
	TypePlayersImported     = "players.imported"
	TypePlayerRegistered    = "player.registered"
	TypeRegistrationUpdated = "registration.updated"
	TypeAuctionLive         = "auction.live"
	TypeAuctionPaused       = "auction.paused"
	TypeAuctionResumed      = "auction.resumed"
	TypeAuctionEnded        = "auction.ended"
	TypeUnsoldRound         = "auction.unsold_round"
	TypeLotSold             = "lot.sold"
	TypeLotUnsold           = "lot.unsold"
	TypeLotSaleUndone       = "lot.sale_undone"

	TypeRoundCreated    = "round.created"
	TypeRoundUpdated    = "round.updated"
	TypeRoundDeleted    = "round.deleted"
	TypeFixtureCreated  = "fixture.created"
	TypeFixtureUpdated  = "fixture.updated"
	TypeFixtureDeleted  = "fixture.deleted"
	TypeLineupSaved     = "lineup.saved"
	TypePointsManual    = "points.manual"
	TypePointsSynced    = "points.synced"
	TypePointsCorrected = "points.corrected"
	TypeCricbuzzMapped  = "cricbuzz.mapped"
)

// Entry is one activity record.
type Entry struct {
	ID        bson.ObjectID `bson:"_id,omitempty" json:"id"`
	AuctionID bson.ObjectID `bson:"auctionId" json:"auctionId"`
	ActorID   bson.ObjectID `bson:"actorId" json:"actorId"`
	ActorName string        `bson:"actorName" json:"actorName"`
	Type      string        `bson:"type" json:"type"`
	Data      bson.M        `bson:"data,omitempty" json:"data,omitempty"`
	CreatedAt time.Time     `bson:"createdAt" json:"createdAt"`
}
