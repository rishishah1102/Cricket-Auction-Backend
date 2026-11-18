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
	db       *mongo.Database
	cache    *mongo.Collection
	rounds   *mongo.Collection
	fixtures *mongo.Collection
	lineups  *mongo.Collection
	points   *mongo.Collection
	scores   *mongo.Collection
	players  *mongo.Collection
	cards    *mongo.Collection
	state    *mongo.Collection
}

func newRepo(db *mongo.Database) *repo {
	return &repo{
		db: db, cache: db.Collection(collCache),
		rounds: db.Collection(collRounds), fixtures: db.Collection(collFixtures),
		lineups: db.Collection(collLineups), points: db.Collection(collPoints),
		scores: db.Collection(collScores), players: db.Collection(collPlayers),
		cards: db.Collection(collScorecards), state: db.Collection(collState),
	}
}

// Indexes lists the season module's indexes. The usage and cache collections
// are only read and written by _id.
func Indexes() []mongox.IndexSpec {
	return []mongox.IndexSpec{
		{Collection: collRounds, Models: []mongo.IndexModel{
			{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "number", Value: 1}}, Options: options.Index().SetUnique(true)},
			{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "frozenAt", Value: 1}, {Key: "locksAt", Value: 1}}},
		}},
		{Collection: collLineups, Models: []mongo.IndexModel{
			{Keys: bson.D{{Key: "roundId", Value: 1}, {Key: "teamId", Value: 1}}, Options: options.Index().SetUnique(true)},
			{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "teamId", Value: 1}, {Key: "roundNumber", Value: -1}}},
		}},
		{Collection: collPoints, Models: []mongo.IndexModel{
			{Keys: bson.D{{Key: "fixtureId", Value: 1}, {Key: "playerId", Value: 1}}, Options: options.Index().SetUnique(true)},
			{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "playerId", Value: 1}}},
			{Keys: bson.D{{Key: "roundId", Value: 1}, {Key: "playerId", Value: 1}}},
		}},
		{Collection: collScores, Models: []mongo.IndexModel{
			{Keys: bson.D{{Key: "roundId", Value: 1}, {Key: "teamId", Value: 1}}, Options: options.Index().SetUnique(true)},
			{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "teamId", Value: 1}}},
		}},
		{Collection: collFixtures, Models: []mongo.IndexModel{
			{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "number", Value: 1}}, Options: options.Index().SetUnique(true)},
			{Keys: bson.D{{Key: "roundId", Value: 1}}},
			{
				Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "cricbuzzMatchId", Value: 1}},
				Options: options.Index().SetUnique(true).
					SetPartialFilterExpression(bson.D{{Key: "cricbuzzMatchId", Value: bson.D{{Key: "$gt", Value: 0}}}}),
			},
			{Keys: bson.D{{Key: "status", Value: 1}, {Key: "startsAt", Value: 1}}},
			{Keys: bson.D{{Key: "status", Value: 1}, {Key: "rechecked", Value: 1}, {Key: "recheckAt", Value: 1}}},
		}},
	}
}

// Cascade removes every season row of a deleted auction.
type Cascade struct{ db *mongo.Database }

// NewCascade returns the auction-delete cascade for the season collections.
func NewCascade(db *mongo.Database) *Cascade { return &Cascade{db: db} }

// DeleteByAuction deletes the season rows of an auction (draft-only, so cheap).
func (c *Cascade) DeleteByAuction(ctx context.Context, auctionID bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	for _, name := range []string{collRounds, collFixtures, collLineups, collPoints, collScores} {
		if _, err := c.db.Collection(name).DeleteMany(ctx, bson.D{{Key: "auctionId", Value: auctionID}}); err != nil {
			return err
		}
	}
	if _, err := c.db.Collection(collState).DeleteOne(ctx, bson.D{{Key: "_id", Value: auctionID}}); err != nil {
		return err
	}
	return nil
}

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
