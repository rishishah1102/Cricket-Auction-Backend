// Package live owns the live auction room: lots, bids, bid rules and the
// per-auction media state.
package live

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

// Lot statuses.
const (
	LotOpen      = "open"
	LotSold      = "sold"
	LotUnsold    = "unsold"
	LotCancelled = "cancelled"
)

// Lot rounds.
const (
	RoundMain   = "main"
	RoundUnsold = "unsold"
)

// Bid sources.
const (
	SourceOwner      = "owner"
	SourceAuctioneer = "auctioneer"
)

// Media projects.
const (
	ProjectPrimary  = "primary"
	ProjectFallback = "fallback"
)

// Top is the denormalised highest bid of a lot.
type Top struct {
	TeamID bson.ObjectID `bson:"teamId" json:"teamId"`
	BidID  bson.ObjectID `bson:"bidId" json:"bidId"`
	Amount money.Cr      `bson:"amount" json:"amount"`
}

// Lot is one player on the block.
type Lot struct {
	ID        bson.ObjectID `bson:"_id" json:"id"`
	AuctionID bson.ObjectID `bson:"auctionId" json:"auctionId"`
	PlayerID  bson.ObjectID `bson:"playerId" json:"playerId"`
	LotNo     int           `bson:"lotNo" json:"lotNo"`
	Round     string        `bson:"round" json:"round"`
	Status    string        `bson:"status" json:"status"`
	OpenedAt  time.Time     `bson:"openedAt" json:"openedAt"`
	ClosedAt  *time.Time    `bson:"closedAt,omitempty" json:"closedAt"`
	Top       *Top          `bson:"top,omitempty" json:"top"`
	// FromUnsold marks a lot opened for a player that was unsold, so a skip
	// puts the player back there.
	FromUnsold bool `bson:"fromUnsold,omitempty" json:"-"`
}

// Bid is one accepted bid. Bids are append-only; an undo flips Undone.
type Bid struct {
	ID        bson.ObjectID `bson:"_id" json:"id"`
	AuctionID bson.ObjectID `bson:"auctionId" json:"auctionId"`
	LotID     bson.ObjectID `bson:"lotId" json:"lotId"`
	TeamID    bson.ObjectID `bson:"teamId" json:"teamId"`
	PlacedBy  bson.ObjectID `bson:"placedBy" json:"placedBy"`
	Amount    money.Cr      `bson:"amount" json:"amount"`
	Source    string        `bson:"source" json:"source"`
	Undone    bool          `bson:"undone" json:"undone"`
	CreatedAt time.Time     `bson:"createdAt" json:"createdAt"`
}

// MediaState is the per-auction call state (one document per auction).
type MediaState struct {
	AuctionID  bson.ObjectID `bson:"_id" json:"auctionId"`
	Project    string        `bson:"project" json:"project"`
	MicsLocked bool          `bson:"micsLocked" json:"micsLocked"`
	UpdatedAt  time.Time     `bson:"updatedAt" json:"updatedAt"`
}
