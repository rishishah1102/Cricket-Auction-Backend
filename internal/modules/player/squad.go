package player

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
)

// RoundFreezer freezes the season rounds whose lock time has passed. The
// season service implements it; it is optional (a nil freezer is a no-op).
type RoundFreezer interface {
	FreezeDue(ctx context.Context, auctionID bson.ObjectID) error
}

// SetFreezer wires the season round freezer; call it before serving.
func (s *Service) SetFreezer(f RoundFreezer) { s.freezer = f }

// SquadMember is the slice of a player that lineup rules need.
type SquadMember struct {
	ID       bson.ObjectID `bson:"_id"`
	Role     cricket.Role  `bson:"role"`
	Overseas bool          `bson:"overseas"`
	Name     string        `bson:"name"`
}

var squadProjection = bson.D{
	{Key: "role", Value: 1}, {Key: "overseas", Value: 1}, {Key: "name", Value: 1}, {Key: "sale.teamId", Value: 1},
}

// squadsByTeam returns the sold players of the given teams in one query
// (index {auctionId, sale.teamId}).
func (r *repo) squadsByTeam(ctx context.Context, auctionID bson.ObjectID, teamIDs []bson.ObjectID) (map[bson.ObjectID][]SquadMember, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.c.Find(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "sale.teamId", Value: bson.D{{Key: "$in", Value: teamIDs}}}},
		options.Find().SetProjection(squadProjection))
	if err != nil {
		return nil, err
	}
	var rows []struct {
		SquadMember `bson:",inline"`
		Sale        struct {
			TeamID bson.ObjectID `bson:"teamId"`
		} `bson:"sale"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	out := make(map[bson.ObjectID][]SquadMember, len(teamIDs))
	for _, row := range rows {
		out[row.Sale.TeamID] = append(out[row.Sale.TeamID], row.SquadMember)
	}
	return out, nil
}

// byIDs returns the lineup-relevant fields of the given players.
func (r *repo) byIDs(ctx context.Context, auctionID bson.ObjectID, ids []bson.ObjectID) ([]SquadMember, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.c.Find(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		options.Find().SetProjection(squadProjection))
	if err != nil {
		return nil, err
	}
	var out []SquadMember
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// SquadMembers returns the players sold to a team with the fields lineup
// rules need.
func (s *Service) SquadMembers(ctx context.Context, auctionID, teamID bson.ObjectID) ([]SquadMember, error) {
	m, err := s.repo.squadsByTeam(ctx, auctionID, []bson.ObjectID{teamID})
	if err != nil {
		return nil, apperr.Internal(err)
	}
	return m[teamID], nil
}

// SquadsByTeam returns the squads of several teams in one query.
func (s *Service) SquadsByTeam(ctx context.Context, auctionID bson.ObjectID, teamIDs []bson.ObjectID) (map[bson.ObjectID][]SquadMember, error) {
	if len(teamIDs) == 0 {
		return map[bson.ObjectID][]SquadMember{}, nil
	}
	m, err := s.repo.squadsByTeam(ctx, auctionID, teamIDs)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	return m, nil
}

// PlayersByID returns lineup-relevant fields of the given players, sold or not.
func (s *Service) PlayersByID(ctx context.Context, auctionID bson.ObjectID, ids []bson.ObjectID) ([]SquadMember, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out, err := s.repo.byIDs(ctx, auctionID, ids)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	return out, nil
}
