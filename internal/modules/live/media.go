package live

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/livekit"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
)

// MediaTokenTTL is how long a LiveKit participant token lives. It is short
// because a token carries the mics-lock state it was minted under: clients
// fetch a fresh one on every (re)connect and on media.state.
const MediaTokenTTL = 15 * time.Minute

const (
	// pingFresh is how long a primary health check answers failover reports.
	pingFresh = 30 * time.Second
	// fanoutBudget bounds a whole mute-all or mics-permission run.
	fanoutBudget = 20 * time.Second
)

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
	Auctions AuctionGetter
	Notifier MediaNotifier
	Log      *zap.Logger
	// MonthlyMinutes is the per-project monthly budget shown by Usage.
	MonthlyMinutes int
}

// MediaService mints LiveKit tokens and runs the admin call controls. It is
// used from REST handlers only, so LiveKit HTTP never blocks a room actor.
type MediaService struct {
	repo  *repo
	lk    *livekit.Client
	users UserGetter
	aucts AuctionGetter
	note  MediaNotifier
	log   *zap.Logger
	limit int // monthly participant-minutes budget per project

	// ping caches the last primary health check, so failover reports from
	// many clients cost at most one LiveKit call per pingFresh.
	ping struct {
		mu  sync.Mutex
		at  time.Time
		err error
	}
}

// NewMediaService builds the service.
func NewMediaService(d MediaDeps) *MediaService {
	if d.DB == nil || d.Users == nil || d.Auctions == nil || d.Notifier == nil || d.Log == nil {
		panic("live: MediaDeps is missing a required dependency")
	}
	return &MediaService{repo: newRepo(d.DB), lk: d.LiveKit, users: d.Users, aucts: d.Auctions, note: d.Notifier, log: d.Log, limit: d.MonthlyMinutes}
}

// AuctionGetter reads an auction (implemented by auction.Service).
type AuctionGetter interface {
	Get(ctx context.Context, id bson.ObjectID) (auction.Auction, error)
}

var errCallsIPLOnly = apperr.New(http.StatusConflict, apperr.MediaUnavailable,
	"Audio and video are for IPL auctions only.")

// RequireCalls lets media requests through only for fantasy (IPL) auctions;
// local auctions have no live audio or video.
func (s *MediaService) RequireCalls() gin.HandlerFunc {
	return func(c *gin.Context) {
		a, err := s.aucts.Get(c.Request.Context(), auction.AuctionID(c))
		if err != nil {
			respond.Error(c, err)
			return
		}
		if a.Kind != auction.KindFantasy {
			respond.Error(c, errCallsIPLOnly)
			return
		}
		c.Next()
	}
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

// servedProject is the project calls go to: a stored "fallback" whose keys
// were removed from the config is served as the primary.
func servedProject(stored string, hasFallback bool) string {
	if stored == ProjectFallback && hasFallback {
		return ProjectFallback
	}
	return ProjectPrimary
}

func view(m MediaState, hasFallback bool) MediaView {
	return MediaView{Project: servedProject(m.Project, hasFallback), MicsLocked: m.MicsLocked}
}

func (s *MediaService) view(m MediaState) MediaView { return view(m, s.lk.Has(ProjectFallback)) }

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
	return servedProject(m.Project, s.lk.Has(ProjectFallback))
}

// primaryDown checks the primary with a ListRooms call, cached for
// pingFresh; concurrent reports wait for one check. A check cut short by the
// caller's own cancellation is neither cached nor treated as down.
func (s *MediaService) primaryDown(ctx context.Context) bool {
	p := &s.ping
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.at.IsZero() && time.Since(p.at) < pingFresh {
		return p.err != nil
	}
	err := s.lk.Ping(ctx, ProjectPrimary)
	if ctx.Err() != nil {
		return false
	}
	p.at, p.err = time.Now(), err
	if err != nil {
		s.log.Warn("livekit primary health check failed", zap.Error(err))
	}
	return err != nil
}

// Token mints a LiveKit token for the member. failedProject reports that the
// caller could not connect to that project: when it is the auction's current
// project, that is the primary, the fallback is configured and the server's
// own health check of the primary fails too, the auction moves to the
// fallback and every client is told through media.state. The switch is
// conditional on the stored project, so it happens (and is logged) once. It
// never moves back on its own.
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

	if failedProject == ProjectPrimary && s.activeProject(st) == ProjectPrimary && s.lk.Has(ProjectFallback) &&
		s.primaryDown(ctx) {
		next, switched, err := s.repo.switchProject(ctx, m.AuctionID, ProjectPrimary, ProjectFallback)
		if err != nil {
			return MediaToken{}, apperr.Internal(err)
		}
		st = next
		if switched {
			s.note.Notify(ctx, m.AuctionID, realtime.Notice{Kind: realtime.NoticeMedia})
			s.log.Warn("livekit failover", zap.String("auctionId", m.AuctionID.Hex()),
				zap.String("userId", userID.Hex()), zap.String("from", ProjectPrimary), zap.String("to", ProjectFallback))
		}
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
	g.Go(func() (err error) {
		fctx, cancel := context.WithTimeout(gctx, fanoutBudget)
		defer cancel()
		n, err = s.lk.MuteMics(fctx, s.activeProject(st), auctionID.Hex())
		return err
	})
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
	fctx, cancel := context.WithTimeout(ctx, fanoutBudget)
	defer cancel()
	n, err := s.lk.SetMicPermission(fctx, s.activeProject(st), auctionID.Hex(), !locked)
	if err != nil {
		return MicsResult{}, err
	}
	return MicsResult{MediaView: s.view(st), Updated: n}, nil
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
	return s.view(st), nil
}

// usageBudget bounds each project's reachability check.
const usageBudget = 3 * time.Second

// ProjectUsage is one LiveKit project in the usage report.
type ProjectUsage struct {
	Name       string `json:"name"`
	Configured bool   `json:"configured"`
	Active     bool   `json:"active"`
	Minutes    int64  `json:"minutes"`
	Reachable  bool   `json:"reachable"`
}

// Usage is the reply of GET /live/media/usage. Minutes are approximate: they
// are participant-minutes reported by our clients and are shared by every
// auction on the LiveKit project.
type Usage struct {
	Month    string         `json:"month"`
	Limit    int            `json:"limit"`
	Projects []ProjectUsage `json:"projects"`
}

// Usage reports this month's call minutes per project and pings each
// configured project concurrently. Active marks the project this auction's
// calls go to.
func (s *MediaService) Usage(ctx context.Context, auctionID bson.ObjectID) (Usage, error) {
	month := time.Now().UTC().Format("2006-01")
	var (
		mins map[string]int64
		st   MediaState
	)
	names := []string{ProjectPrimary, ProjectFallback}
	out := Usage{Month: month, Limit: s.limit, Projects: make([]ProjectUsage, len(names))}
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) {
		if mins, err = s.repo.usageMinutes(gctx, month); err != nil {
			return apperr.Internal(err)
		}
		return nil
	})
	g.Go(func() (err error) { st, err = s.current(gctx, auctionID); return err })
	for i, n := range names {
		out.Projects[i] = ProjectUsage{Name: n, Configured: s.lk.Has(n)}
		if !out.Projects[i].Configured {
			continue
		}
		g.Go(func() error { // each goroutine writes only its own element
			pctx, cancel := context.WithTimeout(gctx, usageBudget)
			defer cancel()
			out.Projects[i].Reachable = s.lk.Ping(pctx, n) == nil
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return Usage{}, err
	}
	active := s.activeProject(st)
	for i := range out.Projects {
		p := &out.Projects[i]
		p.Minutes = mins[p.Name]
		p.Active = p.Configured && p.Name == active
	}
	return out, nil
}
