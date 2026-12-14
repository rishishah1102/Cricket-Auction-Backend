package season

import (
	"context"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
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

// RoundPointsPlayer is one player's points per fixture (same order as the
// fixtures). Plays marks the fixtures the player's real team is in.
type RoundPointsPlayer struct {
	PlayerID bson.ObjectID `json:"playerId"`
	Name     string        `json:"name"`
	Role     cricket.Role  `json:"role"`
	RealTeam string        `json:"realTeam"`
	Points   []int         `json:"points"`
	Plays    []bool        `json:"plays"`
	Total    int           `json:"total"`
}

// RoundPointsTeam is one team's XI and bench in the grid. Earned counts the
// XI, Benched the bench. Hidden teams carry no players.
type RoundPointsTeam struct {
	TeamID   bson.ObjectID       `json:"teamId"`
	TeamName string              `json:"teamName"`
	Hidden   bool                `json:"hidden"`
	Points   []int               `json:"points"` // XI sum per fixture
	Earned   int                 `json:"earned"`
	Benched  int                 `json:"benched"`
	Total    int                 `json:"total"`
	Players  []RoundPointsPlayer `json:"players"`
	Bench    []RoundPointsPlayer `json:"bench"`
}

// RoundPoints is the GET /rounds/:roundId/points response.
type RoundPoints struct {
	Fixtures []RoundPointsFixture `json:"fixtures"`
	Teams    []RoundPointsTeam    `json:"teams"`
}

// ScoreRow is one player on the round scoreboard. XI is nil while the
// player's team keeps its XI hidden from the viewer.
type ScoreRow struct {
	RoundPointsPlayer
	TeamID   *bson.ObjectID `json:"teamId"`
	TeamName string         `json:"teamName"`
	XI       *bool          `json:"xi"`
	Season   int            `json:"season"`
}

// RoundScoreboard is the GET /rounds/:roundId/scoreboard response: every
// player whose side plays in the round, or who has points in it.
type RoundScoreboard struct {
	Fixtures []RoundPointsFixture `json:"fixtures"`
	Players  []ScoreRow           `json:"players"`
}

type scorePlayer struct {
	ID       bson.ObjectID `bson:"_id"`
	Name     string        `bson:"name"`
	Role     cricket.Role  `bson:"role"`
	RealTeam string        `bson:"realTeam"`
	Sale     *struct {
		TeamID bson.ObjectID `bson:"teamId"`
	} `bson:"sale"`
}

// auctionPlayers reads the given players, or every player when ids is nil.
func (r *repo) auctionPlayers(ctx context.Context, auctionID bson.ObjectID, ids []bson.ObjectID) (map[bson.ObjectID]scorePlayer, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	filter := bson.D{{Key: "auctionId", Value: auctionID}}
	if ids != nil {
		if len(ids) == 0 {
			return map[bson.ObjectID]scorePlayer{}, nil
		}
		filter = append(filter, bson.E{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}})
	}
	cur, err := r.players.Find(ctx, filter, options.Find().SetProjection(bson.D{
		{Key: "name", Value: 1}, {Key: "role", Value: 1}, {Key: "realTeam", Value: 1}, {Key: "sale.teamId", Value: 1},
	}))
	if err != nil {
		return nil, err
	}
	var rows []scorePlayer
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	out := make(map[bson.ObjectID]scorePlayer, len(rows))
	for _, p := range rows {
		out[p.ID] = p
	}
	return out, nil
}

// roundView is what both round reads share.
type roundView struct {
	rd       Round
	fixtures []RoundPointsFixture
	teams    []team.Team
	splits   map[bson.ObjectID]xiSplit
	hidden   func(bson.ObjectID) bool
	pts      map[bson.ObjectID][]int
}

func (s *Service) loadRound(ctx context.Context, viewer auction.Member, auctionID, roundID bson.ObjectID) (roundView, error) {
	if err := s.ensureFrozen(ctx, auctionID); err != nil {
		return roundView{}, err
	}
	rd, err := s.repo.getRound(ctx, auctionID, roundID)
	if err != nil {
		return roundView{}, internalErr(err)
	}
	var (
		fxs   []Fixture
		teams []team.Team
		rows  []PlayerPoints
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { fxs, err = s.repo.listFixtures(gctx, auctionID, &roundID); return })
	g.Go(func() (err error) { teams, err = s.teams.List(gctx, auctionID); return })
	g.Go(func() (err error) {
		rows, err = s.repo.pointRows(gctx, bson.D{{Key: "roundId", Value: roundID}})
		return
	})
	if err := g.Wait(); err != nil {
		return roundView{}, internalErr(err)
	}
	splits, err := s.roundSplits(ctx, auctionID, rd, teams)
	if err != nil {
		return roundView{}, internalErr(err)
	}
	sort.SliceStable(fxs, func(i, j int) bool {
		if !fxs[i].StartsAt.Equal(fxs[j].StartsAt) {
			return fxs[i].StartsAt.Before(fxs[j].StartsAt)
		}
		return fxs[i].Number < fxs[j].Number
	})
	v := roundView{rd: rd, teams: teams, splits: splits, fixtures: make([]RoundPointsFixture, len(fxs)), pts: map[bson.ObjectID][]int{}}
	col := make(map[bson.ObjectID]int, len(fxs))
	for i, f := range fxs {
		col[f.ID] = i
		sides := f.Teams
		if sides == nil {
			sides = []string{}
		}
		v.fixtures[i] = RoundPointsFixture{ID: f.ID, Number: f.Number, Title: f.Title, Teams: sides, StartsAt: f.StartsAt, Status: f.Status}
	}
	for _, r := range rows {
		c, ok := col[r.FixtureID]
		if !ok {
			continue
		}
		if v.pts[r.PlayerID] == nil {
			v.pts[r.PlayerID] = make([]int, len(fxs))
		}
		v.pts[r.PlayerID][c] += r.Points
	}
	locked := !mongox.Now().Before(rd.LocksAt)
	v.hidden = func(teamID bson.ObjectID) bool {
		own := viewer.TeamID != nil && *viewer.TeamID == teamID
		return !locked && viewer.Role != auction.RoleAdmin && !own
	}
	return v, nil
}

// row builds one player's per-fixture line.
func (v roundView) row(id bson.ObjectID, p scorePlayer, known bool) RoundPointsPlayer {
	if !known {
		p = scorePlayer{ID: id, Name: deletedPlayerName}
	}
	n := len(v.fixtures)
	out := RoundPointsPlayer{PlayerID: id, Name: p.Name, Role: p.Role, RealTeam: p.RealTeam, Points: make([]int, n), Plays: make([]bool, n)}
	if got := v.pts[id]; got != nil {
		copy(out.Points, got)
	}
	for i, f := range v.fixtures {
		for _, side := range f.Teams {
			if teamMatches(side, p.RealTeam) {
				out.Plays[i] = true
				break
			}
		}
		out.Total += out.Points[i]
	}
	return out
}

func byTotal(ps []RoundPointsPlayer) {
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].Total > ps[j].Total })
}

// RoundPoints returns every team's XI and bench for a round with each
// player's points in each of the round's fixtures (0 where none are stored).
// XIs hidden from the viewer before the lock stay hidden.
func (s *Service) RoundPoints(ctx context.Context, viewer auction.Member, auctionID, roundID bson.ObjectID) (RoundPoints, error) {
	v, err := s.loadRound(ctx, viewer, auctionID, roundID)
	if err != nil {
		return RoundPoints{}, err
	}
	var ids []bson.ObjectID
	for _, sp := range v.splits {
		ids = append(ids, sp.xi...)
		ids = append(ids, sp.bench...)
	}
	if ids == nil {
		ids = []bson.ObjectID{}
	}
	facts, err := s.repo.auctionPlayers(ctx, auctionID, ids)
	if err != nil {
		return RoundPoints{}, internalErr(err)
	}
	out := RoundPoints{Fixtures: v.fixtures, Teams: make([]RoundPointsTeam, 0, len(v.teams))}
	for _, t := range v.teams {
		rt := RoundPointsTeam{TeamID: t.ID, TeamName: t.Name, Points: make([]int, len(v.fixtures)), Players: []RoundPointsPlayer{}, Bench: []RoundPointsPlayer{}}
		if v.hidden(t.ID) {
			rt.Hidden = true
			out.Teams = append(out.Teams, rt)
			continue
		}
		sp := v.splits[t.ID]
		for _, id := range sp.xi {
			p, ok := facts[id]
			r := v.row(id, p, ok)
			for i, x := range r.Points {
				rt.Points[i] += x
			}
			rt.Earned += r.Total
			rt.Players = append(rt.Players, r)
		}
		for _, id := range sp.bench {
			p, ok := facts[id]
			r := v.row(id, p, ok)
			rt.Benched += r.Total
			rt.Bench = append(rt.Bench, r)
		}
		byTotal(rt.Bench)
		rt.Total = rt.Earned + rt.Benched
		out.Teams = append(out.Teams, rt)
	}
	sort.SliceStable(out.Teams, func(i, j int) bool {
		a, b := out.Teams[i], out.Teams[j]
		if a.Earned != b.Earned {
			return a.Earned > b.Earned
		}
		return a.Benched > b.Benched
	})
	return out, nil
}

// RoundScoreboard lists every player whose real team plays in the round or
// who has points in it, highest round total first, with season totals.
func (s *Service) RoundScoreboard(ctx context.Context, viewer auction.Member, auctionID, roundID bson.ObjectID) (RoundScoreboard, error) {
	v, err := s.loadRound(ctx, viewer, auctionID, roundID)
	if err != nil {
		return RoundScoreboard{}, err
	}
	all, err := s.repo.auctionPlayers(ctx, auctionID, nil)
	if err != nil {
		return RoundScoreboard{}, internalErr(err)
	}
	inXI := map[bson.ObjectID]bool{}
	for _, sp := range v.splits {
		for _, id := range sp.xi {
			inXI[id] = true
		}
	}
	names := make(map[bson.ObjectID]string, len(v.teams))
	for _, t := range v.teams {
		names[t.ID] = t.Name
	}
	rows := make([]ScoreRow, 0, len(all))
	ids := make([]bson.ObjectID, 0, len(all))
	for id, p := range all {
		r := v.row(id, p, true)
		plays := false
		for _, x := range r.Plays {
			plays = plays || x
		}
		if !plays && v.pts[id] == nil {
			continue
		}
		sr := ScoreRow{RoundPointsPlayer: r}
		if p.Sale != nil {
			tid := p.Sale.TeamID
			sr.TeamID, sr.TeamName = &tid, names[tid]
			if !v.hidden(tid) {
				x := inXI[id]
				sr.XI = &x
			}
		}
		rows = append(rows, sr)
		ids = append(ids, id)
	}
	totals, err := s.repo.playerTotals(ctx, auctionID, ids)
	if err != nil {
		return RoundScoreboard{}, internalErr(err)
	}
	season := make(map[bson.ObjectID]int, len(totals))
	for _, t := range totals {
		season[t.PlayerID] = t.Points
	}
	for i := range rows {
		rows[i].Season = season[rows[i].PlayerID]
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Total != rows[j].Total {
			return rows[i].Total > rows[j].Total
		}
		if rows[i].Season != rows[j].Season {
			return rows[i].Season > rows[j].Season
		}
		return strings.ToLower(rows[i].Name) < strings.ToLower(rows[j].Name)
	})
	return RoundScoreboard{Fixtures: v.fixtures, Players: rows}, nil
}
