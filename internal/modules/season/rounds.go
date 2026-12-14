package season

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/sync/singleflight"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/user"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

const (
	maxRoundName = 40
)

const (
	activityRoundCreated   = activity.TypeRoundCreated
	activityRoundUpdated   = activity.TypeRoundUpdated
	activityRoundDeleted   = activity.TypeRoundDeleted
	activityFixtureCreated = activity.TypeFixtureCreated
	activityFixtureUpdated = activity.TypeFixtureUpdated
	activityFixtureDeleted = activity.TypeFixtureDeleted
)

// Service holds the season rules for rounds and fixtures.
type Service struct {
	client      *mongo.Client
	auctions    *auction.Service
	repo        *repo
	users       *user.Service
	act         *activity.Repo
	fixtureMode bool
	squads      SquadIDs
	teams       TeamLister
	cb          *cricbuzz.Client
	meter       *Meter
	players     PlayerLookup
	leaseTTL    time.Duration
	cardFlight  singleflight.Group // one Cricbuzz fetch per match at a time
}

// NewService builds the season service. fixtureMode selects which recent-match
// cache the fixture defaults read.
func NewService(client *mongo.Client, db *mongo.Database, auctions *auction.Service, users *user.Service, act *activity.Repo, fixtureMode bool) *Service {
	if client == nil || db == nil || auctions == nil || users == nil || act == nil {
		panic("season: missing a required dependency")
	}
	return &Service{client: client, auctions: auctions, repo: newRepo(db), users: users, act: act, fixtureMode: fixtureMode, leaseTTL: defaultLeaseTTL}
}

func (s *Service) record(ctx context.Context, auctionID, actorID bson.ObjectID, typ string, data bson.M) {
	s.act.RecordAs(ctx, s.users, auctionID, actorID, typ, data)
}

type event struct {
	typ  string
	data bson.M
}

type eventsKey struct{}

// note queues an activity entry; tx records it after the commit.
func (s *Service) note(ctx context.Context, typ string, data bson.M) {
	if evs, ok := ctx.Value(eventsKey{}).(*[]event); ok {
		*evs = append(*evs, event{typ, data})
	}
}

// tx runs a rule-checked write in a transaction that first touches the
// auction, so concurrent season writers conflict and the driver retries them.
// fn may run more than once and must do all its reads inside.
func (s *Service) tx(ctx context.Context, actorID, auctionID bson.ObjectID, fn func(ctx context.Context) error) error {
	var evs []event
	err := mongox.WithTx(ctx, s.client, func(tctx context.Context) error {
		evs = nil
		tctx = context.WithValue(tctx, eventsKey{}, &evs)
		if err := s.auctions.Touch(tctx, auctionID); err != nil {
			return err
		}
		return fn(tctx)
	})
	if err != nil {
		return internalErr(err)
	}
	for _, e := range evs {
		s.record(ctx, auctionID, actorID, e.typ, e.data)
	}
	return nil
}

func normTime(t time.Time) time.Time { return t.UTC().Truncate(time.Millisecond) }

func internalErr(err error) error {
	if err == nil {
		return nil
	}
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return err
	}
	return apperr.Internal(err)
}

// ---- repo ----

func (r *repo) listRounds(ctx context.Context, auctionID bson.ObjectID) ([]Round, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.rounds.Find(ctx, bson.D{{Key: "auctionId", Value: auctionID}},
		options.Find().SetSort(bson.D{{Key: "number", Value: 1}}))
	if err != nil {
		return nil, err
	}
	out := []Round{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *repo) fixtureCounts(ctx context.Context, auctionID bson.ObjectID) (map[bson.ObjectID]int, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.fixtures.Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "auctionId", Value: auctionID}}}},
		{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$roundId"}, {Key: "n", Value: bson.D{{Key: "$sum", Value: 1}}}}}},
	})
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID bson.ObjectID `bson:"_id"`
		N  int           `bson:"n"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	m := make(map[bson.ObjectID]int, len(rows))
	for _, row := range rows {
		m[row.ID] = row.N
	}
	return m, nil
}

func (r *repo) getRound(ctx context.Context, auctionID, roundID bson.ObjectID) (Round, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var rd Round
	err := r.rounds.FindOne(ctx, bson.D{{Key: "_id", Value: roundID}, {Key: "auctionId", Value: auctionID}}).Decode(&rd)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Round{}, apperr.NotFound("round")
	}
	return rd, err
}

func (r *repo) lastRound(ctx context.Context, auctionID bson.ObjectID) (Round, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var rd Round
	err := r.rounds.FindOne(ctx, bson.D{{Key: "auctionId", Value: auctionID}},
		options.FindOne().SetSort(bson.D{{Key: "number", Value: -1}})).Decode(&rd)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Round{}, false, nil
	}
	return rd, err == nil, err
}

func (r *repo) insertRound(ctx context.Context, rd Round) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.rounds.InsertOne(ctx, rd)
	return err
}

func (r *repo) countFixtures(ctx context.Context, roundID bson.ObjectID) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	return r.fixtures.CountDocuments(ctx, bson.D{{Key: "roundId", Value: roundID}})
}

func (r *repo) countLineups(ctx context.Context, auctionID bson.ObjectID, roundNumber int) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	return r.lineups.CountDocuments(ctx, bson.D{{Key: "auctionId", Value: auctionID}, {Key: "roundNumber", Value: roundNumber}})
}

// earliestFixtureStart returns the first start time in a round, if any.
func (r *repo) earliestFixtureStart(ctx context.Context, roundID bson.ObjectID) (Fixture, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var f Fixture
	err := r.fixtures.FindOne(ctx, bson.D{{Key: "roundId", Value: roundID}},
		options.FindOne().SetSort(bson.D{{Key: "startsAt", Value: 1}}).
			SetProjection(bson.D{{Key: "number", Value: 1}, {Key: "startsAt", Value: 1}})).Decode(&f)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Fixture{}, false, nil
	}
	return f, err == nil, err
}

func (r *repo) updateRound(ctx context.Context, auctionID, roundID bson.ObjectID, set bson.D) (Round, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	set = append(set, bson.E{Key: "updatedAt", Value: mongox.Now()})
	var rd Round
	err := r.rounds.FindOneAndUpdate(ctx,
		bson.D{{Key: "_id", Value: roundID}, {Key: "auctionId", Value: auctionID}},
		bson.D{{Key: "$set", Value: set}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&rd)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Round{}, apperr.NotFound("round")
	}
	return rd, err
}

func (r *repo) deleteRound(ctx context.Context, auctionID, roundID bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	if _, err := r.scores.DeleteMany(ctx, bson.D{{Key: "roundId", Value: roundID}}); err != nil {
		return err
	}
	res, err := r.rounds.DeleteOne(ctx, bson.D{{Key: "_id", Value: roundID}, {Key: "auctionId", Value: auctionID}})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return apperr.NotFound("round")
	}
	return nil
}

// ---- service ----

func validRoundName(n string) bool {
	c := utf8.RuneCountInString(n)
	return c >= 1 && c <= maxRoundName
}

// ListRounds returns the auction's rounds with derived status and fixture counts.
func (s *Service) ListRounds(ctx context.Context, auctionID bson.ObjectID) ([]RoundView, error) {
	rounds, err := s.repo.listRounds(ctx, auctionID)
	if err != nil {
		return nil, internalErr(err)
	}
	counts, err := s.repo.fixtureCounts(ctx, auctionID)
	if err != nil {
		return nil, internalErr(err)
	}
	now := mongox.Now()
	out := make([]RoundView, len(rounds))
	for i, rd := range rounds {
		out[i] = viewRound(rd, now, counts[rd.ID])
	}
	return out, nil
}

func viewRound(rd Round, now time.Time, fixtures int) RoundView {
	rd.Status = rd.Derived(now)
	return RoundView{Round: rd, Fixtures: fixtures}
}

// opensMsg checks an XI opening time against the round's lock time.
func opensMsg(opensAt *time.Time, locksAt time.Time) string {
	if opensAt != nil && !opensAt.Before(locksAt) {
		return "must be before the XI closes"
	}
	return ""
}

// CreateRound appends a round; its lock time must be after the previous one.
// opensAt, when set, is when owners may start picking their XI.
func (s *Service) CreateRound(ctx context.Context, actorID, auctionID bson.ObjectID, name string, opensAt *time.Time, locksAt time.Time) (RoundView, error) {
	name = strings.TrimSpace(name)
	fields := map[string]string{}
	if !validRoundName(name) {
		fields["name"] = fmt.Sprintf("must be 1 to %d characters", maxRoundName)
	}
	if locksAt.IsZero() {
		fields["locksAt"] = "is required"
	}
	if opensAt != nil {
		if opensAt.IsZero() {
			opensAt = nil
		} else {
			t := normTime(*opensAt)
			opensAt = &t
		}
	}
	if !locksAt.IsZero() {
		if msg := opensMsg(opensAt, normTime(locksAt)); msg != "" {
			fields["opensAt"] = msg
		}
	}
	if len(fields) > 0 {
		return RoundView{}, apperr.Validation(fields)
	}
	locksAt = normTime(locksAt)
	var out RoundView
	err := s.tx(ctx, actorID, auctionID, func(ctx context.Context) error {
		last, ok, err := s.repo.lastRound(ctx, auctionID)
		if err != nil {
			return err
		}
		number := 1
		if ok {
			if !locksAt.After(last.LocksAt) {
				return apperr.Validation(map[string]string{
					"locksAt": fmt.Sprintf("must be after round %d locks", last.Number)})
			}
			number = last.Number + 1
		}
		now := mongox.Now()
		rd := Round{
			ID: bson.NewObjectID(), AuctionID: auctionID, Number: number, Name: name, OpensAt: opensAt, LocksAt: locksAt,
			Status: RoundOpen, CreatedAt: now, UpdatedAt: now,
		}
		if err := s.repo.insertRound(ctx, rd); err != nil {
			return err
		}
		s.note(ctx, activityRoundCreated, bson.M{"number": rd.Number, "name": rd.Name})
		out = viewRound(rd, now, 0)
		return nil
	})
	return out, err
}

// RoundPatch holds the optional round fields.
type RoundPatch struct {
	Name    *string
	OpensAt *time.Time // zero time clears it (open straight away)
	LocksAt *time.Time
}

func (s *Service) updateRound(ctx context.Context, actorID, auctionID, roundID bson.ObjectID, p RoundPatch) (RoundView, error) {
	rd, err := s.repo.getRound(ctx, auctionID, roundID)
	if err != nil {
		return RoundView{}, internalErr(err)
	}
	set := bson.D{}
	fields := map[string]string{}
	now := mongox.Now()
	if p.Name != nil {
		n := strings.TrimSpace(*p.Name)
		if !validRoundName(n) {
			fields["name"] = fmt.Sprintf("must be 1 to %d characters", maxRoundName)
		} else {
			set = append(set, bson.E{Key: "name", Value: n})
		}
	}
	if p.LocksAt != nil {
		at := normTime(*p.LocksAt)
		if at.IsZero() {
			fields["locksAt"] = "is required"
		} else if !at.Equal(rd.LocksAt) {
			if rd.FrozenAt != nil && at.After(now) {
				return RoundView{}, apperr.Conflict("Round already locked; its XIs are frozen.")
			}
			if !now.Before(rd.LocksAt) {
				fields["locksAt"] = "This round is already locked."
			} else if msg, err := s.checkLocksAt(ctx, rd, at); err != nil {
				return RoundView{}, internalErr(err)
			} else if msg != "" {
				fields["locksAt"] = msg
			} else {
				set = append(set, bson.E{Key: "locksAt", Value: at})
			}
		}
	}
	if p.OpensAt != nil {
		var at *time.Time
		if !p.OpensAt.IsZero() {
			t := normTime(*p.OpensAt)
			at = &t
		}
		changed := (at == nil) != (rd.OpensAt == nil) || (at != nil && !at.Equal(*rd.OpensAt))
		if changed {
			locks := rd.LocksAt
			if p.LocksAt != nil && !p.LocksAt.IsZero() {
				locks = normTime(*p.LocksAt)
			}
			if !now.Before(rd.LocksAt) {
				fields["opensAt"] = "This round is already locked."
			} else if msg := opensMsg(at, locks); msg != "" {
				fields["opensAt"] = msg
			} else if at == nil {
				set = append(set, bson.E{Key: "opensAt", Value: nil})
			} else {
				set = append(set, bson.E{Key: "opensAt", Value: *at})
			}
		}
	} else if p.LocksAt != nil && rd.OpensAt != nil {
		if msg := opensMsg(rd.OpensAt, normTime(*p.LocksAt)); msg != "" && fields["locksAt"] == "" {
			fields["locksAt"] = "must be after the XI opens"
		}
	}
	if len(fields) > 0 {
		return RoundView{}, apperr.Validation(fields)
	}
	if len(set) == 0 {
		return s.viewOne(ctx, rd)
	}
	updated, err := s.repo.updateRound(ctx, auctionID, roundID, set)
	if err != nil {
		return RoundView{}, internalErr(err)
	}
	s.note(ctx, activityRoundUpdated, bson.M{"number": updated.Number, "name": updated.Name})
	return s.viewOne(ctx, updated)
}

// UpdateRound renames a round or moves its lock time between its neighbours.
func (s *Service) UpdateRound(ctx context.Context, actorID, auctionID, roundID bson.ObjectID, p RoundPatch) (RoundView, error) {
	var out RoundView
	err := s.tx(ctx, actorID, auctionID, func(ctx context.Context) (err error) {
		out, err = s.updateRound(ctx, actorID, auctionID, roundID, p)
		return err
	})
	return out, err
}

// checkLocksAt validates a new lock time. It returns a field message for
// 422, an apperr 409 for a frozen round, or an internal error.
func (s *Service) checkLocksAt(ctx context.Context, rd Round, at time.Time) (string, error) {
	now := mongox.Now()
	if rd.FrozenAt != nil && at.After(now) {
		return "", apperr.Conflict("Round already locked; its XIs are frozen.")
	}
	rounds, err := s.repo.listRounds(ctx, rd.AuctionID)
	if err != nil {
		return "", err
	}
	var prev, next *Round
	for i := range rounds {
		o := &rounds[i]
		if o.Number < rd.Number && (prev == nil || o.Number > prev.Number) {
			prev = o
		}
		if o.Number > rd.Number && (next == nil || o.Number < next.Number) {
			next = o
		}
	}
	if prev != nil && !at.After(prev.LocksAt) {
		return fmt.Sprintf("must be after round %d locks", prev.Number), nil
	}
	if next != nil && !at.Before(next.LocksAt) {
		return fmt.Sprintf("must be before round %d locks", next.Number), nil
	}
	first, ok, err := s.repo.earliestFixtureStart(ctx, rd.ID)
	if err != nil {
		return "", err
	}
	if ok && first.StartsAt.Before(at) {
		return fmt.Sprintf("must not be after fixture %d starts", first.Number), nil
	}
	return "", nil
}

func (s *Service) viewOne(ctx context.Context, rd Round) (RoundView, error) {
	n, err := s.repo.countFixtures(ctx, rd.ID)
	if err != nil {
		return RoundView{}, internalErr(err)
	}
	return viewRound(rd, mongox.Now(), int(n)), nil
}

func (s *Service) deleteRound(ctx context.Context, auctionID, roundID bson.ObjectID) error {
	rd, err := s.repo.getRound(ctx, auctionID, roundID)
	if err != nil {
		return internalErr(err)
	}
	if n, err := s.repo.countFixtures(ctx, rd.ID); err != nil {
		return internalErr(err)
	} else if n > 0 {
		return apperr.Conflict("This round has fixtures. Delete them first.")
	}
	if n, err := s.repo.countLineups(ctx, auctionID, rd.Number); err != nil {
		return internalErr(err)
	} else if n > 0 {
		return apperr.Conflict("This round already has lineups.")
	}
	if err := s.repo.deleteRound(ctx, auctionID, roundID); err != nil {
		return internalErr(err)
	}
	s.note(ctx, activityRoundDeleted, bson.M{"number": rd.Number, "name": rd.Name})
	return nil
}

// DeleteRound removes a round that has no fixtures and no lineups.
func (s *Service) DeleteRound(ctx context.Context, actorID, auctionID, roundID bson.ObjectID) error {
	return s.tx(ctx, actorID, auctionID, func(ctx context.Context) error {
		return s.deleteRound(ctx, auctionID, roundID)
	})
}
