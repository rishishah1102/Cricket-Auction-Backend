package live

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

const (
	lotsColl   = "lots"
	bidsColl   = "bids"
	mediaColl  = "live_media"
	usageColl  = "media_usage"
	opTimeout  = 5 * time.Second
	bidTimeout = 3 * time.Second
	usageField = "minutes"
)

// Indexes lists the indexes of the live collections.
func Indexes() []mongox.IndexSpec {
	return []mongox.IndexSpec{
		{
			Collection: lotsColl,
			Models: []mongo.IndexModel{
				{
					Keys:    bson.D{{Key: "auctionId", Value: 1}, {Key: "lotNo", Value: 1}},
					Options: options.Index().SetUnique(true),
				},
				{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "status", Value: 1}}},
			},
		},
		{
			// Bid ids come from one actor, so they are monotonic and tie-free;
			// {lotId, _id} replaces {lotId, createdAt}.
			Collection: bidsColl,
			Models: []mongo.IndexModel{
				{Keys: bson.D{{Key: "lotId", Value: 1}, {Key: "_id", Value: 1}}},
			},
		},
		{Collection: mediaColl},
		{Collection: usageColl},
	}
}

type repo struct {
	lots  *mongo.Collection
	bids  *mongo.Collection
	media *mongo.Collection
	usage *mongo.Collection
}

func newRepo(db *mongo.Database) *repo {
	return &repo{
		lots:  db.Collection(lotsColl),
		bids:  db.Collection(bidsColl),
		media: db.Collection(mediaColl),
		usage: db.Collection(usageColl),
	}
}

func (r *repo) insertLot(ctx context.Context, l Lot) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.lots.InsertOne(ctx, l)
	return err
}

// getLot returns one lot; ok is false when it does not exist.
func (r *repo) getLot(ctx context.Context, id bson.ObjectID) (Lot, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var l Lot
	err := r.lots.FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&l)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Lot{}, false, nil
	}
	return l, err == nil, err
}

// lastLot returns the auction's highest-numbered lot; ok is false when it has none.
func (r *repo) lastLot(ctx context.Context, auctionID bson.ObjectID) (Lot, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var l Lot
	err := r.lots.FindOne(ctx, bson.D{{Key: "auctionId", Value: auctionID}},
		options.FindOne().SetSort(bson.D{{Key: "lotNo", Value: -1}})).Decode(&l)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Lot{}, false, nil
	}
	return l, err == nil, err
}

// closeLot moves a lot from status `from` to `to` and writes its final top:
// top is stored when non-nil and removed when nil, so a stale lots.top cache
// never outlives the lot. closedAt is stored when non-nil. ok is false when
// the lot was not in `from`.
func (r *repo) closeLot(ctx context.Context, id bson.ObjectID, from, to string, top *Top, closedAt *time.Time) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	set := bson.D{{Key: "status", Value: to}}
	upd := bson.D{}
	if top != nil {
		set = append(set, bson.E{Key: "top", Value: *top})
	} else {
		upd = append(upd, bson.E{Key: "$unset", Value: bson.D{{Key: "top", Value: ""}}})
	}
	if closedAt != nil {
		set = append(set, bson.E{Key: "closedAt", Value: *closedAt})
	}
	upd = append(upd, bson.E{Key: "$set", Value: set})
	res, err := r.lots.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: id}, {Key: "status", Value: from}}, upd)
	if err != nil {
		return false, err
	}
	return res.MatchedCount > 0, nil
}

// reopenLot moves a sold lot back to open (closedAt goes, top stays) and
// returns it as reopened. ok is false when the lot was not sold.
func (r *repo) reopenLot(ctx context.Context, id bson.ObjectID) (Lot, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var l Lot
	err := r.lots.FindOneAndUpdate(ctx,
		bson.D{{Key: "_id", Value: id}, {Key: "status", Value: LotSold}},
		bson.D{
			{Key: "$set", Value: bson.D{{Key: "status", Value: LotOpen}}},
			{Key: "$unset", Value: bson.D{{Key: "closedAt", Value: ""}}},
		},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&l)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Lot{}, false, nil
	}
	return l, err == nil, err
}

// setTop stores the denormalised top bid of an open lot; nil clears it. A
// closed lot's top is final (undo sale refunds from it), so the filter never
// lets this rewrite it.
func (r *repo) setTop(ctx context.Context, id bson.ObjectID, top *Top) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var upd bson.D
	if top == nil {
		upd = bson.D{{Key: "$unset", Value: bson.D{{Key: "top", Value: ""}}}}
	} else {
		upd = bson.D{{Key: "$set", Value: bson.D{{Key: "top", Value: *top}}}}
	}
	_, err := r.lots.UpdateOne(ctx, bson.D{{Key: "_id", Value: id}, {Key: "status", Value: LotOpen}}, upd)
	return err
}

func (r *repo) insertBid(ctx context.Context, b Bid) error {
	ctx, cancel := context.WithTimeout(ctx, bidTimeout)
	defer cancel()
	_, err := r.bids.InsertOne(ctx, b)
	return err
}

// lotBids returns the lot's live (not undone) bids, oldest first.
func (r *repo) lotBids(ctx context.Context, lotID bson.ObjectID) ([]Bid, error) {
	ctx, cancel := context.WithTimeout(ctx, bidTimeout)
	defer cancel()
	cur, err := r.bids.Find(ctx,
		bson.D{{Key: "lotId", Value: lotID}, {Key: "undone", Value: false}},
		options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return nil, err
	}
	out := []Bid{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *repo) markUndone(ctx context.Context, bidID bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, bidTimeout)
	defer cancel()
	_, err := r.bids.UpdateOne(ctx, bson.D{{Key: "_id", Value: bidID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "undone", Value: true}}}})
	return err
}

// latestBid returns the lot's newest live bid ({lotId, _id} index).
func (r *repo) latestBid(ctx context.Context, lotID bson.ObjectID) (Bid, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, bidTimeout)
	defer cancel()
	var b Bid
	err := r.bids.FindOne(ctx,
		bson.D{{Key: "lotId", Value: lotID}, {Key: "undone", Value: false}},
		options.FindOne().SetSort(bson.D{{Key: "_id", Value: -1}})).Decode(&b)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Bid{}, false, nil
	}
	return b, err == nil, err
}

// mediaState returns the auction's media state, or the defaults when none is stored.
func (r *repo) mediaState(ctx context.Context, auctionID bson.ObjectID) (MediaState, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var m MediaState
	err := r.media.FindOne(ctx, bson.D{{Key: "_id", Value: auctionID}}).Decode(&m)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return MediaState{AuctionID: auctionID, Project: ProjectPrimary}, nil
	}
	return m, err
}

// updateMedia sets one field of the auction's media state atomically (so a
// concurrent change of the other field is never lost) and returns the state
// after the write. onInsert gives the other field's default for a new doc.
func (r *repo) updateMedia(ctx context.Context, auctionID bson.ObjectID, set, onInsert bson.E) (MediaState, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var m MediaState
	err := r.media.FindOneAndUpdate(ctx, bson.D{{Key: "_id", Value: auctionID}},
		bson.D{
			{Key: "$set", Value: bson.D{set, {Key: "updatedAt", Value: mongox.Now()}}},
			{Key: "$setOnInsert", Value: bson.D{onInsert}},
		},
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&m)
	return m, err
}

// switchProject moves the auction from project `from` to `to` only while it
// is still on `from` (an absent doc counts as primary). It reports whether
// this call made the switch; when it did not, it returns the current state.
// Concurrent callers therefore switch once, and a stale read can never undo
// a newer admin choice.
func (r *repo) switchProject(ctx context.Context, auctionID bson.ObjectID, from, to string) (MediaState, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var m MediaState
	err := r.media.FindOneAndUpdate(ctx, bson.D{{Key: "_id", Value: auctionID}, {Key: "project", Value: from}},
		bson.D{
			{Key: "$set", Value: bson.D{{Key: "project", Value: to}, {Key: "updatedAt", Value: mongox.Now()}}},
			{Key: "$setOnInsert", Value: bson.D{{Key: "micsLocked", Value: false}}},
		},
		// Upsert only applies when the doc is absent (the default primary
		// state); a doc on another project makes the insert a duplicate key.
		options.FindOneAndUpdate().SetUpsert(from == ProjectPrimary).SetReturnDocument(options.After)).Decode(&m)
	switch {
	case err == nil:
		return m, true, nil
	case mongo.IsDuplicateKeyError(err), errors.Is(err, mongo.ErrNoDocuments):
		m, err = r.mediaState(ctx, auctionID)
		return m, false, err
	}
	return MediaState{}, false, err
}

// addUsage adds minutes to the project's tally for month ("2026-11").
func (r *repo) addUsage(ctx context.Context, project, month string, minutes int64) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.usage.UpdateOne(ctx, bson.D{{Key: "_id", Value: project + ":" + month}},
		bson.D{
			{Key: "$inc", Value: bson.D{{Key: usageField, Value: minutes}}},
			{Key: "$setOnInsert", Value: bson.D{{Key: "project", Value: project}, {Key: "month", Value: month}}},
		},
		options.UpdateOne().SetUpsert(true))
	return err
}

// usageMinutes returns the minutes used per project in month. Projects with
// no usage are absent from the map.
func (r *repo) usageMinutes(ctx context.Context, month string) (map[string]int64, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	ids := bson.A{ProjectPrimary + ":" + month, ProjectFallback + ":" + month}
	cur, err := r.usage.Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}})
	if err != nil {
		return nil, err
	}
	var docs []struct {
		Project string `bson:"project"`
		Minutes int64  `bson:"minutes"`
	}
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(docs))
	for _, d := range docs {
		out[d.Project] = d.Minutes
	}
	return out, nil
}
