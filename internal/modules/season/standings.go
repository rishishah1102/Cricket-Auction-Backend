package season

import (
	"context"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
)

const (
	defaultPlayerLimit = 50
	maxPlayerLimit     = 300
)

// ---- repo ----

// writeScores upserts a round's team rows and removes rows of vanished teams.
func (r *repo) writeScores(ctx context.Context, roundID bson.ObjectID, teamIDs []bson.ObjectID, ops []mongo.WriteModel) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	if len(ops) > 0 {
		if _, err := r.scores.BulkWrite(ctx, ops, options.BulkWrite().SetOrdered(false)); err != nil {
			return err
		}
	}
	_, err := r.scores.DeleteMany(ctx, bson.D{{Key: "roundId", Value: roundID}, {Key: "teamId", Value: bson.D{{Key: "$nin", Value: teamIDs}}}})
	return err
}

type teamTotals struct {
	TeamID bson.ObjectID `bson:"_id"`
	Rounds []struct {
		RoundID bson.ObjectID `bson:"roundId"`
		Number  int           `bson:"number"`
		Earned  int           `bson:"earned"`
		Benched int           `bson:"benched"`
		Total   int           `bson:"total"`
	} `bson:"rounds"`
}

func (r *repo) teamTotals(ctx context.Context, auctionID bson.ObjectID) ([]teamTotals, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.scores.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "auctionId", Value: auctionID}}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$teamId"},
			{Key: "rounds", Value: bson.D{{Key: "$push", Value: bson.D{
				{Key: "roundId", Value: "$roundId"}, {Key: "number", Value: "$roundNumber"},
				{Key: "earned", Value: "$earned"}, {Key: "benched", Value: "$benched"}, {Key: "total", Value: "$total"},
			}}}},
		}}},
	})
	if err != nil {
		return nil, err
	}
	var out []teamTotals
	err = cur.All(ctx, &out)
	return out, err
}

type playerTotal struct {
	PlayerID bson.ObjectID `bson:"_id"`
	Points   int           `bson:"points"`
	Fixtures int           `bson:"fixtures"`
}

func (r *repo) playerTotals(ctx context.Context, auctionID bson.ObjectID, only []bson.ObjectID) ([]playerTotal, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	match := bson.D{{Key: "auctionId", Value: auctionID}}
	if only != nil {
		match = append(match, bson.E{Key: "playerId", Value: bson.D{{Key: "$in", Value: only}}})
	}
	cur, err := r.points.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$playerId"},
			{Key: "points", Value: bson.D{{Key: "$sum", Value: "$points"}}},
			{Key: "fixtures", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
	})
	if err != nil {
		return nil, err
	}
	var out []playerTotal
	err = cur.All(ctx, &out)
	return out, err
}

// lastSync returns the most recent fixture sync time of an auction.
func (r *repo) lastSync(ctx context.Context, auctionID bson.ObjectID) (*time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var f Fixture
	err := r.fixtures.FindOne(ctx, bson.D{{Key: "auctionId", Value: auctionID}, {Key: "lastSyncAt", Value: bson.D{{Key: "$ne", Value: nil}}}},
		options.FindOne().SetSort(bson.D{{Key: "lastSyncAt", Value: -1}}).SetProjection(bson.D{{Key: "lastSyncAt", Value: 1}})).Decode(&f)
	if err != nil {
		if err == mongo.ErrNoDocuments {
			return nil, nil
		}
		return nil, err
	}
	return f.LastSyncAt, nil
}

// ---- views ----

// RoundScoreView is one team's score in one round.
type RoundScoreView struct {
	RoundID bson.ObjectID `json:"roundId"`
	Number  int           `json:"number"`
	Earned  int           `json:"earned"`
	Benched int           `json:"benched"`
	Total   int           `json:"total"`
}

// StandingRow is one team in the standings.
type StandingRow struct {
	TeamID    bson.ObjectID    `json:"teamId"`
	Name      string           `json:"name"`
	ShortCode string           `json:"shortCode"`
	Color     string           `json:"color"`
	LogoURL   string           `json:"logoUrl"`
	Rank      int              `json:"rank"`
	Earned    int              `json:"earned"`
	Benched   int              `json:"benched"`
	Total     int              `json:"total"`
	Rounds    []RoundScoreView `json:"rounds"`
}

// StandingRound labels a round in the standings.
type StandingRound struct {
	ID     bson.ObjectID `json:"id"`
	Number int           `json:"number"`
	Name   string        `json:"name"`
	Status string        `json:"status"`
}

// SyncView is the Cricbuzz sync state shown with the standings.
type SyncView struct {
	LastSyncAt *time.Time `json:"lastSyncAt"`
	Running    bool       `json:"running"`
}

// Standings is the GET /standings response.
type Standings struct {
	Teams  []StandingRow   `json:"teams"`
	Rounds []StandingRound `json:"rounds"`
	Sync   SyncView        `json:"sync"`
}

// PlayerStanding is one player's season total.
type PlayerStanding struct {
	PlayerID bson.ObjectID  `json:"playerId"`
	Name     string         `json:"name"`
	Role     cricket.Role   `json:"role"`
	TeamID   *bson.ObjectID `json:"teamId"`
	TeamName *string        `json:"teamName"`
	Points   int            `json:"points"`
	Fixtures int            `json:"fixtures"`
}

// Standings ranks the teams by earned, then benched points.
func (s *Service) Standings(ctx context.Context, auctionID bson.ObjectID) (Standings, error) {
	// One rounds read yields both the due set and the round list.
	rounds, err := s.repo.listRounds(ctx, auctionID)
	if err != nil {
		return Standings{}, internalErr(err)
	}
	froze := false
	now := mongox.Now()
	for _, rd := range rounds {
		if rd.FrozenAt != nil || now.Before(rd.LocksAt) {
			continue
		}
		froze = true
		if err := s.tx(ctx, bson.ObjectID{}, auctionID, func(ctx context.Context) error {
			_, err := s.freezeRound(ctx, auctionID, rd.ID)
			return err
		}); err != nil {
			return Standings{}, err
		}
	}
	if froze { // freezing may have flipped a round's stored status
		if rounds, err = s.repo.listRounds(ctx, auctionID); err != nil {
			return Standings{}, internalErr(err)
		}
	}
	var (
		teams  []team.Team
		totals []teamTotals
		last   *time.Time
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { teams, err = s.teams.List(gctx, auctionID); return })
	g.Go(func() (err error) { totals, err = s.repo.teamTotals(gctx, auctionID); return })
	g.Go(func() (err error) { last, err = s.repo.lastSync(gctx, auctionID); return })
	if err := g.Wait(); err != nil {
		return Standings{}, internalErr(err)
	}
	return buildStandings(teams, rounds, totals, last, mongox.Now()), nil
}

func buildStandings(teams []team.Team, rounds []Round, totals []teamTotals, last *time.Time, now time.Time) Standings {
	byTeam := make(map[bson.ObjectID]teamTotals, len(totals))
	for _, t := range totals {
		byTeam[t.TeamID] = t
	}
	out := Standings{Teams: make([]StandingRow, 0, len(teams)), Rounds: make([]StandingRound, 0, len(rounds)), Sync: SyncView{LastSyncAt: last}}
	for _, rd := range rounds {
		out.Rounds = append(out.Rounds, StandingRound{ID: rd.ID, Number: rd.Number, Name: rd.Name, Status: rd.Derived(now)})
	}
	for _, t := range teams {
		row := StandingRow{
			TeamID: t.ID, Name: t.Name, ShortCode: t.ShortCode, Color: t.Color, LogoURL: t.LogoURL,
			Rounds: make([]RoundScoreView, 0, len(rounds)),
		}
		tt := byTeam[t.ID]
		per := make(map[bson.ObjectID]RoundScoreView, len(tt.Rounds))
		for _, x := range tt.Rounds {
			per[x.RoundID] = RoundScoreView{RoundID: x.RoundID, Number: x.Number, Earned: x.Earned, Benched: x.Benched, Total: x.Total}
		}
		for _, rd := range rounds { // one entry per round, zeros where nothing is stored yet
			v, ok := per[rd.ID]
			if !ok {
				v = RoundScoreView{RoundID: rd.ID, Number: rd.Number}
			}
			row.Rounds = append(row.Rounds, v)
			row.Earned += v.Earned
			row.Benched += v.Benched
			row.Total += v.Total
		}
		out.Teams = append(out.Teams, row)
	}
	sort.SliceStable(out.Teams, func(i, j int) bool {
		a, b := out.Teams[i], out.Teams[j]
		if a.Earned != b.Earned {
			return a.Earned > b.Earned
		}
		if a.Benched != b.Benched {
			return a.Benched > b.Benched
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	for i := range out.Teams {
		if i > 0 && out.Teams[i].Earned == out.Teams[i-1].Earned && out.Teams[i].Benched == out.Teams[i-1].Benched {
			out.Teams[i].Rank = out.Teams[i-1].Rank
		} else {
			out.Teams[i].Rank = i + 1
		}
	}
	return out
}

// PlayerStandings lists players by season points. teamID filters to the
// players currently in that team's squad.
func (s *Service) PlayerStandings(ctx context.Context, auctionID bson.ObjectID, teamID *bson.ObjectID, limit int) ([]PlayerStanding, error) {
	if limit <= 0 {
		limit = defaultPlayerLimit
	}
	if limit > maxPlayerLimit {
		limit = maxPlayerLimit
	}
	if err := s.ensureFrozen(ctx, auctionID); err != nil {
		return nil, err
	}
	var only []bson.ObjectID
	if teamID != nil {
		names, err := s.teams.Names(ctx, auctionID, []bson.ObjectID{*teamID})
		if err != nil {
			return nil, internalErr(err)
		}
		if _, ok := names[*teamID]; !ok {
			return nil, apperr.NotFound("team")
		}
		sq, err := s.squads.SquadMembers(ctx, auctionID, *teamID)
		if err != nil {
			return nil, internalErr(err)
		}
		only = memberIDs(sq)
	}
	totals, err := s.repo.playerTotals(ctx, auctionID, only)
	if err != nil {
		return nil, internalErr(err)
	}
	ids := make([]bson.ObjectID, len(totals))
	for i, t := range totals {
		ids[i] = t.PlayerID
	}
	facts, err := s.repo.playerFacts(ctx, auctionID, ids)
	if err != nil {
		return nil, internalErr(err)
	}
	out := make([]PlayerStanding, 0, len(totals))
	tset := map[bson.ObjectID]bool{}
	for _, t := range totals {
		p, ok := facts[t.PlayerID]
		if !ok {
			continue // the player was deleted
		}
		row := PlayerStanding{PlayerID: t.PlayerID, Name: p.Name, Role: p.Role, TeamID: p.teamID(), Points: t.Points, Fixtures: t.Fixtures}
		if row.TeamID != nil {
			tset[*row.TeamID] = true
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Points != out[j].Points {
			return out[i].Points > out[j].Points
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	tids := make([]bson.ObjectID, 0, len(tset))
	for _, r := range out {
		if r.TeamID != nil {
			tids = append(tids, *r.TeamID)
		}
	}
	if len(tids) > 0 {
		names, err := s.teams.Names(ctx, auctionID, tids)
		if err != nil {
			return nil, internalErr(err)
		}
		for i := range out {
			if out[i].TeamID != nil {
				if n, ok := names[*out[i].TeamID]; ok {
					out[i].TeamName = &n
				}
			}
		}
	}
	return out, nil
}
