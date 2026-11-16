package auction

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/user"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

// Consumer-declared dependencies, implemented by later modules.

// TeamPurseSyncer rewrites every team's total purse when the auction purse changes.
type TeamPurseSyncer interface {
	SyncPurse(ctx context.Context, auctionID bson.ObjectID, purse money.Cr) error
}

// MemberPlayerEnsurer idempotently creates the player linked to a member of a local auction.
type MemberPlayerEnsurer interface {
	EnsureForMember(ctx context.Context, auctionID bson.ObjectID, u user.User) error
}

// Cascader deletes everything an auction owns in another module.
type Cascader interface {
	DeleteByAuction(ctx context.Context, auctionID bson.ObjectID) error
}

// TeamChecker reports whether a team exists in an auction.
type TeamChecker interface {
	Exists(ctx context.Context, auctionID, teamID bson.ObjectID) (bool, error)
}

// TeamNames resolves team display names with one query.
type TeamNames interface {
	Names(ctx context.Context, auctionID bson.ObjectID, ids []bson.ObjectID) (map[bson.ObjectID]string, error)
}

// Deps are the collaborators of the auction module. Nil cross-module
// interfaces fall back to no-ops until their modules exist.
type Deps struct {
	Client   *mongo.Client
	DB       *mongo.Database
	Users    *user.Service
	Activity *activity.Repo

	PurseSyncer TeamPurseSyncer
	Ensurer     MemberPlayerEnsurer
	Cascader    Cascader
	Teams       TeamChecker
	TeamNames   TeamNames
}

func isDup(err error) bool { return mongox.IsDuplicateKey(err) }

// Service holds auction business rules.
type Service struct {
	client  *mongo.Client
	repo    *repo
	members *membersRepo
	users   *user.Service
	act     *activity.Repo
	syncer  TeamPurseSyncer
	ensurer MemberPlayerEnsurer
	cascade Cascader
}

func newService(d Deps, r *repo, m *membersRepo) *Service {
	s := &Service{client: d.Client, repo: r, members: m, users: d.Users, act: d.Activity,
		syncer: d.PurseSyncer, ensurer: d.Ensurer, cascade: d.Cascader}
	if s.syncer == nil {
		s.syncer = noop{}
	}
	if s.ensurer == nil {
		s.ensurer = noop{}
	}
	if s.cascade == nil {
		s.cascade = noop{}
	}
	return s
}

// noop satisfies every consumer interface until Tasks 9-10 provide the real ones.
type noop struct{}

func (noop) SyncPurse(context.Context, bson.ObjectID, money.Cr) error           { return nil }
func (noop) EnsureForMember(context.Context, bson.ObjectID, user.User) error    { return nil }
func (noop) DeleteByAuction(context.Context, bson.ObjectID) error               { return nil }
func (noop) Exists(context.Context, bson.ObjectID, bson.ObjectID) (bool, error) { return true, nil }
func (noop) Names(context.Context, bson.ObjectID, []bson.ObjectID) (map[bson.ObjectID]string, error) {
	return map[bson.ObjectID]string{}, nil
}

// record writes an activity entry (best-effort), naming the actor.
func record(ctx context.Context, act *activity.Repo, users *user.Service, auctionID, actorID bson.ObjectID, typ string, data bson.M) {
	if act == nil {
		return
	}
	if data == nil {
		data = bson.M{}
	}
	if u, err := users.Get(ctx, actorID); err == nil && u.Name != "" {
		data["actorName"] = u.Name
	}
	act.Record(ctx, auctionID, actorID, typ, data)
}

func (s *Service) record(ctx context.Context, auctionID, actorID bson.ObjectID, typ string, data bson.M) {
	record(ctx, s.act, s.users, auctionID, actorID, typ, data)
}

func (s *Service) validImageURL(raw string) bool {
	if len(raw) > 500 {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

func validName(name string) bool {
	n := utf8.RuneCountInString(name)
	return n >= 2 && n <= 60
}

// Create makes a draft auction with the caller as its admin.
func (s *Service) Create(ctx context.Context, userID bson.ObjectID, in CreateInput) (Auction, error) {
	fields := map[string]string{}
	name := strings.TrimSpace(in.Name)
	if !validName(name) {
		fields["name"] = "must be 2 to 60 characters"
	}
	if in.Kind != KindFantasy && in.Kind != KindLocal {
		fields["kind"] = "must be one of: fantasy, local"
	}
	if in.ImageURL != "" && !s.validImageURL(in.ImageURL) {
		fields["imageUrl"] = "must be an https URL"
	}
	rules := DefaultRules()
	if in.Rules != nil {
		rules = *in.Rules
	}
	mergeFields(fields, ValidateRules(rules))
	if len(fields) > 0 {
		return Auction{}, apperr.Validation(fields)
	}

	u, err := s.users.Get(ctx, userID)
	if err != nil {
		return Auction{}, err
	}

	now := mongox.Now()
	var a Auction
	for attempt := 0; attempt < 5; attempt++ {
		a = Auction{
			ID: bson.NewObjectID(), Name: name, ImageURL: in.ImageURL, Code: GenerateCode(name),
			Kind: in.Kind, Status: StatusDraft, ScheduledAt: in.ScheduledAt, CreatedBy: userID,
			Rules: rules, Version: 1, CreatedAt: now, UpdatedAt: now,
		}
		admin := Member{
			ID: bson.NewObjectID(), AuctionID: a.ID, UserID: &userID, Email: u.Email,
			Role: RoleAdmin, JoinedAt: now, InvitedBy: userID,
		}
		err = mongox.WithTx(ctx, s.client, func(ctx context.Context) error {
			if err := s.repo.insert(ctx, a); err != nil {
				return err
			}
			return s.members.insert(ctx, admin)
		})
		if err == nil {
			s.record(ctx, a.ID, userID, activity.TypeAuctionCreated, bson.M{"name": a.Name, "kind": a.Kind})
			return a, nil
		}
		if !isDup(err) {
			return Auction{}, apperr.Internal(err)
		}
	}
	return Auction{}, apperr.Internal(errors.New("could not allocate a unique auction code"))
}

// Get returns one auction.
func (s *Service) Get(ctx context.Context, auctionID bson.ObjectID) (Auction, error) {
	return s.repo.get(ctx, auctionID)
}

// Update applies the non-nil fields of in when in.Version is current.
func (s *Service) Update(ctx context.Context, actorID, auctionID bson.ObjectID, in UpdateInput) (Auction, error) {
	fields := map[string]string{}
	set := bson.D{}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if !validName(name) {
			fields["name"] = "must be 2 to 60 characters"
		} else {
			set = append(set, bson.E{Key: "name", Value: name})
		}
	}
	if in.ImageURL != nil {
		if *in.ImageURL != "" && !s.validImageURL(*in.ImageURL) {
			fields["imageUrl"] = "must be an https URL"
		} else {
			set = append(set, bson.E{Key: "imageUrl", Value: *in.ImageURL})
		}
	}
	if in.ScheduledAt != nil {
		set = append(set, bson.E{Key: "scheduledAt", Value: *in.ScheduledAt})
	}
	if len(fields) > 0 {
		return Auction{}, apperr.Validation(fields)
	}

	var out Auction
	wrote := false
	err := mongox.WithTx(ctx, s.client, func(ctx context.Context) error {
		cur, err := s.repo.get(ctx, auctionID)
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return apperr.Conflict("")
		}
		upd := append(bson.D{}, set...)
		purseChanged := false
		if in.Rules != nil && !rulesEqual(*in.Rules, cur.Rules) {
			if cur.WentLiveAt != nil {
				return apperr.New(http.StatusUnprocessableEntity, apperr.RulesLocked,
					"Rules are locked once the auction has gone live.")
			}
			if err := ValidateRules(*in.Rules); err != nil {
				return err
			}
			upd = append(upd, bson.E{Key: "rules", Value: *in.Rules})
			purseChanged = in.Rules.Purse != cur.Rules.Purse
		}
		if len(upd) == 0 {
			out = cur
			return nil
		}
		wrote = true
		out, err = s.repo.updateVersioned(ctx, auctionID, in.Version, upd)
		if errors.Is(err, errVersion) {
			return apperr.Conflict("")
		}
		if err != nil {
			return err
		}
		if purseChanged {
			return s.syncer.SyncPurse(ctx, auctionID, in.Rules.Purse)
		}
		return nil
	})
	if err != nil {
		return Auction{}, wrapInternal(err)
	}
	if wrote {
		s.record(ctx, auctionID, actorID, activity.TypeAuctionUpdated, nil)
	}
	return out, nil
}

// Delete removes a draft auction and everything it owns.
func (s *Service) Delete(ctx context.Context, actorID, auctionID bson.ObjectID) error {
	err := mongox.WithTx(ctx, s.client, func(ctx context.Context) error {
		ok, err := s.repo.deleteDraft(ctx, auctionID)
		if err != nil {
			return err
		}
		if !ok {
			if _, err := s.repo.get(ctx, auctionID); err != nil {
				return err
			}
			return apperr.Conflict("Only draft auctions can be deleted.")
		}
		if err := s.members.deleteByAuction(ctx, auctionID); err != nil {
			return err
		}
		return s.cascade.DeleteByAuction(ctx, auctionID)
	})
	return wrapInternal(err)
}

// Join adds the caller as a viewer of the auction with that code. Joining
// again returns the existing membership.
func (s *Service) Join(ctx context.Context, userID bson.ObjectID, code string) (Auction, Member, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	a, err := s.repo.getByCode(ctx, code)
	if err != nil {
		return Auction{}, Member{}, err
	}
	if m, err := s.members.getByUser(ctx, a.ID, userID); err == nil {
		return a, m, nil
	} else if apperr.As(err).Code != apperr.NotFoundCode {
		return Auction{}, Member{}, err
	}
	u, err := s.users.Get(ctx, userID)
	if err != nil {
		return Auction{}, Member{}, err
	}

	var m Member
	err = mongox.WithTx(ctx, s.client, func(ctx context.Context) error {
		bound, ok, err := s.members.bindInvite(ctx, a.ID, userID, u.Email)
		if err != nil {
			return err
		}
		if ok {
			m = bound
		} else {
			m = Member{
				ID: bson.NewObjectID(), AuctionID: a.ID, UserID: &userID, Email: u.Email,
				Role: RoleViewer, JoinedAt: mongox.Now(), InvitedBy: userID,
			}
			if err := s.members.insert(ctx, m); err != nil {
				return err
			}
		}
		if a.Kind == KindLocal {
			return s.ensurer.EnsureForMember(ctx, a.ID, u)
		}
		return nil
	})
	if isDup(err) {
		// A parallel join won the race; both callers get the same member.
		existing, rerr := s.members.getByUser(ctx, a.ID, userID)
		if rerr != nil {
			return Auction{}, Member{}, rerr
		}
		return a, existing, nil
	}
	if err != nil {
		return Auction{}, Member{}, wrapInternal(err)
	}
	s.record(ctx, a.ID, userID, activity.TypeMemberJoined, bson.M{"email": u.Email})
	return a, m, nil
}

// ListMine returns the caller's auctions, most recently joined first.
func (s *Service) ListMine(ctx context.Context, userID bson.ObjectID) ([]MyAuction, error) {
	ms, err := s.members.listByUser(ctx, userID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	out := make([]MyAuction, 0, len(ms))
	if len(ms) == 0 {
		return out, nil
	}
	ids := make([]bson.ObjectID, len(ms))
	for i, m := range ms {
		ids[i] = m.AuctionID
	}
	byID, err := s.repo.listCards(ctx, ids)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	for _, m := range ms {
		a, ok := byID[m.AuctionID]
		if !ok {
			continue
		}
		out = append(out, MyAuction{
			ID: a.ID, Name: a.Name, ImageURL: a.ImageURL, Code: a.Code, Kind: a.Kind,
			Status: a.Status, ScheduledAt: a.ScheduledAt, Counts: a.Counts, Role: m.Role, TeamID: m.TeamID,
		})
	}
	return out, nil
}

// OnSignIn binds pending email invites to the user (auth.SignInHook).
func (s *Service) OnSignIn(ctx context.Context, userID bson.ObjectID, email string) error {
	bound, err := s.members.bindAllInvites(ctx, userID, strings.ToLower(email))
	if err != nil {
		return err
	}
	if len(bound) == 0 {
		return nil
	}
	u, err := s.users.Get(ctx, userID)
	if err != nil {
		return err
	}
	auctions, err := s.repo.listCards(ctx, bound)
	if err != nil {
		return err
	}
	for id, a := range auctions {
		if a.Kind == KindLocal {
			if err := s.ensurer.EnsureForMember(ctx, id, u); err != nil {
				logx.From(ctx).Error("ensure player for invited member failed", zap.Error(err))
			}
		}
	}
	return nil
}

// IncCounts adds deltas to the denormalised counts. Keys: players, teams,
// sold, unsold. Call it with the caller's transaction context.
func (s *Service) IncCounts(ctx context.Context, auctionID bson.ObjectID, deltas map[string]int) error {
	inc := bson.D{}
	for _, k := range []string{"players", "teams", "sold", "unsold"} {
		if d := deltas[k]; d != 0 {
			inc = append(inc, bson.E{Key: "counts." + k, Value: d})
		}
	}
	for k := range deltas {
		switch k {
		case "players", "teams", "sold", "unsold":
		default:
			return apperr.Internal(errors.New("unknown count key " + k))
		}
	}
	if len(inc) == 0 {
		return nil
	}
	return s.repo.incCounts(ctx, auctionID, inc)
}

func mergeFields(dst map[string]string, err error) {
	if err == nil {
		return
	}
	if ae := apperr.As(err); ae.Fields != nil {
		for k, v := range ae.Fields {
			dst[k] = v
		}
	}
}

// wrapInternal keeps *apperr.Error values and wraps anything else as Internal.
func wrapInternal(err error) error {
	if err == nil {
		return nil
	}
	return apperr.As(err)
}
