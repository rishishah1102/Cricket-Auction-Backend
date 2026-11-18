package season

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

const opTimeout = 5 * time.Second

// Meter counts Cricbuzz requests per UTC month in Mongo. Fixture-mode calls
// count under "fixture:YYYY-MM", so the real counter is never touched.
type Meter struct {
	coll    *mongo.Collection
	quota   int
	fixture bool // which counter Usage reports
}

// NewMeter builds the meter. fixtureMode selects the counter Usage reports.
func NewMeter(db *mongo.Database, quota int, fixtureMode bool) *Meter {
	return &Meter{coll: db.Collection(collUsage), quota: quota, fixture: fixtureMode}
}

func monthKey(now time.Time, fixture bool) string {
	k := now.UTC().Format("2006-01")
	if fixture {
		return fixturePrefix + k
	}
	return k
}

// Reserve takes one unit atomically. It fails with cricbuzz.ErrQuota once the
// month is full or marked exhausted by the upstream.
func (m *Meter) Reserve(ctx context.Context, fixtureMode bool) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	id := monthKey(now, fixtureMode)
	filter := bson.D{
		{Key: "_id", Value: id},
		{Key: "calls", Value: bson.D{{Key: "$lt", Value: m.quota}}},
		{Key: "exhausted", Value: bson.D{{Key: "$ne", Value: true}}},
	}
	update := bson.D{
		{Key: "$inc", Value: bson.D{{Key: "calls", Value: 1}}},
		{Key: "$set", Value: bson.D{{Key: "lastCallAt", Value: now}, {Key: "updatedAt", Value: now}}},
		{Key: "$setOnInsert", Value: bson.D{{Key: "exhausted", Value: false}, {Key: "createdAt", Value: now}}},
	}
	opts := options.FindOneAndUpdate().SetUpsert(true).SetProjection(bson.D{{Key: "_id", Value: 1}})
	// The first call of a month upserts; two racing first calls make one of
	// them hit a duplicate key, so a duplicate is retried once before it
	// counts as a full month.
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		err = m.coll.FindOneAndUpdate(ctx, filter, update, opts).Err()
		if err == nil || errors.Is(err, mongo.ErrNoDocuments) { // upserted: no document existed before
			return id, nil
		}
		if !mongox.IsDuplicateKey(err) {
			return "", err
		}
	}
	return "", cricbuzz.ErrQuota
}

// Observe records the upstream's remaining count and, when exhausted, marks
// the month closed. Failures are logged; the request already happened.
func (m *Meter) Observe(ctx context.Context, fixtureMode bool, period string, upstreamRemaining int, exhausted bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
	defer cancel()
	now := mongox.Now()
	set := bson.D{{Key: "updatedAt", Value: now}}
	if upstreamRemaining >= 0 {
		set = append(set, bson.E{Key: "upstreamRemaining", Value: upstreamRemaining})
	}
	if exhausted {
		set = append(set, bson.E{Key: "exhausted", Value: true}, bson.E{Key: "exhaustedAt", Value: now})
	}
	_, err := m.coll.UpdateOne(ctx, bson.D{{Key: "_id", Value: period}},
		bson.D{{Key: "$set", Value: set}})
	if err != nil {
		logx.From(ctx).Warn("cricbuzz meter observe", zap.Error(err))
	}
}

// Usage returns this month's usage (zero calls when nothing was counted yet).
func (m *Meter) Usage(ctx context.Context) (Usage, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	id := monthKey(now, m.fixture)
	u := Usage{
		Month: id, Quota: m.quota,
		ResetsAt: time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC),
	}
	var d usageDoc
	err := m.coll.FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return u, nil
	}
	if err != nil {
		return Usage{}, err
	}
	u.Calls, u.UpstreamRemaining = d.Calls, d.UpstreamRemaining
	// Reserve refuses at calls >= quota, so usage must say exhausted there too.
	u.Exhausted = d.Exhausted || d.Calls >= m.quota
	return u, nil
}
