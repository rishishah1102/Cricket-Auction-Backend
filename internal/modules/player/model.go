// Package player owns the players collection: the pool an auction sells from.
package player

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

// Statuses.
const (
	StatusUpcoming = "upcoming"
	StatusOnBlock  = "onBlock"
	StatusSold     = "sold"
	StatusUnsold   = "unsold"
)

// Stats are career numbers shown on the player card.
type Stats struct {
	Matches    int     `bson:"matches" json:"matches"`
	Runs       int     `bson:"runs" json:"runs"`
	Wickets    int     `bson:"wickets" json:"wickets"`
	StrikeRate float64 `bson:"strikeRate" json:"strikeRate"`
}

// Sale is present only while the player is sold.
type Sale struct {
	TeamID bson.ObjectID `bson:"teamId" json:"teamId"`
	LotID  bson.ObjectID `bson:"lotId" json:"lotId"`
	Price  money.Cr      `bson:"price" json:"price"`
	SoldAt time.Time     `bson:"soldAt" json:"soldAt"`
}

// Player is one auctionable player (spec 5.1).
type Player struct {
	ID           bson.ObjectID  `bson:"_id" json:"id"`
	AuctionID    bson.ObjectID  `bson:"auctionId" json:"auctionId"`
	Number       int            `bson:"number" json:"number"`
	Name         string         `bson:"name" json:"name"`
	NameLower    string         `bson:"nameLower" json:"-"`
	Country      string         `bson:"country" json:"country"`
	Overseas     bool           `bson:"overseas" json:"overseas"`
	Role         cricket.Role   `bson:"role" json:"role"`
	BattingStyle string         `bson:"battingStyle" json:"battingStyle"`
	BowlingStyle string         `bson:"bowlingStyle" json:"bowlingStyle"`
	BasePrice    money.Cr       `bson:"basePrice" json:"basePrice"`
	Set          string         `bson:"set" json:"set"`
	RealTeam     string         `bson:"realTeam" json:"realTeam"`
	Stats        Stats          `bson:"stats" json:"stats"`
	PhotoURL     string         `bson:"photoUrl" json:"photoUrl"`
	UserID       *bson.ObjectID `bson:"userId,omitempty" json:"userId"`
	CricbuzzName string         `bson:"cricbuzzName" json:"cricbuzzName"`
	// Local auctions: email is the player's identity in the auction; answers
	// hold the custom registration questions. Both are personal data, served
	// to admins only (see AdminView), never in the live room or team views.
	Email      string         `bson:"email,omitempty" json:"-"`
	Answers    map[string]any `bson:"answers,omitempty" json:"-"`
	Source     string         `bson:"source,omitempty" json:"source,omitempty"`
	CricbuzzID int            `bson:"cricbuzzId,omitempty" json:"cricbuzzId"`
	Status     string         `bson:"status" json:"status"`
	Sale       *Sale          `bson:"sale,omitempty" json:"sale"`
	Version    int64          `bson:"version" json:"version"`
	CreatedAt  time.Time      `bson:"createdAt" json:"createdAt"`
	UpdatedAt  time.Time      `bson:"updatedAt" json:"updatedAt"`
}

// Input is the data for a new player. BasePrice nil means the auction default.
type Input struct {
	Name         string
	Role         string
	Country      string
	Overseas     bool
	BasePrice    *money.Cr
	Set          string
	RealTeam     string
	BattingStyle string
	BowlingStyle string
	CricbuzzName string
	PhotoURL     string
	Stats        Stats
	Email        string
	Answers      map[string]any
}

// Patch is a partial update guarded by Version; nil fields are left alone.
type Patch struct {
	Version      int64
	Name         *string
	Role         *string
	Country      *string
	Overseas     *bool
	BasePrice    *money.Cr
	Set          *string
	RealTeam     *string
	BattingStyle *string
	BowlingStyle *string
	CricbuzzName *string
	CricbuzzID   *int // 0 clears the mapping
	PhotoURL     *string
	Stats        *Stats
	Email        *string
	Answers      map[string]any // merged per key; a nil value clears that key
}

// QueueItem is the slice of a player the live queue needs.
type QueueItem struct {
	ID     bson.ObjectID `bson:"_id"`
	Number int           `bson:"number"`
	Set    string        `bson:"set"`
}

// Filter narrows a player listing. After is the last number of the previous page.
type Filter struct {
	Status string
	Role   string
	Set    string
	TeamID *bson.ObjectID
	Q      string
	After  int
	Limit  int
}

// Candidate is the slice of a player that Cricbuzz name matching needs.
type Candidate struct {
	ID           bson.ObjectID `bson:"_id"`
	Name         string        `bson:"name"`
	CricbuzzName string        `bson:"cricbuzzName"`
	RealTeam     string        `bson:"realTeam"`
	Role         cricket.Role  `bson:"role"`
	CricbuzzID   int           `bson:"cricbuzzId"`
}

// Sources.
const (
	SourceAdmin        = "admin"
	SourceRegistration = "registration"
)

// AdminView is a player with the admin-only fields.
type AdminView struct {
	Player
	Email   string         `json:"email,omitempty"`
	Answers map[string]any `json:"answers,omitempty"`
}

// ForAdmin wraps p with its email and answers.
func ForAdmin(p Player) AdminView { return AdminView{Player: p, Email: p.Email, Answers: p.Answers} }
