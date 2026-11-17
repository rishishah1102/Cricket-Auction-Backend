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

// applyMode selects how applyPoints treats existing rows.
type applyMode interface{ isMode() }

// modeManual upserts the given rows as manual and deletes the players in
// deletes. names (optional) label the activity entry.
type modeManual struct {
	deletes []bson.ObjectID
	names   map[bson.ObjectID]string
}

// modeCricbuzz upserts scorecard rows, skipping manual ones unless
// overwriteManual, and drops cricbuzz rows that vanished from the scorecard.
type modeCricbuzz struct{ overwriteManual bool }

func (modeManual) isMode()   {}
func (modeCricbuzz) isMode() {}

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

func (r *repo) fixtureRowsFor(ctx context.Context, fixtureID bson.ObjectID, ids []bson.ObjectID) ([]PlayerPoints, error) {
	return r.pointRows(ctx, bson.D{{Key: "fixtureId", Value: fixtureID}, {Key: "playerId", Value: bson.D{{Key: "$in", Value: ids}}}})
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

// fixtureSources returns the distinct sources of a fixture's rows.
func (r *repo) fixtureSources(ctx context.Context, fixtureID bson.ObjectID) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.points.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "fixtureId", Value: fixtureID}}}},
		{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$source"}}}},
	})
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID string `bson:"_id"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, x := range rows {
		out[x.ID] = true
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
	_, err := r.rounds.UpdateOne(ctx, bson.D{{Key: "_id", Value: roundID}, {Key: "status", Value: bson.D{{Key: "$ne", Value: status}}}},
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

func (r *repo) bulkPoints(ctx context.Context, ops []mongo.WriteModel) error {
	if len(ops) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.points.BulkWrite(ctx, ops, options.BulkWrite().SetOrdered(false))
	return err
}

func (r *repo) deleteCricbuzzRowsExcept(ctx context.Context, fixtureID bson.ObjectID, keep []bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.points.DeleteMany(ctx, bson.D{{Key: "fixtureId", Value: fixtureID}, {Key: "source", Value: SourceCricbuzz},
		{Key: "playerId", Value: bson.D{{Key: "$nin", Value: keep}}}})
	return err
}

func (r *repo) setFixtureScored(ctx context.Context, fixtureID bson.ObjectID, status, source string, firstScore bool) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	set := bson.D{{Key: "status", Value: status}, {Key: "source", Value: source}, {Key: "updatedAt", Value: now}}
	upd := bson.D{{Key: "$set", Value: set}}
	if status == FixtureScored {
		if firstScore { // later applies keep the first scoring time
			set = append(set, bson.E{Key: "scoredAt", Value: now})
		}
		upd = bson.D{{Key: "$set", Value: set}}
	} else {
		upd = append(upd, bson.E{Key: "$unset", Value: bson.D{{Key: "scoredAt", Value: ""}}})
	}
	_, err := r.fixtures.UpdateOne(ctx, bson.D{{Key: "_id", Value: fixtureID}}, upd)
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

	type split struct{ xi, bench []bson.ObjectID }
	src := make(map[bson.ObjectID]split, len(teams))
	if rd.FrozenAt != nil {
		ls, err := s.repo.lineupsOfRound(ctx, roundID)
		if err != nil {
			return err
		}
		for _, l := range ls {
			src[l.TeamID] = split{xi: l.PlayerIDs, bench: l.BenchIDs}
		}
	} else {
		squads, err := s.squads.SquadsByTeam(ctx, auctionID, tids)
		if err != nil {
			return err
		}
		docs, err := s.repo.lineupsUpTo(ctx, auctionID, rd.Number)
		if err != nil {
			return err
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
			src[t.ID] = split{xi: xi, bench: bench}
		}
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

// ---- apply ----

// applyPoints is the single write path for both point sources. It runs in its
// own transaction (with the auction touch); applyTx is the part that runs
// inside a caller's transaction.
func (s *Service) applyPoints(ctx context.Context, actorID bson.ObjectID, f Fixture, rows []PlayerPoints, mode applyMode) error {
	return s.tx(ctx, actorID, f.AuctionID, func(ctx context.Context) error {
		return s.applyTx(ctx, actorID, f, rows, mode)
	})
}

func (s *Service) applyTx(ctx context.Context, actorID bson.ObjectID, f Fixture, rows []PlayerPoints, mode applyMode) error {
	cur, err := s.repo.getFixture(ctx, f.AuctionID, f.ID) // the fixture may have moved or vanished
	if err != nil {
		return err
	}
	f = cur
	rd, err := s.repo.getRound(ctx, f.AuctionID, f.RoundID)
	if err != nil {
		return err
	}
	now := mongox.Now()
	if rd.FrozenAt == nil && !now.Before(rd.LocksAt) {
		// The lock has passed: freeze first so points are scored on frozen XIs.
		if _, err := s.freezeRound(ctx, f.AuctionID, rd.ID); err != nil {
			return err
		}
	}
	var ops []mongo.WriteModel
	upsert := func(r PlayerPoints) {
		bd := r.Breakdown
		if bd.Details == nil {
			bd.Details = []string{}
		}
		set := bson.D{
			{Key: "auctionId", Value: f.AuctionID}, {Key: "roundId", Value: f.RoundID},
			{Key: "points", Value: r.Points}, {Key: "breakdown", Value: bd}, {Key: "source", Value: r.Source},
			{Key: "cricbuzzId", Value: r.CricbuzzID}, {Key: "note", Value: r.Note}, {Key: "updatedAt", Value: now},
		}
		upd := bson.D{{Key: "$set", Value: set}}
		if r.UpdatedBy != nil {
			set = append(set, bson.E{Key: "updatedBy", Value: *r.UpdatedBy})
			upd = bson.D{{Key: "$set", Value: set}}
		} else {
			upd = append(upd, bson.E{Key: "$unset", Value: bson.D{{Key: "updatedBy", Value: ""}}})
		}
		ops = append(ops, mongo.NewUpdateOneModel().
			SetFilter(bson.D{{Key: "fixtureId", Value: f.ID}, {Key: "playerId", Value: r.PlayerID}}).
			SetUpdate(upd).SetUpsert(true))
	}

	switch m := mode.(type) {
	case modeManual:
		ids := make([]bson.ObjectID, 0, len(rows)+len(m.deletes))
		for _, r := range rows {
			ids = append(ids, r.PlayerID)
		}
		ids = append(ids, m.deletes...)
		old, err := s.repo.fixtureRowsFor(ctx, f.ID, ids)
		if err != nil {
			return err
		}
		prev := make(map[bson.ObjectID]int, len(old))
		for _, o := range old {
			prev[o.PlayerID] = o.Points
		}
		var changes []bson.M
		change := func(id bson.ObjectID, to any) {
			if len(changes) >= maxChanges {
				return
			}
			var from any
			if v, ok := prev[id]; ok {
				from = v
			}
			if from == to {
				return
			}
			name := m.names[id]
			if name == "" {
				name = id.Hex()
			}
			changes = append(changes, bson.M{"name": name, "from": from, "to": to})
		}
		for _, r := range rows {
			r.Source, r.UpdatedBy, r.CricbuzzID, r.Breakdown = SourceManual, &actorID, 0, scoring.Breakdown{}
			if actorID.IsZero() {
				r.UpdatedBy = nil
			}
			upsert(r)
			change(r.PlayerID, r.Points)
		}
		for _, id := range m.deletes {
			ops = append(ops, mongo.NewDeleteOneModel().SetFilter(bson.D{{Key: "fixtureId", Value: f.ID}, {Key: "playerId", Value: id}}))
			change(id, nil)
		}
		if err := s.repo.bulkPoints(ctx, ops); err != nil {
			return err
		}
		if changes == nil {
			changes = []bson.M{}
		}
		s.note(ctx, activityPointsManual, bson.M{"fixture": f.Title, "count": len(rows) + len(m.deletes), "changes": changes})
	case modeCricbuzz:
		skip := map[bson.ObjectID]bool{}
		if !m.overwriteManual {
			old, err := s.repo.fixtureRows(ctx, f.ID)
			if err != nil {
				return err
			}
			for _, o := range old {
				if o.Source == SourceManual {
					skip[o.PlayerID] = true
				}
			}
		}
		keep := make([]bson.ObjectID, 0, len(rows))
		for _, r := range rows {
			keep = append(keep, r.PlayerID)
			if skip[r.PlayerID] {
				continue
			}
			r.Source, r.UpdatedBy, r.Note = SourceCricbuzz, nil, ""
			upsert(r)
		}
		if err := s.repo.bulkPoints(ctx, ops); err != nil {
			return err
		}
		if err := s.repo.deleteCricbuzzRowsExcept(ctx, f.ID, keep); err != nil {
			return err
		}
	default:
		return fmt.Errorf("season: unknown apply mode %T", mode)
	}

	srcs, err := s.repo.fixtureSources(ctx, f.ID)
	if err != nil {
		return err
	}
	status, source := FixtureScored, ""
	switch {
	case srcs[SourceCricbuzz] && srcs[SourceManual]:
		source = SourceMixed
	case srcs[SourceCricbuzz]:
		source = SourceCricbuzz
	case srcs[SourceManual]:
		source = SourceManual
	default:
		if _, manual := mode.(modeManual); manual {
			status = FixtureScheduled // every manual row was removed
		} else {
			source = SourceCricbuzz
		}
	}
	if err := s.repo.setFixtureScored(ctx, f.ID, status, source, f.ScoredAt == nil); err != nil {
		return err
	}
	return s.recomputeRound(ctx, f.AuctionID, f.RoundID)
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

// SetManualPoints writes manual points for a fixture. Validation reads run
// inside the transaction, so a concurrent fixture or player change is seen.
func (s *Service) SetManualPoints(ctx context.Context, actorID, auctionID, fixtureID bson.ObjectID, in []PointInput) error {
	if len(in) == 0 {
		return apperr.Validation(map[string]string{"points": "needs at least one row"})
	}
	if len(in) > maxPointRows {
		return apperr.Validation(map[string]string{"points": fmt.Sprintf("at most %d rows at a time", maxPointRows)})
	}
	return s.tx(ctx, actorID, auctionID, func(ctx context.Context) error {
		f, err := s.repo.getFixture(ctx, auctionID, fixtureID)
		if err != nil {
			return err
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
		facts, err := s.repo.playerFacts(ctx, auctionID, ids)
		if err != nil {
			return err
		}
		var missing []bson.ObjectID
		for _, id := range ids {
			if _, ok := facts[id]; !ok {
				missing = append(missing, id)
			}
		}
		if len(missing) > 0 {
			// A deleted player's row may still be removed.
			have := map[bson.ObjectID]bool{}
			old, err := s.repo.fixtureRowsFor(ctx, fixtureID, missing)
			if err != nil {
				return err
			}
			for _, o := range old {
				have[o.PlayerID] = true
			}
			for i, id := range ids {
				if _, ok := facts[id]; !ok && !(vals[i] == nil && have[id]) {
					fields[fmt.Sprintf("points.%d.playerId", i)] = "is not a player of this auction"
				}
			}
		}
		if len(fields) > 0 {
			return apperr.Validation(fields)
		}
		var rows []PlayerPoints
		var dels []bson.ObjectID
		names := make(map[bson.ObjectID]string, len(ids))
		for i, id := range ids {
			names[id] = facts[id].Name
			if _, ok := facts[id]; !ok {
				names[id] = deletedPlayerName
			}
			if vals[i] == nil {
				dels = append(dels, id)
				continue
			}
			rows = append(rows, PlayerPoints{PlayerID: id, Points: *vals[i], Note: strings.TrimSpace(in[i].Note)})
		}
		return s.applyTx(ctx, actorID, f, rows, modeManual{deletes: dels, names: names})
	})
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
