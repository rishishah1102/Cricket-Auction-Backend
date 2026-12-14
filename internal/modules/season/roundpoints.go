package season

import (
	"context"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
)

// RoundPointsFixture is one column of the round points grid.
type RoundPointsFixture struct {
	ID       bson.ObjectID `json:"id"`
	Number   int           `json:"number"`
	Title    string        `json:"title"`
	Teams    []string      `json:"teams"`
	StartsAt time.Time     `json:"startsAt"`
	Status   string        `json:"status"`
}

// RoundPointsPlayer is one XI player's points per fixture (same order as
// the fixtures). Plays marks the fixtures the player's real team is in.
type RoundPointsPlayer struct {
	PlayerID bson.ObjectID `json:"playerId"`
	Name     string        `json:"name"`
	Role     cricket.Role  `json:"role"`
	RealTeam string        `json:"realTeam"`
	Points   []int         `json:"points"`
	Plays    []bool        `json:"plays"`
	Total    int           `json:"total"`
}

// RoundPointsTeam is one team's XI in the grid. Hidden XIs carry no players.
type RoundPointsTeam struct {
	TeamID   bson.ObjectID       `json:"teamId"`
	TeamName string              `json:"teamName"`
	Hidden   bool                `json:"hidden"`
	Points   []int               `json:"points"` // XI sum per fixture
	Total    int                 `json:"total"`
	Players  []RoundPointsPlayer `json:"players"`
}

// RoundPoints is the GET /rounds/:roundId/points response.
type RoundPoints struct {
	Fixtures []RoundPointsFixture `json:"fixtures"`
	Teams    []RoundPointsTeam    `json:"teams"`
}

type realTeamRow struct {
	ID       bson.ObjectID `bson:"_id"`
	Name     string        `bson:"name"`
	Role     cricket.Role  `bson:"role"`
	RealTeam string        `bson:"realTeam"`
}

func (r *repo) realTeams(ctx context.Context, auctionID bson.ObjectID, ids []bson.ObjectID) (map[bson.ObjectID]realTeamRow, error) {
	out := make(map[bson.ObjectID]realTeamRow, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.players.Find(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		options.Find().SetProjection(bson.D{{Key: "name", Value: 1}, {Key: "role", Value: 1}, {Key: "realTeam", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var rows []realTeamRow
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	for _, p := range rows {
		out[p.ID] = p
	}
	return out, nil
}

// RoundPoints returns every team's effective XI for a round with each
// player's points in each of the round's fixtures (0 where none are stored).
// XIs hidden from the viewer before the lock stay hidden.
func (s *Service) RoundPoints(ctx context.Context, viewer auction.Member, auctionID, roundID bson.ObjectID) (RoundPoints, error) {
	entries, err := s.ListLineups(ctx, viewer, auctionID, roundID)
	if err != nil {
		return RoundPoints{}, err
	}
	fxs, err := s.repo.listFixtures(ctx, auctionID, &roundID)
	if err != nil {
		return RoundPoints{}, internalErr(err)
	}
	sort.SliceStable(fxs, func(i, j int) bool {
		if !fxs[i].StartsAt.Equal(fxs[j].StartsAt) {
			return fxs[i].StartsAt.Before(fxs[j].StartsAt)
		}
		return fxs[i].Number < fxs[j].Number
	})
	col := make(map[bson.ObjectID]int, len(fxs))
	out := RoundPoints{Fixtures: make([]RoundPointsFixture, len(fxs)), Teams: make([]RoundPointsTeam, 0, len(entries))}
	for i, f := range fxs {
		col[f.ID] = i
		teams := f.Teams
		if teams == nil {
			teams = []string{}
		}
		out.Fixtures[i] = RoundPointsFixture{ID: f.ID, Number: f.Number, Title: f.Title, Teams: teams, StartsAt: f.StartsAt, Status: f.Status}
	}

	var ids []bson.ObjectID
	for _, e := range entries {
		ids = append(ids, e.PlayerIDs...)
	}
	facts, err := s.repo.realTeams(ctx, auctionID, ids)
	if err != nil {
		return RoundPoints{}, internalErr(err)
	}
	rows, err := s.repo.pointRows(ctx, bson.D{{Key: "roundId", Value: roundID}})
	if err != nil {
		return RoundPoints{}, internalErr(err)
	}
	pts := make(map[bson.ObjectID][]int, len(rows))
	for _, r := range rows {
		c, ok := col[r.FixtureID]
		if !ok {
			continue
		}
		if pts[r.PlayerID] == nil {
			pts[r.PlayerID] = make([]int, len(fxs))
		}
		pts[r.PlayerID][c] += r.Points
	}

	for _, e := range entries {
		t := RoundPointsTeam{TeamID: e.TeamID, TeamName: e.TeamName, Hidden: e.Hidden, Points: make([]int, len(fxs)), Players: []RoundPointsPlayer{}}
		for _, id := range e.PlayerIDs {
			p, ok := facts[id]
			if !ok {
				p = realTeamRow{ID: id, Name: deletedPlayerName}
			}
			row := RoundPointsPlayer{PlayerID: id, Name: p.Name, Role: p.Role, RealTeam: p.RealTeam, Points: make([]int, len(fxs)), Plays: make([]bool, len(fxs))}
			if got := pts[id]; got != nil {
				copy(row.Points, got)
			}
			for i, f := range fxs {
				for _, side := range f.Teams {
					if teamMatches(side, p.RealTeam) {
						row.Plays[i] = true
						break
					}
				}
				row.Total += row.Points[i]
				t.Points[i] += row.Points[i]
			}
			t.Total += row.Total
			t.Players = append(t.Players, row)
		}
		out.Teams = append(out.Teams, t)
	}
	sort.SliceStable(out.Teams, func(i, j int) bool { return out.Teams[i].Total > out.Teams[j].Total })
	return out, nil
}
