package season

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/player"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
)

// Lineup rules (spec section 5).
const (
	xiSize        = 11
	minBatters    = 2
	minBowlers    = 3
	minAllrounder = 1
	minKeepers    = 1
	maxOverseas   = 4
)

const activityLineupSaved = activity.TypeLineupSaved

// Lineup is one team's XI for one round.
type Lineup struct {
	ID          bson.ObjectID   `bson:"_id,omitempty" json:"id"`
	AuctionID   bson.ObjectID   `bson:"auctionId" json:"auctionId"`
	RoundID     bson.ObjectID   `bson:"roundId" json:"roundId"`
	TeamID      bson.ObjectID   `bson:"teamId" json:"teamId"`
	RoundNumber int             `bson:"roundNumber" json:"roundNumber"`
	PlayerIDs   []bson.ObjectID `bson:"playerIds" json:"playerIds"`
	BenchIDs    []bson.ObjectID `bson:"benchIds,omitempty" json:"benchIds"`
	Frozen      bool            `bson:"frozen" json:"frozen"`
	CarriedFrom int             `bson:"carriedFrom" json:"carriedFrom"` // 0 = saved for this round
	Dropped     []bson.ObjectID `bson:"dropped,omitempty" json:"dropped"`
	UpdatedBy   bson.ObjectID   `bson:"updatedBy" json:"updatedBy"`
	CreatedAt   time.Time       `bson:"createdAt" json:"createdAt"`
	UpdatedAt   time.Time       `bson:"updatedAt" json:"updatedAt"`
}

// LineupEntry is one team's effective XI in GET /rounds/:roundId/lineups.
type LineupEntry struct {
	TeamID      bson.ObjectID     `json:"teamId"`
	TeamName    string            `json:"teamName"`
	PlayerIDs   []bson.ObjectID   `json:"playerIds"`
	CarriedFrom int               `json:"carriedFrom"`
	Frozen      bool              `json:"frozen"`
	Dropped     []bson.ObjectID   `json:"dropped"`
	Missing     []bson.ObjectID   `json:"missing"`
	Valid       bool              `json:"valid"`
	Errors      map[string]string `json:"errors"`
	Hidden      bool              `json:"hidden"`
}

// SquadIDs reads squads; the player service implements it.
type SquadIDs interface {
	SquadMembers(ctx context.Context, auctionID, teamID bson.ObjectID) ([]player.SquadMember, error)
	SquadsByTeam(ctx context.Context, auctionID bson.ObjectID, teamIDs []bson.ObjectID) (map[bson.ObjectID][]player.SquadMember, error)
	PlayersByID(ctx context.Context, auctionID bson.ObjectID, ids []bson.ObjectID) ([]player.SquadMember, error)
}

// TeamLister reads teams; the team service implements it.
type TeamLister interface {
	List(ctx context.Context, auctionID bson.ObjectID) ([]team.Team, error)
	Names(ctx context.Context, auctionID bson.ObjectID, ids []bson.ObjectID) (map[bson.ObjectID]string, error)
}

// BindLineups wires the squad and team readers the lineup rules need.
func (s *Service) BindLineups(squads SquadIDs, teams TeamLister) {
	s.squads, s.teams = squads, teams
}

// ---- validation ----

// validateXI checks the XI rules and returns every failure at once.
func validateXI(ids []bson.ObjectID, squad []player.SquadMember) map[string]string {
	return validateXIWith(ids, squad, nil)
}

// validateXIWith is validateXI with names for ids outside the squad.
func validateXIWith(ids []bson.ObjectID, squad []player.SquadMember, others map[bson.ObjectID]player.SquadMember) map[string]string {
	errs := map[string]string{}
	in := make(map[bson.ObjectID]player.SquadMember, len(squad))
	for _, m := range squad {
		in[m.ID] = m
	}
	seen := make(map[bson.ObjectID]bool, len(ids))
	dup := false
	var foreign []bson.ObjectID
	var picked []player.SquadMember
	for _, id := range ids {
		if seen[id] {
			dup = true
			continue
		}
		seen[id] = true
		if m, ok := in[id]; ok {
			picked = append(picked, m)
		} else {
			foreign = append(foreign, id)
		}
	}
	switch {
	case len(ids) != xiSize:
		errs["playerIds"] = "Pick exactly 11 players"
	case dup:
		errs["playerIds"] = "Duplicate player"
	case len(foreign) > 0:
		name := foreign[0].Hex()
		if m, ok := others[foreign[0]]; ok && m.Name != "" {
			name = m.Name
		}
		errs["playerIds"] = name + " is not in your squad"
	}
	if len(errs) > 0 {
		return errs
	}
	var bat, bowl, ar, wk, os int
	for _, m := range picked {
		switch m.Role {
		case cricket.Batter:
			bat++
		case cricket.Bowler:
			bowl++
		case cricket.AllRounder:
			ar++
		case cricket.Keeper:
			wk++
		}
		if m.Overseas {
			os++
		}
	}
	if bat < minBatters {
		errs["batters"] = fmt.Sprintf("Need at least %d batters (have %d)", minBatters, bat)
	}
	if bowl < minBowlers {
		errs["bowlers"] = fmt.Sprintf("Need at least %d bowlers (have %d)", minBowlers, bowl)
	}
	if ar < minAllrounder {
		errs["allrounders"] = fmt.Sprintf("Need at least %d all-rounder (have %d)", minAllrounder, ar)
	}
	if wk < minKeepers {
		errs["keepers"] = fmt.Sprintf("Need at least %d keeper (have %d)", minKeepers, wk)
	}
	if os > maxOverseas {
		errs["overseas"] = fmt.Sprintf("At most %d overseas (have %d)", maxOverseas, os)
	}
	return errs
}

// validateWithNames validates and, when some ids are outside the squad,
// looks their names up for the message.
func (s *Service) validateWithNames(ctx context.Context, auctionID bson.ObjectID, ids []bson.ObjectID, squad []player.SquadMember) (map[string]string, error) {
	errs := validateXI(ids, squad)
	if errs["playerIds"] == "" || len(ids) != xiSize {
		return errs, nil
	}
	infos, err := s.squads.PlayersByID(ctx, auctionID, ids)
	if err != nil {
		return nil, err
	}
	others := make(map[bson.ObjectID]player.SquadMember, len(infos))
	for _, m := range infos {
		others[m.ID] = m
	}
	return validateXIWith(ids, squad, others), nil
}

// ---- repo ----

func (r *repo) dueRounds(ctx context.Context, auctionID bson.ObjectID, now time.Time) ([]Round, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.rounds.Find(ctx, bson.D{
		{Key: "auctionId", Value: auctionID}, {Key: "frozenAt", Value: nil}, {Key: "locksAt", Value: bson.D{{Key: "$lte", Value: now}}},
	}, options.Find().SetSort(bson.D{{Key: "locksAt", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var out []Round
	err = cur.All(ctx, &out)
	return out, err
}

// freezeGuard marks a round frozen; ok is false when another caller won.
func (r *repo) freezeGuard(ctx context.Context, roundID bson.ObjectID) (Round, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	var rd Round
	err := r.rounds.FindOneAndUpdate(ctx,
		bson.D{{Key: "_id", Value: roundID}, {Key: "frozenAt", Value: nil}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "frozenAt", Value: now}, {Key: "updatedAt", Value: now}}}, {Key: "$inc", Value: bson.D{{Key: "rev", Value: 1}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&rd)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Round{}, false, nil
	}
	return rd, err == nil, err
}

func (r *repo) bumpRev(ctx context.Context, roundID bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.rounds.UpdateOne(ctx, bson.D{{Key: "_id", Value: roundID}},
		bson.D{{Key: "$inc", Value: bson.D{{Key: "rev", Value: 1}}}, {Key: "$set", Value: bson.D{{Key: "updatedAt", Value: mongox.Now()}}}})
	return err
}

// lineupsOfRound returns every team's lineup doc of one round.
func (r *repo) lineupsOfRound(ctx context.Context, roundID bson.ObjectID) ([]Lineup, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.lineups.Find(ctx, bson.D{{Key: "roundId", Value: roundID}})
	if err != nil {
		return nil, err
	}
	var out []Lineup
	err = cur.All(ctx, &out)
	return out, err
}

// lineupsUpTo returns the auction's lineups of rounds 1..n, newest round first.
func (r *repo) lineupsUpTo(ctx context.Context, auctionID bson.ObjectID, n int) ([]Lineup, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.lineups.Find(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "roundNumber", Value: bson.D{{Key: "$lte", Value: n}}}},
		options.Find().SetSort(bson.D{{Key: "roundNumber", Value: -1}}))
	if err != nil {
		return nil, err
	}
	var out []Lineup
	err = cur.All(ctx, &out)
	return out, err
}

func (r *repo) getLineup(ctx context.Context, roundID, teamID bson.ObjectID) (Lineup, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var l Lineup
	err := r.lineups.FindOne(ctx, bson.D{{Key: "roundId", Value: roundID}, {Key: "teamId", Value: teamID}}).Decode(&l)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Lineup{}, false, nil
	}
	return l, err == nil, err
}

// upsertLineup writes the set fields to the (round, team) lineup.
func (r *repo) upsertLineup(ctx context.Context, auctionID, roundID, teamID bson.ObjectID, roundNumber int, set bson.D, updatedBy bson.ObjectID) (Lineup, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	set = append(set,
		bson.E{Key: "auctionId", Value: auctionID}, bson.E{Key: "roundNumber", Value: roundNumber},
		bson.E{Key: "updatedAt", Value: now})
	onInsert := bson.D{{Key: "createdAt", Value: now}}
	explicit := false
	for _, e := range set {
		explicit = explicit || e.Key == "updatedBy"
	}
	if !explicit { // freeze writes: keep the saver, else the system actor
		onInsert = append(onInsert, bson.E{Key: "updatedBy", Value: updatedBy})
	}
	upd := bson.D{{Key: "$set", Value: set}, {Key: "$setOnInsert", Value: onInsert}}
	var l Lineup
	err := r.lineups.FindOneAndUpdate(ctx, bson.D{{Key: "roundId", Value: roundID}, {Key: "teamId", Value: teamID}}, upd,
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&l)
	return l, err
}

// bulkLineups writes the freeze upserts in one round trip.
func (r *repo) bulkLineups(ctx context.Context, ops []mongo.WriteModel) error {
	if len(ops) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.lineups.BulkWrite(ctx, ops, options.BulkWrite().SetOrdered(false))
	return err
}

// ---- effective lineup and freezing ----

type effective struct {
	ids         []bson.ObjectID
	carriedFrom int
	own         *Lineup // the round's own doc, if any
}

// pickEffective resolves each team's effective lineup for round n from docs
// of rounds <= n sorted newest first.
func pickEffective(docs []Lineup, n int) map[bson.ObjectID]effective {
	out := map[bson.ObjectID]effective{}
	for i := range docs {
		d := &docs[i]
		if _, ok := out[d.TeamID]; ok {
			continue
		}
		if d.RoundNumber == n {
			out[d.TeamID] = effective{ids: d.PlayerIDs, carriedFrom: d.CarriedFrom, own: d}
		} else {
			out[d.TeamID] = effective{ids: d.PlayerIDs, carriedFrom: d.RoundNumber}
		}
	}
	return out
}

func idSet(ids []bson.ObjectID) map[bson.ObjectID]bool {
	m := make(map[bson.ObjectID]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m
}

func memberIDs(ms []player.SquadMember) []bson.ObjectID {
	out := make([]bson.ObjectID, len(ms))
	for i, m := range ms {
		out[i] = m.ID
	}
	return out
}

// FreezeDue freezes every due round of the auction (player.RoundFreezer).
func (s *Service) FreezeDue(ctx context.Context, auctionID bson.ObjectID) error {
	return s.ensureFrozen(ctx, auctionID)
}

// ensureFrozen freezes, in number order, each round whose lock time has
// passed. It costs one indexed query when nothing is due.
func (s *Service) ensureFrozen(ctx context.Context, auctionID bson.ObjectID) error {
	due, err := s.repo.dueRounds(ctx, auctionID, mongox.Now())
	if err != nil {
		return internalErr(err)
	}
	for _, rd := range due {
		if err := s.tx(ctx, bson.ObjectID{}, auctionID, func(ctx context.Context) error {
			_, err := s.freezeRound(ctx, auctionID, rd.ID)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// freezeRound runs inside a transaction. It returns false when another
// caller already froze the round.
func (s *Service) freezeRound(ctx context.Context, auctionID, roundID bson.ObjectID) (bool, error) {
	rd, ok, err := s.repo.freezeGuard(ctx, roundID)
	if err != nil || !ok {
		return false, err
	}
	teams, err := s.teams.List(ctx, auctionID)
	if err != nil {
		return false, err
	}
	ids := make([]bson.ObjectID, len(teams))
	for i, t := range teams {
		ids[i] = t.ID
	}
	squads, err := s.squads.SquadsByTeam(ctx, auctionID, ids)
	if err != nil {
		return false, err
	}
	docs, err := s.repo.lineupsUpTo(ctx, auctionID, rd.Number)
	if err != nil {
		return false, err
	}
	eff := pickEffective(docs, rd.Number)
	now := mongox.Now()
	ops := make([]mongo.WriteModel, 0, len(teams))
	for _, t := range teams {
		squad := squads[t.ID]
		inSquad := idSet(memberIDs(squad))
		e := eff[t.ID]
		play := []bson.ObjectID{}
		dropped := []bson.ObjectID{}
		for _, id := range e.ids {
			if inSquad[id] {
				play = append(play, id)
			} else {
				dropped = append(dropped, id)
			}
		}
		picked := idSet(play)
		bench := []bson.ObjectID{}
		for _, m := range squad {
			if !picked[m.ID] {
				bench = append(bench, m.ID)
			}
		}
		set := bson.D{
			{Key: "playerIds", Value: play}, {Key: "benchIds", Value: bench}, {Key: "dropped", Value: dropped},
			{Key: "frozen", Value: true}, {Key: "carriedFrom", Value: e.carriedFrom},
			{Key: "auctionId", Value: auctionID}, {Key: "roundNumber", Value: rd.Number}, {Key: "updatedAt", Value: now},
		}
		// Keep the saver; a carried or missing lineup gets the system actor.
		onInsert := bson.D{{Key: "createdAt", Value: now}, {Key: "updatedBy", Value: bson.ObjectID{}}}
		ops = append(ops, mongo.NewUpdateOneModel().
			SetFilter(bson.D{{Key: "roundId", Value: rd.ID}, {Key: "teamId", Value: t.ID}}).
			SetUpdate(bson.D{{Key: "$set", Value: set}, {Key: "$setOnInsert", Value: onInsert}}).SetUpsert(true))
	}
	if err := s.repo.bulkLineups(ctx, ops); err != nil {
		return false, err
	}
	// Squads may have traded since points were entered; rescore on the frozen XIs.
	if err := s.recomputeRound(ctx, auctionID, rd.ID); err != nil {
		return false, err
	}
	return true, nil
}

// ---- reads ----

// ListLineups returns every team's effective XI for a round.
func (s *Service) ListLineups(ctx context.Context, viewer auction.Member, auctionID, roundID bson.ObjectID) ([]LineupEntry, error) {
	if err := s.ensureFrozen(ctx, auctionID); err != nil {
		return nil, err
	}
	rd, err := s.repo.getRound(ctx, auctionID, roundID)
	if err != nil {
		return nil, internalErr(err)
	}
	teams, err := s.teams.List(ctx, auctionID)
	if err != nil {
		return nil, internalErr(err)
	}
	tids := make([]bson.ObjectID, len(teams))
	for i, t := range teams {
		tids[i] = t.ID
	}
	squads, err := s.squads.SquadsByTeam(ctx, auctionID, tids)
	if err != nil {
		return nil, internalErr(err)
	}
	docs, err := s.repo.lineupsUpTo(ctx, auctionID, rd.Number)
	if err != nil {
		return nil, internalErr(err)
	}
	eff := pickEffective(docs, rd.Number)
	now := mongox.Now()
	locked := !now.Before(rd.LocksAt)

	// One lookup covers roles of frozen squads and names of foreign picks.
	need := map[bson.ObjectID]bool{}
	for _, t := range teams {
		e := eff[t.ID]
		if e.own != nil && e.own.Frozen {
			for _, id := range e.own.PlayerIDs {
				need[id] = true
			}
			for _, id := range e.own.BenchIDs {
				need[id] = true
			}
			continue
		}
		inSquad := idSet(memberIDs(squads[t.ID]))
		for _, id := range e.ids {
			if !inSquad[id] {
				need[id] = true
			}
		}
	}
	list := make([]bson.ObjectID, 0, len(need))
	for id := range need {
		list = append(list, id)
	}
	infos, err := s.squads.PlayersByID(ctx, auctionID, list)
	if err != nil {
		return nil, internalErr(err)
	}
	info := make(map[bson.ObjectID]player.SquadMember, len(infos))
	for _, m := range infos {
		info[m.ID] = m
	}

	out := make([]LineupEntry, 0, len(teams))
	for _, t := range teams {
		e := eff[t.ID]
		en := LineupEntry{
			TeamID: t.ID, TeamName: t.Name, PlayerIDs: []bson.ObjectID{}, Dropped: []bson.ObjectID{},
			Missing: []bson.ObjectID{}, Errors: map[string]string{},
		}
		isOwn := viewer.TeamID != nil && *viewer.TeamID == t.ID
		if !locked && viewer.Role != auction.RoleAdmin && !isOwn {
			en.Hidden = true
			out = append(out, en)
			continue
		}
		en.PlayerIDs = append(en.PlayerIDs, e.ids...)
		en.CarriedFrom = e.carriedFrom
		var squad []player.SquadMember
		if e.own != nil && e.own.Frozen {
			en.Frozen = true
			en.Dropped = append(en.Dropped[:0], e.own.Dropped...)
			for _, id := range append(append([]bson.ObjectID{}, e.own.PlayerIDs...), e.own.BenchIDs...) {
				if m, ok := info[id]; ok {
					squad = append(squad, m)
				}
			}
		} else {
			squad = squads[t.ID]
			inSquad := idSet(memberIDs(squad))
			for _, id := range e.ids {
				if !inSquad[id] {
					en.Missing = append(en.Missing, id)
				}
			}
		}
		en.Errors = validateXIWith(e.ids, squad, info)
		en.Valid = len(en.Errors) == 0
		out = append(out, en)
	}
	return out, nil
}

// ---- save ----

func lockedErr(rd Round) error {
	return apperr.New(http.StatusConflict, apperr.RoundLocked,
		fmt.Sprintf("Round %d locked at %s. Pick your XI for round %d.", rd.Number,
			rd.LocksAt.UTC().Format(time.RFC3339), rd.Number+1))
}

func notOpenErr(rd Round) error {
	return apperr.New(http.StatusConflict, apperr.RoundNotOpen,
		fmt.Sprintf("XI picks for round %d open at %s.", rd.Number, rd.OpensAt.UTC().Format(time.RFC3339)))
}

// SaveLineup stores a team's XI for a round. Owners may save their own
// team's XI while the round's XI window is open (OpensAt to LocksAt);
// admins may save at any time, including correcting a frozen one.
func (s *Service) SaveLineup(ctx context.Context, actor auction.Member, actorID, auctionID, roundID, teamID bson.ObjectID, ids []bson.ObjectID) (Lineup, error) {
	isAdmin := actor.Role == auction.RoleAdmin
	if !isAdmin && !(actor.Role == auction.RoleOwner && actor.TeamID != nil && *actor.TeamID == teamID) {
		return Lineup{}, apperr.Forbidden()
	}
	if err := s.ensureFrozen(ctx, auctionID); err != nil {
		return Lineup{}, err
	}
	var out Lineup
	err := s.tx(ctx, actorID, auctionID, func(ctx context.Context) error {
		rd, err := s.repo.getRound(ctx, auctionID, roundID)
		if err != nil {
			return err
		}
		names, err := s.teams.Names(ctx, auctionID, []bson.ObjectID{teamID})
		if err != nil {
			return err
		}
		teamName := names[teamID]
		if teamName == "" {
			return apperr.NotFound("team")
		}
		if rd.FrozenAt == nil && !mongox.Now().Before(rd.LocksAt) {
			// The lock passed since ensureFrozen; freeze inside this tx.
			if _, err := s.freezeRound(ctx, auctionID, rd.ID); err != nil {
				return err
			}
			if rd, err = s.repo.getRound(ctx, auctionID, roundID); err != nil {
				return err
			}
		}
		frozen := rd.FrozenAt != nil
		if frozen && !isAdmin {
			return lockedErr(rd)
		}
		if !isAdmin && rd.OpensAt != nil && mongox.Now().Before(*rd.OpensAt) {
			return notOpenErr(rd)
		}
		if frozen {
			cur, ok, err := s.repo.getLineup(ctx, roundID, teamID)
			if err != nil {
				return err
			}
			var all []bson.ObjectID
			if ok {
				all = append(append(all, cur.PlayerIDs...), cur.BenchIDs...)
			}
			infos, err := s.squads.PlayersByID(ctx, auctionID, append(append([]bson.ObjectID{}, all...), ids...))
			if err != nil {
				return err
			}
			inFrozen := idSet(all)
			var squad []player.SquadMember
			others := make(map[bson.ObjectID]player.SquadMember, len(infos))
			for _, m := range infos {
				others[m.ID] = m
				if inFrozen[m.ID] {
					squad = append(squad, m)
				}
			}
			if errs := validateXIWith(ids, squad, others); len(errs) > 0 {
				return invalidXI(errs)
			}
			picked := idSet(ids)
			bench := []bson.ObjectID{}
			for _, id := range all {
				if !picked[id] {
					bench = append(bench, id)
				}
			}
			set := bson.D{
				{Key: "playerIds", Value: ids}, {Key: "benchIds", Value: bench}, {Key: "frozen", Value: true},
				{Key: "carriedFrom", Value: cur.CarriedFrom}, {Key: "updatedBy", Value: actorID},
			}
			if out, err = s.repo.upsertLineup(ctx, auctionID, rd.ID, teamID, rd.Number, set, actorID); err != nil {
				return err
			}
			if err := s.repo.bumpRev(ctx, rd.ID); err != nil {
				return err
			}
			if err := s.recomputeRound(ctx, auctionID, rd.ID); err != nil {
				return err
			}
		} else {
			squad, err := s.squads.SquadMembers(ctx, auctionID, teamID)
			if err != nil {
				return err
			}
			errs, err := s.validateWithNames(ctx, auctionID, ids, squad)
			if err != nil {
				return err
			}
			if len(errs) > 0 {
				return invalidXI(errs)
			}
			set := bson.D{
				{Key: "playerIds", Value: ids}, {Key: "frozen", Value: false},
				{Key: "carriedFrom", Value: 0}, {Key: "updatedBy", Value: actorID},
			}
			if out, err = s.repo.upsertLineup(ctx, auctionID, rd.ID, teamID, rd.Number, set, actorID); err != nil {
				return err
			}
			if err := s.repo.bumpRev(ctx, rd.ID); err != nil {
				return err
			}
		}
		s.note(ctx, activityLineupSaved, bson.M{"team": teamName, "round": rd.Number, "byAdmin": isAdmin})
		return nil
	})
	return out, err
}

func invalidXI(errs map[string]string) error {
	return apperr.New(http.StatusUnprocessableEntity, apperr.LineupInvalid, "That XI breaks the lineup rules.").WithFields(errs)
}
