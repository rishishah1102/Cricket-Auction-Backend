package season

import (
	"context"
	"errors"
	"reflect"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/errgroup"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/player"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/season/scoring"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

// Points writes are planned outside any transaction (phase A: parallel reads,
// all arithmetic in memory) and committed in a short transaction (phase B:
// guarded writes only). Every write that changes a plan's inputs bumps the
// fixture's pointsRev or the round's rev, so a stale plan never commits: its
// guard matches nothing and phase A runs again.

// errStalePlan means a phase B guard matched nothing.
var errStalePlan = errors.New("season: points plan is stale")

const maxPlanTries = 3

type teamSplit struct{ xi, bench []bson.ObjectID }

// roundInputs is what a points write of one fixture reads in phase A.
type roundInputs struct {
	f      Fixture
	rd     Round
	rows   []PlayerPoints        // this fixture's rows
	others map[bson.ObjectID]int // the round's per-player sums without this fixture
	teams  []team.Team
	split  map[bson.ObjectID]teamSplit
	credit map[bson.ObjectID]bson.ObjectID // player -> credited team
	total  int                             // the round's other fixtures
	scored int                             // ... of which scored
}

// pointSumsExcept is pointSums without one fixture's rows.
func (r *repo) pointSumsExcept(ctx context.Context, roundID, fixtureID bson.ObjectID) (map[bson.ObjectID]int, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.points.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "roundId", Value: roundID}, {Key: "fixtureId", Value: bson.D{{Key: "$ne", Value: fixtureID}}}}}},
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

// otherFixtureCounts counts a round's fixtures other than one, and how many are scored.
func (r *repo) otherFixtureCounts(ctx context.Context, roundID, fixtureID bson.ObjectID) (total, scored int, err error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.fixtures.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "roundId", Value: roundID}, {Key: "_id", Value: bson.D{{Key: "$ne", Value: fixtureID}}}}}},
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

// loadInputs is phase A's reads, in parallel and without a session. A
// round whose lock passed is frozen first, in its own transaction. extra
// runs alongside (for example the match candidates).
func (s *Service) loadInputs(ctx context.Context, auctionID, fixtureID bson.ObjectID, extra func(ctx context.Context, f Fixture) error) (*roundInputs, error) {
	if err := s.ensureFrozen(ctx, auctionID); err != nil {
		return nil, err
	}
	f, err := s.repo.getFixture(ctx, auctionID, fixtureID)
	if err != nil {
		return nil, internalErr(err)
	}
	// The fixture and round versions are read before everything else, so any
	// write the other reads miss bumps a version the commit guards on.
	rd, err := s.repo.getRound(ctx, auctionID, f.RoundID)
	if err != nil {
		return nil, internalErr(err)
	}
	in := &roundInputs{f: f, rd: rd}
	var (
		frozenLineups []Lineup
		docs          []Lineup
		squads        map[bson.ObjectID][]bson.ObjectID
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) {
		if rd.FrozenAt != nil {
			frozenLineups, err = s.repo.lineupsOfRound(gctx, rd.ID)
		} else {
			docs, err = s.repo.lineupsUpTo(gctx, auctionID, rd.Number)
		}
		return err
	})
	g.Go(func() (err error) { in.rows, err = s.repo.fixtureRows(gctx, f.ID); return })
	g.Go(func() (err error) { in.others, err = s.repo.pointSumsExcept(gctx, f.RoundID, f.ID); return })
	g.Go(func() (err error) {
		in.total, in.scored, err = s.repo.otherFixtureCounts(gctx, f.RoundID, f.ID)
		return
	})
	g.Go(func() error {
		teams, err := s.teams.List(gctx, auctionID)
		if err != nil {
			return err
		}
		in.teams = teams
		tids := make([]bson.ObjectID, len(teams))
		for i, t := range teams {
			tids[i] = t.ID
		}
		sq, err := s.squads.SquadsByTeam(gctx, auctionID, tids)
		if err != nil {
			return err
		}
		squads = make(map[bson.ObjectID][]bson.ObjectID, len(sq))
		for tid, ms := range sq {
			squads[tid] = memberIDs(ms)
		}
		return nil
	})
	if extra != nil {
		g.Go(func() error { return extra(gctx, f) })
	}
	if err := g.Wait(); err != nil {
		return nil, internalErr(err)
	}
	if in.rd.FrozenAt == nil && !mongox.Now().Before(in.rd.LocksAt) {
		return nil, errStalePlan // locked since ensureFrozen: freeze and plan again
	}

	in.split = make(map[bson.ObjectID]teamSplit, len(in.teams))
	in.credit = map[bson.ObjectID]bson.ObjectID{}
	if in.rd.FrozenAt != nil {
		for _, l := range frozenLineups {
			in.split[l.TeamID] = teamSplit{xi: l.PlayerIDs, bench: l.BenchIDs}
			for _, id := range l.PlayerIDs {
				in.credit[id] = l.TeamID
			}
			for _, id := range l.BenchIDs {
				in.credit[id] = l.TeamID
			}
		}
		return in, nil
	}
	eff := pickEffective(docs, in.rd.Number)
	for _, t := range in.teams {
		inSquad := map[bson.ObjectID]bool{}
		for _, id := range squads[t.ID] {
			inSquad[id] = true
			in.credit[id] = t.ID
		}
		var sp teamSplit
		picked := map[bson.ObjectID]bool{}
		for _, id := range eff[t.ID].ids {
			if inSquad[id] {
				sp.xi = append(sp.xi, id)
				picked[id] = true
			}
		}
		for _, id := range squads[t.ID] {
			if !picked[id] {
				sp.bench = append(sp.bench, id)
			}
		}
		in.split[t.ID] = sp
	}
	return in, nil
}

// pointsPlan is a planned points write of one fixture.
type pointsPlan struct {
	in          *roundInputs
	final       map[bson.ObjectID]PlayerPoints // the fixture's rows after the write
	ops         []mongo.WriteModel             // player_points upserts and deletes
	status      string
	source      string
	roundStatus string
	scoreOps    []mongo.WriteModel
	totals      map[bson.ObjectID]int // team -> round total after the write

	fixtureFilter bson.D // extra guards (cricbuzz: match id, previous hash, lease)
	fixtureSet    bson.D // extra fields (cricbuzz: unmatched, hash, recheck)
	fixtureUnset  bson.D
	claims        map[bson.ObjectID]int // Cricbuzz ids to store on players
	notes         []event
}

func sameRow(a, b PlayerPoints) bool {
	norm := func(bd scoring.Breakdown) scoring.Breakdown {
		if bd.Details == nil {
			bd.Details = []string{}
		}
		return bd
	}
	ub := func(p *bson.ObjectID) bson.ObjectID {
		if p == nil {
			return bson.ObjectID{}
		}
		return *p
	}
	return a.Points == b.Points && a.Source == b.Source && a.Note == b.Note && a.CricbuzzID == b.CricbuzzID &&
		ub(a.UpdatedBy) == ub(b.UpdatedBy) && reflect.DeepEqual(norm(a.Breakdown), norm(b.Breakdown))
}

// plan works out every write for the fixture's final rows. manual selects
// what an empty fixture becomes: manual -> scheduled, cricbuzz -> scored.
func (in *roundInputs) plan(final map[bson.ObjectID]PlayerPoints, manual bool, now time.Time) *pointsPlan {
	p := &pointsPlan{in: in, final: final}
	f := in.f
	old := make(map[bson.ObjectID]PlayerPoints, len(in.rows))
	for _, r := range in.rows {
		old[r.PlayerID] = r
	}
	for id, r := range final {
		if o, ok := old[id]; ok && sameRow(o, r) {
			continue
		}
		bd := r.Breakdown
		if bd.Details == nil {
			bd.Details = []string{}
		}
		set := bson.D{
			{Key: "auctionId", Value: f.AuctionID}, {Key: "roundId", Value: f.RoundID},
			{Key: "points", Value: r.Points}, {Key: "breakdown", Value: bd}, {Key: "source", Value: r.Source},
			{Key: "cricbuzzId", Value: r.CricbuzzID}, {Key: "note", Value: r.Note}, {Key: "updatedAt", Value: now},
		}
		upd := bson.D{}
		if r.UpdatedBy != nil {
			set = append(set, bson.E{Key: "updatedBy", Value: *r.UpdatedBy})
			upd = bson.D{{Key: "$set", Value: set}}
		} else {
			upd = bson.D{{Key: "$set", Value: set}, {Key: "$unset", Value: bson.D{{Key: "updatedBy", Value: ""}}}}
		}
		p.ops = append(p.ops, mongo.NewUpdateOneModel().
			SetFilter(bson.D{{Key: "fixtureId", Value: f.ID}, {Key: "playerId", Value: id}}).
			SetUpdate(upd).SetUpsert(true))
	}
	for id := range old {
		if _, ok := final[id]; !ok {
			p.ops = append(p.ops, mongo.NewDeleteOneModel().SetFilter(bson.D{{Key: "fixtureId", Value: f.ID}, {Key: "playerId", Value: id}}))
		}
	}

	hasCB, hasManual := false, false
	for _, r := range final {
		hasCB = hasCB || r.Source == SourceCricbuzz
		hasManual = hasManual || r.Source == SourceManual
	}
	p.status = FixtureScored
	switch {
	case hasCB && hasManual:
		p.source = SourceMixed
	case hasCB:
		p.source = SourceCricbuzz
	case hasManual:
		p.source = SourceManual
	case manual:
		p.status, p.source = FixtureScheduled, "" // every manual row was removed
	default:
		p.source = SourceCricbuzz
	}

	sums := make(map[bson.ObjectID]int, len(in.others)+len(final))
	for id, v := range in.others {
		sums[id] = v
	}
	for id, r := range final {
		sums[id] += r.Points
	}
	tids := make([]bson.ObjectID, len(in.teams))
	p.totals = make(map[bson.ObjectID]int, len(in.teams))
	for i, t := range in.teams {
		tids[i] = t.ID
		sp := in.split[t.ID]
		earned, benched := 0, 0
		for _, id := range sp.xi {
			earned += sums[id]
		}
		for _, id := range sp.bench {
			benched += sums[id]
		}
		p.totals[t.ID] = earned + benched
		p.scoreOps = append(p.scoreOps, mongo.NewUpdateOneModel().
			SetFilter(bson.D{{Key: "roundId", Value: in.rd.ID}, {Key: "teamId", Value: t.ID}}).
			SetUpdate(bson.D{{Key: "$set", Value: bson.D{
				{Key: "auctionId", Value: f.AuctionID}, {Key: "roundNumber", Value: in.rd.Number},
				{Key: "earned", Value: earned}, {Key: "benched", Value: benched}, {Key: "total", Value: earned + benched},
				{Key: "updatedAt", Value: now},
			}}}).SetUpsert(true))
	}
	p.scoreOps = append(p.scoreOps, mongo.NewDeleteManyModel().
		SetFilter(bson.D{{Key: "roundId", Value: in.rd.ID}, {Key: "teamId", Value: bson.D{{Key: "$nin", Value: tids}}}}))

	total, scored := in.total+1, in.scored
	if p.status == FixtureScored {
		scored++
	}
	p.roundStatus = RoundOpen
	if scored == total {
		p.roundStatus = RoundScored
	}
	return p
}

// revFilter matches a counter that is v, or missing when v is 0.
func revFilter(v int64) any {
	if v == 0 {
		return bson.D{{Key: "$in", Value: bson.A{int64(0), nil}}}
	}
	return v
}

// writePlan is phase B: guarded writes only, inside the caller's s.tx.
func (s *Service) writePlan(ctx context.Context, p *pointsPlan) error {
	in, f := p.in, p.in.f
	now := mongox.Now()
	ctx, cancel := context.WithTimeout(ctx, 2*opTimeout)
	defer cancel()

	filter := bson.D{
		{Key: "_id", Value: f.ID}, {Key: "auctionId", Value: f.AuctionID}, {Key: "roundId", Value: f.RoundID},
		{Key: "pointsRev", Value: revFilter(f.PointsRev)},
	}
	filter = append(filter, p.fixtureFilter...)
	set := bson.D{{Key: "status", Value: p.status}, {Key: "source", Value: p.source}, {Key: "updatedAt", Value: now}}
	set = append(set, p.fixtureSet...)
	unset := append(bson.D{}, p.fixtureUnset...)
	if p.status == FixtureScored {
		if f.ScoredAt == nil { // later writes keep the first scoring time
			set = append(set, bson.E{Key: "scoredAt", Value: now})
		}
	} else {
		unset = append(unset, bson.E{Key: "scoredAt", Value: ""})
	}
	upd := bson.D{{Key: "$set", Value: set}, {Key: "$inc", Value: bson.D{{Key: "pointsRev", Value: 1}}}}
	if len(unset) > 0 {
		upd = append(upd, bson.E{Key: "$unset", Value: unset})
	}
	res, err := s.repo.fixtures.UpdateOne(ctx, filter, upd)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return errStalePlan
	}

	res, err = s.repo.rounds.UpdateOne(ctx, bson.D{{Key: "_id", Value: in.rd.ID}, {Key: "rev", Value: in.rd.Rev}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "status", Value: p.roundStatus}, {Key: "updatedAt", Value: now}}},
			{Key: "$inc", Value: bson.D{{Key: "rev", Value: 1}}}})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return errStalePlan
	}

	if len(p.ops) > 0 {
		if _, err := s.repo.points.BulkWrite(ctx, p.ops, options.BulkWrite().SetOrdered(false)); err != nil {
			return err
		}
	}
	if len(p.claims) > 0 {
		if err := s.players.ClaimCricbuzzIDs(ctx, f.AuctionID, p.claims); err != nil {
			if errors.Is(err, player.ErrCricbuzzClaim) {
				return errStalePlan
			}
			return err
		}
	}
	if _, err := s.repo.scores.BulkWrite(ctx, p.scoreOps, options.BulkWrite().SetOrdered(true)); err != nil {
		return err
	}
	for _, e := range p.notes {
		s.note(ctx, e.typ, e.data)
	}
	return nil
}

// runPlan plans (phase A) and commits (phase B), planning again when a guard
// misses. build turns the inputs into a plan; it may return an API error.
func (s *Service) runPlan(ctx context.Context, actorID, auctionID, fixtureID bson.ObjectID,
	extra func(ctx context.Context, f Fixture) error, build func(in *roundInputs) (*pointsPlan, error)) (*pointsPlan, error) {
	for try := 0; try < maxPlanTries; try++ {
		in, err := s.loadInputs(ctx, auctionID, fixtureID, extra)
		if errors.Is(err, errStalePlan) {
			continue
		}
		if err != nil {
			return nil, err
		}
		p, err := build(in)
		if err != nil {
			return nil, err
		}
		err = s.tx(ctx, actorID, auctionID, func(ctx context.Context) error { return s.writePlan(ctx, p) })
		if errors.Is(err, errStalePlan) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return p, nil
	}
	return nil, apperr.Conflict("These points changed while saving. Try again.")
}
