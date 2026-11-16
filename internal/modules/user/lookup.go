package user

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
)

// GetMany returns the users with the given ids keyed by id. Only ID, Email,
// Name and PhotoURL are populated; missing ids are simply absent.
func (s *Service) GetMany(ctx context.Context, ids []bson.ObjectID) (map[bson.ObjectID]User, error) {
	out := make(map[bson.ObjectID]User, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cur, err := s.repo.c.Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		options.Find().SetProjection(bson.D{{Key: "name", Value: 1}, {Key: "photoUrl", Value: 1}, {Key: "email", Value: 1}}))
	if err != nil {
		return nil, apperr.Internal(err)
	}
	var list []User
	if err := cur.All(ctx, &list); err != nil {
		return nil, apperr.Internal(err)
	}
	for _, u := range list {
		out[u.ID] = u
	}
	return out, nil
}

// FindByEmail returns the user with the (already normalised) email; the bool
// is false when there is none.
func (s *Service) FindByEmail(ctx context.Context, email string) (User, bool, error) {
	u, err := s.repo.getByEmail(ctx, email)
	if err != nil {
		if apperr.As(err).Code == apperr.NotFoundCode {
			return User{}, false, nil
		}
		return User{}, false, err
	}
	return u, true, nil
}
