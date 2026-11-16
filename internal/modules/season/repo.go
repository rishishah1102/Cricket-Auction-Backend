package season

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

type repo struct {
	cache *mongo.Collection
}

func newRepo(db *mongo.Database) *repo {
	return &repo{cache: db.Collection(collCache)}
}

// Indexes lists the season module's indexes. The usage and cache collections
// are only read and written by _id.
func Indexes() []mongox.IndexSpec { return nil }

func cacheKey(fixtureMode bool) string {
	if fixtureMode {
		return fixturePrefix + recentCacheID
	}
	return recentCacheID
}

// getRecent returns the cached recent matches, if any.
func (r *repo) getRecent(ctx context.Context, fixtureMode bool) (recentCache, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var c recentCache
	err := r.cache.FindOne(ctx, bson.D{{Key: "_id", Value: cacheKey(fixtureMode)}}).Decode(&c)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return recentCache{}, false, nil
	}
	if err != nil {
		return recentCache{}, false, err
	}
	return c, true, nil
}

// putRecent replaces the cached recent matches.
func (r *repo) putRecent(ctx context.Context, fixtureMode bool, matches []cricbuzz.Match) (recentCache, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	c := recentCache{ID: cacheKey(fixtureMode), Matches: matches, FetchedAt: now, UpdatedAt: now}
	_, err := r.cache.ReplaceOne(ctx, bson.D{{Key: "_id", Value: c.ID}}, c, options.Replace().SetUpsert(true))
	return c, err
}
