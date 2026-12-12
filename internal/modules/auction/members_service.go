package auction

import (
	"context"
	"net/http"
	"net/url"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/user"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/logx"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mail"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
)

const lastAdminMsg = "An auction needs at least one admin."

// MembersService manages who belongs to an auction and in what role.
type MembersService struct {
	client    *mongo.Client
	auctions  *repo
	members   *membersRepo
	users     *user.Service
	act       *activity.Repo
	teams     TeamChecker
	teamNames TeamNames
	ensurer   MemberPlayerEnsurer
	notifier  MemberNotifier
	mailer    mail.Mailer
	appURL    string
}

// MemberNotifier is told when a member's role or team changed or they were
// removed, so a running live room can re-authorize their sockets.
type MemberNotifier interface {
	MemberChanged(auctionID, userID bson.ObjectID)
}

// SetNotifier sets the live-room notifier; nil restores the no-op default.
func (s *MembersService) SetNotifier(n MemberNotifier) { s.notifier = n }

func (s *MembersService) notify(auctionID bson.ObjectID, m Member) {
	if s.notifier != nil && m.UserID != nil {
		s.notifier.MemberChanged(auctionID, *m.UserID)
	}
}

func newMembersService(d Deps, a *repo, m *membersRepo) *MembersService {
	if d.Client == nil || d.Users == nil || d.Activity == nil || d.Teams == nil || d.TeamNames == nil || d.Ensurer == nil {
		panic("auction: Deps is missing a required dependency")
	}
	return &MembersService{client: d.Client, auctions: a, members: m, users: d.Users, act: d.Activity,
		teams: d.Teams, teamNames: d.TeamNames, ensurer: d.Ensurer, mailer: d.Mailer, appURL: d.AppURL}
}

// GetMember returns the caller's membership (404 "Auction not found." when absent).
func (s *MembersService) GetMember(ctx context.Context, auctionID, userID bson.ObjectID) (Member, error) {
	m, err := s.members.getByUser(ctx, auctionID, userID)
	if err != nil {
		if apperr.As(err).Code == apperr.NotFoundCode {
			return Member{}, apperr.NotFound("auction")
		}
		return Member{}, err
	}
	return m, nil
}

// List returns the members with display names; users and teams are fetched
// with one $in query each.
func (s *MembersService) List(ctx context.Context, auctionID bson.ObjectID) ([]MemberView, error) {
	ms, err := s.members.list(ctx, auctionID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	var userIDs, teamIDs []bson.ObjectID
	for _, m := range ms {
		if m.UserID != nil {
			userIDs = append(userIDs, *m.UserID)
		}
		if m.TeamID != nil {
			teamIDs = append(teamIDs, *m.TeamID)
		}
	}
	us, err := s.users.GetMany(ctx, userIDs)
	if err != nil {
		return nil, err
	}
	names := map[bson.ObjectID]string{}
	if len(teamIDs) > 0 {
		if names, err = s.teamNames.Names(ctx, auctionID, teamIDs); err != nil {
			return nil, apperr.Internal(err)
		}
	}
	out := make([]MemberView, 0, len(ms))
	for _, m := range ms {
		v := MemberView{Member: m}
		if m.UserID != nil {
			if u, ok := us[*m.UserID]; ok {
				v.Name, v.PhotoURL = u.Name, u.PhotoURL
			}
		}
		if m.TeamID != nil {
			v.TeamName = names[*m.TeamID]
		}
		out = append(out, v)
	}
	return out, nil
}

// Owners returns the owner members of one team, or of every team when teamID
// is nil. Only the matching users are fetched.
func (s *MembersService) Owners(ctx context.Context, auctionID bson.ObjectID, teamID *bson.ObjectID) ([]MemberView, error) {
	ms, err := s.members.listOwners(ctx, auctionID, teamID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	ids := make([]bson.ObjectID, 0, len(ms))
	for _, m := range ms {
		if m.UserID != nil {
			ids = append(ids, *m.UserID)
		}
	}
	us, err := s.users.GetMany(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]MemberView, 0, len(ms))
	for _, m := range ms {
		v := MemberView{Member: m}
		if m.UserID != nil {
			if u, ok := us[*m.UserID]; ok {
				v.Name, v.PhotoURL = u.Name, u.PhotoURL
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// checkTeam parses a team id and confirms it exists in the auction.
func (s *MembersService) checkTeam(ctx context.Context, auctionID bson.ObjectID, raw string) (bson.ObjectID, error) {
	id, err := bson.ObjectIDFromHex(raw)
	if err != nil {
		return bson.ObjectID{}, apperr.Validation(map[string]string{"teamId": "is not a valid id"})
	}
	ok, err := s.teams.Exists(ctx, auctionID, id)
	if err != nil {
		return bson.ObjectID{}, apperr.Internal(err)
	}
	if !ok {
		return bson.ObjectID{}, apperr.Validation(map[string]string{"teamId": "team not found in this auction"})
	}
	return id, nil
}

// Invite adds a member by email. A known user is linked immediately; an
// unknown email stays pending until that person signs in.
func (s *MembersService) Invite(ctx context.Context, actorID, auctionID bson.ObjectID, in InviteInput) (Member, error) {
	email, err := user.NormalizeEmail(in.Email)
	if err != nil {
		return Member{}, apperr.Validation(map[string]string{"email": "must be a valid email"})
	}
	if !in.Role.Valid() {
		return Member{}, apperr.Validation(map[string]string{"role": "must be one of: admin, owner, viewer"})
	}
	rawTeam := ""
	if in.TeamID != nil {
		rawTeam = *in.TeamID
	}
	if in.Role == RoleOwner && rawTeam == "" {
		return Member{}, apperr.Validation(map[string]string{"teamId": "is required for an owner"})
	}
	if in.Role != RoleOwner && rawTeam != "" {
		return Member{}, apperr.Validation(map[string]string{"teamId": "only owners have a team"})
	}

	existing, found, err := s.users.FindByEmail(ctx, email)
	if err != nil {
		return Member{}, err
	}
	var auctionName string
	m := Member{
		ID: bson.NewObjectID(), AuctionID: auctionID, Email: email, Role: in.Role,
		JoinedAt: mongox.Now(), InvitedBy: actorID,
	}
	if found {
		uid := existing.ID
		m.UserID = &uid
	}
	err = mongox.WithTx(ctx, s.client, func(ctx context.Context) error {
		// Touching the auction first serialises this invite against team
		// deletion (which also touches it) and fails when the auction is gone.
		if err := s.auctions.touch(ctx, auctionID); err != nil {
			return err
		}
		a, err := s.auctions.get(ctx, auctionID)
		if err != nil {
			return err
		}
		auctionName = a.Name
		if in.Role == RoleOwner {
			id, err := s.checkTeam(ctx, auctionID, rawTeam)
			if err != nil {
				return err
			}
			m.TeamID = &id
		}
		if err := s.members.insert(ctx, m); err != nil {
			return err
		}
		if found && a.Kind == KindLocal {
			return s.ensurer.EnsureForMember(ctx, auctionID, existing)
		}
		return nil
	})
	if isDup(err) {
		return Member{}, apperr.New(http.StatusConflict, apperr.AlreadyExists, "That person is already in this auction.")
	}
	if err != nil {
		return Member{}, wrapInternal(err)
	}
	s.act.RecordAs(ctx, s.users, auctionID, actorID, activity.TypeMemberInvited, bson.M{"email": email, "role": string(in.Role)})
	s.sendInvite(ctx, actorID, auctionName, m)
	return m, nil
}

// sendInvite emails the invitee in the background. The invite already
// stands, so a mail failure is only logged.
func (s *MembersService) sendInvite(ctx context.Context, actorID bson.ObjectID, auctionName string, m Member) {
	if s.mailer == nil || s.appURL == "" {
		return
	}
	inv := mail.Invite{Auction: auctionName, Role: string(m.Role)}
	if u, err := s.users.Get(ctx, actorID); err == nil {
		inv.Inviter = u.Name
	}
	if m.TeamID != nil {
		if names, err := s.teamNames.Names(ctx, m.AuctionID, []bson.ObjectID{*m.TeamID}); err == nil {
			inv.Team = names[*m.TeamID]
		}
	}
	q := url.Values{"email": {m.Email}, "next": {"/a/" + m.AuctionID.Hex()}}
	inv.Link = s.appURL + "/signin?" + q.Encode()
	msg := mail.InviteMessage(m.Email, inv)
	l := logx.From(ctx)
	go func() {
		mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mail.SendTimeout)
		defer cancel()
		if err := s.mailer.Send(mctx, msg); err != nil {
			l.Warn("invite email failed", logx.Email("to", m.Email), zap.Error(err))
			return
		}
		l.Info("invite email sent", logx.Email("to", m.Email))
	}()
}

// Update changes a member's role and/or team.
func (s *MembersService) Update(ctx context.Context, actorID, auctionID, memberID bson.ObjectID, in UpdateMemberInput) (Member, error) {
	if in.Role != nil && !in.Role.Valid() {
		return Member{}, apperr.Validation(map[string]string{"role": "must be one of: admin, owner, viewer"})
	}
	var out Member
	var oldRole Role
	err := mongox.WithTx(ctx, s.client, func(ctx context.Context) error {
		// Touching the auction serialises concurrent membership changes so the
		// last-admin check cannot be raced by two transactions.
		if err := s.auctions.touch(ctx, auctionID); err != nil {
			return err
		}
		cur, err := s.members.getByID(ctx, auctionID, memberID)
		if err != nil {
			return err
		}
		oldRole = cur.Role
		newRole := cur.Role
		if in.Role != nil {
			newRole = *in.Role
		}
		set := bson.D{}
		unset := bson.D{}
		switch {
		case newRole == RoleOwner:
			var raw string
			switch {
			case in.TeamID != nil:
				raw = *in.TeamID
			case cur.TeamID != nil:
				raw = cur.TeamID.Hex()
			}
			if raw == "" {
				return apperr.Validation(map[string]string{"teamId": "is required for an owner"})
			}
			tid, err := s.checkTeam(ctx, auctionID, raw)
			if err != nil {
				return err
			}
			set = append(set, bson.E{Key: "teamId", Value: tid})
		default:
			if in.TeamID != nil && *in.TeamID != "" {
				return apperr.Validation(map[string]string{"teamId": "only owners have a team"})
			}
			unset = append(unset, bson.E{Key: "teamId", Value: ""})
		}
		if cur.Role == RoleAdmin && newRole != RoleAdmin {
			n, err := s.members.countAdmins(ctx, auctionID)
			if err != nil {
				return err
			}
			if n <= 1 {
				return apperr.New(http.StatusUnprocessableEntity, apperr.LastAdmin, lastAdminMsg)
			}
		}
		set = append(set, bson.E{Key: "role", Value: newRole})
		upd := bson.D{{Key: "$set", Value: set}}
		if len(unset) > 0 {
			upd = append(upd, bson.E{Key: "$unset", Value: unset})
		}
		out, err = s.members.update(ctx, auctionID, memberID, upd)
		return err
	})
	if err != nil {
		return Member{}, wrapInternal(err)
	}
	if oldRole != out.Role {
		s.act.RecordAs(ctx, s.users, auctionID, actorID, activity.TypeMemberRoleChanged,
			bson.M{"email": out.Email, "from": string(oldRole), "to": string(out.Role)})
	}
	s.notify(auctionID, out)
	return out, nil
}

// Remove deletes a member.
func (s *MembersService) Remove(ctx context.Context, actorID, auctionID, memberID bson.ObjectID) error {
	var removed Member
	err := mongox.WithTx(ctx, s.client, func(ctx context.Context) error {
		if err := s.auctions.touch(ctx, auctionID); err != nil {
			return err
		}
		cur, err := s.members.getByID(ctx, auctionID, memberID)
		if err != nil {
			return err
		}
		if cur.Role == RoleAdmin {
			n, err := s.members.countAdmins(ctx, auctionID)
			if err != nil {
				return err
			}
			if n <= 1 {
				return apperr.New(http.StatusUnprocessableEntity, apperr.LastAdmin, lastAdminMsg)
			}
		}
		removed = cur
		return s.members.delete(ctx, auctionID, memberID)
	})
	if err != nil {
		return wrapInternal(err)
	}
	s.act.RecordAs(ctx, s.users, auctionID, actorID, activity.TypeMemberRemoved, bson.M{"email": removed.Email})
	s.notify(auctionID, removed)
	return nil
}

// DemoteTeamOwners turns every owner of the team into a viewer. It uses the
// caller's context so it joins the caller's transaction (team deletion).
func (s *MembersService) DemoteTeamOwners(ctx context.Context, auctionID, teamID bson.ObjectID) error {
	return s.members.demoteTeamOwners(ctx, auctionID, teamID)
}
