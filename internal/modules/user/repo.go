package user

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

const (
	collection = "users"
	opTimeout  = 5 * time.Second
)

// Indexes lists the indexes the users collection needs.
func Indexes() []mongox.IndexSpec {
	return []mongox.IndexSpec{{
		Collection: collection,
		Models: []mongo.IndexModel{
			{Keys: bson.D{{Key: "email", Value: 1}}, Options: options.Index().SetUnique(true)},
		},
	}}
}

type repo struct{ c *mongo.Collection }

func newRepo(db *mongo.Database) *repo { return &repo{c: db.Collection(collection)} }

func (r *repo) get(ctx context.Context, id bson.ObjectID) (User, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var u User
	err := r.c.FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&u)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return User{}, apperr.NotFound("user")
	}
	if err != nil {
		return User{}, apperr.Internal(err)
	}
	return u, nil
}

func (r *repo) getByEmail(ctx context.Context, email string) (User, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var u User
	err := r.c.FindOne(ctx, bson.D{{Key: "email", Value: email}}).Decode(&u)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return User{}, apperr.NotFound("user")
	}
	if err != nil {
		return User{}, apperr.Internal(err)
	}
	return u, nil
}

// upsert inserts a new user when none has email. It reports whether it inserted.
func (r *repo) upsert(ctx context.Context, email string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	update := bson.D{{Key: "$setOnInsert", Value: bson.D{
		{Key: "email", Value: email},
		{Key: "name", Value: ""},
		{Key: "mobile", Value: ""},
		{Key: "photoUrl", Value: ""},
		{Key: "profile", Value: Profile{}},
		{Key: "onboarded", Value: false},
		{Key: "createdAt", Value: now},
		{Key: "updatedAt", Value: now},
	}}}
	// ReturnDocument Before yields ErrNoDocuments exactly when the upsert inserted.
	opts := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.Before).
		SetProjection(bson.D{{Key: "_id", Value: 1}})
	err := r.c.FindOneAndUpdate(ctx, bson.D{{Key: "email", Value: email}}, update, opts).Err()
	switch {
	case errors.Is(err, mongo.ErrNoDocuments):
		return true, nil
	case err != nil:
		return false, err
	}
	return false, nil
}

func (r *repo) update(ctx context.Context, id bson.ObjectID, set bson.D) (User, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var u User
	opts := options.FindOneAndUpdate().SetReturnDocument(options.After)
	err := r.c.FindOneAndUpdate(ctx, bson.D{{Key: "_id", Value: id}}, bson.D{{Key: "$set", Value: set}}, opts).Decode(&u)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return User{}, apperr.NotFound("user")
	}
	if err != nil {
		return User{}, apperr.Internal(err)
	}
	return u, nil
}

// markOnboarded flips onboarded when name and role are both set. It reports
// whether it changed the document.
func (r *repo) markOnboarded(ctx context.Context, id bson.ObjectID) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	res, err := r.c.UpdateOne(ctx, bson.D{
		{Key: "_id", Value: id},
		{Key: "onboarded", Value: false},
		{Key: "name", Value: bson.D{{Key: "$ne", Value: ""}}},
		{Key: "profile.role", Value: bson.D{{Key: "$ne", Value: ""}}},
	}, bson.D{{Key: "$set", Value: bson.D{{Key: "onboarded", Value: true}}}})
	if err != nil {
		return false, apperr.Internal(err)
	}
	return res.ModifiedCount > 0, nil
}
