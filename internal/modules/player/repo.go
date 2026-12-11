package player

import (
	"context"
	"errors"
	"regexp"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

const (
	playersColl = "players"
	opTimeout   = 5 * time.Second
)

// Indexes lists the indexes of the players collection.
func Indexes() []mongox.IndexSpec {
	return []mongox.IndexSpec{{
		Collection: playersColl,
		Models: []mongo.IndexModel{
			{
				Keys:    bson.D{{Key: "auctionId", Value: 1}, {Key: "number", Value: 1}},
				Options: options.Index().SetUnique(true),
			},
			{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "status", Value: 1}, {Key: "number", Value: 1}}},
			{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "sale.teamId", Value: 1}}},
			{
				Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "userId", Value: 1}},
				Options: options.Index().SetUnique(true).SetPartialFilterExpression(
					bson.D{{Key: "userId", Value: bson.D{{Key: "$exists", Value: true}}}}),
			},
			{Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "nameLower", Value: 1}}},
			{
				Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "email", Value: 1}},
				Options: options.Index().SetUnique(true).SetPartialFilterExpression(
					bson.D{{Key: "email", Value: bson.D{{Key: "$gt", Value: ""}}}}),
			},
			{
				Keys: bson.D{{Key: "auctionId", Value: 1}, {Key: "cricbuzzId", Value: 1}},
				Options: options.Index().SetUnique(true).SetPartialFilterExpression(
					bson.D{{Key: "cricbuzzId", Value: bson.D{{Key: "$gt", Value: 0}}}}),
			},
		},
	}}
}

// errVersion signals a stale version on a guarded update.
var errVersion = errors.New("player version mismatch")

type repo struct{ c *mongo.Collection }

func newRepo(db *mongo.Database) *repo { return &repo{c: db.Collection(playersColl)} }

func idFilter(auctionID, id bson.ObjectID) bson.D {
	return bson.D{{Key: "_id", Value: id}, {Key: "auctionId", Value: auctionID}}
}

func (r *repo) insert(ctx context.Context, p Player) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.c.InsertOne(ctx, p)
	return err
}

// maxNumber returns the highest player number in the auction (0 when empty).
func (r *repo) maxNumber(ctx context.Context, auctionID bson.ObjectID) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var p struct {
		Number int `bson:"number"`
	}
	err := r.c.FindOne(ctx, bson.D{{Key: "auctionId", Value: auctionID}},
		options.FindOne().SetSort(bson.D{{Key: "number", Value: -1}}).
			SetProjection(bson.D{{Key: "number", Value: 1}})).Decode(&p)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return 0, nil
	}
	return p.Number, err
}

func (r *repo) get(ctx context.Context, auctionID, id bson.ObjectID) (Player, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var p Player
	err := r.c.FindOne(ctx, idFilter(auctionID, id)).Decode(&p)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Player{}, apperr.NotFound("player")
	}
	if err != nil {
		return Player{}, apperr.Internal(err)
	}
	return p, nil
}

func (r *repo) list(ctx context.Context, auctionID bson.ObjectID, f Filter) ([]Player, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	q := bson.D{{Key: "auctionId", Value: auctionID}}
	if f.Status != "" {
		q = append(q, bson.E{Key: "status", Value: f.Status})
	}
	if f.Role != "" {
		q = append(q, bson.E{Key: "role", Value: f.Role})
	}
	if f.Set != "" {
		q = append(q, bson.E{Key: "set", Value: f.Set})
	}
	if f.TeamID != nil {
		q = append(q, bson.E{Key: "sale.teamId", Value: *f.TeamID})
	}
	if f.Q != "" {
		q = append(q, bson.E{Key: "nameLower", Value: bson.D{{Key: "$regex", Value: "^" + regexp.QuoteMeta(f.Q)}}})
	}
	if f.After > 0 {
		q = append(q, bson.E{Key: "number", Value: bson.D{{Key: "$gt", Value: f.After}}})
	}
	cur, err := r.c.Find(ctx, q, options.Find().SetSort(bson.D{{Key: "number", Value: 1}}).SetLimit(int64(f.Limit)))
	if err != nil {
		return nil, err
	}
	var out []Player
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// updateVersioned applies set and bumps version only when version matches.
func (r *repo) updateVersioned(ctx context.Context, auctionID, id bson.ObjectID, version int64, set bson.D, notSold bool) (Player, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	set = append(set, bson.E{Key: "updatedAt", Value: mongox.Now()})
	f := idFilter(auctionID, id)
	f = append(f, bson.E{Key: "version", Value: version})
	if notSold {
		f = append(f, bson.E{Key: "status", Value: bson.D{{Key: "$ne", Value: StatusSold}}})
	}
	var p Player
	err := r.c.FindOneAndUpdate(ctx, f,
		bson.D{{Key: "$set", Value: set}, {Key: "$inc", Value: bson.D{{Key: "version", Value: 1}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&p)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Player{}, errVersion
	}
	return p, err
}

// deleteIdle deletes the player unless it is sold or on the block, returning it.
func (r *repo) deleteIdle(ctx context.Context, auctionID, id bson.ObjectID) (Player, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	f := idFilter(auctionID, id)
	f = append(f, bson.E{Key: "status", Value: bson.D{{Key: "$in", Value: bson.A{StatusUpcoming, StatusUnsold}}}})
	var p Player
	err := r.c.FindOneAndDelete(ctx, f).Decode(&p)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Player{}, false, nil
	}
	return p, err == nil, err
}

// unsell moves a sold player back to upcoming, returning the document as it was.
func (r *repo) unsell(ctx context.Context, auctionID, id bson.ObjectID) (Player, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	f := idFilter(auctionID, id)
	f = append(f, bson.E{Key: "status", Value: StatusSold})
	var p Player
	err := r.c.FindOneAndUpdate(ctx, f, bson.D{
		{Key: "$set", Value: bson.D{{Key: "status", Value: StatusUpcoming}, {Key: "updatedAt", Value: mongox.Now()}}},
		{Key: "$unset", Value: bson.D{{Key: "sale", Value: ""}}},
		{Key: "$inc", Value: bson.D{{Key: "version", Value: 1}}},
	}, options.FindOneAndUpdate().SetReturnDocument(options.Before)).Decode(&p)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Player{}, false, nil
	}
	return p, err == nil, err
}

// queue lists the auction's players in a status as QueueItems, by number.
func (r *repo) queue(ctx context.Context, auctionID bson.ObjectID, status string) ([]QueueItem, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.c.Find(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "status", Value: status}},
		options.Find().SetSort(bson.D{{Key: "number", Value: 1}}).
			SetProjection(bson.D{{Key: "number", Value: 1}, {Key: "set", Value: 1}}))
	if err != nil {
		return nil, err
	}
	out := []QueueItem{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// transition moves one player to status `to` while its status is in from.
func (r *repo) transition(ctx context.Context, auctionID, id bson.ObjectID, extra bson.D, from []string, to string, sale *Sale) (Player, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	f := idFilter(auctionID, id)
	f = append(f, extra...)
	f = append(f, bson.E{Key: "status", Value: bson.D{{Key: "$in", Value: from}}})
	set := bson.D{{Key: "status", Value: to}, {Key: "updatedAt", Value: mongox.Now()}}
	unset := to != StatusSold
	if sale != nil && !unset {
		set = append(set, bson.E{Key: "sale", Value: *sale})
	}
	upd := bson.D{
		{Key: "$set", Value: set},
		{Key: "$inc", Value: bson.D{{Key: "version", Value: 1}}},
	}
	if unset {
		upd = append(upd, bson.E{Key: "$unset", Value: bson.D{{Key: "sale", Value: ""}}})
	}
	var p Player
	err := r.c.FindOneAndUpdate(ctx, f, upd, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&p)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Player{}, false, nil
	}
	return p, err == nil, err
}

// requeueUnsold moves every unsold player back to upcoming.
func (r *repo) requeueUnsold(ctx context.Context, auctionID bson.ObjectID) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	res, err := r.c.UpdateMany(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "status", Value: StatusUnsold}},
		bson.D{
			{Key: "$set", Value: bson.D{{Key: "status", Value: StatusUpcoming}, {Key: "updatedAt", Value: mongox.Now()}}},
			{Key: "$inc", Value: bson.D{{Key: "version", Value: 1}}},
		})
	if err != nil {
		return 0, err
	}
	return res.ModifiedCount, nil
}

// listByTeam returns the players sold to a team, by number.
func (r *repo) listByTeam(ctx context.Context, auctionID, teamID bson.ObjectID) ([]Player, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.c.Find(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "sale.teamId", Value: teamID}},
		options.Find().SetSort(bson.D{{Key: "number", Value: 1}}).SetLimit(200).SetProjection(bson.D{
			{Key: "number", Value: 1}, {Key: "name", Value: 1}, {Key: "role", Value: 1},
			{Key: "overseas", Value: 1}, {Key: "photoUrl", Value: 1}, {Key: "sale", Value: 1},
		}))
	if err != nil {
		return nil, err
	}
	var out []Player
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *repo) countOverseas(ctx context.Context, auctionID bson.ObjectID) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	n, err := r.c.CountDocuments(ctx, bson.D{{Key: "auctionId", Value: auctionID}, {Key: "overseas", Value: true}})
	return int(n), err
}

func (r *repo) deleteByAuction(ctx context.Context, auctionID bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.c.DeleteMany(ctx, bson.D{{Key: "auctionId", Value: auctionID}})
	return err
}

func (r *repo) existsForUser(ctx context.Context, auctionID, userID bson.ObjectID) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	n, err := r.c.CountDocuments(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "userId", Value: userID}},
		options.Count().SetLimit(1))
	return n > 0, err
}

func (r *repo) insertMany(ctx context.Context, ps []Player) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.c.InsertMany(ctx, ps)
	return err
}

// existingNames returns which of the lower-cased names already exist in the auction.
func (r *repo) existingNames(ctx context.Context, auctionID bson.ObjectID, lower []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(lower) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.c.Find(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "nameLower", Value: bson.D{{Key: "$in", Value: lower}}}},
		options.Find().SetProjection(bson.D{{Key: "_id", Value: 0}, {Key: "nameLower", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var docs []struct {
		NameLower string `bson:"nameLower"`
	}
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	for _, d := range docs {
		out[d.NameLower] = true
	}
	return out, nil
}

// candidates returns every player of the auction with the matching fields
// (index {auctionId, number}).
func (r *repo) candidates(ctx context.Context, auctionID bson.ObjectID) ([]Candidate, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.c.Find(ctx, bson.D{{Key: "auctionId", Value: auctionID}},
		options.Find().SetSort(bson.D{{Key: "number", Value: 1}}).SetProjection(bson.D{
			{Key: "name", Value: 1}, {Key: "cricbuzzName", Value: 1}, {Key: "realTeam", Value: 1},
			{Key: "role", Value: 1}, {Key: "cricbuzzId", Value: 1},
		}))
	if err != nil {
		return nil, err
	}
	out := []Candidate{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// cricbuzzHolders returns the players (other than except) that hold one of
// the given Cricbuzz ids, as id -> name (index {auctionId, cricbuzzId}).
func (r *repo) cricbuzzHolders(ctx context.Context, auctionID bson.ObjectID, ids []int, except []bson.ObjectID) (map[int]string, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	f := bson.D{{Key: "auctionId", Value: auctionID}, {Key: "cricbuzzId", Value: bson.D{{Key: "$in", Value: ids}}}}
	if len(except) > 0 {
		f = append(f, bson.E{Key: "_id", Value: bson.D{{Key: "$nin", Value: except}}})
	}
	cur, err := r.c.Find(ctx, f, options.Find().SetProjection(bson.D{{Key: "name", Value: 1}, {Key: "cricbuzzId", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Name       string `bson:"name"`
		CricbuzzID int    `bson:"cricbuzzId"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	out := make(map[int]string, len(rows))
	for _, x := range rows {
		out[x.CricbuzzID] = x.Name
	}
	return out, nil
}

// setCricbuzzIDs stores the ids in one ordered bulk write: it first zeroes
// every given player's id (so ids can move between players of the batch),
// then sets each one. The version is not bumped (a mapping is not a profile
// edit, so open edit forms do not go stale). false when a player is missing.
func (r *repo) setCricbuzzIDs(ctx context.Context, auctionID bson.ObjectID, keys []bson.ObjectID, ids map[bson.ObjectID]int) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	ops := make([]mongo.WriteModel, 0, len(keys)+1)
	ops = append(ops, mongo.NewUpdateManyModel().
		SetFilter(bson.D{{Key: "auctionId", Value: auctionID}, {Key: "_id", Value: bson.D{{Key: "$in", Value: keys}}}}).
		SetUpdate(bson.D{{Key: "$set", Value: bson.D{{Key: "cricbuzzId", Value: 0}}}}))
	for _, k := range keys {
		ops = append(ops, mongo.NewUpdateOneModel().SetFilter(idFilter(auctionID, k)).SetUpdate(bson.D{
			{Key: "$set", Value: bson.D{{Key: "cricbuzzId", Value: ids[k]}, {Key: "updatedAt", Value: now}}},
		}))
	}
	res, err := r.c.BulkWrite(ctx, ops, options.BulkWrite().SetOrdered(true))
	if err != nil {
		return false, err
	}
	return res.MatchedCount == int64(2*len(keys)), nil
}

// setCricbuzzNames stores Cricbuzz names in one bulk write (no version
// bump); false when a player is missing.
func (r *repo) setCricbuzzNames(ctx context.Context, auctionID bson.ObjectID, names map[bson.ObjectID]string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	ops := make([]mongo.WriteModel, 0, len(names))
	for id, n := range names {
		ops = append(ops, mongo.NewUpdateOneModel().SetFilter(idFilter(auctionID, id)).SetUpdate(bson.D{
			{Key: "$set", Value: bson.D{{Key: "cricbuzzName", Value: n}, {Key: "updatedAt", Value: now}}},
		}))
	}
	res, err := r.c.BulkWrite(ctx, ops)
	if err != nil {
		return false, err
	}
	return res.MatchedCount == int64(len(names)), nil
}

// claimCricbuzzIDs sets ids only on players that have none, in one bulk
// write without a version bump. It returns how many players matched; the
// unique index reports an id another player holds as a duplicate key.
func (r *repo) claimCricbuzzIDs(ctx context.Context, auctionID bson.ObjectID, ids map[bson.ObjectID]int) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	ops := make([]mongo.WriteModel, 0, len(ids))
	for id, v := range ids {
		f := idFilter(auctionID, id)
		f = append(f, bson.E{Key: "cricbuzzId", Value: bson.D{{Key: "$in", Value: bson.A{0, nil}}}})
		ops = append(ops, mongo.NewUpdateOneModel().SetFilter(f).SetUpdate(bson.D{
			{Key: "$set", Value: bson.D{{Key: "cricbuzzId", Value: v}, {Key: "updatedAt", Value: now}}},
		}))
	}
	res, err := r.c.BulkWrite(ctx, ops, options.BulkWrite().SetOrdered(false))
	if err != nil {
		return 0, err
	}
	return res.MatchedCount, nil
}
