// Package auction owns auctions and their members (auctions, auction_members).
package auction

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

// Kinds.
const (
	KindFantasy = "fantasy"
	KindLocal   = "local"
)

// Statuses.
const (
	StatusDraft     = "draft"
	StatusReady     = "ready"
	StatusLive      = "live"
	StatusPaused    = "paused"
	StatusCompleted = "completed"
)

// Bid modes.
const (
	BidOwners     = "owners"
	BidAuctioneer = "auctioneer"
	BidBoth       = "both"
)

// Role is a member's role inside one auction.
type Role string

const (
	RoleAdmin  Role = "admin"
	RoleOwner  Role = "owner"
	RoleViewer Role = "viewer"
)

// Valid reports whether r is a known role.
func (r Role) Valid() bool { return r == RoleAdmin || r == RoleOwner || r == RoleViewer }

// Increment is one bid-step band: bids up to UpTo move by Step. UpTo 0 means no limit.
type Increment struct {
	UpTo money.Cr `bson:"upTo" json:"upTo"`
	Step money.Cr `bson:"step" json:"step"`
}

// Rules are the auction rules, editable until the auction first goes live.
type Rules struct {
	Purse              money.Cr    `bson:"purse" json:"purse"`
	BasePrice          money.Cr    `bson:"basePrice" json:"basePrice"`
	SquadMin           int         `bson:"squadMin" json:"squadMin"`
	SquadMax           int         `bson:"squadMax" json:"squadMax"`
	OverseasMax        int         `bson:"overseasMax" json:"overseasMax"`
	BidMode            string      `bson:"bidMode" json:"bidMode"`
	Increments         []Increment `bson:"increments" json:"increments"`
	ReserveForMinSquad bool        `bson:"reserveForMinSquad" json:"reserveForMinSquad"`
	// Unit is what every amount counts in: "cr" (default), "l" or "k".
	// Only a local auction may pick lakh or thousand.
	Unit string `bson:"unit" json:"unit"`
	// Per-role squad minimums (IPL-style auctions only; 0 means none).
	MinBat  int `bson:"minBat" json:"minBat"`
	MinBowl int `bson:"minBowl" json:"minBowl"`
	MinAR   int `bson:"minAr" json:"minAr"`
	MinWK   int `bson:"minWk" json:"minWk"`
}

// MoneyUnit is the rules' unit, crore when unset.
func (r Rules) MoneyUnit() string {
	if r.Unit == "" {
		return money.UnitCrore
	}
	return r.Unit
}

// Fmt renders an amount in the rules' unit.
func (r Rules) Fmt(c money.Cr) string { return money.FormatIn(c, r.MoneyUnit()) }

// LiveState is the crash-recovery pointer written while an auction runs.
type LiveState struct {
	LotID    *bson.ObjectID `bson:"lotId,omitempty" json:"lotId"`
	LotNo    int            `bson:"lotNo" json:"lotNo"`
	PausedAt *time.Time     `bson:"pausedAt,omitempty" json:"pausedAt"`
	// Round is "main" or "unsold"; empty means main.
	Round string `bson:"round" json:"round"`
	// Skipped lists players moved to the end of the queue, in skip order.
	Skipped []bson.ObjectID `bson:"skipped,omitempty" json:"skipped,omitempty"`
}

// Counts are denormalised totals kept by the modules that change them.
type Counts struct {
	Players int `bson:"players" json:"players"`
	Teams   int `bson:"teams" json:"teams"`
	Sold    int `bson:"sold" json:"sold"`
	Unsold  int `bson:"unsold" json:"unsold"`
}

// Auction is one auction (spec 5.1).
type Auction struct {
	ID          bson.ObjectID `bson:"_id" json:"id"`
	Name        string        `bson:"name" json:"name"`
	ImageURL    string        `bson:"imageUrl" json:"imageUrl"`
	Code        string        `bson:"code" json:"code"`
	Kind        string        `bson:"kind" json:"kind"`
	Status      string        `bson:"status" json:"status"`
	ScheduledAt *time.Time    `bson:"scheduledAt,omitempty" json:"scheduledAt"`
	WentLiveAt  *time.Time    `bson:"wentLiveAt,omitempty" json:"wentLiveAt"`
	CreatedBy   bson.ObjectID `bson:"createdBy" json:"createdBy"`
	Rules       Rules         `bson:"rules" json:"rules"`
	LiveState   *LiveState    `bson:"liveState,omitempty" json:"liveState"`
	Counts      Counts        `bson:"counts" json:"counts"`
	// Registration is the local-auction sign-up form and link; served only
	// through the registration endpoints.
	Registration *Registration `bson:"registration,omitempty" json:"-"`
	Version      int64         `bson:"version" json:"version"`
	CreatedAt    time.Time     `bson:"createdAt" json:"createdAt"`
	UpdatedAt    time.Time     `bson:"updatedAt" json:"updatedAt"`
}

// Member links a user (or a pending invite) to an auction.
type Member struct {
	ID        bson.ObjectID  `bson:"_id" json:"id"`
	AuctionID bson.ObjectID  `bson:"auctionId" json:"auctionId"`
	UserID    *bson.ObjectID `bson:"userId,omitempty" json:"userId"`
	Email     string         `bson:"email" json:"email"`
	Role      Role           `bson:"role" json:"role"`
	TeamID    *bson.ObjectID `bson:"teamId,omitempty" json:"teamId"`
	JoinedAt  time.Time      `bson:"joinedAt" json:"joinedAt"`
	InvitedBy bson.ObjectID  `bson:"invitedBy" json:"invitedBy"`
}

// MemberView is a Member with display fields for the members list.
type MemberView struct {
	Member
	Name     string `json:"name"`
	PhotoURL string `json:"photoUrl"`
	TeamName string `json:"teamName"`
}

// MyAuction is one row of "my auctions".
type MyAuction struct {
	ID          bson.ObjectID  `json:"id"`
	Name        string         `json:"name"`
	ImageURL    string         `json:"imageUrl"`
	Code        string         `json:"code"`
	Kind        string         `json:"kind"`
	Status      string         `json:"status"`
	ScheduledAt *time.Time     `json:"scheduledAt"`
	Counts      Counts         `json:"counts"`
	Role        Role           `json:"role"`
	TeamID      *bson.ObjectID `json:"teamId"`
}

// CreateInput is the data for a new auction.
type CreateInput struct {
	Name        string
	ImageURL    string
	Kind        string
	ScheduledAt *time.Time
	Rules       *Rules
}

// UpdateInput is a partial auction update guarded by Version.
type UpdateInput struct {
	Version     int64
	Name        *string
	ImageURL    *string
	ScheduledAt *time.Time
	Rules       *Rules
}

// InviteInput invites an email address to an auction.
type InviteInput struct {
	Email  string
	Role   Role
	TeamID *string
}

// UpdateMemberInput changes a member's role and/or team.
type UpdateMemberInput struct {
	Role   *Role
	TeamID *string
}
