package season

import (
	"context"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
)

// Column kinds of the player points grid.
const (
	ColFixture = "fixture"
	ColRound   = "round"
)

// PointsColumn is one column of the player points grid: a fixture of the
// picked round, or a whole round when no round is picked.
type PointsColumn struct {
	ID       bson.ObjectID `json:"id"`
	Kind     string        `json:"kind"`
	Number   int           `json:"number"`
	Title    string        `json:"title"`
	Teams    []string      `json:"teams"`
	StartsAt time.Time     `json:"startsAt"`
	Status   string        `json:"status"`
}

// PlayerPointsRow is one player's points per column. Earned counts the
// columns where the player was in their team's XI, Benched those on its
// bench; Total is every point. Plays (fixture columns only) marks matches
// the player's real team is in. XI (fixture columns only) is nil while the
// team's XI is hidden from the viewer or the player is unsold.
type PlayerPointsRow struct {
	PlayerID bson.ObjectID  `json:"playerId"`
	Name     string         `json:"name"`
	Role     cricket.Role   `json:"role"`
	RealTeam string         `json:"realTeam"`
	TeamID   *bson.ObjectID `json:"teamId"`
	TeamName string         `json:"teamName"`
	Cells    []int          `json:"cells"`
	Plays    []bool         `json:"plays,omitempty"`
	XI       *bool          `json:"xi"`
	Earned   int            `json:"earned"`
	Benched  int            `json:"benched"`
	Total    int            `json:"total"`
}

// PointsGrid is the GET /points/players response.
type PointsGrid struct {
	RoundID *bson.ObjectID    `json:"roundId"`
	Columns []PointsColumn    `json:"columns"`
	Players []PlayerPointsRow `json:"players"`
}

type scorePlayer struct {
	ID       bson.ObjectID `bson:"_id"`
	Number   int           `bson:"number"`
	Name     string        `bson:"name"`
	Role     cricket.Role  `bson:"role"`
	RealTeam string        `bson:"realTeam"`
	Sale     *struct {
		TeamID bson.ObjectID `bson:"teamId"`
	} `bson:"sale"`
}

// scorePlayers reads every player of an auction, or one team's squad.
func (r *repo) scorePlayers(ctx context.Context, auctionID bson.ObjectID, teamID *bson.ObjectID) ([]scorePlayer, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	filter := bson.D{{Key: "auctionId", Value: auctionID}}
	if teamID != nil {
		filter = append(filter, bson.E{Key: "sale.teamId", Value: *teamID})
	}
	cur, err := r.players.Find(ctx, filter, options.Find().SetProjection(bson.D{
		{Key: "number", Value: 1}, {Key: "name", Value: 1}, {Key: "role", Value: 1}, {Key: "realTeam", Value: 1}, {Key: "sale.teamId", Value: 1},
	}))
	if err != nil {
		return nil, err
	}
	out := []scorePlayer{}
	err = cur.All(ctx, &out)
	return out, err
}

// seat says where a player sat in one round.
type seat int8

const (
	seatNone seat = iota
	seatXI
	seatBench
)

func seats(sp map[bson.ObjectID]xiSplit) map[bson.ObjectID]seat {
	out := map[bson.ObjectID]seat{}
	for _, s := range sp {
		for _, id := range s.xi {
			out[id] = seatXI
		}
		for _, id := range s.bench {
			out[id] = seatBench
		}
	}
	return out
}

// PointsGrid lists every player (or one team's squad) with points per
// fixture of a round, or per round for the season when roundID is nil.
// Every player is listed, with zeros where nothing is scored yet.
func (s *Service) PointsGrid(ctx context.Context, viewer auction.Member, auctionID bson.ObjectID, roundID, teamID *bson.ObjectID) (PointsGrid, error) {
	if err := s.ensureFrozen(ctx, auctionID); err != nil {
		return PointsGrid{}, err
	}
	var (
		rounds  []Round
		teams   []team.Team
		players []scorePlayer
		rows    []PlayerPoints
		fxs     []Fixture
	)
	ptsFilter := bson.D{{Key: "auctionId", Value: auctionID}}
	if roundID != nil {
		ptsFilter = append(ptsFilter, bson.E{Key: "roundId", Value: *roundID})
	}
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { rounds, err = s.repo.listRounds(gctx, auctionID); return })
	g.Go(func() (err error) { teams, err = s.teams.List(gctx, auctionID); return })
	g.Go(func() (err error) { players, err = s.repo.scorePlayers(gctx, auctionID, teamID); return })
	g.Go(func() (err error) { rows, err = s.repo.pointRows(gctx, ptsFilter); return })
	if roundID != nil {
		g.Go(func() (err error) { fxs, err = s.repo.listFixtures(gctx, auctionID, roundID); return })
	}
	if err := g.Wait(); err != nil {
		return PointsGrid{}, internalErr(err)
	}
	names := make(map[bson.ObjectID]string, len(teams))
	for _, t := range teams {
		names[t.ID] = t.Name
	}
	if teamID != nil {
		if _, ok := names[*teamID]; !ok {
			return PointsGrid{}, apperr.NotFound("team")
		}
	}
	sort.Slice(rounds, func(i, j int) bool { return rounds[i].Number < rounds[j].Number })

	out := PointsGrid{RoundID: roundID, Columns: []PointsColumn{}, Players: make([]PlayerPointsRow, 0, len(players))}
	col := map[bson.ObjectID]int{}         // fixture id (round mode: round id) -> column
	colSeats := []map[bson.ObjectID]seat{} // per column
	var hidden func(bson.ObjectID) bool

	if roundID != nil {
		var rd *Round
		for i := range rounds {
			if rounds[i].ID == *roundID {
				rd = &rounds[i]
			}
		}
		if rd == nil {
			return PointsGrid{}, apperr.NotFound("round")
		}
		sp, err := s.roundSplits(ctx, auctionID, *rd, teams)
		if err != nil {
			return PointsGrid{}, internalErr(err)
		}
		st := seats(sp)
		sort.SliceStable(fxs, func(i, j int) bool {
			if !fxs[i].StartsAt.Equal(fxs[j].StartsAt) {
				return fxs[i].StartsAt.Before(fxs[j].StartsAt)
			}
			return fxs[i].Number < fxs[j].Number
		})
		for i, f := range fxs {
			col[f.ID] = i
			sides := f.Teams
			if sides == nil {
				sides = []string{}
			}
			out.Columns = append(out.Columns, PointsColumn{ID: f.ID, Kind: ColFixture, Number: f.Number, Title: f.Title, Teams: sides, StartsAt: f.StartsAt, Status: f.Status})
			colSeats = append(colSeats, st)
		}
		locked := !mongox.Now().Before(rd.LocksAt)
		hidden = func(t bson.ObjectID) bool {
			own := viewer.TeamID != nil && *viewer.TeamID == t
			return !locked && viewer.Role != auction.RoleAdmin && !own
		}
	} else {
		for i, rd := range rounds {
			sp, err := s.roundSplits(ctx, auctionID, rd, teams)
			if err != nil {
				return PointsGrid{}, internalErr(err)
			}
			col[rd.ID] = i
			out.Columns = append(out.Columns, PointsColumn{ID: rd.ID, Kind: ColRound, Number: rd.Number, Title: rd.Name, Teams: []string{}, StartsAt: rd.LocksAt, Status: rd.Derived(mongox.Now())})
			colSeats = append(colSeats, seats(sp))
		}
	}

	n := len(out.Columns)
	cells := map[bson.ObjectID][]int{}
	for _, r := range rows {
		key := r.FixtureID
		if roundID == nil {
			key = r.RoundID
		}
		c, ok := col[key]
		if !ok {
			continue
		}
		if cells[r.PlayerID] == nil {
			cells[r.PlayerID] = make([]int, n)
		}
		cells[r.PlayerID][c] += r.Points
	}

	for _, p := range players {
		row := PlayerPointsRow{PlayerID: p.ID, Name: p.Name, Role: p.Role, RealTeam: p.RealTeam, Cells: make([]int, n)}
		if p.Sale != nil {
			tid := p.Sale.TeamID
			row.TeamID, row.TeamName = &tid, names[tid]
		}
		if got := cells[p.ID]; got != nil {
			copy(row.Cells, got)
		}
		for i, v := range row.Cells {
			row.Total += v
			switch colSeats[i][p.ID] {
			case seatXI:
				row.Earned += v
			case seatBench:
				row.Benched += v
			}
		}
		if roundID != nil {
			row.Plays = make([]bool, n)
			for i, c := range out.Columns {
				for _, side := range c.Teams {
					if teamMatches(side, p.RealTeam) {
						row.Plays[i] = true
						break
					}
				}
			}
			if row.TeamID != nil && n > 0 && !hidden(*row.TeamID) {
				x := colSeats[0][p.ID] == seatXI
				row.XI = &x
			}
		}
		out.Players = append(out.Players, row)
	}
	sort.SliceStable(out.Players, func(i, j int) bool {
		a, b := out.Players[i], out.Players[j]
		if a.Earned != b.Earned {
			return a.Earned > b.Earned
		}
		if a.Total != b.Total {
			return a.Total > b.Total
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return out, nil
}
