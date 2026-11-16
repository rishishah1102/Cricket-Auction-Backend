// Package user owns the users collection and the signed-in user's profile.
package user

import (
	"errors"
	"net/mail"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Profile is the player-facing cricket profile. Empty values mean "not set".
type Profile struct {
	Role         string `bson:"role" json:"role"`
	BattingHand  string `bson:"battingHand" json:"battingHand"`
	BattingOrder string `bson:"battingOrder" json:"battingOrder"`
	BattingStyle string `bson:"battingStyle" json:"battingStyle"`
	BowlingArm   string `bson:"bowlingArm" json:"bowlingArm"`
	BowlingType  string `bson:"bowlingType" json:"bowlingType"`
}

// User is a person who can sign in.
type User struct {
	ID        bson.ObjectID `bson:"_id" json:"id"`
	Email     string        `bson:"email" json:"email"`
	Name      string        `bson:"name" json:"name"`
	Mobile    string        `bson:"mobile" json:"mobile"`
	PhotoURL  string        `bson:"photoUrl" json:"photoUrl"`
	Profile   Profile       `bson:"profile" json:"profile"`
	Onboarded bool          `bson:"onboarded" json:"onboarded"`
	CreatedAt time.Time     `bson:"createdAt" json:"createdAt"`
	UpdatedAt time.Time     `bson:"updatedAt" json:"updatedAt"`
}

// ProfileInput is a partial profile update; nil fields are left alone.
type ProfileInput struct {
	Role         *string `json:"role"`
	BattingHand  *string `json:"battingHand"`
	BattingOrder *string `json:"battingOrder"`
	BattingStyle *string `json:"battingStyle"`
	BowlingArm   *string `json:"bowlingArm"`
	BowlingType  *string `json:"bowlingType"`
}

// UpdateInput is a partial user update; nil fields are left alone.
type UpdateInput struct {
	Name     *string       `json:"name"`
	Mobile   *string       `json:"mobile"`
	PhotoURL *string       `json:"photoUrl"`
	Profile  *ProfileInput `json:"profile"`
}

// NormalizeEmail trims, lowercases and validates a bare email address.
func NormalizeEmail(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > 254 {
		return "", errors.New("invalid email")
	}
	addr, err := mail.ParseAddress(s)
	if err != nil || addr.Address != s || addr.Name != "" {
		return "", errors.New("invalid email")
	}
	if at := strings.LastIndex(s, "@"); !strings.Contains(s[at:], ".") {
		return "", errors.New("invalid email")
	}
	return s, nil
}
