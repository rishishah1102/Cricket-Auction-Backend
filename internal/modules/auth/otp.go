package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

const (
	otpCollection = "otp_codes"
	otpTTL        = 10 * time.Minute
	otpCooldown   = 45 * time.Second
	otpWindow     = time.Hour
	otpMaxSends   = 5
	otpMaxTries   = 5
)

type otpStore struct {
	c      *mongo.Collection
	secret []byte
}

func newOTPStore(db *mongo.Database, secret []byte) *otpStore {
	return &otpStore{c: db.Collection(otpCollection), secret: secret}
}

// newCode returns 6 random digits.
func newCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func (s *otpStore) hash(email, code string) string {
	m := hmac.New(sha256.New, s.secret)
	m.Write([]byte(email + ":" + code))
	return hex.EncodeToString(m.Sum(nil))
}

func rateLimited(msg string) *apperr.Error {
	return apperr.New(http.StatusTooManyRequests, apperr.RateLimited, msg)
}

// issue enforces cooldown and the hourly cap, then stores a fresh code for
// email (resetting attempts) and returns the plain code to send.
func (s *otpStore) issue(ctx context.Context, email string, now time.Time) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()

	var cur otpDoc
	err := s.c.FindOne(ctx, bson.D{{Key: "email", Value: email}}).Decode(&cur)
	exists := true
	if errors.Is(err, mongo.ErrNoDocuments) {
		exists = false
	} else if err != nil {
		return "", apperr.Internal(err)
	}

	sent, windowStart := 1, now
	if exists {
		if now.Sub(cur.LastSentAt) < otpCooldown {
			return "", rateLimited("Wait a few seconds before asking for another code.")
		}
		if now.Before(cur.WindowStart.Add(otpWindow)) {
			if cur.SentCount >= otpMaxSends {
				return "", rateLimited("Too many codes requested. Try again in a while.")
			}
			sent, windowStart = cur.SentCount+1, cur.WindowStart
		}
	}

	code, err := newCode()
	if err != nil {
		return "", apperr.Internal(err)
	}
	// The TTL monitor must never delete a document whose code is still valid.
	docExpiry := windowStart.Add(otpWindow)
	if ce := now.Add(otpTTL); ce.After(docExpiry) {
		docExpiry = ce
	}
	fields := bson.D{
		{Key: "codeHash", Value: s.hash(email, code)},
		{Key: "attempts", Value: 0},
		{Key: "sentCount", Value: sent},
		{Key: "windowStart", Value: windowStart},
		{Key: "lastSentAt", Value: now},
		{Key: "codeExpiresAt", Value: now.Add(otpTTL)},
		{Key: "expiresAt", Value: docExpiry},
	}

	if !exists {
		doc := append(bson.D{{Key: "email", Value: email}}, fields...)
		if _, err := s.c.InsertOne(ctx, doc); err != nil {
			if mongox.IsDuplicateKey(err) {
				return "", rateLimited("Wait a few seconds before asking for another code.")
			}
			return "", apperr.Internal(err)
		}
		return code, nil
	}
	// Optimistic guard: only replace the document we inspected.
	res, err := s.c.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: cur.ID}, {Key: "lastSentAt", Value: cur.LastSentAt}},
		bson.D{{Key: "$set", Value: fields}})
	if err != nil {
		return "", apperr.Internal(err)
	}
	if res.MatchedCount == 0 {
		return "", rateLimited("Wait a few seconds before asking for another code.")
	}
	return code, nil
}

// reopenCooldown lets the user retry at once after a mail failure.
func (s *otpStore) reopenCooldown(ctx context.Context, email string) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := s.c.UpdateOne(ctx, bson.D{{Key: "email", Value: email}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "lastSentAt", Value: time.Unix(0, 0).UTC()}}}})
	if err != nil {
		logx.From(ctx).Warn("reopen otp cooldown failed", logx.Email("email", email), zap.Error(err))
	}
}

// check validates code for email, consuming one attempt. On success the
// document is deleted so the code works once.
func (s *otpStore) check(ctx context.Context, email, code string, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()

	var doc otpDoc
	err := s.c.FindOneAndUpdate(ctx,
		bson.D{{Key: "email", Value: email}, {Key: "attempts", Value: bson.D{{Key: "$lt", Value: otpMaxTries}}}},
		bson.D{{Key: "$inc", Value: bson.D{{Key: "attempts", Value: 1}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		n, cerr := s.c.CountDocuments(ctx, bson.D{{Key: "email", Value: email}})
		if cerr != nil {
			return apperr.Internal(cerr)
		}
		if n > 0 {
			return tooManyAttempts()
		}
		return otpInvalid()
	}
	if err != nil {
		return apperr.Internal(err)
	}
	if now.After(doc.CodeExpiresAt) {
		return apperr.New(http.StatusUnprocessableEntity, apperr.OTPExpired, "That code has expired. Ask for a new one.")
	}
	if !hmac.Equal([]byte(s.hash(email, code)), []byte(doc.CodeHash)) {
		return otpInvalid()
	}
	res, err := s.c.DeleteOne(ctx, bson.D{{Key: "_id", Value: doc.ID}, {Key: "codeHash", Value: doc.CodeHash}})
	if err != nil {
		return apperr.Internal(err)
	}
	if res.DeletedCount == 0 {
		return otpInvalid() // a concurrent verify consumed it
	}
	return nil
}

func otpInvalid() *apperr.Error {
	return apperr.New(http.StatusUnprocessableEntity, apperr.OTPInvalid, "That code isn't right.")
}

func tooManyAttempts() *apperr.Error {
	return apperr.New(http.StatusTooManyRequests, apperr.OTPTooManyAttempts, "Too many tries. Ask for a new code.")
}
