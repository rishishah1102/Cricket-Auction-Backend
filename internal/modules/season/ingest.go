package season

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/player"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/season/scoring"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

const (
	incompleteCardTTL = 30 * time.Minute // a not-yet-complete card is re-fetched at most this often
	recheckAfter      = 12 * time.Hour   // one correction re-check after the first complete fetch
	defaultLeaseTTL   = 60 * time.Second
	leaseReleaseWait  = 3 * time.Second
	maxMappings       = 50
	maxCricbuzzName   = 100

	TriggerAdmin   = "admin"
	TriggerMapping = "mapping"

	activityPointsSynced    = activity.TypePointsSynced
	activityPointsCorrected = activity.TypePointsCorrected
	activityCricbuzzMapped  = activity.TypeCricbuzzMapped
)

// PlayerLookup is the part of the player service Cricbuzz ingestion needs.
type PlayerLookup interface {
	MatchCandidates(ctx context.Context, auctionID bson.ObjectID) ([]player.Candidate, error)
	SetCricbuzzIDs(ctx context.Context, auctionID bson.ObjectID, ids map[bson.ObjectID]int) error
	SetCricbuzzNames(ctx context.Context, auctionID bson.ObjectID, names map[bson.ObjectID]string) error
	ClaimCricbuzzIDs(ctx context.Context, auctionID bson.ObjectID, ids map[bson.ObjectID]int) error
}

// BindIngest wires the Cricbuzz client, usage meter and player lookup that
// scorecard ingestion needs; call it before serving.
func (s *Service) BindIngest(cb *cricbuzz.Client, meter *Meter, players PlayerLookup, leaseTTL time.Duration) {
	if leaseTTL <= 0 {
		leaseTTL = defaultLeaseTTL
	}
	s.cb, s.meter, s.players, s.leaseTTL = cb, meter, players, leaseTTL
}

// ---- repo ----

func (r *repo) getCard(ctx context.Context, key any) (scorecardDoc, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var d scorecardDoc
	err := r.cards.FindOne(ctx, bson.D{{Key: "_id", Value: key}}).Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return scorecardDoc{}, false, nil
	}
	if err != nil {
		return scorecardDoc{}, false, err
	}
	return d, true, nil
}

func (r *repo) putCard(ctx context.Context, d scorecardDoc) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.cards.ReplaceOne(ctx, bson.D{{Key: "_id", Value: d.ID}}, d, options.Replace().SetUpsert(true))
	return err
}

// acquireLease takes the fixture's sync lease when it is free or expired.
func (r *repo) acquireLease(ctx context.Context, auctionID, fixtureID bson.ObjectID, ttl time.Duration, by string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	now := mongox.Now()
	res, err := r.fixtures.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: fixtureID}, {Key: "auctionId", Value: auctionID}, {Key: "$or", Value: bson.A{
			bson.D{{Key: "lease", Value: nil}},
			bson.D{{Key: "lease.until", Value: bson.D{{Key: "$lt", Value: now}}}},
		}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "lease", Value: Lease{Until: now.Add(ttl), By: by}}}}})
	if err != nil {
		return false, err
	}
	return res.MatchedCount == 1, nil
}

// releaseLease drops the lease when it is still ours.
func (r *repo) releaseLease(ctx context.Context, fixtureID bson.ObjectID, by string) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.fixtures.UpdateOne(ctx, bson.D{{Key: "_id", Value: fixtureID}, {Key: "lease.by", Value: by}},
		bson.D{{Key: "$unset", Value: bson.D{{Key: "lease", Value: ""}}}})
	return err
}

// fixturesWithUnmatched lists an auction's fixtures that have unmatched
// scorecard names (index {auctionId, number}).
func (r *repo) fixturesWithUnmatched(ctx context.Context, auctionID bson.ObjectID) ([]Fixture, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.fixtures.Find(ctx,
		bson.D{{Key: "auctionId", Value: auctionID}, {Key: "unmatched.0", Value: bson.D{{Key: "$exists", Value: true}}}},
		options.Find().SetSort(bson.D{{Key: "number", Value: 1}}).SetProjection(bson.D{
			{Key: "_id", Value: 1}, {Key: "cricbuzzMatchId", Value: 1}, {Key: "unmatched", Value: 1},
		}))
	if err != nil {
		return nil, err
	}
	out := []Fixture{}
	err = cur.All(ctx, &out)
	return out, err
}

// ---- scorecards ----

func (s *Service) cardKey(matchID int) any {
	if s.cb != nil && s.cb.FixtureMode() {
		return fixturePrefix + strconv.Itoa(matchID)
	}
	return matchID
}

func cardHash(card cricbuzz.Scorecard) (string, error) {
	b, err := json.Marshal(card)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

type cardResult struct {
	doc       scorecardDoc
	fromCache bool
}

// getScorecard returns a match's scorecard: from the shared cache when it is
// complete, or incomplete but fetched within 30 min (unless force), else
// from Cricbuzz (one metered call), refreshing the cache. A complete cached
// card is never replaced by an incomplete one; such a refresh returns the
// cached card. Concurrent misses for one match share one fetch. Cricbuzz
// errors are returned unchanged for cricbuzzErr.
// cardFetchTimeout bounds one shared scorecard fetch.
const cardFetchTimeout = 15 * time.Second

func (s *Service) getScorecard(ctx context.Context, matchID int, force bool) (scorecardDoc, bool, error) {
	key := s.cardKey(matchID)
	cached, ok, err := s.repo.getCard(ctx, key)
	if err != nil {
		return scorecardDoc{}, false, apperr.Internal(err)
	}
	if ok && !force && (cached.Complete || time.Since(cached.FetchedAt) < incompleteCardTTL) {
		return cached, true, nil
	}
	if s.cb == nil {
		return scorecardDoc{}, false, cricbuzz.ErrNotConfigured
	}
	v, err, _ := s.cardFlight.Do(fmt.Sprint(key), func() (any, error) {
		// Shared by every waiter: one caller hanging up must not cancel a
		// fetch whose quota is already spent, nor fail the others.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cardFetchTimeout)
		defer cancel()
		card, err := s.cb.Scorecard(ctx, matchID)
		if err != nil {
			return nil, err
		}
		hash, err := cardHash(card)
		if err != nil {
			return nil, apperr.Internal(err)
		}
		d := scorecardDoc{ID: key, Card: card, Complete: card.Complete, Hash: hash, FetchedAt: mongox.Now()}
		if ok && cached.Complete && !card.Complete {
			logx.From(ctx).Warn("season: cricbuzz returned an incomplete card for a completed match; keeping the cached one",
				zap.Int("matchId", matchID))
			return cardResult{doc: cached, fromCache: true}, nil
		}
		if err := s.repo.putCard(ctx, d); err != nil {
			return nil, apperr.Internal(err)
		}
		return cardResult{doc: d}, nil
	})
	if err != nil {
		return scorecardDoc{}, false, err
	}
	r := v.(cardResult)
	return r.doc, r.fromCache, nil
}

// cachedScorecard returns the cached card only (never a Cricbuzz call).
func (s *Service) cachedScorecard(ctx context.Context, matchID int) (scorecardDoc, bool, error) {
	return s.repo.getCard(ctx, s.cardKey(matchID))
}

// cricbuzzErr turns Cricbuzz client errors into API errors.
func cricbuzzErr(ctx context.Context, meter *Meter, err error) error {
	switch {
	case errors.Is(err, cricbuzz.ErrNotConfigured):
		return apperr.New(http.StatusServiceUnavailable, apperr.NotConfigured,
			"Cricbuzz is not set up on this server. You can still enter points by hand.").WithCause(err)
	case errors.Is(err, cricbuzz.ErrMeter):
		return apperr.Internal(err)
	case errors.Is(err, cricbuzz.ErrQuota):
		msg := "Cricbuzz monthly limit reached. You can still enter points by hand."
		if meter == nil {
			return apperr.New(http.StatusServiceUnavailable, apperr.QuotaExhausted, msg).WithCause(err)
		}
		if u, uerr := meter.Usage(ctx); uerr == nil && u.Exhausted {
			msg = fmt.Sprintf("Cricbuzz has used up its allowance for this month. It resets on %s. You can still enter points by hand.",
				u.ResetsAt.Format("2 Jan"))
		} else if uerr == nil {
			msg = fmt.Sprintf("Cricbuzz monthly limit reached (%d/%d). It resets on %s. You can still enter points by hand.",
				u.Calls, u.Quota, u.ResetsAt.Format("2 Jan"))
		}
		return apperr.New(http.StatusServiceUnavailable, apperr.QuotaExhausted, msg).WithCause(err)
	case errors.As(err, new(*apperr.Error)):
		return err
	default:
		return apperr.Upstream("Cricbuzz", err)
	}
}

// ---- ingest ----

// IngestOptions controls one Cricbuzz points request.
type IngestOptions struct {
	Apply           bool
	Refresh         bool
	OverwriteManual bool
	Hash            string // apply only: the previewed card's hash; a different card is PREVIEW_STALE
	Trigger         string // admin|mapping|cron|lazy|ticker
	Recheck         bool   // the one automatic correction re-check: marks the fixture rechecked
}

// IngestRow is one matched player in a preview.
type IngestRow struct {
	PlayerID     bson.ObjectID     `json:"playerId"`
	Name         string            `json:"name"`
	TeamID       *bson.ObjectID    `json:"teamId"`
	CricbuzzName string            `json:"cricbuzzName"`
	CricbuzzID   int               `json:"cricbuzzId"`
	Points       int               `json:"points"`
	Breakdown    scoring.Breakdown `json:"breakdown"`
	Match        string            `json:"match"`  // exact|lastName
	Manual       bool              `json:"manual"` // a manual row holds this player (kept unless overwriteManual)
}

// IngestResult is the preview (or the outcome of an apply).
type IngestResult struct {
	Fixture   Fixture         `json:"fixture"`
	Hash      string          `json:"hash"`
	Changed   bool            `json:"changed"` // the scorecard differs from the last applied one
	Applied   bool            `json:"applied"`
	FromCache bool            `json:"fromCache"`
	Rows      []IngestRow     `json:"rows"`
	Unmatched []UnmatchedName `json:"unmatched"`
	Quota     Usage           `json:"quota"`
}

func leaseOwner(trigger string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return trigger + ":" + hex.EncodeToString(b)
}

// withLease runs fn while holding the fixture's sync lease; a held lease is
// 409 SYNC_IN_PROGRESS. The lease is released with a detached context.
func (s *Service) withLease(ctx context.Context, f Fixture, trigger string, fn func(by string) error) error {
	by := leaseOwner(trigger)
	ok, err := s.repo.acquireLease(ctx, f.AuctionID, f.ID, s.leaseTTL, by)
	if err != nil {
		return apperr.Internal(err)
	}
	if !ok {
		return apperr.New(http.StatusConflict, apperr.SyncInProgress, "This fixture is being synced right now. Try again in a minute.")
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseReleaseWait)
		defer cancel()
		if err := s.repo.releaseLease(rctx, f.ID, by); err != nil {
			logx.From(ctx).Warn("season: release fixture lease", zap.Error(err))
		}
	}()
	return fn(by)
}

// IngestFixture previews (or with Apply, applies) a fixture's Cricbuzz
// scorecard. A preview writes nothing but the shared scorecard cache.
func (s *Service) IngestFixture(ctx context.Context, actorID, auctionID, fixtureID bson.ObjectID, o IngestOptions) (IngestResult, error) {
	if o.Trigger == "" {
		o.Trigger = TriggerAdmin
	}
	f, err := s.repo.getFixture(ctx, auctionID, fixtureID)
	if err != nil {
		return IngestResult{}, internalErr(err)
	}
	if f.CricbuzzMatchID <= 0 {
		return IngestResult{}, apperr.Validation(map[string]string{"cricbuzzMatchId": "is not set for this fixture"})
	}
	var out IngestResult
	err = s.withLease(ctx, f, o.Trigger, func(by string) error {
		card, fromCache, err := s.getScorecard(ctx, f.CricbuzzMatchID, o.Refresh)
		if err != nil {
			return cricbuzzErr(ctx, s.meter, err)
		}
		if !card.Complete {
			status := strings.TrimSpace(card.Card.Status)
			if status == "" {
				status = "no result yet"
			}
			return apperr.New(http.StatusConflict, apperr.MatchNotComplete, fmt.Sprintf("Match still in progress (%s).", status))
		}
		if o.Apply && o.Hash != "" && o.Hash != card.Hash {
			return apperr.New(http.StatusConflict, apperr.PreviewStale, "The scorecard changed since your preview. Preview again.")
		}
		out, err = s.ingestCard(ctx, actorID, f, card, o, by)
		out.FromCache = fromCache
		return err
	})
	if err == nil && o.Apply {
		s.RefreshNextDue(ctx, auctionID)
	}
	return out, err
}

// ingestCard matches a complete card to the auction's players and, with
// Apply, writes the points through the plan-then-commit path (plan.go).
// leaseBy is the caller's lease; the commit checks it is still held.
func (s *Service) ingestCard(ctx context.Context, actorID bson.ObjectID, f Fixture, card scorecardDoc, o IngestOptions, leaseBy string) (IngestResult, error) {
	results := scoring.Compute(card.Card)
	var (
		matched   []Matched
		unmatched []UnmatchedName
		credit    map[bson.ObjectID]bson.ObjectID
		final     map[bson.ObjectID]PlayerPoints
	)
	prevHash := f.ScorecardHash
	if o.Apply {
		var cands []player.Candidate
		extra := func(ctx context.Context, _ Fixture) (err error) {
			cands, err = s.players.MatchCandidates(ctx, f.AuctionID)
			return err
		}
		build := func(in *roundInputs) (*pointsPlan, error) {
			cur := in.f
			if cur.Lease == nil || cur.Lease.By != leaseBy {
				return nil, apperr.New(http.StatusConflict, apperr.SyncInProgress, "This fixture is being synced right now. Try again in a minute.")
			}
			if cur.CricbuzzMatchID != f.CricbuzzMatchID {
				return nil, apperr.Conflict("This fixture's Cricbuzz match changed. Refresh and try again.")
			}
			prevHash = cur.ScorecardHash
			matched, unmatched = matchPlayers(results, cands, cur.Teams)
			names := make(map[bson.ObjectID]string, len(cands))
			for _, c := range cands {
				names[c.ID] = c.Name
			}
			old := make(map[bson.ObjectID]PlayerPoints, len(in.rows))
			fin := make(map[bson.ObjectID]PlayerPoints, len(in.rows)+len(matched))
			for _, r := range in.rows {
				old[r.PlayerID] = r
				if r.Source != SourceCricbuzz { // cricbuzz rows are rebuilt; vanished ones go
					fin[r.PlayerID] = r
				}
			}
			for _, m := range matched {
				if o2, ok := old[m.Candidate.ID]; ok && o2.Source == SourceManual && !o.OverwriteManual {
					continue // manual wins
				}
				fin[m.Candidate.ID] = PlayerPoints{PlayerID: m.Candidate.ID, Points: m.Result.Points,
					Breakdown: m.Result.Breakdown, Source: SourceCricbuzz, CricbuzzID: m.Result.CricbuzzID}
			}
			now := mongox.Now()
			p := in.plan(fin, false, now)
			um := unmatched
			if um == nil {
				um = []UnmatchedName{}
			}
			p.fixtureFilter = bson.D{
				{Key: "cricbuzzMatchId", Value: f.CricbuzzMatchID},
				{Key: "lease.by", Value: leaseBy},
			}
			if prevHash == "" {
				p.fixtureFilter = append(p.fixtureFilter, bson.E{Key: "scorecardHash", Value: bson.D{{Key: "$in", Value: bson.A{"", nil}}}})
			} else {
				p.fixtureFilter = append(p.fixtureFilter, bson.E{Key: "scorecardHash", Value: prevHash})
			}
			p.fixtureSet = bson.D{
				{Key: "unmatched", Value: um}, {Key: "scorecardHash", Value: card.Hash}, {Key: "lastSyncAt", Value: now},
			}
			if cur.RecheckAt == nil { // the first complete scorecard schedules the one re-check
				p.fixtureSet = append(p.fixtureSet,
					bson.E{Key: "recheckAt", Value: card.FetchedAt.Add(recheckAfter)}, bson.E{Key: "rechecked", Value: false})
			}
			if o.Recheck {
				p.fixtureSet = append(p.fixtureSet, bson.E{Key: "rechecked", Value: true})
			}
			p.fixtureUnset = bson.D{{Key: "syncNote", Value: ""}}
			p.claims = newCricbuzzIDs(matched)

			changes := []bson.M{}
			changed := 0
			diff := func(id bson.ObjectID, from, to any) {
				if from == to {
					return
				}
				changed++
				if len(changes) < maxChanges {
					name := names[id]
					if name == "" {
						name = deletedPlayerName
					}
					changes = append(changes, bson.M{"name": name, "from": from, "to": to})
				}
			}
			for id, r := range fin {
				var from any
				if o2, ok := old[id]; ok {
					from = o2.Points
				}
				diff(id, from, r.Points)
			}
			for id, r := range old {
				if _, ok := fin[id]; !ok {
					diff(id, r.Points, nil)
				}
			}
			if prevHash != "" && prevHash != card.Hash && changed > 0 {
				p.notes = []event{{activityPointsCorrected, bson.M{"fixture": cur.Title, "changedPlayers": changed,
					"changes": changes, "trigger": o.Trigger}}}
			} else {
				p.notes = []event{{activityPointsSynced, bson.M{"fixture": cur.Title, "matched": len(matched),
					"unmatched": len(unmatched), "trigger": o.Trigger}}}
			}
			return p, nil
		}
		p, err := s.runPlan(ctx, actorID, f.AuctionID, f.ID, extra, build)
		if err != nil {
			return IngestResult{}, err
		}
		credit, final = p.in.credit, p.final
		cur, err := s.repo.getFixture(ctx, f.AuctionID, f.ID)
		if err != nil {
			return IngestResult{}, internalErr(err)
		}
		f = cur
	} else {
		cands, err := s.players.MatchCandidates(ctx, f.AuctionID)
		if err != nil {
			return IngestResult{}, err
		}
		matched, unmatched = matchPlayers(results, cands, f.Teams)
		rows, err := s.repo.fixtureRows(ctx, f.ID)
		if err != nil {
			return IngestResult{}, internalErr(err)
		}
		final = make(map[bson.ObjectID]PlayerPoints, len(rows))
		for _, r := range rows {
			final[r.PlayerID] = r
		}
		ids := make([]bson.ObjectID, len(matched))
		for i, m := range matched {
			ids[i] = m.Candidate.ID
		}
		if credit, err = s.creditedTeams(ctx, f, ids); err != nil {
			return IngestResult{}, internalErr(err)
		}
	}

	rows := make([]IngestRow, len(matched))
	for i, m := range matched {
		bd := m.Result.Breakdown
		if bd.Details == nil {
			bd.Details = []string{}
		}
		var tid *bson.ObjectID
		if t, ok := credit[m.Candidate.ID]; ok {
			tid = &t
		}
		rows[i] = IngestRow{
			PlayerID: m.Candidate.ID, Name: m.Candidate.Name, TeamID: tid,
			CricbuzzName: m.Result.Name, CricbuzzID: m.Result.CricbuzzID, Points: m.Result.Points,
			Breakdown: bd, Match: m.How, Manual: final[m.Candidate.ID].Source == SourceManual,
		}
	}
	if unmatched == nil {
		unmatched = []UnmatchedName{}
	}
	if f.Unmatched == nil {
		f.Unmatched = []UnmatchedName{}
	}
	var quota Usage
	if s.meter != nil {
		var err error
		if quota, err = s.meter.Usage(ctx); err != nil {
			return IngestResult{}, internalErr(err)
		}
	}
	return IngestResult{
		Fixture: f, Hash: card.Hash, Changed: card.Hash != prevHash, Applied: o.Apply,
		Rows: rows, Unmatched: unmatched, Quota: quota,
	}, nil
}

// creditedTeams returns the team each player's points go to: the owner of
// the frozen XI or bench in a frozen round, else the current team.
func (s *Service) creditedTeams(ctx context.Context, f Fixture, ids []bson.ObjectID) (map[bson.ObjectID]bson.ObjectID, error) {
	out := make(map[bson.ObjectID]bson.ObjectID, len(ids))
	rd, err := s.repo.getRound(ctx, f.AuctionID, f.RoundID)
	if err != nil {
		return nil, err
	}
	if rd.FrozenAt != nil {
		ls, err := s.repo.lineupsOfRound(ctx, f.RoundID)
		if err != nil {
			return nil, err
		}
		for _, l := range ls {
			for _, id := range l.PlayerIDs {
				out[id] = l.TeamID
			}
			for _, id := range l.BenchIDs {
				out[id] = l.TeamID
			}
		}
		return out, nil
	}
	facts, err := s.repo.playerFacts(ctx, f.AuctionID, ids)
	if err != nil {
		return nil, err
	}
	for id, p := range facts {
		if t := p.teamID(); t != nil {
			out[id] = *t
		}
	}
	return out, nil
}

// ---- mappings ----

// MappingInput binds one player to a Cricbuzz player.
type MappingInput struct {
	PlayerID     string
	CricbuzzID   int
	CricbuzzName *string
}

// SkippedFixture is a fixture a mapping fix could not re-apply.
type SkippedFixture struct {
	FixtureID bson.ObjectID `json:"fixtureId"`
	Reason    string        `json:"reason"`
}

// MappingResult is the response of PUT /cricbuzz/mappings.
type MappingResult struct {
	Reapplied []bson.ObjectID  `json:"reapplied"`
	Skipped   []SkippedFixture `json:"skipped"`
}

// PutMappings stores Cricbuzz ids (and optional names) on players in one
// transaction, then re-applies every fixture whose unmatched list names one
// of them, from the cached scorecard only (never a Cricbuzz call).
func (s *Service) PutMappings(ctx context.Context, actorID, auctionID bson.ObjectID, in []MappingInput) (MappingResult, error) {
	if len(in) == 0 {
		return MappingResult{}, apperr.Validation(map[string]string{"mappings": "needs at least one mapping"})
	}
	if len(in) > maxMappings {
		return MappingResult{}, apperr.Validation(map[string]string{"mappings": fmt.Sprintf("at most %d mappings at a time", maxMappings)})
	}
	fields := map[string]string{}
	ids := make(map[bson.ObjectID]int, len(in))
	names := map[bson.ObjectID]string{}
	cbIDs := map[int]bool{}
	cbNames := map[string]bool{}
	order := make([]bson.ObjectID, len(in))
	for i, m := range in {
		key := fmt.Sprintf("mappings.%d.", i)
		id, err := bson.ObjectIDFromHex(m.PlayerID)
		switch {
		case err != nil:
			fields[key+"playerId"] = "is not a valid id"
		case ids[id] != 0:
			fields[key+"playerId"] = "appears twice"
		}
		if m.CricbuzzID <= 0 {
			fields[key+"cricbuzzId"] = "must be a positive whole number"
		}
		ids[id] = m.CricbuzzID
		order[i] = id
		cbIDs[m.CricbuzzID] = true
		if m.CricbuzzName != nil {
			n := strings.Join(strings.Fields(*m.CricbuzzName), " ")
			if utf8.RuneCountInString(n) > maxCricbuzzName {
				fields[key+"cricbuzzName"] = fmt.Sprintf("must be at most %d characters", maxCricbuzzName)
			}
			names[id] = n
			if n != "" {
				cbNames[normName(n)] = true
			}
		}
	}
	if len(fields) > 0 {
		return MappingResult{}, apperr.Validation(fields)
	}
	err := s.tx(ctx, actorID, auctionID, func(ctx context.Context) error {
		cands, err := s.players.MatchCandidates(ctx, auctionID)
		if err != nil {
			return err
		}
		known := make(map[bson.ObjectID]bool, len(cands))
		for _, c := range cands {
			known[c.ID] = true
		}
		for i, id := range order {
			if !known[id] {
				fields[fmt.Sprintf("mappings.%d.playerId", i)] = "is not a player of this auction"
			}
		}
		if len(fields) > 0 {
			return apperr.Validation(fields)
		}
		if err := s.players.SetCricbuzzIDs(ctx, auctionID, ids); err != nil {
			return err
		}
		if len(names) > 0 {
			if err := s.players.SetCricbuzzNames(ctx, auctionID, names); err != nil {
				return err
			}
		}
		s.note(ctx, activityCricbuzzMapped, bson.M{"count": len(ids)})
		return nil
	})
	if err != nil {
		return MappingResult{}, err
	}

	out := MappingResult{Reapplied: []bson.ObjectID{}, Skipped: []SkippedFixture{}}
	fs, err := s.repo.fixturesWithUnmatched(ctx, auctionID)
	if err != nil {
		return MappingResult{}, internalErr(err)
	}
	for _, lf := range fs {
		if lf.CricbuzzMatchID <= 0 || !unmatchedMentions(lf.Unmatched, cbIDs, cbNames) {
			continue
		}
		reason, err := s.reapplyCached(ctx, actorID, auctionID, lf.ID)
		if err != nil {
			logx.From(ctx).Warn("season: re-apply after mapping", zap.String("fixtureId", lf.ID.Hex()), zap.Error(err))
			reason = apperr.As(err).Message
		}
		if reason != "" {
			out.Skipped = append(out.Skipped, SkippedFixture{FixtureID: lf.ID, Reason: reason})
			continue
		}
		out.Reapplied = append(out.Reapplied, lf.ID)
	}
	return out, nil
}

// reapplyCached re-applies a fixture from its cached complete scorecard. A
// non-empty reason (no error) means it was skipped.
func (s *Service) reapplyCached(ctx context.Context, actorID, auctionID, fixtureID bson.ObjectID) (string, error) {
	f, err := s.repo.getFixture(ctx, auctionID, fixtureID)
	if err != nil {
		return "", err
	}
	card, ok, err := s.cachedScorecard(ctx, f.CricbuzzMatchID)
	if err != nil {
		return "", err
	}
	if !ok || !card.Complete {
		return "No complete scorecard is cached for this fixture. Apply it from Cricbuzz.", nil
	}
	return "", s.withLease(ctx, f, TriggerMapping, func(by string) error {
		_, err := s.ingestCard(ctx, actorID, f, card, IngestOptions{Apply: true, Trigger: TriggerMapping}, by)
		return err
	})
}
