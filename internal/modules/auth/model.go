// Package auth implements email-OTP sign-in, short-lived access tokens and
// rotating refresh sessions.
package auth

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/user"
)

const opTimeout = 5 * time.Second

// SignInHook runs after every successful sign-in. A hook error is logged and
// never fails the sign-in.
type SignInHook interface {
	OnSignIn(ctx context.Context, userID bson.ObjectID, email string) error
}

// Result is what a successful verify or refresh returns.
type Result struct {
	AccessToken  string    `json:"accessToken"`
	RefreshToken string    `json:"refreshToken"`
	ExpiresAt    time.Time `json:"expiresAt"`
	User         user.User `json:"user"`
	IsNew        bool      `json:"isNew"`
}

// otpDoc is one live code per email. expiresAt is the document TTL (end of the
// send window); codeExpiresAt is when the code itself stops working.
type otpDoc struct {
	ID            bson.ObjectID `bson:"_id"`
	Email         string        `bson:"email"`
	CodeHash      string        `bson:"codeHash"`
	Attempts      int           `bson:"attempts"`
	SentCount     int           `bson:"sentCount"`
	WindowStart   time.Time     `bson:"windowStart"`
	LastSentAt    time.Time     `bson:"lastSentAt"`
	CodeExpiresAt time.Time     `bson:"codeExpiresAt"`
	ExpiresAt     time.Time     `bson:"expiresAt"`
}

// sessionDoc is one refresh token.
type sessionDoc struct {
	ID         bson.ObjectID `bson:"_id"`
	UserID     bson.ObjectID `bson:"userId"`
	TokenHash  string        `bson:"tokenHash"`
	UserAgent  string        `bson:"userAgent"`
	IP         string        `bson:"ip"`
	CreatedAt  time.Time     `bson:"createdAt"`
	LastUsedAt time.Time     `bson:"lastUsedAt"`
	ExpiresAt  time.Time     `bson:"expiresAt"`
	RevokedAt  *time.Time    `bson:"revokedAt"`
	// ReuseAt is set on a revoked session when its token is presented again.
	ReuseAt *time.Time `bson:"reuseAt,omitempty"`
}
