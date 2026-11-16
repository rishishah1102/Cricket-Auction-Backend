package auth

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
)

// AccessTTL is how long an access token lives.
const AccessTTL = 15 * time.Minute

// Claims identifies the caller and the session that minted the token.
type Claims struct {
	UserID    bson.ObjectID
	SessionID bson.ObjectID
}

type jwtClaims struct {
	SessionID string `json:"sid"`
	jwt.RegisteredClaims
}

// Issuer signs and verifies HS256 access tokens.
type Issuer struct {
	secret []byte
	ttl    time.Duration
	now    func() time.Time
}

func NewIssuer(secret []byte) *Issuer {
	return &Issuer{secret: secret, ttl: AccessTTL, now: time.Now}
}

// Issue returns a signed token and its expiry.
func (i *Issuer) Issue(userID, sessionID bson.ObjectID) (string, time.Time, error) {
	now := i.now().UTC()
	exp := now.Add(i.ttl)
	claims := jwtClaims{
		SessionID: sessionID.Hex(),
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID.Hex(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(i.secret)
	if err != nil {
		return "", time.Time{}, err
	}
	return s, exp, nil
}

// Verify checks signature (HS256 only) and expiry.
func (i *Issuer) Verify(token string) (Claims, error) {
	var c jwtClaims
	_, err := jwt.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return i.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithTimeFunc(i.now),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return Claims{}, apperr.Unauthenticated(apperr.TokenExpired)
		}
		return Claims{}, apperr.Unauthenticated(apperr.UnauthenticatedCode)
	}
	uid, err := bson.ObjectIDFromHex(c.Subject)
	if err != nil {
		return Claims{}, apperr.Unauthenticated(apperr.UnauthenticatedCode)
	}
	sid, err := bson.ObjectIDFromHex(c.SessionID)
	if err != nil {
		return Claims{}, apperr.Unauthenticated(apperr.UnauthenticatedCode)
	}
	return Claims{UserID: uid, SessionID: sid}, nil
}
