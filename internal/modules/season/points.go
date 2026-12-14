package season

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/season/scoring"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
)

const (
	collPlayers = "players"

	SourceCricbuzz = "cricbuzz"
	SourceManual   = "manual"
	SourceMixed    = "mixed"

	maxPointRows  = 300
	minPointValue = -500
	maxPointValue = 1000
	maxPointNote  = 80
	maxChanges    = 20

	deletedPlayerName = "Deleted player"

	activityPointsManual = activity.TypePointsManual
)

// PlayerPoints is one player's points for one fixture.
type PlayerPoints struct {
	ID         bson.ObjectID     `bson:"_id,omitempty" json:"-"`
	AuctionID  bson.ObjectID     `bson:"auctionId" json:"-"`
	FixtureID  bson.ObjectID     `bson:"fixtureId" json:"fixtureId"`
	RoundID    bson.ObjectID     `bson:"roundId" json:"-"`
	PlayerID   bson.ObjectID     `bson:"playerId" json:"playerId"`
	Points     int               `bson:"points" json:"points"`
	Breakdown  scoring.Breakdown `bson:"breakdown" json:"breakdown"`
	Source     string            `bson:"source" json:"source"` // cricbuzz|manual
	CricbuzzID int               `bson:"cricbuzzId" json:"cricbuzzId"`
	Note       string            `bson:"note" json:"note"`
	UpdatedBy  *bson.ObjectID    `bson:"updatedBy,omitempty" json:"updatedBy"`
	UpdatedAt  time.Time         `bson:"updatedAt" json:"updatedAt"`
}

// ---- repo ----

func (r *repo) pointRows(ctx context.Context, filter bson.D) ([]PlayerPoints, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.points.Find(ctx, filter)
	if err != nil {
		return nil, err
	}
	out := []PlayerPoints{}
	err = cur.All(ctx, &out)
	return out, err
}

func (r *repo) fixtureRows(ctx context.Context, fixtureID bson.ObjectID) ([]PlayerPoints, error) {
	return r.pointRows(ctx, bson.D{{Key: "fixtureId", Value: fixtureID}})
}

// pointSums returns each player's total over a round's fixtures (one $group).
func (r *repo) pointSums(ctx context.Context, roundID bson.ObjectID) (map[bson.ObjectID]int, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.points.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "roundId", Value: roundID}}}},
		{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$playerId"}, {Key: "points", Value: bson.D{{Key: "$sum", Value: "$points"}}}}}},
	})
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID     bson.ObjectID `bson:"_id"`
		Points int           `bson:"points"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	out := make(map[bson.ObjectID]int, len(rows))
	for _, x := range rows {
		out[x.ID] = x.Points
	}
	return out, nil
}

// roundFixtureCounts returns the number of fixtures and scored fixtures of a round.
func (r *repo) roundFixtureCounts(ctx context.Context, roundID bson.ObjectID) (total, scored int, err error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.fixtures.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "roundId", Value: roundID}}}},
		{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$status"}, {Key: "n", Value: bson.D{{Key: "$sum", Value: 1}}}}}},
	})
	if err != nil {
		return 0, 0, err
	}
	var rows []struct {
		ID string `bson:"_id"`
		N  int    `bson:"n"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return 0, 0, err
	}
	for _, x := range rows {
		total += x.N
		if x.ID == FixtureScored {
			scored = x.N
		}
	}
	return total, scored, nil
}

func (r *repo) setRoundStatus(ctx context.Context, roundID bson.ObjectID, status string) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	// Always bump rev: it versions every input of the round's scores, so
	// planned points writes (plan.go) see any recompute that ran meanwhile.
	_, err := r.rounds.UpdateOne(ctx, bson.D{{Key: "_id", Value: roundID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "status", Value: status}, {Key: "updatedAt", Value: mongox.Now()}}},
			{Key: "$inc", Value: bson.D{{Key: "rev", Value: 1}}}})
	return err
}

// movePoints re-labels a fixture's rows with the round it moved to.
func (r *repo) movePoints(ctx context.Context, fixtureID, roundID bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.points.UpdateMany(ctx, bson.D{{Key: "fixtureId", Value: fixtureID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "roundId", Value: roundID}, {Key: "updatedAt", Value: mongox.Now()}}}})
	return err
}

// playerFacts are the fields standings and point lists show for a player.
type playerFacts struct {
	ID   bson.ObjectID `bson:"_id"`
	Name string        `bson:"name"`
	Role cricket.Role  `bson:"role"`
	Sale *struct {
		TeamID bson.ObjectID `bson:"teamId"`
	} `bson:"sale"`
}

func (p playerFacts) teamID() *bson.ObjectID {
	if p.Sale == nil {
		return nil
	}
	id := p.Sale.TeamID
	return &id
}

func (r *repo) playerFacts(ctx context.Context, auctionID bson.ObjectID, ids []bson.ObjectID) (map[bson.ObjectID]playerFacts, error) {
	out := make(map[bson.ObjectID]playerFacts, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.players.Find(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}},
		options.Find().SetProjection(bson.D{{Key: "name", Value: 1}, {Key: "role", Value: 1}, {Key: "sale.teamId", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var rows []playerFacts
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	for _, p := range rows {
		out[p.ID] = p
	}
	return out, nil
}

// ---- recompute ----

// xiSplit is a team's scoring XI and bench for one round.
type xiSplit struct{ xi, bench []bson.ObjectID }

// roundSplits returns each team's XI and bench for a round: the frozen
// lineups once the round froze, else the effective XI (current squad
// members only) with the rest of the squad on the bench.
func (s *Service) roundSplits(ctx context.Context, auctionID bson.ObjectID, rd Round, teams []team.Team) (map[bson.ObjectID]xiSplit, error) {
	src := make(map[bson.ObjectID]xiSplit, len(teams))
	if rd.FrozenAt != nil {
		ls, err := s.repo.lineupsOfRound(ctx, rd.ID)
		if err != nil {
			return nil, err
		}
		for _, l := range ls {
			src[l.TeamID] = xiSplit{xi: l.PlayerIDs, bench: l.BenchIDs}
		}
		return src, nil
	}
	tids := make([]bson.ObjectID, len(teams))
	for i, t := range teams {
		tids[i] = t.ID
	}
	squads, err := s.squads.SquadsByTeam(ctx, auctionID, tids)
	if err != nil {
		return nil, err
	}
	docs, err := s.repo.lineupsUpTo(ctx, auctionID, rd.Number)
	if err != nil {
		return nil, err
	}
	eff := pickEffective(docs, rd.Number)
	for _, t := range teams {
		in := idSet(memberIDs(squads[t.ID]))
		var xi, bench []bson.ObjectID
		picked := map[bson.ObjectID]bool{}
		for _, id := range eff[t.ID].ids {
			if in[id] {
				xi = append(xi, id)
				picked[id] = true
			}
		}
		for _, m := range squads[t.ID] {
			if !picked[m.ID] {
				bench = append(bench, m.ID)
			}
		}
		src[t.ID] = xiSplit{xi: xi, bench: bench}
	}
	return src, nil
}

// recomputeRound rebuilds every team's score row of a round from the points
// store. It runs in the caller's transaction and is idempotent.
func (s *Service) recomputeRound(ctx context.Context, auctionID, roundID bson.ObjectID) error {
	rd, err := s.repo.getRound(ctx, auctionID, roundID)
	if err != nil {
		if apperr.As(err).Code == apperr.NotFoundCode {
			return nil
		}
		return err
	}
	sums, err := s.repo.pointSums(ctx, roundID)
	if err != nil {
		return err
	}
	teams, err := s.teams.List(ctx, auctionID)
	if err != nil {
		return err
	}
	tids := make([]bson.ObjectID, len(teams))
	for i, t := range teams {
		tids[i] = t.ID
	}

	src, err := s.roundSplits(ctx, auctionID, rd, teams)
	if err != nil {
		return err
	}

	now := mongox.Now()
	ops := make([]mongo.WriteModel, 0, len(teams))
	for _, t := range teams {
		sp := src[t.ID]
		earned, benched := 0, 0
		for _, id := range sp.xi {
			earned += sums[id]
		}
		for _, id := range sp.bench {
			benched += sums[id]
		}
		ops = append(ops, mongo.NewUpdateOneModel().
			SetFilter(bson.D{{Key: "roundId", Value: roundID}, {Key: "teamId", Value: t.ID}}).
			SetUpdate(bson.D{{Key: "$set", Value: bson.D{
				{Key: "auctionId", Value: auctionID}, {Key: "roundNumber", Value: rd.Number},
				{Key: "earned", Value: earned}, {Key: "benched", Value: benched}, {Key: "total", Value: earned + benched},
				{Key: "updatedAt", Value: now},
			}}}).SetUpsert(true))
	}
	if err := s.repo.writeScores(ctx, roundID, tids, ops); err != nil {
		return err
	}

	total, scored, err := s.repo.roundFixtureCounts(ctx, roundID)
	if err != nil {
		return err
	}
	status := RoundOpen
	if total > 0 && scored == total {
		status = RoundScored
	}
	return s.repo.setRoundStatus(ctx, roundID, status)
}

// ---- manual entry and reads ----

// PointInput is one row of a manual points request; Points nil deletes the row.
type PointInput struct {
	PlayerID string
	Points   json.RawMessage // absent, null or a whole number
	Note     string
}

// FixturePoints is a fixture's points list with the fixture's sync facts.
type FixturePoints struct {
	Fixture PointsFixture `json:"fixture"`
	Points  []PointRow    `json:"points"`
}

// PointsFixture is the fixture summary shown beside its points.
type PointsFixture struct {
	ID        bson.ObjectID   `json:"id"`
	Status    string          `json:"status"`
	Source    string          `json:"source"`
	Unmatched []UnmatchedName `json:"unmatched"`
	SyncNote  string          `json:"syncNote"`
}

// PointRow is one player's row with display fields.
type PointRow struct {
	PlayerID  bson.ObjectID     `json:"playerId"`
	Name      string            `json:"name"`
	Role      cricket.Role      `json:"role"`
	TeamID    *bson.ObjectID    `json:"teamId"`
	Points    int               `json:"points"`
	Breakdown scoring.Breakdown `json:"breakdown"`
	Source    string            `json:"source"`
	Note      string            `json:"note"`
	UpdatedAt time.Time         `json:"updatedAt"`
}

// SetManualPoints writes manual points for a fixture. It plans outside the
// transaction (validation included) and commits with guarded writes; a
// concurrent fixture, round or points change makes it plan again.
func (s *Service) SetManualPoints(ctx context.Context, actorID, auctionID, fixtureID bson.ObjectID, in []PointInput) error {
	if len(in) == 0 {
		return apperr.Validation(map[string]string{"points": "needs at least one row"})
	}
	if len(in) > maxPointRows {
		return apperr.Validation(map[string]string{"points": fmt.Sprintf("at most %d rows at a time", maxPointRows)})
	}
	fields := map[string]string{}
	ids := make([]bson.ObjectID, len(in))
	seen := make(map[bson.ObjectID]bool, len(in))
	vals := make([]*int, len(in))
	for i, r := range in {
		key := fmt.Sprintf("points.%d.", i)
		id, err := bson.ObjectIDFromHex(r.PlayerID)
		switch {
		case err != nil:
			fields[key+"playerId"] = "is not a valid id"
		case seen[id]:
			fields[key+"playerId"] = "appears twice"
		}
		seen[id] = true
		ids[i] = id
		switch raw := strings.TrimSpace(string(r.Points)); raw {
		case "":
			fields[key+"points"] = "is required (use null to remove)"
		case "null":
		default:
			var v int
			if err := json.Unmarshal(r.Points, &v); err != nil {
				fields[key+"points"] = "must be a whole number"
			} else if v < minPointValue || v > maxPointValue {
				fields[key+"points"] = fmt.Sprintf("must be between %d and %d", minPointValue, maxPointValue)
			} else {
				vals[i] = &v
			}
		}
		if utf8.RuneCountInString(strings.TrimSpace(r.Note)) > maxPointNote {
			fields[key+"note"] = fmt.Sprintf("must be at most %d characters", maxPointNote)
		}
	}
	if len(fields) > 0 {
		return apperr.Validation(fields)
	}

	var facts map[bson.ObjectID]playerFacts
	extra := func(ctx context.Context, _ Fixture) (err error) {
		facts, err = s.repo.playerFacts(ctx, auctionID, ids)
		return err
	}
	build := func(ri *roundInputs) (*pointsPlan, error) {
		old := make(map[bson.ObjectID]PlayerPoints, len(ri.rows))
		final := make(map[bson.ObjectID]PlayerPoints, len(ri.rows)+len(in))
		for _, r := range ri.rows {
			old[r.PlayerID] = r
			final[r.PlayerID] = r
		}
		fields := map[string]string{}
		for i, id := range ids {
			if _, ok := facts[id]; ok {
				continue
			}
			// A deleted player's row may still be removed.
			if _, had := old[id]; !(vals[i] == nil && had) {
				fields[fmt.Sprintf("points.%d.playerId", i)] = "is not a player of this auction"
			}
		}
		if len(fields) > 0 {
			return nil, apperr.Validation(fields)
		}
		var by *bson.ObjectID
		if !actorID.IsZero() {
			a := actorID
			by = &a
		}
		changes := []bson.M{}
		change := func(id bson.ObjectID, to any) {
			if len(changes) >= maxChanges {
				return
			}
			var from any
			if o, ok := old[id]; ok {
				from = o.Points
			}
			if from == to {
				return
			}
			name := deletedPlayerName
			if p, ok := facts[id]; ok {
				name = p.Name
			}
			changes = append(changes, bson.M{"name": name, "from": from, "to": to})
		}
		for i, id := range ids {
			if vals[i] == nil {
				delete(final, id)
				change(id, nil)
				continue
			}
			final[id] = PlayerPoints{PlayerID: id, Points: *vals[i], Note: strings.TrimSpace(in[i].Note),
				Source: SourceManual, UpdatedBy: by}
			change(id, *vals[i])
		}
		p := ri.plan(final, true, mongox.Now())
		p.notes = []event{{activityPointsManual, bson.M{"fixture": ri.f.Title, "count": len(in), "changes": changes}}}
		return p, nil
	}
	_, err := s.runPlan(ctx, actorID, auctionID, fixtureID, extra, build)
	return err
}

// FixturePoints lists a fixture's rows, highest first, with player names.
func (s *Service) FixturePoints(ctx context.Context, auctionID, fixtureID bson.ObjectID) (FixturePoints, error) {
	f, err := s.repo.getFixture(ctx, auctionID, fixtureID)
	if err != nil {
		return FixturePoints{}, internalErr(err)
	}
	rows, err := s.repo.fixtureRows(ctx, fixtureID)
	if err != nil {
		return FixturePoints{}, internalErr(err)
	}
	ids := make([]bson.ObjectID, len(rows))
	for i, r := range rows {
		ids[i] = r.PlayerID
	}
	facts, err := s.repo.playerFacts(ctx, auctionID, ids)
	if err != nil {
		return FixturePoints{}, internalErr(err)
	}
	// In a frozen round the credited team is the owner of the frozen XI or
	// bench; otherwise the player's current team.
	credited := map[bson.ObjectID]bson.ObjectID{}
	rd, err := s.repo.getRound(ctx, auctionID, f.RoundID)
	if err != nil {
		return FixturePoints{}, internalErr(err)
	}
	frozen := rd.FrozenAt != nil
	if frozen {
		ls, err := s.repo.lineupsOfRound(ctx, f.RoundID)
		if err != nil {
			return FixturePoints{}, internalErr(err)
		}
		for _, l := range ls {
			for _, id := range l.PlayerIDs {
				credited[id] = l.TeamID
			}
			for _, id := range l.BenchIDs {
				credited[id] = l.TeamID
			}
		}
	}
	out := make([]PointRow, 0, len(rows))
	for _, r := range rows {
		p, known := facts[r.PlayerID]
		if !known {
			p.Name = deletedPlayerName
		}
		tid := p.teamID()
		if frozen {
			tid = nil
			if t, ok := credited[r.PlayerID]; ok {
				tid = &t
			}
		}
		if r.Breakdown.Details == nil {
			r.Breakdown.Details = []string{}
		}
		out = append(out, PointRow{
			PlayerID: r.PlayerID, Name: p.Name, Role: p.Role, TeamID: tid, Points: r.Points,
			Breakdown: r.Breakdown, Source: r.Source, Note: r.Note, UpdatedAt: r.UpdatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Points != out[j].Points {
			return out[i].Points > out[j].Points
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	um := f.Unmatched
	if um == nil {
		um = []UnmatchedName{}
	}
	return FixturePoints{
		Fixture: PointsFixture{ID: f.ID, Status: f.Status, Source: f.Source, Unmatched: um, SyncNote: f.SyncNote},
		Points:  out,
	}, nil
}
