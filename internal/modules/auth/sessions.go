package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

const (
	sessionCollection = "sessions"
	sessionTTL        = 30 * 24 * time.Hour
)

type sessionStore struct{ c *mongo.Collection }

func newSessionStore(db *mongo.Database) *sessionStore {
	return &sessionStore{c: db.Collection(sessionCollection)}
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// create stores a new session and returns it with the plain refresh token.
func (s *sessionStore) create(ctx context.Context, userID bson.ObjectID, ua, ip string, now time.Time) (sessionDoc, string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return sessionDoc{}, "", apperr.Internal(err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	doc := sessionDoc{
		ID:         bson.NewObjectID(),
		UserID:     userID,
		TokenHash:  hashToken(token),
		UserAgent:  ua,
		IP:         ip,
		CreatedAt:  now,
		LastUsedAt: now,
		ExpiresAt:  now.Add(sessionTTL),
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	if _, err := s.c.InsertOne(ctx, doc); err != nil {
		return sessionDoc{}, "", apperr.Internal(err)
	}
	return doc, token, nil
}

// rotate revokes the live session for token and returns it. A revoked token
// being presented again means theft: every session of that user is revoked.
func (s *sessionStore) rotate(ctx context.Context, token string, now time.Time) (sessionDoc, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	hash := hashToken(token)

	var doc sessionDoc
	err := s.c.FindOneAndUpdate(ctx,
		bson.D{
			{Key: "tokenHash", Value: hash},
			{Key: "revokedAt", Value: nil},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		},
		bson.D{{Key: "$set", Value: bson.D{{Key: "revokedAt", Value: now}, {Key: "lastUsedAt", Value: now}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&doc)
	if err == nil {
		return doc, nil
	}
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return sessionDoc{}, apperr.Internal(err)
	}

	var old sessionDoc
	err = s.c.FindOne(ctx, bson.D{{Key: "tokenHash", Value: hash}},
		options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}, {Key: "userId", Value: 1}, {Key: "revokedAt", Value: 1}})).Decode(&old)
	if err == nil && old.RevokedAt != nil {
		// Mark the presented session first so a rotation in flight can see it.
		_, _ = s.c.UpdateOne(ctx, bson.D{{Key: "_id", Value: old.ID}},
			bson.D{{Key: "$set", Value: bson.D{{Key: "reuseAt", Value: now}}}})
		if rerr := s.revokeAll(ctx, old.UserID, now); rerr != nil {
			return sessionDoc{}, rerr
		}
	}
	return sessionDoc{}, apperr.Unauthenticated(apperr.UnauthenticatedCode)
}

func (s *sessionStore) revokeAll(ctx context.Context, userID bson.ObjectID, now time.Time) error {
	_, err := s.c.UpdateMany(ctx,
		bson.D{{Key: "userId", Value: userID}, {Key: "revokedAt", Value: nil}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "revokedAt", Value: now}}}})
	if err != nil {
		return apperr.Internal(err)
	}
	return nil
}

// revoke revokes the session for token; unknown or already revoked tokens are fine.
func (s *sessionStore) revoke(ctx context.Context, token string) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := s.c.UpdateOne(ctx,
		bson.D{{Key: "tokenHash", Value: hashToken(token)}, {Key: "revokedAt", Value: nil}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "revokedAt", Value: mongox.Now()}}}})
	if err != nil {
		return apperr.Internal(err)
	}
	return nil
}

// reuseDetected reports whether the (already revoked) session id had its token
// replayed, meaning every session of the user is being revoked. Errors count
// as detected: failing closed is safe here.
func (s *sessionStore) reuseDetected(ctx context.Context, id bson.ObjectID) bool {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var d sessionDoc
	err := s.c.FindOne(ctx, bson.D{{Key: "_id", Value: id}},
		options.FindOne().SetProjection(bson.D{{Key: "reuseAt", Value: 1}})).Decode(&d)
	return err != nil || d.ReuseAt != nil
}
