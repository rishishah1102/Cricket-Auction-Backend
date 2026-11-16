// Package team owns teams: identity, purse and squad counters.
package team

import (
	"encoding/json"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

// Purse is a team's budget. Left is derived, never stored.
type Purse struct {
	Total money.Cr `bson:"total" json:"total"`
	Spent money.Cr `bson:"spent" json:"spent"`
}

// MarshalJSON adds the derived "left" field.
func (p Purse) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Total money.Cr `json:"total"`
		Spent money.Cr `json:"spent"`
		Left  money.Cr `json:"left"`
	}{p.Total, p.Spent, p.Total - p.Spent})
}

// Squad holds denormalised squad counters, kept by ApplySquadChange.
type Squad struct {
	Count    int `bson:"count" json:"count"`
	Overseas int `bson:"overseas" json:"overseas"`
	Bat      int `bson:"bat" json:"bat"`
	Bowl     int `bson:"bowl" json:"bowl"`
	AR       int `bson:"ar" json:"ar"`
	WK       int `bson:"wk" json:"wk"`
}

// Team is one team of an auction (spec 5.1).
type Team struct {
	ID        bson.ObjectID `bson:"_id" json:"id"`
	AuctionID bson.ObjectID `bson:"auctionId" json:"auctionId"`
	Name      string        `bson:"name" json:"name"`
	ShortCode string        `bson:"shortCode" json:"shortCode"`
	Color     string        `bson:"color" json:"color"`
	LogoURL   string        `bson:"logoUrl" json:"logoUrl"`
	Purse     Purse         `bson:"purse" json:"purse"`
	Squad     Squad         `bson:"squad" json:"squad"`
	Version   int64         `bson:"version" json:"version"`
	CreatedAt time.Time     `bson:"createdAt" json:"createdAt"`
	UpdatedAt time.Time     `bson:"updatedAt" json:"updatedAt"`
}

// OwnerView is an owner member of a team with display fields.
type OwnerView struct {
	MemberID bson.ObjectID  `json:"memberId"`
	UserID   *bson.ObjectID `json:"userId"`
	Email    string         `json:"email"`
	Name     string         `json:"name"`
	PhotoURL string         `json:"photoUrl"`
}

// PlayerSummary is a squad row, supplied by the players module.
type PlayerSummary struct {
	ID       bson.ObjectID `json:"id"`
	Number   int           `json:"number"`
	Name     string        `json:"name"`
	Role     cricket.Role  `json:"role"`
	Overseas bool          `json:"overseas"`
	Price    money.Cr      `json:"price"`
	PhotoURL string        `json:"photoUrl"`
}

// TeamDetail is a team with its owners and squad.
type TeamDetail struct {
	Team
	Owners  []OwnerView     `json:"owners"`
	Players []PlayerSummary `json:"players"`
}

// CreateInput is the data for a new team.
type CreateInput struct {
	Name      string
	ShortCode string
	Color     string
	LogoURL   string
}

// UpdateInput changes the non-nil fields when Version is current.
type UpdateInput struct {
	Version   int64
	Name      *string
	ShortCode *string
	Color     *string
	LogoURL   *string
}

// SquadInc builds the $inc document for one player entering (sign +1) or
// leaving (sign -1) a squad.
func SquadInc(role cricket.Role, overseas bool, sign int) bson.M {
	inc := bson.M{"squad.count": sign}
	if f := role.SquadField(); f != "" {
		inc["squad."+f] = sign
	}
	if overseas {
		inc["squad.overseas"] = sign
	}
	return inc
}
