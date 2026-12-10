package auction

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
	auctionsColl = "auctions"
	membersColl  = "auction_members"
	opTimeout    = 5 * time.Second
)

// Indexes lists the indexes of the auctions and auction_members collections.
func Indexes() []mongox.IndexSpec {
	return []mongox.IndexSpec{
		{
			Collection: auctionsColl,
			Models: []mongo.IndexModel{
				{Keys: bson.D{{Key: "code", Value: 1}}, Options: options.Index().SetUnique(true)},
				{
					Keys: bson.D{{Key: "registration.link.token", Value: 1}},
					Options: options.Index().SetUnique(true).SetPartialFilterExpression(
						bson.D{{Key: "registration.link.token", Value: bson.D{{Key: "$gt", Value: ""}}}}),
				},
			},
		},
		{
			Collection: membersColl,
			Models: []mongo.IndexModel{
				{
					Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "userId", Value: 1}},
					Options: options.Index().SetUnique(true).SetPartialFilterExpression(
						bson.D{{Key: "userId", Value: bson.D{{Key: "$exists", Value: true}}}}),
				},
				{
					Keys:    bson.D{{Key: "auctionId", Value: 1}, {Key: "email", Value: 1}},
					Options: options.Index().SetUnique(true),
				},
				{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "role", Value: 1}, {Key: "teamId", Value: 1}}},
				{Keys: bson.D{{Key: "userId", Value: 1}, {Key: "joinedAt", Value: -1}}},
				// pending-invite lookup on sign-in
				{Keys: bson.D{{Key: "email", Value: 1}}},
			},
		},
	}
}

// errVersion signals a stale version on a guarded update.
var errVersion = errors.New("auction version mismatch")

type repo struct{ c *mongo.Collection }

func newRepo(db *mongo.Database) *repo { return &repo{c: db.Collection(auctionsColl)} }

func (r *repo) insert(ctx context.Context, a Auction) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.c.InsertOne(ctx, a)
	return err
}

func (r *repo) get(ctx context.Context, id bson.ObjectID) (Auction, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var a Auction
	err := r.c.FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&a)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Auction{}, apperr.NotFound("auction")
	}
	if err != nil {
		return Auction{}, apperr.Internal(err)
	}
	return a, nil
}

func (r *repo) getByCode(ctx context.Context, code string) (Auction, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var a Auction
	err := r.c.FindOne(ctx, bson.D{{Key: "code", Value: code}}).Decode(&a)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Auction{}, apperr.New(404, apperr.NotFoundCode, "No auction with that code.")
	}
	if err != nil {
		return Auction{}, apperr.Internal(err)
	}
	return a, nil
}

// updateVersioned applies set and bumps version, only when version matches.
func (r *repo) updateVersioned(ctx context.Context, id bson.ObjectID, version int64, set bson.D) (Auction, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	set = append(set, bson.E{Key: "updatedAt", Value: mongox.Now()})
	var a Auction
	err := r.c.FindOneAndUpdate(ctx,
		bson.D{{Key: "_id", Value: id}, {Key: "version", Value: version}},
		bson.D{{Key: "$set", Value: set}, {Key: "$inc", Value: bson.D{{Key: "version", Value: 1}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&a)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Auction{}, errVersion
	}
	if err != nil {
		return Auction{}, err
	}
	return a, nil
}

// deleteDraft removes the auction only while it is a draft.
func (r *repo) deleteDraft(ctx context.Context, id bson.ObjectID) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	res, err := r.c.DeleteOne(ctx, bson.D{{Key: "_id", Value: id}, {Key: "status", Value: StatusDraft}})
	if err != nil {
		return false, err
	}
	return res.DeletedCount > 0, nil
}

// setStatus moves the auction to status `to` when its current status is in
// from, bumping version. The pipeline update lets wentLiveAt keep its first
// value ($ifNull). ok is false when the status did not match.
func (r *repo) setStatus(ctx context.Context, id bson.ObjectID, from []string, to string) (Auction, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	set := bson.D{
		{Key: "status", Value: to},
		{Key: "updatedAt", Value: now},
		{Key: "version", Value: bson.D{{Key: "$add", Value: bson.A{"$version", 1}}}},
	}
	pipeline := bson.A{}
	switch to {
	case StatusLive:
		set = append(set, bson.E{Key: "wentLiveAt", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$wentLiveAt", now}}}})
	case StatusPaused:
		set = append(set, bson.E{Key: "liveState.pausedAt", Value: now})
	}
	pipeline = append(pipeline, bson.D{{Key: "$set", Value: set}})
	if to == StatusLive {
		pipeline = append(pipeline, bson.D{{Key: "$unset", Value: bson.A{"liveState.pausedAt"}}})
	}
	var a Auction
	err := r.c.FindOneAndUpdate(ctx,
		bson.D{{Key: "_id", Value: id}, {Key: "status", Value: bson.D{{Key: "$in", Value: from}}}},
		pipeline,
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&a)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Auction{}, false, nil
	}
	if err != nil {
		return Auction{}, false, err
	}
	return a, true, nil
}

// setLiveState replaces liveState without touching version.
func (r *repo) setLiveState(ctx context.Context, id bson.ObjectID, ls LiveState) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	res, err := r.c.UpdateOne(ctx, bson.D{{Key: "_id", Value: id}}, bson.D{{Key: "$set", Value: bson.D{
		{Key: "liveState", Value: ls},
		{Key: "updatedAt", Value: mongox.Now()},
	}}})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return apperr.NotFound("auction")
	}
	return nil
}

// touch writes the auction document so concurrent transactions on one
// auction conflict and retry. It always changes a counter: a $set of an equal
// updatedAt (two writers in the same millisecond) would be a no-op write and
// would not conflict.
func (r *repo) touch(ctx context.Context, id bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	res, err := r.c.UpdateOne(ctx, bson.D{{Key: "_id", Value: id}}, bson.D{
		{Key: "$set", Value: bson.D{{Key: "updatedAt", Value: mongox.Now()}}},
		{Key: "$inc", Value: bson.D{{Key: "touchSeq", Value: 1}}},
	})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return apperr.NotFound("auction")
	}
	return nil
}

func (r *repo) incCounts(ctx context.Context, id bson.ObjectID, inc bson.D) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	res, err := r.c.UpdateOne(ctx, bson.D{{Key: "_id", Value: id}}, bson.D{
		{Key: "$inc", Value: inc},
		{Key: "$set", Value: bson.D{{Key: "updatedAt", Value: mongox.Now()}}},
	})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return apperr.NotFound("auction")
	}
	return nil
}

// listCards loads the fields "my auctions" needs for ids.
func (r *repo) listCards(ctx context.Context, ids []bson.ObjectID) (map[bson.ObjectID]Auction, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.c.Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		options.Find().SetProjection(bson.D{
			{Key: "name", Value: 1}, {Key: "imageUrl", Value: 1}, {Key: "code", Value: 1},
			{Key: "kind", Value: 1}, {Key: "status", Value: 1}, {Key: "scheduledAt", Value: 1},
			{Key: "counts", Value: 1},
		}))
	if err != nil {
		return nil, err
	}
	var list []Auction
	if err := cur.All(ctx, &list); err != nil {
		return nil, err
	}
	out := make(map[bson.ObjectID]Auction, len(list))
	for _, a := range list {
		out[a.ID] = a
	}
	return out, nil
}
