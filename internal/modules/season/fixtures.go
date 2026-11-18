package season

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

const (
	maxFixtureTitle = 80
	maxTeamShort    = 20
)

// ---- repo ----

func (r *repo) listFixtures(ctx context.Context, auctionID bson.ObjectID, roundID *bson.ObjectID) ([]Fixture, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	filter := bson.D{{Key: "auctionId", Value: auctionID}}
	if roundID != nil {
		filter = append(filter, bson.E{Key: "roundId", Value: *roundID})
	}
	cur, err := r.fixtures.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "number", Value: 1}}))
	if err != nil {
		return nil, err
	}
	out := []Fixture{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *repo) getFixture(ctx context.Context, auctionID, fixtureID bson.ObjectID) (Fixture, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var f Fixture
	err := r.fixtures.FindOne(ctx, bson.D{{Key: "_id", Value: fixtureID}, {Key: "auctionId", Value: auctionID}}).Decode(&f)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Fixture{}, apperr.NotFound("fixture")
	}
	return f, err
}

func (r *repo) lastFixtureNumber(ctx context.Context, auctionID bson.ObjectID) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	var f Fixture
	err := r.fixtures.FindOne(ctx, bson.D{{Key: "auctionId", Value: auctionID}},
		options.FindOne().SetSort(bson.D{{Key: "number", Value: -1}}).
			SetProjection(bson.D{{Key: "number", Value: 1}})).Decode(&f)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return 0, nil
	}
	return f.Number, err
}

func (r *repo) insertFixture(ctx context.Context, f Fixture) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.fixtures.InsertOne(ctx, f)
	return err
}

func (r *repo) updateFixture(ctx context.Context, auctionID, fixtureID bson.ObjectID, set bson.D) (Fixture, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	set = append(set, bson.E{Key: "updatedAt", Value: mongox.Now()})
	var f Fixture
	err := r.fixtures.FindOneAndUpdate(ctx,
		bson.D{{Key: "_id", Value: fixtureID}, {Key: "auctionId", Value: auctionID}},
		bson.D{{Key: "$set", Value: set}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&f)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Fixture{}, apperr.NotFound("fixture")
	}
	return f, err
}

func (r *repo) deleteFixture(ctx context.Context, auctionID, fixtureID bson.ObjectID) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	if _, err := r.points.DeleteMany(ctx, bson.D{{Key: "auctionId", Value: auctionID}, {Key: "fixtureId", Value: fixtureID}}); err != nil {
		return err
	}
	res, err := r.fixtures.DeleteOne(ctx, bson.D{{Key: "_id", Value: fixtureID}, {Key: "auctionId", Value: auctionID}})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return apperr.NotFound("fixture")
	}
	return nil
}

// ---- service ----

// FixtureInput creates a fixture.
type FixtureInput struct {
	RoundID         bson.ObjectID
	Title           string
	StartsAt        time.Time
	CricbuzzMatchID int
	Teams           []string
}

// FixturePatch holds the optional fixture fields.
type FixturePatch struct {
	RoundID         *bson.ObjectID
	Title           *string
	StartsAt        *time.Time
	CricbuzzMatchID *int
	Teams           *[]string
}

// ListFixtures returns fixtures by number, optionally of one round.
func (s *Service) ListFixtures(ctx context.Context, auctionID bson.ObjectID, roundID *bson.ObjectID) ([]Fixture, error) {
	fs, err := s.repo.listFixtures(ctx, auctionID, roundID)
	return fs, internalErr(err)
}

// cachedMatch looks the match up in the recent-matches cache; no API call.
func (s *Service) cachedMatch(ctx context.Context, matchID int) (cricbuzz.Match, bool, error) {
	c, ok, err := s.repo.getRecent(ctx, s.fixtureMode)
	if err != nil || !ok {
		return cricbuzz.Match{}, false, err
	}
	for _, m := range c.Matches {
		if m.ID == matchID {
			return m, true, nil
		}
	}
	return cricbuzz.Match{}, false, nil
}

func cleanTeams(in []string) ([]string, string) {
	if len(in) == 0 {
		return []string{}, ""
	}
	if len(in) != 2 {
		return nil, "must be exactly 2 team short names"
	}
	out := make([]string, 2)
	for i, t := range in {
		t = strings.TrimSpace(t)
		if t == "" || utf8.RuneCountInString(t) > maxTeamShort {
			return nil, fmt.Sprintf("each name must be 1 to %d characters", maxTeamShort)
		}
		out[i] = t
	}
	return out, ""
}

func validFixtureTitle(t string) bool {
	c := utf8.RuneCountInString(t)
	return c >= 1 && c <= maxFixtureTitle
}

func matchDefaults(m cricbuzz.Match) ([]string, string) {
	title := fmt.Sprintf("%s v %s", m.Team1.Short, m.Team2.Short)
	if m.Desc != "" {
		title += ", " + m.Desc
	}
	if utf8.RuneCountInString(title) > maxFixtureTitle {
		title = string([]rune(title)[:maxFixtureTitle])
	}
	return []string{m.Team1.Short, m.Team2.Short}, title
}

func startsBeforeLock(rd Round) map[string]string {
	return map[string]string{"startsAt": fmt.Sprintf("Starts before round %d locks", rd.Number)}
}

func fixtureDupErr(err error) error {
	if !mongo.IsDuplicateKeyError(err) {
		return nil
	}
	// Both write errors and command errors (inside a transaction) carry the
	// index name in their message.
	var msgs []string
	var we mongo.WriteException
	if errors.As(err, &we) {
		for _, e := range we.WriteErrors {
			msgs = append(msgs, e.Message)
		}
	}
	var ce mongo.CommandError
	if errors.As(err, &ce) {
		msgs = append(msgs, ce.Message)
	}
	for _, m := range msgs {
		if strings.Contains(m, "auctionId_1_cricbuzzMatchId_1") {
			return apperr.New(http.StatusConflict, apperr.AlreadyExists, "This Cricbuzz match is already a fixture in this auction.").
				WithFields(map[string]string{"cricbuzzMatchId": "is already used in this auction"})
		}
	}
	return nil
}

func (s *Service) createFixture(ctx context.Context, auctionID bson.ObjectID, in FixtureInput) (Fixture, error) {
	rd, err := s.repo.getRound(ctx, auctionID, in.RoundID)
	if err != nil {
		return Fixture{}, internalErr(err)
	}
	fields := map[string]string{}
	title := strings.TrimSpace(in.Title)
	teams, msg := cleanTeams(in.Teams)
	if msg != "" {
		fields["teams"] = msg
	}
	if in.CricbuzzMatchID < 0 {
		fields["cricbuzzMatchId"] = "must be positive"
	}
	if in.StartsAt.IsZero() {
		fields["startsAt"] = "is required"
	} else if normTime(in.StartsAt).Before(rd.LocksAt) {
		fields["startsAt"] = startsBeforeLock(rd)["startsAt"]
	}
	if in.CricbuzzMatchID > 0 && (title == "" || len(teams) == 0) && len(fields) == 0 {
		m, ok, err := s.cachedMatch(ctx, in.CricbuzzMatchID)
		if err != nil {
			return Fixture{}, internalErr(err)
		}
		if ok {
			dt, dtitle := matchDefaults(m)
			if len(teams) == 0 {
				teams = dt
			}
			if title == "" {
				title = dtitle
			}
		}
	}
	if title == "" {
		fields["title"] = "is required"
	} else if !validFixtureTitle(title) {
		fields["title"] = fmt.Sprintf("must be 1 to %d characters", maxFixtureTitle)
	}
	if len(fields) > 0 {
		return Fixture{}, apperr.Validation(fields)
	}
	if teams == nil {
		teams = []string{}
	}
	last, err := s.repo.lastFixtureNumber(ctx, auctionID)
	if err != nil {
		return Fixture{}, internalErr(err)
	}
	now := mongox.Now()
	f := Fixture{
		ID: bson.NewObjectID(), AuctionID: auctionID, RoundID: rd.ID, Number: last + 1, Title: title,
		StartsAt: normTime(in.StartsAt), CricbuzzMatchID: in.CricbuzzMatchID, Teams: teams,
		Status: FixtureScheduled, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.repo.insertFixture(ctx, f); err != nil {
		return Fixture{}, internalErr(err)
	}
	if rd.Status == RoundScored { // a new unscored fixture reopens the round
		if err := s.repo.setRoundStatus(ctx, rd.ID, RoundOpen); err != nil {
			return Fixture{}, internalErr(err)
		}
	}
	s.note(ctx, activityFixtureCreated, bson.M{"number": f.Number, "title": f.Title})
	return f, nil
}

// CreateFixture adds a fixture to a round.
func (s *Service) CreateFixture(ctx context.Context, actorID, auctionID bson.ObjectID, in FixtureInput) (Fixture, error) {
	var out Fixture
	err := s.tx(ctx, actorID, auctionID, func(ctx context.Context) (err error) {
		out, err = s.createFixture(ctx, auctionID, in)
		return err
	})
	if err == nil {
		s.RefreshNextDue(ctx, auctionID)
	}
	return out, mapFixtureDup(err)
}

// mapFixtureDup turns a duplicate Cricbuzz match into 409 ALREADY_EXISTS.
func mapFixtureDup(err error) error {
	if err == nil {
		return nil
	}
	if de := fixtureDupErr(err); de != nil {
		return de
	}
	return err
}

func (s *Service) updateFixture(ctx context.Context, auctionID, fixtureID bson.ObjectID, p FixturePatch) (Fixture, error) {
	f, err := s.repo.getFixture(ctx, auctionID, fixtureID)
	if err != nil {
		return Fixture{}, internalErr(err)
	}
	moving := p.RoundID != nil && *p.RoundID != f.RoundID
	if f.Status == FixtureScored && p.CricbuzzMatchID != nil && *p.CricbuzzMatchID != f.CricbuzzMatchID {
		return Fixture{}, apperr.Conflict("This fixture is scored; its Cricbuzz match can't change.")
	}
	rd, err := s.repo.getRound(ctx, auctionID, f.RoundID)
	if err != nil {
		return Fixture{}, internalErr(err)
	}
	if moving {
		if rd, err = s.repo.getRound(ctx, auctionID, *p.RoundID); err != nil {
			return Fixture{}, internalErr(err)
		}
	}

	fields := map[string]string{}
	set := bson.D{}
	startsAt := f.StartsAt
	if p.StartsAt != nil {
		startsAt = normTime(*p.StartsAt)
		if p.StartsAt.IsZero() {
			fields["startsAt"] = "is required"
		}
	}
	if (moving || p.StartsAt != nil) && fields["startsAt"] == "" {
		if startsAt.Before(rd.LocksAt) {
			fields["startsAt"] = startsBeforeLock(rd)["startsAt"]
		} else {
			set = append(set, bson.E{Key: "startsAt", Value: startsAt})
			if !startsAt.Equal(f.StartsAt) {
				// A moved match is due again on its new time.
				set = append(set, bson.E{Key: "syncAttempts", Value: 0}, bson.E{Key: "syncNote", Value: ""})
			}
		}
	}
	if moving {
		set = append(set, bson.E{Key: "roundId", Value: rd.ID})
	}
	title := f.Title
	if p.Title != nil {
		title = strings.TrimSpace(*p.Title)
		if !validFixtureTitle(title) {
			fields["title"] = fmt.Sprintf("must be 1 to %d characters", maxFixtureTitle)
		} else {
			set = append(set, bson.E{Key: "title", Value: title})
		}
	}
	teams := f.Teams
	if p.Teams != nil {
		var msg string
		if teams, msg = cleanTeams(*p.Teams); msg != "" {
			fields["teams"] = msg
		} else {
			set = append(set, bson.E{Key: "teams", Value: teams})
		}
	}
	if p.CricbuzzMatchID != nil && *p.CricbuzzMatchID != f.CricbuzzMatchID {
		if *p.CricbuzzMatchID < 0 {
			fields["cricbuzzMatchId"] = "must be positive"
		} else {
			set = append(set, bson.E{Key: "cricbuzzMatchId", Value: *p.CricbuzzMatchID},
				// The old match's sync facts no longer apply.
				bson.E{Key: "scorecardHash", Value: ""}, bson.E{Key: "unmatched", Value: []UnmatchedName{}},
				bson.E{Key: "recheckAt", Value: nil}, bson.E{Key: "rechecked", Value: false},
				// A corrected match id gets a fresh set of sync attempts.
				bson.E{Key: "syncAttempts", Value: 0}, bson.E{Key: "syncNote", Value: ""}, bson.E{Key: "lastSyncAt", Value: nil})
			// Teams are filled from the cache only when the fixture has none.
			if *p.CricbuzzMatchID > 0 && p.Teams == nil && len(teams) == 0 {
				m, ok, err := s.cachedMatch(ctx, *p.CricbuzzMatchID)
				if err != nil {
					return Fixture{}, internalErr(err)
				}
				if ok {
					dt, _ := matchDefaults(m)
					set = append(set, bson.E{Key: "teams", Value: dt})
				}
			}
		}
	}
	if len(fields) > 0 {
		return Fixture{}, apperr.Validation(fields)
	}
	if len(set) == 0 {
		return f, nil
	}
	updated, err := s.repo.updateFixture(ctx, auctionID, fixtureID, set)
	if err != nil {
		return Fixture{}, internalErr(err)
	}
	if moving {
		// Both rounds' derived scores change.
		if err := s.repo.movePoints(ctx, fixtureID, updated.RoundID); err != nil {
			return Fixture{}, internalErr(err)
		}
		for _, id := range []bson.ObjectID{f.RoundID, updated.RoundID} {
			if err := s.recomputeRound(ctx, auctionID, id); err != nil {
				return Fixture{}, internalErr(err)
			}
		}
	}
	s.note(ctx, activityFixtureUpdated, bson.M{"number": updated.Number, "title": updated.Title})
	return updated, nil
}

// UpdateFixture edits a fixture. A scored fixture cannot move to another round
// or change its Cricbuzz match.
func (s *Service) UpdateFixture(ctx context.Context, actorID, auctionID, fixtureID bson.ObjectID, p FixturePatch) (Fixture, error) {
	var out Fixture
	err := s.tx(ctx, actorID, auctionID, func(ctx context.Context) (err error) {
		out, err = s.updateFixture(ctx, auctionID, fixtureID, p)
		return err
	})
	if err == nil {
		s.RefreshNextDue(ctx, auctionID)
	}
	return out, mapFixtureDup(err)
}

func (s *Service) deleteFixtureTx(ctx context.Context, auctionID, fixtureID bson.ObjectID) error {
	f, err := s.repo.getFixture(ctx, auctionID, fixtureID)
	if err != nil {
		return internalErr(err)
	}
	if err := s.repo.deleteFixture(ctx, auctionID, fixtureID); err != nil {
		return internalErr(err)
	}
	if err := s.recomputeRound(ctx, auctionID, f.RoundID); err != nil {
		return internalErr(err)
	}
	s.note(ctx, activityFixtureDeleted, bson.M{"number": f.Number, "title": f.Title})
	return nil
}

// DeleteFixture removes a fixture and its points, then recomputes its round.
func (s *Service) DeleteFixture(ctx context.Context, actorID, auctionID, fixtureID bson.ObjectID) error {
	err := s.tx(ctx, actorID, auctionID, func(ctx context.Context) error {
		return s.deleteFixtureTx(ctx, auctionID, fixtureID)
	})
	if err == nil {
		s.RefreshNextDue(ctx, auctionID)
	}
	return err
}
