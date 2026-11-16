package activity

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/user"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

const (
	collection  = "activity"
	ttl         = 180 * 24 * time.Hour
	recordLimit = 3 * time.Second
	readLimit   = 5 * time.Second
	maxRecent   = 50
)

// Repo reads and writes activity entries.
type Repo struct {
	coll *mongo.Collection
}

// NewRepo returns a Repo over db.
func NewRepo(db *mongo.Database) *Repo {
	return &Repo{coll: db.Collection(collection)}
}

// Indexes returns the index specs for the activity collection.
func Indexes() []mongox.IndexSpec {
	return []mongox.IndexSpec{{
		Collection: collection,
		Models: []mongo.IndexModel{
			{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "createdAt", Value: -1}}},
			{
				Keys:    bson.D{{Key: "createdAt", Value: 1}},
				Options: options.Index().SetName("createdAt_ttl").SetExpireAfterSeconds(int32(ttl / time.Second)),
			},
		},
	}}
}

func newEntry(auctionID, actorID bson.ObjectID, typ string, data bson.M) Entry {
	e := Entry{
		AuctionID: auctionID,
		ActorID:   actorID,
		Type:      typ,
		CreatedAt: mongox.Now(),
	}
	if len(data) > 0 {
		rest := make(bson.M, len(data))
		for k, v := range data {
			if k == "actorName" {
				if s, ok := v.(string); ok {
					e.ActorName = s
					continue
				}
			}
			rest[k] = v
		}
		if len(rest) > 0 {
			e.Data = rest
		}
	}
	return e
}

// Record stores an entry. It is best-effort: failures are logged and
// swallowed. data["actorName"], when a string, is lifted into Entry.ActorName.
func (r *Repo) Record(ctx context.Context, auctionID, actorID bson.ObjectID, typ string, data bson.M) {
	// Detach from request cancellation so the entry survives a finished
	// response; the timeout still bounds the write.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordLimit)
	defer cancel()

	e := newEntry(auctionID, actorID, typ, data)
	if _, err := r.coll.InsertOne(ctx, e); err != nil {
		logx.From(ctx).Warn("activity record failed", zap.String("type", typ), zap.Error(err))
	}
}

// Item is one entry of a RecordMany batch.
type Item struct {
	ActorID bson.ObjectID
	Type    string
	Data    bson.M
}

// RecordMany stores several entries of one auction with a single insert under
// one recordLimit budget. Best-effort like Record.
func (r *Repo) RecordMany(ctx context.Context, auctionID bson.ObjectID, items []Item) {
	if len(items) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordLimit)
	defer cancel()

	docs := make([]Entry, len(items))
	for i, it := range items {
		docs[i] = newEntry(auctionID, it.ActorID, it.Type, it.Data)
	}
	if _, err := r.coll.InsertMany(ctx, docs); err != nil {
		logx.From(ctx).Warn("activity record failed", zap.Int("entries", len(docs)), zap.Error(err))
	}
}

// ActorNamer resolves the display name of an acting user.
type ActorNamer interface {
	Get(ctx context.Context, id bson.ObjectID) (user.User, error)
}

// RecordAs is Record plus the actor's display name, looked up best-effort.
func (r *Repo) RecordAs(ctx context.Context, users ActorNamer, auctionID, actorID bson.ObjectID, typ string, data bson.M) {
	if data == nil {
		data = bson.M{}
	}
	if u, err := users.Get(ctx, actorID); err == nil && u.Name != "" {
		data["actorName"] = u.Name
	}
	r.Record(ctx, auctionID, actorID, typ, data)
}

// Recent returns the newest entries of an auction, newest first. limit is
// clamped to 1..50.
func (r *Repo) Recent(ctx context.Context, auctionID bson.ObjectID, limit int) ([]Entry, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > maxRecent {
		limit = maxRecent
	}
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()

	cur, err := r.coll.Find(ctx, bson.D{{Key: "auctionId", Value: auctionID}},
		options.Find().
			SetSort(bson.D{{Key: "createdAt", Value: -1}}).
			SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	out := []Entry{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}
