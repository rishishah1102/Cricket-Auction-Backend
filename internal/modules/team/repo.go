package team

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
	teamsColl = "teams"
	opTimeout = 5 * time.Second
)

// Indexes lists the indexes of the teams collection.
func Indexes() []mongox.IndexSpec {
	return []mongox.IndexSpec{{
		Collection: teamsColl,
		Models: []mongo.IndexModel{
			{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "name", Value: 1}}, Options: options.Index().SetUnique(true)},
			{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "shortCode", Value: 1}}, Options: options.Index().SetUnique(true)},
		},
	}}
}

var errVersion = errors.New("team version mismatch")

type repo struct{ c *mongo.Collection }

func newRepo(db *mongo.Database) *repo { return &repo{c: db.Collection(teamsColl)} }

func (r *repo) insert(ctx context.Context, t Team) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.c.InsertOne(ctx, t)
	return err
}

func (r *repo) count(ctx context.Context, auctionID bson.ObjectID) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	return r.c.CountDocuments(ctx, bson.D{{Key: "auctionId", Value: auctionID}})
}

func (r *repo) get(ctx context.Context, auctionID, id bson.ObjectID) (Team, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var t Team
	err := r.c.FindOne(ctx, bson.D{{Key: "_id", Value: id}, {Key: "auctionId", Value: auctionID}}).Decode(&t)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Team{}, apperr.NotFound("team")
	}
	if err != nil {
		return Team{}, apperr.Internal(err)
	}
	return t, nil
}

func (r *repo) list(ctx context.Context, auctionID bson.ObjectID) ([]Team, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.c.Find(ctx, bson.D{{Key: "auctionId", Value: auctionID}},
		options.Find().SetSort(bson.D{{Key: "name", Value: 1}}))
	if err != nil {
		return nil, err
	}
	out := []Team{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *repo) updateVersioned(ctx context.Context, auctionID, id bson.ObjectID, version int64, set bson.D) (Team, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	set = append(set, bson.E{Key: "updatedAt", Value: mongox.Now()})
	var t Team
	err := r.c.FindOneAndUpdate(ctx,
		bson.D{{Key: "_id", Value: id}, {Key: "auctionId", Value: auctionID}, {Key: "version", Value: version}},
		bson.D{{Key: "$set", Value: set}, {Key: "$inc", Value: bson.D{{Key: "version", Value: 1}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&t)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Team{}, errVersion
	}
	return t, err
}

// deleteEmpty deletes the team only while its squad is empty.
func (r *repo) deleteEmpty(ctx context.Context, auctionID, id bson.ObjectID) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	res, err := r.c.DeleteOne(ctx, bson.D{
		{Key: "_id", Value: id}, {Key: "auctionId", Value: auctionID}, {Key: "squad.count", Value: bson.D{{Key: "$lte", Value: 0}}},
	})
	if err != nil {
		return false, err
	}
	return res.DeletedCount > 0, nil
}

func (r *repo) deleteByAuction(ctx context.Context, auctionID bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.c.DeleteMany(ctx, bson.D{{Key: "auctionId", Value: auctionID}})
	return err
}

func (r *repo) setTotal(ctx context.Context, auctionID bson.ObjectID, total int64) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.c.UpdateMany(ctx, bson.D{{Key: "auctionId", Value: auctionID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "purse.total", Value: total}, {Key: "updatedAt", Value: mongox.Now()}}}})
	return err
}

func (r *repo) exists(ctx context.Context, auctionID, id bson.ObjectID) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	n, err := r.c.CountDocuments(ctx, bson.D{{Key: "_id", Value: id}, {Key: "auctionId", Value: auctionID}})
	return n > 0, err
}

// countOverspent counts teams whose spend exceeds their total purse.
func (r *repo) countOverspent(ctx context.Context, auctionID bson.ObjectID) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	return r.c.CountDocuments(ctx, bson.D{
		{Key: "auctionId", Value: auctionID},
		{Key: "$expr", Value: bson.D{{Key: "$gt", Value: bson.A{"$purse.spent", "$purse.total"}}}},
	})
}

func (r *repo) names(ctx context.Context, auctionID bson.ObjectID, ids []bson.ObjectID) (map[bson.ObjectID]string, error) {
	if len(ids) == 0 {
		return map[bson.ObjectID]string{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.c.Find(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		options.Find().SetProjection(bson.D{{Key: "name", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID   bson.ObjectID `bson:"_id"`
		Name string        `bson:"name"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	out := make(map[bson.ObjectID]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out, nil
}

// guardedInc applies inc to the team only when filter extras hold; it
// reports whether a document matched.
func (r *repo) guardedInc(ctx context.Context, filter bson.D, inc bson.M) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	res, err := r.c.UpdateOne(ctx, filter, bson.D{
		{Key: "$inc", Value: inc},
		{Key: "$set", Value: bson.D{{Key: "updatedAt", Value: mongox.Now()}}},
	})
	if err != nil {
		return false, err
	}
	return res.MatchedCount > 0, nil
}
