package team

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/user"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/media"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

// AuctionReader reads the owning auction and keeps its team count.
type AuctionReader interface {
	Get(ctx context.Context, auctionID bson.ObjectID) (auction.Auction, error)
	IncCounts(ctx context.Context, auctionID bson.ObjectID, deltas map[string]int) error
	Touch(ctx context.Context, auctionID bson.ObjectID) error
}

// MemberStore reads owners and demotes owners (implemented by auction.MembersService).
type MemberStore interface {
	Owners(ctx context.Context, auctionID bson.ObjectID, teamID *bson.ObjectID) ([]auction.MemberView, error)
	DemoteTeamOwners(ctx context.Context, auctionID, teamID bson.ObjectID) error
}

// SquadReader lists a team's players (implemented by the players module).
type SquadReader interface {
	ListByTeam(ctx context.Context, auctionID, teamID bson.ObjectID) ([]PlayerSummary, error)
}

// Deps are the collaborators of the team service.
type Deps struct {
	Client   *mongo.Client
	DB       *mongo.Database
	Users    *user.Service
	Activity *activity.Repo
	Squads   SquadReader
	Media    *media.Validator
}

// Service holds team business rules.
type Service struct {
	client   *mongo.Client
	repo     *repo
	users    *user.Service
	act      *activity.Repo
	auctions AuctionReader
	members  MemberStore
	squads   SquadReader
	media    *media.Validator
	notifier LiveNotifier
}

// LiveNotifier is told when an auction's teams changed outside the live room.
type LiveNotifier interface {
	TeamsChanged(auctionID bson.ObjectID)
}

// SetNotifier sets the live-room notifier; nil restores the no-op default.
func (s *Service) SetNotifier(n LiveNotifier) { s.notifier = n }

func (s *Service) teamsChanged(auctionID bson.ObjectID) {
	if s.notifier != nil {
		s.notifier.TeamsChanged(auctionID)
	}
}

// NewService builds the team service.
func NewService(d Deps) *Service {
	if d.Client == nil || d.Users == nil || d.Activity == nil || d.Squads == nil || d.Media == nil {
		panic("team: Deps is missing a required dependency")
	}
	return &Service{client: d.Client, repo: newRepo(d.DB), users: d.Users, act: d.Activity,
		squads: d.Squads, media: d.Media}
}

// palette is the team colour list, in the order the frontend picker shows it:
// white, yellow, green, orange, red, violet, black, blue.
var palette = []string{"#f5f7fa", "#f4e76a", "#3ddc97", "#ff9f3d", "#ff4b3e", "#9b5cff", "#16181d", "#3d8bff"}

var (
	colorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	codeRe  = regexp.MustCompile(`^[A-Z0-9]{2,3}$`)
	wordRe  = regexp.MustCompile(`[A-Za-z0-9]+`)
)

func validName(n string) bool {
	c := utf8.RuneCountInString(n)
	return c >= 2 && c <= 40
}

// deriveShortCode takes the initials of the name's words ("Thunder XI" ->
// "TX"); a one-word name uses its first three characters.
func deriveShortCode(name string) string {
	words := wordRe.FindAllString(name, -1)
	var b strings.Builder
	for _, w := range words {
		if b.Len() < 3 {
			b.WriteByte(w[0])
		}
	}
	code := b.String()
	if len(code) < 2 {
		all := strings.Join(words, "")
		if len(all) > 3 {
			all = all[:3]
		}
		code = all
	}
	return strings.ToUpper(code)
}

func dupError(err error) error {
	f, msg := "name", "A team with this name already exists."
	if strings.Contains(err.Error(), "shortCode") {
		f, msg = "shortCode", "A team with this short code already exists."
	}
	return apperr.New(http.StatusConflict, apperr.AlreadyExists, msg).
		WithFields(map[string]string{f: "is already used in this auction"})
}

func wrapInternal(err error) error {
	if err == nil {
		return nil
	}
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return err
	}
	if mongox.IsDuplicateKey(err) {
		return dupError(err)
	}
	return apperr.Internal(err)
}

func (s *Service) record(ctx context.Context, auctionID, actorID bson.ObjectID, typ string, data bson.M) {
	s.act.RecordAs(ctx, s.users, auctionID, actorID, typ, data)
}

// Create adds a team to the auction with the auction's purse.
func (s *Service) Create(ctx context.Context, actorID, auctionID bson.ObjectID, in CreateInput) (Team, error) {
	fields := map[string]string{}
	name := strings.TrimSpace(in.Name)
	if !validName(name) {
		fields["name"] = "must be 2 to 40 characters"
	}
	code := strings.ToUpper(strings.TrimSpace(in.ShortCode))
	if code == "" && validName(name) {
		code = deriveShortCode(name)
	}
	if !codeRe.MatchString(code) {
		fields["shortCode"] = "must be 2 or 3 letters or digits"
	}
	if in.Color != "" && !colorRe.MatchString(in.Color) {
		fields["color"] = "must be a hex color like #1a2b3c"
	}
	if in.LogoURL != "" && !s.media.Valid(in.LogoURL) {
		fields["logoUrl"] = s.media.Message()
	}
	if len(fields) > 0 {
		return Team{}, apperr.Validation(fields)
	}

	var t Team
	err := mongox.WithTx(ctx, s.client, func(ctx context.Context) error {
		// Read the purse and team count inside the transaction so a retry or a
		// concurrent rules change cannot leave a stale total on the new team.
		a, err := s.auctions.Get(ctx, auctionID)
		if err != nil {
			return err
		}
		n, err := s.repo.count(ctx, auctionID)
		if err != nil {
			return err
		}
		color := in.Color
		if color == "" {
			color = palette[int(n)%len(palette)]
		}
		now := mongox.Now()
		t = Team{
			ID: bson.NewObjectID(), AuctionID: auctionID, Name: name, ShortCode: code, Color: color, LogoURL: in.LogoURL,
			Purse: Purse{Total: a.Rules.Purse}, Version: 1, CreatedAt: now, UpdatedAt: now,
		}
		if err := s.repo.insert(ctx, t); err != nil {
			return err
		}
		return s.auctions.IncCounts(ctx, auctionID, map[string]int{"teams": 1})
	})
	if err != nil {
		return Team{}, wrapInternal(err)
	}
	s.record(ctx, auctionID, actorID, activity.TypeTeamCreated, bson.M{"teamId": t.ID, "name": t.Name})
	s.teamsChanged(auctionID)
	return t, nil
}

// List returns the auction's teams sorted by name.
func (s *Service) List(ctx context.Context, auctionID bson.ObjectID) ([]Team, error) {
	ts, err := s.repo.list(ctx, auctionID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	return ts, nil
}

// Get returns a team with its owners and players.
func (s *Service) Get(ctx context.Context, auctionID, teamID bson.ObjectID) (TeamDetail, error) {
	t, err := s.repo.get(ctx, auctionID, teamID)
	if err != nil {
		return TeamDetail{}, err
	}
	ms, err := s.members.Owners(ctx, auctionID, &teamID)
	if err != nil {
		return TeamDetail{}, err
	}
	owners := make([]OwnerView, 0, len(ms))
	for _, m := range ms {
		owners = append(owners, OwnerView{MemberID: m.ID, UserID: m.UserID, Email: m.Email, Name: m.Name, PhotoURL: m.PhotoURL})
	}
	players, err := s.squads.ListByTeam(ctx, auctionID, teamID)
	if err != nil {
		return TeamDetail{}, apperr.Internal(err)
	}
	if players == nil {
		players = []PlayerSummary{}
	}
	return TeamDetail{Team: t, Owners: owners, Players: players}, nil
}

// Update applies the non-nil fields when in.Version is current.
func (s *Service) Update(ctx context.Context, actorID, auctionID, teamID bson.ObjectID, in UpdateInput) (Team, error) {
	fields := map[string]string{}
	set := bson.D{}
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if !validName(n) {
			fields["name"] = "must be 2 to 40 characters"
		} else {
			set = append(set, bson.E{Key: "name", Value: n})
		}
	}
	if in.ShortCode != nil {
		c := strings.ToUpper(strings.TrimSpace(*in.ShortCode))
		if !codeRe.MatchString(c) {
			fields["shortCode"] = "must be 2 or 3 letters or digits"
		} else {
			set = append(set, bson.E{Key: "shortCode", Value: c})
		}
	}
	if in.Color != nil {
		if !colorRe.MatchString(*in.Color) {
			fields["color"] = "must be a hex color like #1a2b3c"
		} else {
			set = append(set, bson.E{Key: "color", Value: *in.Color})
		}
	}
	if in.LogoURL != nil {
		if *in.LogoURL != "" && !s.media.Valid(*in.LogoURL) {
			fields["logoUrl"] = s.media.Message()
		} else {
			set = append(set, bson.E{Key: "logoUrl", Value: *in.LogoURL})
		}
	}
	if len(fields) > 0 {
		return Team{}, apperr.Validation(fields)
	}
	if len(set) == 0 {
		cur, err := s.repo.get(ctx, auctionID, teamID)
		if err != nil {
			return Team{}, err
		}
		if cur.Version != in.Version {
			return Team{}, apperr.Conflict("")
		}
		return cur, nil
	}
	t, err := s.repo.updateVersioned(ctx, auctionID, teamID, in.Version, set)
	if errors.Is(err, errVersion) {
		if _, gerr := s.repo.get(ctx, auctionID, teamID); gerr != nil {
			return Team{}, gerr
		}
		return Team{}, apperr.Conflict("")
	}
	if err != nil {
		return Team{}, wrapInternal(err)
	}
	s.record(ctx, auctionID, actorID, activity.TypeTeamUpdated, bson.M{"teamId": t.ID, "name": t.Name})
	s.teamsChanged(auctionID)
	return t, nil
}

// Delete removes an empty team; its owners become viewers.
func (s *Service) Delete(ctx context.Context, actorID, auctionID, teamID bson.ObjectID) error {
	var name string
	err := mongox.WithTx(ctx, s.client, func(ctx context.Context) error {
		t, err := s.repo.get(ctx, auctionID, teamID)
		if err != nil {
			return err
		}
		a, err := s.auctions.Get(ctx, auctionID)
		if err != nil {
			return err
		}
		if a.Status == auction.StatusLive || a.Status == auction.StatusPaused {
			return apperr.Conflict("Teams can't be deleted while the auction is live.")
		}
		// Write-conflicts with a concurrent go-live inside its transaction.
		if err := s.auctions.Touch(ctx, auctionID); err != nil {
			return err
		}
		name = t.Name
		ok, err := s.repo.deleteEmpty(ctx, auctionID, teamID)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.New(http.StatusConflict, apperr.TeamHasPlayers, "Release this team's players before deleting it.")
		}
		if err := s.members.DemoteTeamOwners(ctx, auctionID, teamID); err != nil {
			return err
		}
		return s.auctions.IncCounts(ctx, auctionID, map[string]int{"teams": -1})
	})
	if err != nil {
		return wrapInternal(err)
	}
	s.record(ctx, auctionID, actorID, activity.TypeTeamDeleted, bson.M{"teamId": teamID, "name": name})
	s.teamsChanged(auctionID)
	return nil
}

// SyncPurse sets every team's total purse (auction.TeamPurseSyncer).
func (s *Service) SyncPurse(ctx context.Context, auctionID bson.ObjectID, purse money.Cr) error {
	if err := s.repo.setTotal(ctx, auctionID, int64(purse)); err != nil {
		return apperr.Internal(err)
	}
	n, err := s.repo.countOverspent(ctx, auctionID)
	if err != nil {
		return apperr.Internal(err)
	}
	if n > 0 {
		msg := "Purse can't be lower than what a team has already spent."
		return apperr.New(http.StatusUnprocessableEntity, apperr.PurseBelowSpent, msg).
			WithFields(map[string]string{"rules.purse": msg})
	}
	return nil
}

// DeleteByAuction removes all teams of an auction (auction.Cascader).
func (s *Service) DeleteByAuction(ctx context.Context, auctionID bson.ObjectID) error {
	return s.repo.deleteByAuction(ctx, auctionID)
}

// Exists reports whether the team belongs to the auction (auction.TeamChecker).
func (s *Service) Exists(ctx context.Context, auctionID, teamID bson.ObjectID) (bool, error) {
	return s.repo.exists(ctx, auctionID, teamID)
}

// Names resolves team names (auction.TeamNames).
func (s *Service) Names(ctx context.Context, auctionID bson.ObjectID, ids []bson.ObjectID) (map[bson.ObjectID]string, error) {
	return s.repo.names(ctx, auctionID, ids)
}

// ApplySquadChange books a player into (sign +1) or out of (sign -1) a
// team's squad: spentDelta is added to purse.spent (negative on release) and
// the squad counters move by sign. The update is a single guarded $inc: a
// sale cannot overspend the purse, exceed the squad maximum or the overseas
// cap, and a release cannot drive a counter below zero. Call it with the
// caller's transaction context.
func (s *Service) ApplySquadChange(ctx context.Context, auctionID, teamID bson.ObjectID, spentDelta money.Cr, role cricket.Role, overseas bool, sign int) error {
	if sign != 1 && sign != -1 {
		return apperr.Internal(errors.New("squad change sign must be 1 or -1"))
	}
	if (sign > 0 && spentDelta < 0) || (sign < 0 && spentDelta > 0) {
		return apperr.Internal(errors.New("squad change sign and spentDelta disagree"))
	}
	a, err := s.auctions.Get(ctx, auctionID)
	if err != nil {
		return err
	}
	filter := bson.D{{Key: "_id", Value: teamID}, {Key: "auctionId", Value: auctionID}}
	if sign > 0 {
		filter = append(filter,
			bson.E{Key: "squad.count", Value: bson.D{{Key: "$lt", Value: a.Rules.SquadMax}}},
			bson.E{Key: "$expr", Value: bson.D{{Key: "$gte", Value: bson.A{
				bson.D{{Key: "$subtract", Value: bson.A{"$purse.total", "$purse.spent"}}}, int64(spentDelta)}}}},
		)
		if overseas {
			filter = append(filter, bson.E{Key: "squad.overseas", Value: bson.D{{Key: "$lt", Value: a.Rules.OverseasMax}}})
		}
	} else {
		filter = append(filter,
			bson.E{Key: "squad.count", Value: bson.D{{Key: "$gte", Value: 1}}},
			bson.E{Key: "$expr", Value: bson.D{{Key: "$gte", Value: bson.A{"$purse.spent", int64(-spentDelta)}}}},
		)
		if f := role.SquadField(); f != "" {
			filter = append(filter, bson.E{Key: "squad." + f, Value: bson.D{{Key: "$gte", Value: 1}}})
		}
		if overseas {
			filter = append(filter, bson.E{Key: "squad.overseas", Value: bson.D{{Key: "$gte", Value: 1}}})
		}
	}
	inc := SquadInc(role, overseas, sign)
	inc["purse.spent"] = int64(spentDelta)
	ok, err := s.repo.guardedInc(ctx, filter, inc)
	if err != nil {
		return apperr.Internal(err)
	}
	if ok {
		return nil
	}
	t, err := s.repo.get(ctx, auctionID, teamID)
	if err != nil {
		return err
	}
	if sign > 0 {
		switch {
		case t.Purse.Total-t.Purse.Spent < spentDelta:
			return apperr.New(http.StatusUnprocessableEntity, apperr.PurseExceeded, "Not enough purse left for this team.")
		case t.Squad.Count >= a.Rules.SquadMax:
			return apperr.New(http.StatusUnprocessableEntity, apperr.SquadFull, "This team's squad is full.")
		case overseas && t.Squad.Overseas >= a.Rules.OverseasMax:
			return apperr.New(http.StatusUnprocessableEntity, apperr.OverseasLimit, "This team has reached its overseas player limit.")
		default:
			return apperr.Conflict("Team changed, try again.")
		}
	}
	return apperr.Conflict("This team's squad counters do not allow releasing that player.")
}

// Bind supplies the auction collaborators. They are built from the same
// wiring step that needs this service, so they arrive after NewService.
func (s *Service) Bind(a AuctionReader, m MemberStore) {
	s.auctions, s.members = a, m
}
