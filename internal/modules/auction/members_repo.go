package auction

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
)

type membersRepo struct{ c *mongo.Collection }

func newMembersRepo(db *mongo.Database) *membersRepo {
	return &membersRepo{c: db.Collection(membersColl)}
}

func (r *membersRepo) insert(ctx context.Context, m Member) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.c.InsertOne(ctx, m)
	return err
}

func (r *membersRepo) getByID(ctx context.Context, auctionID, memberID bson.ObjectID) (Member, error) {
	return r.findOne(ctx, bson.D{{Key: "_id", Value: memberID}, {Key: "auctionId", Value: auctionID}}, "member")
}

func (r *membersRepo) getByUser(ctx context.Context, auctionID, userID bson.ObjectID) (Member, error) {
	return r.findOne(ctx, bson.D{{Key: "auctionId", Value: auctionID}, {Key: "userId", Value: userID}}, "member")
}

func (r *membersRepo) findOne(ctx context.Context, filter bson.D, what string) (Member, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var m Member
	err := r.c.FindOne(ctx, filter).Decode(&m)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Member{}, apperr.NotFound(what)
	}
	if err != nil {
		return Member{}, apperr.Internal(err)
	}
	return m, nil
}

func (r *membersRepo) list(ctx context.Context, auctionID bson.ObjectID) ([]Member, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.c.Find(ctx, bson.D{{Key: "auctionId", Value: auctionID}},
		options.Find().SetSort(bson.D{{Key: "joinedAt", Value: 1}}).SetLimit(1000))
	if err != nil {
		return nil, err
	}
	var out []Member
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// listOwners returns the owner members of an auction, optionally of one team.
func (r *membersRepo) listOwners(ctx context.Context, auctionID bson.ObjectID, teamID *bson.ObjectID) ([]Member, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	filter := bson.D{{Key: "auctionId", Value: auctionID}, {Key: "role", Value: RoleOwner}}
	if teamID != nil {
		filter = append(filter, bson.E{Key: "teamId", Value: *teamID})
	}
	cur, err := r.c.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "joinedAt", Value: 1}}).SetLimit(1000))
	if err != nil {
		return nil, err
	}
	var out []Member
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// listByUser returns a user's memberships, newest first.
func (r *membersRepo) listByUser(ctx context.Context, userID bson.ObjectID) ([]Member, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.c.Find(ctx, bson.D{{Key: "userId", Value: userID}},
		options.Find().SetSort(bson.D{{Key: "joinedAt", Value: -1}}).SetLimit(200))
	if err != nil {
		return nil, err
	}
	var out []Member
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *membersRepo) countAdmins(ctx context.Context, auctionID bson.ObjectID) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	return r.c.CountDocuments(ctx, bson.D{{Key: "auctionId", Value: auctionID}, {Key: "role", Value: RoleAdmin}})
}

func (r *membersRepo) update(ctx context.Context, auctionID, id bson.ObjectID, update bson.D) (Member, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var m Member
	err := r.c.FindOneAndUpdate(ctx, bson.D{{Key: "_id", Value: id}, {Key: "auctionId", Value: auctionID}}, update,
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&m)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Member{}, apperr.NotFound("member")
	}
	if err != nil {
		return Member{}, err
	}
	return m, nil
}

func (r *membersRepo) delete(ctx context.Context, auctionID, id bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.c.DeleteOne(ctx, bson.D{{Key: "_id", Value: id}, {Key: "auctionId", Value: auctionID}})
	return err
}

func (r *membersRepo) deleteByAuction(ctx context.Context, auctionID bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.c.DeleteMany(ctx, bson.D{{Key: "auctionId", Value: auctionID}})
	return err
}

// bindInvite sets userId on a pending invite for email in one auction.
func (r *membersRepo) bindInvite(ctx context.Context, auctionID, userID bson.ObjectID, email string) (Member, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var m Member
	err := r.c.FindOneAndUpdate(ctx, bson.D{
		{Key: "auctionId", Value: auctionID},
		{Key: "email", Value: email},
		{Key: "userId", Value: bson.D{{Key: "$exists", Value: false}}},
	}, bson.D{{Key: "$set", Value: bson.D{{Key: "userId", Value: userID}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&m)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Member{}, false, nil
	}
	if err != nil {
		return Member{}, false, err
	}
	return m, true, nil
}

// bindAllInvites sets userId on every pending invite for email and returns
// the auction ids that were bound.
func (r *membersRepo) bindAllInvites(ctx context.Context, userID bson.ObjectID, email string) ([]bson.ObjectID, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	filter := bson.D{{Key: "email", Value: email}, {Key: "userId", Value: bson.D{{Key: "$exists", Value: false}}}}
	cur, err := r.c.Find(ctx, filter, options.Find().SetProjection(bson.D{{Key: "auctionId", Value: 1}}).SetLimit(500))
	if err != nil {
		return nil, err
	}
	var pending []Member
	if err := cur.All(ctx, &pending); err != nil {
		return nil, err
	}
	var bound []bson.ObjectID
	for _, p := range pending {
		res, err := r.c.UpdateOne(ctx, bson.D{
			{Key: "_id", Value: p.ID},
			{Key: "userId", Value: bson.D{{Key: "$exists", Value: false}}},
		}, bson.D{{Key: "$set", Value: bson.D{{Key: "userId", Value: userID}}}})
		if err != nil {
			if isDup(err) { // user already joined this auction directly
				continue
			}
			return nil, err
		}
		if res.ModifiedCount > 0 {
			bound = append(bound, p.AuctionID)
		}
	}
	return bound, nil
}

// demoteTeamOwners turns every owner of a team into a viewer.
func (r *membersRepo) demoteTeamOwners(ctx context.Context, auctionID, teamID bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.c.UpdateMany(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "teamId", Value: teamID}, {Key: "role", Value: RoleOwner}},
		bson.D{
			{Key: "$set", Value: bson.D{{Key: "role", Value: RoleViewer}}},
			{Key: "$unset", Value: bson.D{{Key: "teamId", Value: ""}}},
		})
	return err
}
