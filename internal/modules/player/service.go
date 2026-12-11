package player

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/user"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/media"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

const (
	defaultLimit = 50
	maxLimit     = 100
	maxCreateTry = 5
)

// Consumer-declared dependencies.

// AuctionAPI is the part of the auction service players use.
type AuctionAPI interface {
	Get(ctx context.Context, auctionID bson.ObjectID) (auction.Auction, error)
	IncCounts(ctx context.Context, auctionID bson.ObjectID, deltas map[string]int) error
}

// SquadChanger applies a sale or release to a team: the purse spent and the
// squad counts. sign is +1 for a sale and -1 for a release. It is implemented
// by the team service and must run with the caller's transaction context.
type SquadChanger interface {
	ApplySquadChange(ctx context.Context, auctionID, teamID bson.ObjectID, spentDelta money.Cr, role cricket.Role, overseas bool, sign int) error
}

// Deps are the collaborators of the player service. All are required.
type Deps struct {
	Client   *mongo.Client
	DB       *mongo.Database
	Auctions AuctionAPI
	Users    *user.Service
	Activity *activity.Repo
	Squad    SquadChanger
	Media    *media.Validator
}

// Service holds player business rules.
type Service struct {
	client   *mongo.Client
	repo     *repo
	auctions AuctionAPI
	users    *user.Service
	act      *activity.Repo
	squad    SquadChanger
	media    *media.Validator
	freezer  RoundFreezer
	notifier LiveNotifier
}

// LiveNotifier is told when a release changed team purses outside the live room.
type LiveNotifier interface {
	TeamsChanged(auctionID bson.ObjectID)
}

// SetNotifier sets the live-room notifier; nil restores the no-op default.
func (s *Service) SetNotifier(n LiveNotifier) { s.notifier = n }

// NewService builds the player service.
func NewService(d Deps) *Service {
	if d.Client == nil || d.Auctions == nil || d.Users == nil || d.Activity == nil || d.Squad == nil || d.Media == nil {
		panic("player: Deps is missing a required dependency")
	}
	return &Service{client: d.Client, repo: newRepo(d.DB), auctions: d.Auctions, users: d.Users, act: d.Activity,
		squad: d.Squad, media: d.Media}
}

func (s *Service) record(ctx context.Context, auctionID, actorID bson.ObjectID, typ string, data bson.M) {
	s.act.RecordAs(ctx, s.users, auctionID, actorID, typ, data)
}

// inTx runs fn in the caller's transaction when ctx has one, else in a new one.
func (s *Service) inTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if mongo.SessionFromContext(ctx) != nil {
		return fn(ctx)
	}
	return mongox.WithTx(ctx, s.client, fn)
}

func validName(name string) bool {
	n := utf8.RuneCountInString(name)
	return n >= 2 && n <= 100
}

func validStatus(s string) bool {
	switch s {
	case StatusUpcoming, StatusOnBlock, StatusSold, StatusUnsold:
		return true
	}
	return false
}

// insertNext inserts p with the next free number. It first bumps the auction
// counts, which takes the auction document's write lock and so serialises
// concurrent inserts; the number is then max+1. Call it inside a transaction.
func (s *Service) insertNext(ctx context.Context, p *Player) error {
	if err := s.auctions.IncCounts(ctx, p.AuctionID, map[string]int{"players": 1}); err != nil {
		return err
	}
	max, err := s.repo.maxNumber(ctx, p.AuctionID)
	if err != nil {
		return err
	}
	p.Number = max + 1
	return s.repo.insert(ctx, *p)
}

// validateInput checks the rules shared by Create and the Excel import and
// returns the trimmed name and parsed role.
func validateInput(in Input, mv *media.Validator) (string, cricket.Role, map[string]string) {
	return validateInputKind(in, mv, false)
}

// validateInputKind is validateInput where a local auction may leave the role empty.
func validateInputKind(in Input, mv *media.Validator, local bool) (string, cricket.Role, map[string]string) {
	fields := map[string]string{}
	name := strings.TrimSpace(in.Name)
	if !validName(name) {
		fields["name"] = "must be 2 to 100 characters"
	}
	role, ok := cricket.ParseRole(in.Role)
	if !ok && !(local && strings.TrimSpace(in.Role) == "") {
		fields["role"] = "must be one of: batter, bowler, allrounder, keeper"
	}
	if in.PhotoURL != "" && !mv.Valid(in.PhotoURL) {
		fields["photoUrl"] = mv.Message()
	}
	return name, role, fields
}

// Create adds a player to the auction with the next number.
func (s *Service) Create(ctx context.Context, actorID, auctionID bson.ObjectID, in Input) (Player, error) {
	a, err := s.auctions.Get(ctx, auctionID)
	if err != nil {
		return Player{}, err
	}
	local := a.Kind == auction.KindLocal
	name, role, fields := validateInputKind(in, s.media, local)
	var email string
	var answers map[string]any
	if local {
		var ok bool
		if email, ok = NormEmail(in.Email); !ok {
			fields["email"] = "must be a valid email address"
		}
		var af map[string]string
		answers, af = CheckAnswers(a.RegForm(), in.Answers, false)
		maps.Copy(fields, af)
	}
	if len(fields) > 0 {
		return Player{}, apperr.Validation(fields)
	}
	base := a.Rules.BasePrice
	if in.BasePrice != nil {
		base = *in.BasePrice
	}

	now := mongox.Now()
	var p Player
	for attempt := 0; attempt < maxCreateTry; attempt++ {
		p = Player{
			ID: bson.NewObjectID(), AuctionID: auctionID, Name: name, NameLower: strings.ToLower(name),
			Country: in.Country, Overseas: in.Overseas, Role: role,
			BattingStyle: in.BattingStyle, BowlingStyle: in.BowlingStyle, BasePrice: base,
			Set: in.Set, RealTeam: in.RealTeam, Stats: in.Stats, PhotoURL: in.PhotoURL,
			CricbuzzName: in.CricbuzzName, Status: StatusUpcoming, Version: 1, CreatedAt: now, UpdatedAt: now,
		}
		if local {
			p.Email, p.Answers, p.Source = email, answers, SourceAdmin
			if len(p.Answers) == 0 {
				p.Answers = nil
			}
		}
		err = mongox.WithTx(ctx, s.client, func(ctx context.Context) error { return s.insertNext(ctx, &p) })
		if local && mongox.IsDuplicateKey(err) && s.emailTaken(ctx, auctionID, email) {
			return Player{}, apperr.Validation(map[string]string{"email": ErrEmailTaken})
		}
		if err == nil {
			s.record(ctx, auctionID, actorID, activity.TypePlayerCreated, bson.M{"name": p.Name, "number": p.Number})
			return p, nil
		}
		if !mongox.IsDuplicateKey(err) {
			return Player{}, apperr.As(err)
		}
	}
	return Player{}, apperr.Internal(errors.New("could not allocate a player number"))
}

// List returns one page of players by number; next is the cursor for the
// following page, empty when the page was not full.
func (s *Service) List(ctx context.Context, auctionID bson.ObjectID, f Filter) ([]Player, string, error) {
	fields := map[string]string{}
	if f.Status != "" && !validStatus(f.Status) {
		fields["status"] = "must be one of: upcoming, onBlock, sold, unsold"
	}
	if f.Role != "" {
		if r, ok := cricket.ParseRole(f.Role); ok {
			f.Role = string(r)
		} else {
			fields["role"] = "must be one of: batter, bowler, allrounder, keeper"
		}
	}
	if f.After < 0 {
		fields["after"] = "must be zero or more"
	}
	if f.Limit < 0 {
		fields["limit"] = "must be zero or more"
	}
	if len(fields) > 0 {
		return nil, "", apperr.Validation(fields)
	}
	if f.Limit == 0 {
		f.Limit = defaultLimit
	}
	if f.Limit > maxLimit {
		f.Limit = maxLimit
	}
	f.Q = strings.ToLower(strings.TrimSpace(f.Q))
	list, err := s.repo.list(ctx, auctionID, f)
	if err != nil {
		return nil, "", apperr.Internal(err)
	}
	next := ""
	if len(list) == f.Limit {
		next = strconv.Itoa(list[len(list)-1].Number)
	}
	return list, next, nil
}

// Get returns one player.
func (s *Service) Get(ctx context.Context, auctionID, playerID bson.ObjectID) (Player, error) {
	return s.repo.get(ctx, auctionID, playerID)
}

// Update applies the non-nil fields of patch when patch.Version is current.
func (s *Service) Update(ctx context.Context, actorID, auctionID, playerID bson.ObjectID, patch Patch) (Player, error) {
	fields := map[string]string{}
	set := bson.D{}
	restricted := false
	add := func(k string, v any) { set = append(set, bson.E{Key: k, Value: v}) }

	if patch.Name != nil {
		name := strings.TrimSpace(*patch.Name)
		if !validName(name) {
			fields["name"] = "must be 2 to 100 characters"
		} else {
			add("name", name)
			add("nameLower", strings.ToLower(name))
		}
	}
	a, err := s.auctions.Get(ctx, auctionID)
	if err != nil {
		return Player{}, err
	}
	local := a.Kind == auction.KindLocal
	var newRole cricket.Role
	if patch.Role != nil {
		r, ok := cricket.ParseRole(*patch.Role)
		if !ok && !(local && strings.TrimSpace(*patch.Role) == "") {
			fields["role"] = "must be one of: batter, bowler, allrounder, keeper"
		} else {
			newRole = r
		}
	}
	if patch.PhotoURL != nil && *patch.PhotoURL != "" && !s.media.Valid(*patch.PhotoURL) {
		fields["photoUrl"] = s.media.Message()
	}
	var email string
	var answers map[string]any
	if local && patch.Email != nil {
		var ok bool
		if email, ok = NormEmail(*patch.Email); !ok {
			fields["email"] = "must be a valid email address"
		}
	}
	if local && patch.Answers != nil {
		var af map[string]string
		answers, af = CheckAnswers(a.RegForm(), patch.Answers, true)
		maps.Copy(fields, af)
	}
	if len(fields) > 0 {
		return Player{}, apperr.Validation(fields)
	}

	cur, err := s.repo.get(ctx, auctionID, playerID)
	if err != nil {
		return Player{}, err
	}
	if cur.Version != patch.Version {
		return Player{}, apperr.Conflict("")
	}
	if patch.Role != nil {
		if newRole != cur.Role {
			restricted = true
			if cur.Status == StatusSold {
				fields["role"] = "cannot change while the player is sold"
			} else if cur.Status == StatusOnBlock {
				fields["role"] = "cannot change while the player is on the block"
			}
		}
		add("role", newRole)
	}
	if patch.Overseas != nil {
		if *patch.Overseas != cur.Overseas {
			restricted = true
			if cur.Status == StatusSold {
				fields["overseas"] = "cannot change while the player is sold"
			} else if cur.Status == StatusOnBlock {
				fields["overseas"] = "cannot change while the player is on the block"
			}
		}
		add("overseas", *patch.Overseas)
	}
	if patch.BasePrice != nil {
		if *patch.BasePrice != cur.BasePrice {
			restricted = true
			if cur.Status == StatusSold {
				fields["basePrice"] = "cannot change while the player is sold"
			} else if cur.Status == StatusOnBlock {
				fields["basePrice"] = "cannot change while the player is on the block"
			}
		}
		add("basePrice", *patch.BasePrice)
	}
	if len(fields) > 0 {
		return Player{}, apperr.Validation(fields)
	}
	if patch.Country != nil {
		add("country", *patch.Country)
	}
	if patch.Set != nil {
		add("set", *patch.Set)
	}
	if patch.RealTeam != nil {
		add("realTeam", *patch.RealTeam)
	}
	if patch.BattingStyle != nil {
		add("battingStyle", *patch.BattingStyle)
	}
	if patch.BowlingStyle != nil {
		add("bowlingStyle", *patch.BowlingStyle)
	}
	if patch.CricbuzzName != nil {
		add("cricbuzzName", *patch.CricbuzzName)
	}
	if patch.CricbuzzID != nil {
		add("cricbuzzId", *patch.CricbuzzID)
	}
	if patch.PhotoURL != nil {
		add("photoUrl", *patch.PhotoURL)
	}
	if local && patch.Email != nil {
		add("email", email)
	}
	if local && patch.Answers != nil {
		merged := map[string]any{}
		maps.Copy(merged, cur.Answers)
		for k, v := range answers {
			if v == nil {
				delete(merged, k)
			} else {
				merged[k] = v
			}
		}
		add("answers", merged)
	}
	if patch.Stats != nil {
		add("stats", *patch.Stats)
	}
	if len(set) == 0 {
		return cur, nil
	}
	out, err := s.repo.updateVersioned(ctx, auctionID, playerID, patch.Version, set, restricted)
	if errors.Is(err, errVersion) {
		return Player{}, apperr.Conflict("")
	}
	if mongox.IsDuplicateKey(err) && local && patch.Email != nil && s.emailTaken(ctx, auctionID, email) {
		return Player{}, apperr.Validation(map[string]string{"email": ErrEmailTaken})
	}
	if mongox.IsDuplicateKey(err) && patch.CricbuzzID != nil {
		return Player{}, s.mappingConflict(ctx, auctionID, *patch.CricbuzzID)
	}
	if err != nil {
		return Player{}, apperr.Internal(err)
	}
	s.record(ctx, auctionID, actorID, activity.TypePlayerUpdated, bson.M{"name": out.Name, "number": out.Number})
	return out, nil
}

// Delete removes a player that is not sold or on the block.
func (s *Service) Delete(ctx context.Context, actorID, auctionID, playerID bson.ObjectID) error {
	var gone Player
	err := mongox.WithTx(ctx, s.client, func(ctx context.Context) error {
		p, ok, err := s.repo.deleteIdle(ctx, auctionID, playerID)
		if err != nil {
			return err
		}
		if !ok {
			cur, err := s.repo.get(ctx, auctionID, playerID)
			if err != nil {
				return err
			}
			if cur.Status == StatusSold {
				return apperr.Conflict("Release this player before deleting.")
			}
			return apperr.Conflict("This player is on the block right now.")
		}
		gone = p
		deltas := map[string]int{"players": -1}
		if p.Status == StatusUnsold {
			deltas["unsold"] = -1
		}
		return s.auctions.IncCounts(ctx, auctionID, deltas)
	})
	if err != nil {
		return apperr.As(err)
	}
	s.record(ctx, auctionID, actorID, activity.TypePlayerDeleted, bson.M{"name": gone.Name, "number": gone.Number})
	return nil
}

// Release undoes a sale: the player goes back to upcoming, the team's purse
// and squad are restored and the sold count drops.
func (s *Service) Release(ctx context.Context, actorID, auctionID, playerID bson.ObjectID) (Player, error) {
	if s.freezer != nil {
		// A release must never slip under a locked round that is not frozen yet.
		if err := s.freezer.FreezeDue(ctx, auctionID); err != nil {
			return Player{}, apperr.As(err)
		}
	}
	var out Player
	err := mongox.WithTx(ctx, s.client, func(ctx context.Context) error {
		before, ok, err := s.repo.unsell(ctx, auctionID, playerID)
		if err != nil {
			return err
		}
		if !ok {
			if _, err := s.repo.get(ctx, auctionID, playerID); err != nil {
				return err
			}
			return apperr.Conflict("Only sold players can be released.")
		}
		if before.Sale == nil {
			return apperr.Internal(errors.New("sold player has no sale"))
		}
		if err := s.squad.ApplySquadChange(ctx, auctionID, before.Sale.TeamID, -before.Sale.Price, before.Role, before.Overseas, -1); err != nil {
			return err
		}
		if err := s.auctions.IncCounts(ctx, auctionID, map[string]int{"sold": -1}); err != nil {
			return err
		}
		out = before
		out.Status, out.Sale = StatusUpcoming, nil
		out.Version++
		return nil
	})
	if err != nil {
		return Player{}, apperr.As(err)
	}
	s.record(ctx, auctionID, actorID, activity.TypePlayerReleased, bson.M{"name": out.Name, "number": out.Number})
	if s.notifier != nil {
		s.notifier.TeamsChanged(auctionID)
	}
	return out, nil
}

// ListByTeam returns the players sold to a team (the team module's SquadReader).
func (s *Service) ListByTeam(ctx context.Context, auctionID, teamID bson.ObjectID) ([]team.PlayerSummary, error) {
	ps, err := s.repo.listByTeam(ctx, auctionID, teamID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	out := make([]team.PlayerSummary, 0, len(ps))
	for _, p := range ps {
		sum := team.PlayerSummary{ID: p.ID, Number: p.Number, Name: p.Name, Role: p.Role, Overseas: p.Overseas, PhotoURL: p.PhotoURL}
		if p.Sale != nil {
			sum.Price = p.Sale.Price
		}
		out = append(out, sum)
	}
	return out, nil
}

// Queue lists the auction's players in a status by number, with only the
// fields the live queue needs.
func (s *Service) Queue(ctx context.Context, auctionID bson.ObjectID, status string) ([]QueueItem, error) {
	out, err := s.repo.queue(ctx, auctionID, status)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	return out, nil
}

// Transition moves a player to status to while its status is one of from, in
// one guarded update. sale is stored when non-nil and cleared whenever to is
// not sold. A mismatch returns 409 CONFLICT. It joins the caller's
// transaction when ctx carries one.
func (s *Service) Transition(ctx context.Context, auctionID, playerID bson.ObjectID, from []string, to string, sale *Sale) (Player, error) {
	p, ok, err := s.repo.transition(ctx, auctionID, playerID, nil, from, to, sale)
	if err != nil {
		return Player{}, apperr.Internal(err)
	}
	if !ok {
		return Player{}, apperr.Conflict("Player is no longer available.")
	}
	return p, nil
}

// UndoSale moves a player sold in lot lotID back on the block and clears the
// sale. A player not sold, or sold in another lot, returns 409 CONFLICT. It
// joins the caller's transaction when ctx carries one.
func (s *Service) UndoSale(ctx context.Context, auctionID, playerID, lotID bson.ObjectID) (Player, error) {
	p, ok, err := s.repo.transition(ctx, auctionID, playerID, bson.D{{Key: "sale.lotId", Value: lotID}},
		[]string{StatusSold}, StatusOnBlock, nil)
	if err != nil {
		return Player{}, apperr.Internal(err)
	}
	if !ok {
		return Player{}, apperr.Conflict("Player is no longer available.")
	}
	return p, nil
}

// RequeueUnsold moves every unsold player back to upcoming (the unsold round).
func (s *Service) RequeueUnsold(ctx context.Context, auctionID bson.ObjectID) (int64, error) {
	n, err := s.repo.requeueUnsold(ctx, auctionID)
	if err != nil {
		return 0, apperr.Internal(err)
	}
	return n, nil
}

// CountOverseas counts the auction's overseas players (used by the live hub).
func (s *Service) CountOverseas(ctx context.Context, auctionID bson.ObjectID) (int, error) {
	n, err := s.repo.countOverseas(ctx, auctionID)
	if err != nil {
		return 0, apperr.Internal(err)
	}
	return n, nil
}

// EnsureForMember idempotently creates the player linked to a local-auction
// member. It joins the caller's transaction when there is one.
func (s *Service) EnsureForMember(ctx context.Context, auctionID bson.ObjectID, u user.User) error {
	a, err := s.auctions.Get(ctx, auctionID)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(u.Name)
	if name == "" {
		name, _, _ = strings.Cut(u.Email, "@")
	}
	role := cricket.Batter
	if r, ok := cricket.ParseRole(u.Profile.Role); ok {
		role = r
	}
	bowling := strings.TrimSpace(u.Profile.BowlingArm + " " + u.Profile.BowlingType)
	uid := u.ID
	now := mongox.Now()
	return s.inTx(ctx, func(ctx context.Context) error {
		// A racing caller is serialised by the auction write lock inside
		// insertNext; the driver's retry then finds the winner here.
		exists, err := s.repo.existsForUser(ctx, auctionID, u.ID)
		if err != nil {
			return err
		}
		email := ""
		if a.Kind == auction.KindLocal {
			email, _ = NormEmail(u.Email)
		}
		if exists {
			// Members who became players before emails existed get theirs now,
			// unless another player already holds it.
			if email != "" && !s.emailTaken(ctx, auctionID, email) {
				_, err = s.repo.c.UpdateOne(ctx,
					bson.D{{Key: "auctionId", Value: auctionID}, {Key: "userId", Value: uid},
						{Key: "email", Value: bson.D{{Key: "$in", Value: bson.A{nil, ""}}}}},
					bson.D{{Key: "$set", Value: bson.D{{Key: "email", Value: email}}}})
			}
			return err
		}
		if email != "" {
			// Someone who registered through the link and later joined is
			// the same player: link the account instead of adding a twin.
			res, err := s.repo.c.UpdateOne(ctx,
				bson.D{{Key: "auctionId", Value: auctionID}, {Key: "email", Value: email}, {Key: "userId", Value: bson.D{{Key: "$exists", Value: false}}}},
				bson.D{{Key: "$set", Value: bson.D{{Key: "userId", Value: uid}}}})
			if err != nil || res.MatchedCount > 0 {
				return err
			}
			// Held by a player linked to another account (an admin typed it):
			// add this member without an email rather than failing the join.
			if s.emailTaken(ctx, auctionID, email) {
				email = ""
			}
		}
		p := Player{Email: email,
			ID: bson.NewObjectID(), AuctionID: auctionID, Name: name, NameLower: strings.ToLower(name),
			Role: role, BattingStyle: u.Profile.BattingStyle, BowlingStyle: bowling,
			BasePrice: a.Rules.BasePrice, PhotoURL: u.PhotoURL, UserID: &uid, Status: StatusUpcoming,
			Version: 1, CreatedAt: now, UpdatedAt: now,
		}
		return s.insertNext(ctx, &p)
	})
}

// DeleteByAuction removes every player of an auction (the auction cascade).
func (s *Service) DeleteByAuction(ctx context.Context, auctionID bson.ObjectID) error {
	return s.repo.deleteByAuction(ctx, auctionID)
}

// mappingConflict is the 409 for a Cricbuzz id another player already holds.
func (s *Service) mappingConflict(ctx context.Context, auctionID bson.ObjectID, cricbuzzID int) error {
	name := "Another player"
	if h, err := s.repo.cricbuzzHolders(ctx, auctionID, []int{cricbuzzID}, nil); err == nil && h[cricbuzzID] != "" {
		name = h[cricbuzzID]
	}
	return mappingConflictErr(name)
}

func mappingConflictErr(name string) error {
	return apperr.New(http.StatusConflict, apperr.MappingConflict, name+" is already mapped to that Cricbuzz player.")
}

// MatchCandidates returns every player of the auction with the fields the
// Cricbuzz name matching needs.
func (s *Service) MatchCandidates(ctx context.Context, auctionID bson.ObjectID) ([]Candidate, error) {
	out, err := s.repo.candidates(ctx, auctionID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	return out, nil
}

// SetCricbuzzIDs stores Cricbuzz ids (> 0) on players. An id held by another
// player, or given to two players, is a 409 MAPPING_CONFLICT. It joins the
// caller's transaction when there is one, so a conflict rejects the batch.
func (s *Service) SetCricbuzzIDs(ctx context.Context, auctionID bson.ObjectID, ids map[bson.ObjectID]int) error {
	if len(ids) == 0 {
		return nil
	}
	keys := make([]bson.ObjectID, 0, len(ids))
	for k := range ids {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Hex() < keys[j].Hex() })
	vals := make([]int, 0, len(keys))
	owner := make(map[int]bool, len(keys))
	for _, k := range keys {
		v := ids[k]
		if v <= 0 {
			return apperr.Validation(map[string]string{"cricbuzzId": "must be a positive whole number"})
		}
		if owner[v] {
			return mappingConflictErr("Another player in this request")
		}
		owner[v] = true
		vals = append(vals, v)
	}
	return s.inTx(ctx, func(ctx context.Context) error {
		held, err := s.repo.cricbuzzHolders(ctx, auctionID, vals, keys)
		if err != nil {
			return err
		}
		for _, v := range vals {
			if name, ok := held[v]; ok {
				return mappingConflictErr(name)
			}
		}
		ok, err := s.repo.setCricbuzzIDs(ctx, auctionID, keys, ids)
		if mongox.IsDuplicateKey(err) {
			return mappingConflictErr("Another player")
		}
		if err != nil {
			return err
		}
		if !ok {
			return apperr.NotFound("player")
		}
		return nil
	})
}

// SetCricbuzzNames stores the Cricbuzz names of players (mapping fixes). It
// joins the caller's transaction when there is one.
func (s *Service) SetCricbuzzNames(ctx context.Context, auctionID bson.ObjectID, names map[bson.ObjectID]string) error {
	if len(names) == 0 {
		return nil
	}
	return s.inTx(ctx, func(ctx context.Context) error {
		ok, err := s.repo.setCricbuzzNames(ctx, auctionID, names)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.NotFound("player")
		}
		return nil
	})
}

// ErrCricbuzzClaim is returned by ClaimCricbuzzIDs when a player already has
// an id or another player holds one of the ids.
var ErrCricbuzzClaim = errors.New("player: cricbuzz id claim lost")

// ClaimCricbuzzIDs stores ids learned from a scorecard on players that have
// none, in the caller's transaction, without bumping versions. Any player
// that gained an id meanwhile, or an id held elsewhere, is ErrCricbuzzClaim.
func (s *Service) ClaimCricbuzzIDs(ctx context.Context, auctionID bson.ObjectID, ids map[bson.ObjectID]int) error {
	if len(ids) == 0 {
		return nil
	}
	n, err := s.repo.claimCricbuzzIDs(ctx, auctionID, ids)
	if mongox.IsDuplicateKey(err) {
		return ErrCricbuzzClaim
	}
	if err != nil {
		return err
	}
	if n != int64(len(ids)) {
		return ErrCricbuzzClaim
	}
	return nil
}

// emailTaken reports whether a player of the auction already has email.
func (s *Service) emailTaken(ctx context.Context, auctionID bson.ObjectID, email string) bool {
	n, err := s.repo.c.CountDocuments(ctx, bson.D{{Key: "auctionId", Value: auctionID}, {Key: "email", Value: email}})
	return err == nil && n > 0
}

// InsertRegistered inserts a player who signed up through the registration
// link. Call it inside the caller's transaction (which also claimed the slot).
func (s *Service) InsertRegistered(ctx context.Context, p *Player) error {
	now := mongox.Now()
	p.ID, p.Status, p.Version, p.CreatedAt, p.UpdatedAt = bson.NewObjectID(), StatusUpcoming, 1, now, now
	p.NameLower, p.Source = strings.ToLower(p.Name), SourceRegistration
	return s.insertNext(ctx, p)
}

// RecordRegistered writes the activity line for a registration.
func (s *Service) RecordRegistered(ctx context.Context, p Player) {
	s.act.Record(ctx, p.AuctionID, bson.NilObjectID, activity.TypePlayerRegistered,
		bson.M{"name": p.Name, "number": p.Number, "actorName": p.Name})
}

// BackfillEmail sets email on the user's member-players (local auctions)
// that have none, skipping auctions where another player already holds it.
// Runs on sign-in so members who joined before emails existed get theirs.
func (s *Service) BackfillEmail(ctx context.Context, userID bson.ObjectID, email string) error {
	email, ok := NormEmail(email)
	if !ok {
		return nil
	}
	cur, err := s.repo.c.Find(ctx, bson.D{{Key: "userId", Value: userID},
		{Key: "email", Value: bson.D{{Key: "$in", Value: bson.A{nil, ""}}}}},
		options.Find().SetProjection(bson.D{{Key: "auctionId", Value: 1}}).SetLimit(200))
	if err != nil {
		return err
	}
	var rows []struct {
		ID        bson.ObjectID `bson:"_id"`
		AuctionID bson.ObjectID `bson:"auctionId"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return err
	}
	for _, r := range rows {
		if s.emailTaken(ctx, r.AuctionID, email) {
			continue
		}
		if _, err := s.repo.c.UpdateOne(ctx, bson.D{{Key: "_id", Value: r.ID}},
			bson.D{{Key: "$set", Value: bson.D{{Key: "email", Value: email}}}}); err != nil && !mongox.IsDuplicateKey(err) {
			return err
		}
	}
	return nil
}
