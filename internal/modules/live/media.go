package live

import (
	"context"
	"errors"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/livekit"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
)

// MediaTokenTTL is how long a LiveKit participant token lives.
const MediaTokenTTL = time.Hour

// Media events.
const (
	EvMediaState = "media.state"
	EvMediaMuted = "media.muted"
)

// MediaNotifier pushes a notice into the auction's room (implemented by realtime.Hub).
type MediaNotifier interface {
	Notify(ctx context.Context, auctionID bson.ObjectID, n realtime.Notice)
}

// MediaDeps are the collaborators of the MediaService. All are required; a
// LiveKit client with no projects makes every call MEDIA_UNAVAILABLE.
type MediaDeps struct {
	DB       *mongo.Database
	LiveKit  *livekit.Client
	Users    UserGetter
	Notifier MediaNotifier
	Log      *zap.Logger
}

// MediaService mints LiveKit tokens and runs the admin call controls. It is
// used from REST handlers only, so LiveKit HTTP never blocks a room actor.
type MediaService struct {
	repo  *repo
	lk    *livekit.Client
	users UserGetter
	note  MediaNotifier
	log   *zap.Logger
}

// NewMediaService builds the service.
func NewMediaService(d MediaDeps) *MediaService {
	if d.DB == nil || d.Users == nil || d.Notifier == nil || d.Log == nil {
		panic("live: MediaDeps is missing a required dependency")
	}
	return &MediaService{repo: newRepo(d.DB), lk: d.LiveKit, users: d.Users, note: d.Notifier, log: d.Log}
}

var errMediaUnavailable = apperr.New(http.StatusServiceUnavailable, apperr.MediaUnavailable,
	"Audio and video aren't available right now.")

// MediaToken is the reply of POST /live/media-token.
type MediaToken struct {
	URL        string    `json:"url"`
	Token      string    `json:"token"`
	Project    string    `json:"project"`
	Identity   string    `json:"identity"`
	ExpiresAt  time.Time `json:"expiresAt"`
	MicsLocked bool      `json:"micsLocked"`
}

// MediaView is the call state as clients see it (also the media.state event).
type MediaView struct {
	Project    string `json:"project"`
	MicsLocked bool   `json:"micsLocked"`
}

// MicsResult is the reply of POST /live/media/mics.
type MicsResult struct {
	MediaView
	Updated int `json:"updated"`
}

// MutedBy names the admin who muted everyone.
type MutedBy struct {
	UserID bson.ObjectID `json:"userId"`
	Name   string        `json:"name"`
}

// mutedData is the media.muted event.
type mutedData struct {
	By    MutedBy `json:"by"`
	Count int     `json:"count"`
}

func view(m MediaState) MediaView { return MediaView{Project: m.Project, MicsLocked: m.MicsLocked} }

// current reads the auction's media state.
func (s *MediaService) current(ctx context.Context, auctionID bson.ObjectID) (MediaState, error) {
	m, err := s.repo.mediaState(ctx, auctionID)
	if err != nil {
		return MediaState{}, apperr.Internal(err)
	}
	return m, nil
}

// activeProject is the project calls of m go to. A stored project whose keys
// were removed from the config falls back to the primary.
func (s *MediaService) activeProject(m MediaState) string {
	if s.lk.Has(m.Project) {
		return m.Project
	}
	return ProjectPrimary
}

// Token mints a LiveKit token for the member. failedProject reports that the
// caller could not connect to that project: when it is the auction's current
// project and that is the primary, the auction moves to the fallback (if
// configured) and every client is told through media.state. It never moves
// back on its own.
func (s *MediaService) Token(ctx context.Context, m auction.Member, userID bson.ObjectID, failedProject string) (MediaToken, error) {
	if !s.lk.Has(ProjectPrimary) {
		return MediaToken{}, errMediaUnavailable
	}
	var (
		st   MediaState
		name string
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { st, err = s.current(gctx, m.AuctionID); return err })
	g.Go(func() error {
		u, err := s.users.Get(gctx, userID)
		name = u.Name
		return err
	})
	if err := g.Wait(); err != nil {
		return MediaToken{}, err
	}

	if failedProject == ProjectPrimary && s.activeProject(st) == ProjectPrimary && s.lk.Has(ProjectFallback) {
		next, err := s.repo.updateMedia(ctx, m.AuctionID,
			bson.E{Key: "project", Value: ProjectFallback}, bson.E{Key: "micsLocked", Value: false})
		if err != nil {
			return MediaToken{}, apperr.Internal(err)
		}
		st = next
		s.note.Notify(ctx, m.AuctionID, realtime.Notice{Kind: realtime.NoticeMedia})
		s.log.Warn("livekit failover", zap.String("auctionId", m.AuctionID.Hex()),
			zap.String("userId", userID.Hex()), zap.String("from", ProjectPrimary), zap.String("to", ProjectFallback))
	}

	project := s.activeProject(st)
	admin := m.Role == auction.RoleAdmin
	identity := userID.Hex()
	tok, url, exp, err := s.lk.Token(project, m.AuctionID.Hex(), identity, name, admin, admin || !st.MicsLocked, MediaTokenTTL)
	if errors.Is(err, livekit.ErrNotConfigured) {
		return MediaToken{}, errMediaUnavailable
	}
	if err != nil {
		return MediaToken{}, err
	}
	return MediaToken{URL: url, Token: tok, Project: project, Identity: identity, ExpiresAt: exp, MicsLocked: st.MicsLocked}, nil
}

// MuteAll mutes every non-admin microphone in the auction's call and tells
// the room (media.muted). It returns how many tracks were muted.
func (s *MediaService) MuteAll(ctx context.Context, auctionID, by bson.ObjectID) (int, error) {
	if !s.lk.Has(ProjectPrimary) {
		return 0, errMediaUnavailable
	}
	st, err := s.current(ctx, auctionID)
	if err != nil {
		return 0, err
	}
	var (
		n    int
		name string
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { n, err = s.lk.MuteMics(gctx, s.activeProject(st), auctionID.Hex()); return err })
	g.Go(func() error {
		u, err := s.users.Get(gctx, by)
		name = u.Name
		return err
	})
	if err := g.Wait(); err != nil {
		return 0, err
	}
	s.note.Notify(ctx, auctionID, realtime.Notice{Kind: realtime.NoticeMuted,
		Data: mutedData{By: MutedBy{UserID: by, Name: name}, Count: n}})
	return n, nil
}

// SetMics locks or unlocks non-admin microphones: the state is stored and
// broadcast first (new tokens follow it), then the permission of everyone
// already in the call is updated.
func (s *MediaService) SetMics(ctx context.Context, auctionID bson.ObjectID, locked bool) (MicsResult, error) {
	if !s.lk.Has(ProjectPrimary) {
		return MicsResult{}, errMediaUnavailable
	}
	st, err := s.repo.updateMedia(ctx, auctionID,
		bson.E{Key: "micsLocked", Value: locked}, bson.E{Key: "project", Value: ProjectPrimary})
	if err != nil {
		return MicsResult{}, apperr.Internal(err)
	}
	s.note.Notify(ctx, auctionID, realtime.Notice{Kind: realtime.NoticeMedia})
	n, err := s.lk.SetMicPermission(ctx, s.activeProject(st), auctionID.Hex(), !locked)
	if err != nil {
		return MicsResult{}, err
	}
	return MicsResult{MediaView: view(st), Updated: n}, nil
}

// SetProject moves the auction's call to a configured project; clients in
// the call reconnect on media.state.
func (s *MediaService) SetProject(ctx context.Context, auctionID bson.ObjectID, project string) (MediaView, error) {
	if !s.lk.Has(project) {
		return MediaView{}, apperr.Validation(map[string]string{"project": "is not configured"})
	}
	st, err := s.repo.updateMedia(ctx, auctionID,
		bson.E{Key: "project", Value: project}, bson.E{Key: "micsLocked", Value: false})
	if err != nil {
		return MediaView{}, apperr.Internal(err)
	}
	s.note.Notify(ctx, auctionID, realtime.Notice{Kind: realtime.NoticeMedia})
	return view(st), nil
}
