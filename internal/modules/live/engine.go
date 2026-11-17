package live

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/player"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

// snapshotBids is how many of the newest bids a snapshot carries.
const snapshotBids = 20

// Consumer-declared dependencies of the engine.

// AuctionOps reads and changes the auction a room runs.
type AuctionOps interface {
	Get(ctx context.Context, auctionID bson.ObjectID) (auction.Auction, error)
	SetStatus(ctx context.Context, auctionID bson.ObjectID, from []string, to string) (auction.Auction, error)
	SetLiveState(ctx context.Context, auctionID bson.ObjectID, ls auction.LiveState) error
	IncCounts(ctx context.Context, auctionID bson.ObjectID, deltas map[string]int) error
}

// TeamOps lists an auction's teams and books players into or out of squads.
type TeamOps interface {
	List(ctx context.Context, auctionID bson.ObjectID) ([]team.Team, error)
	ApplySquadChange(ctx context.Context, auctionID, teamID bson.ObjectID, spentDelta money.Cr, role cricket.Role, overseas bool, sign int) error
}

// PlayerOps reads players and moves them through the lot lifecycle.
type PlayerOps interface {
	Get(ctx context.Context, auctionID, playerID bson.ObjectID) (player.Player, error)
	Queue(ctx context.Context, auctionID bson.ObjectID, status string) ([]player.QueueItem, error)
	Transition(ctx context.Context, auctionID, playerID bson.ObjectID, from []string, to string, sale *player.Sale) (player.Player, error)
	UndoSale(ctx context.Context, auctionID, playerID, lotID bson.ObjectID) (player.Player, error)
	RequeueUnsold(ctx context.Context, auctionID bson.ObjectID) (int64, error)
}

// EngineDeps are the collaborators of every room engine. All are required
// except MediaConfigured and MediaFallback.
type EngineDeps struct {
	DB       *mongo.Database
	Auctions AuctionOps
	Teams    TeamOps
	Players  PlayerOps
	Activity *activity.Repo
	Log      *zap.Logger
	// MediaConfigured reports whether a LiveKit project is configured.
	MediaConfigured bool
	// MediaFallback reports whether the fallback project is configured; a
	// stored "fallback" without it is served (and shown) as the primary.
	MediaFallback bool
}

// NewFactory returns the realtime.Factory that builds one Engine per room.
func NewFactory(d EngineDeps) realtime.Factory {
	if d.DB == nil || d.Auctions == nil || d.Teams == nil || d.Players == nil || d.Activity == nil || d.Log == nil {
		panic("live: EngineDeps is missing a required dependency")
	}
	r := newRepo(d.DB)
	return func(auctionID bson.ObjectID) realtime.Handler {
		return &Engine{d: d, repo: r, auctionID: auctionID, log: d.Log.With(zap.String("auctionId", auctionID.Hex()))}
	}
}

// Engine is the auction logic of one room. It is only ever called from its
// room goroutine, so it holds plain state and no locks.
type Engine struct {
	d         EngineDeps
	repo      *repo
	auctionID bson.ObjectID
	log       *zap.Logger

	auction    auction.Auction
	teams      []team.Team
	media      MediaState
	lot        *Lot           // the open lot, if any
	player     *player.Player // the open lot's player
	bids       []Bid          // the open lot's live bids, oldest first
	lastClosed *LastClosed

	lastSet      string // set of the last lot's player; NextPlayer's currentSet
	lastSetOK    bool   // lastSet is known
	acts         []activity.Item
	topDirty     bool // lots.top of the open lot is behind e.lot.Top
	bidSinceTick bool // a bid or undo arrived since the last tick
	// stale: an op's result was unknown and the reload after it failed, so
	// memory may be behind Mongo. Ops and ticks reload first; ops are refused
	// with BUSY until that succeeds.
	stale bool
	// reopened is the lot the last undoSale reopened, so a repeated undoSale
	// of it acks as a duplicate. Lot ids are unique, so a stale value can only
	// match while that same lot is open again.
	reopened bson.ObjectID

	// Call-minutes meter: participant-time not yet written to Mongo. It is
	// plain state on the room goroutine, so a call costs no goroutine.
	meterAt    time.Time     // last tick that was metered
	meterFlush time.Time     // last flush attempt of the current call
	meterOn    bool          // someone was in the call at the last tick
	meterAcc   time.Duration // unflushed participant-time
}

// usageFlushEvery is how often whole call minutes are written to Mongo.
const usageFlushEvery = time.Minute

var _ realtime.Handler = (*Engine)(nil)

// dbCtx detaches DB calls from the room's cancellation, so a write in
// progress completes during shutdown; every repo call adds its own timeout.
func dbCtx(ctx context.Context) context.Context { return context.WithoutCancel(ctx) }

// Load rebuilds the room state from Mongo in two parallel phases: auction,
// teams, media and the last lot; then the open lot's player and bids (or the
// last closed lot's player name). Each goroutine writes only its own locals;
// e.* is assigned after Wait. Load never writes to the DB.
func (e *Engine) Load(ctx context.Context) error {
	ctx = dbCtx(ctx)

	var (
		a        auction.Auction
		teams    []team.Team
		media    MediaState
		last     Lot
		haveLast bool
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { a, err = e.d.Auctions.Get(gctx, e.auctionID); return err })
	g.Go(func() (err error) { teams, err = e.d.Teams.List(gctx, e.auctionID); return err })
	g.Go(func() (err error) {
		if media, err = e.repo.mediaState(gctx, e.auctionID); err != nil {
			return apperr.Internal(err)
		}
		return nil
	})
	g.Go(func() (err error) {
		if last, haveLast, err = e.repo.lastLot(gctx, e.auctionID); err != nil {
			return apperr.Internal(err)
		}
		return nil
	})
	if err := g.Wait(); err != nil {
		return err
	}

	// The open lot is normally the last lot; fetch it only when it is not.
	var (
		lot     Lot
		haveLot bool
	)
	if ls := a.LiveState; ls != nil && ls.LotID != nil {
		if haveLast && last.ID == *ls.LotID {
			lot, haveLot = last, true
		} else {
			l, ok, err := e.repo.getLot(ctx, *ls.LotID)
			if err != nil {
				return apperr.Internal(err)
			}
			lot, haveLot = l, ok
		}
	}

	var (
		p          player.Player
		bids       []Bid
		lastClosed *LastClosed
		open       = haveLot && lot.Status == LotOpen
	)
	g, gctx = errgroup.WithContext(ctx)
	switch {
	case open:
		g.Go(func() (err error) { p, err = e.d.Players.Get(gctx, e.auctionID, lot.PlayerID); return err })
		g.Go(func() (err error) {
			if bids, err = e.repo.lotBids(gctx, lot.ID); err != nil {
				return apperr.Internal(err)
			}
			return nil
		})
	case haveLast && (last.Status == LotSold || last.Status == LotUnsold):
		lc := &LastClosed{LotID: last.ID, LotNo: last.LotNo, PlayerID: last.PlayerID, Status: last.Status}
		if last.Status == LotSold && last.Top != nil {
			lc.TeamID, lc.Price = &last.Top.TeamID, last.Top.Amount
		}
		lastClosed = lc
		g.Go(func() error {
			lp, err := e.d.Players.Get(gctx, e.auctionID, last.PlayerID)
			if err == nil {
				lc.PlayerName = lp.Name
				return nil
			}
			if apperr.As(err).Code == apperr.NotFoundCode {
				return nil
			}
			return err
		})
	}
	if !open && (a.Status == auction.StatusLive || a.Status == auction.StatusPaused) {
		// Cannot happen through the transactional paths; report and leave
		// it. Recovery never mutates the DB.
		g.Go(func() error {
			items, err := e.d.Players.Queue(gctx, e.auctionID, player.StatusOnBlock)
			if err != nil {
				e.log.Warn("onBlock check failed", zap.Error(err))
			} else if len(items) > 0 {
				e.log.Warn("players on the block without an open lot", zap.Int("count", len(items)))
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}

	e.auction, e.teams, e.media = a, teams, media
	e.lastSet, e.lastSetOK = "", false
	e.lot, e.player, e.bids, e.lastClosed = nil, nil, nil, lastClosed
	e.topDirty = false
	if open {
		lot.Top = nil // bids are the source of truth; lots.top is a cache
		if n := len(bids); n > 0 {
			b := bids[n-1]
			lot.Top = &Top{TeamID: b.TeamID, BidID: b.ID, Amount: b.Amount}
		}
		e.lot, e.player, e.bids, e.lastClosed = &lot, &p, bids, nil
	}
	return nil
}

// Snapshot DTOs.

// Snapshot is the room state as one member sees it. The room adds presence.
type Snapshot struct {
	Auction    SnapAuction `json:"auction"`
	Lot        *SnapLot    `json:"lot"`
	LastClosed *LastClosed `json:"lastClosed"`
	Teams      []SnapTeam  `json:"teams"`
	Me         SnapMe      `json:"me"`
	Media      SnapMedia   `json:"media"`
}

// SnapAuction is the auction part of a snapshot.
type SnapAuction struct {
	ID       bson.ObjectID  `json:"id"`
	Name     string         `json:"name"`
	Status   string         `json:"status"`
	Round    string         `json:"round"`
	PausedAt *time.Time     `json:"pausedAt"`
	Counts   auction.Counts `json:"counts"`
	Rules    auction.Rules  `json:"rules"`
}

// PlayerCard is the player on the block.
type PlayerCard struct {
	ID           bson.ObjectID `json:"id"`
	Number       int           `json:"number"`
	Name         string        `json:"name"`
	Country      string        `json:"country"`
	Overseas     bool          `json:"overseas"`
	Role         cricket.Role  `json:"role"`
	BattingStyle string        `json:"battingStyle"`
	BowlingStyle string        `json:"bowlingStyle"`
	BasePrice    money.Cr      `json:"basePrice"`
	Set          string        `json:"set"`
	RealTeam     string        `json:"realTeam"`
	Stats        player.Stats  `json:"stats"`
	PhotoURL     string        `json:"photoUrl"`
}

// SnapBid is one bid in a snapshot or bid event.
type SnapBid struct {
	ID     bson.ObjectID `json:"id"`
	TeamID bson.ObjectID `json:"teamId"`
	Amount money.Cr      `json:"amount"`
	Source string        `json:"source"`
	At     time.Time     `json:"at"`
}

// SnapLot is the open lot.
type SnapLot struct {
	ID       bson.ObjectID `json:"id"`
	LotNo    int           `json:"lotNo"`
	Round    string        `json:"round"`
	Status   string        `json:"status"`
	OpenedAt time.Time     `json:"openedAt"`
	Player   PlayerCard    `json:"player"`
	Top      *Top          `json:"top"`
	NextMin  money.Cr      `json:"nextMin"`
	Bids     []SnapBid     `json:"bids"`
}

// LastClosed is the most recently closed lot.
type LastClosed struct {
	LotID      bson.ObjectID  `json:"lotId"`
	LotNo      int            `json:"lotNo"`
	PlayerID   bson.ObjectID  `json:"playerId"`
	PlayerName string         `json:"playerName"`
	Status     string         `json:"status"`
	TeamID     *bson.ObjectID `json:"teamId"`
	Price      money.Cr       `json:"price"`
}

// SnapTeam is a team with its bidding headroom.
type SnapTeam struct {
	ID        bson.ObjectID `json:"id"`
	Name      string        `json:"name"`
	ShortCode string        `json:"shortCode"`
	Color     string        `json:"color"`
	LogoURL   string        `json:"logoUrl"`
	Purse     team.Purse    `json:"purse"`
	Squad     team.Squad    `json:"squad"`
	MaxBid    money.Cr      `json:"maxBid"`
}

// SnapMe is the viewer's own capabilities.
type SnapMe struct {
	UserID   bson.ObjectID  `json:"userId"`
	Role     string         `json:"role"`
	TeamID   *bson.ObjectID `json:"teamId"`
	CanBid   bool           `json:"canBid"`
	CanAdmin bool           `json:"canAdmin"`
}

// SnapMedia is the call state.
type SnapMedia struct {
	Project    string `json:"project"`
	MicsLocked bool   `json:"micsLocked"`
	Configured bool   `json:"configured"`
}

func card(p *player.Player) PlayerCard {
	return PlayerCard{ID: p.ID, Number: p.Number, Name: p.Name, Country: p.Country, Overseas: p.Overseas,
		Role: p.Role, BattingStyle: p.BattingStyle, BowlingStyle: p.BowlingStyle, BasePrice: p.BasePrice,
		Set: p.Set, RealTeam: p.RealTeam, Stats: p.Stats, PhotoURL: p.PhotoURL}
}

func snapBid(b *Bid) SnapBid {
	return SnapBid{ID: b.ID, TeamID: b.TeamID, Amount: b.Amount, Source: b.Source, At: b.CreatedAt}
}

func (e *Engine) round() string {
	if ls := e.auction.LiveState; ls != nil && ls.Round != "" {
		return ls.Round
	}
	return RoundMain
}

func (e *Engine) snapTeam(t *team.Team) SnapTeam {
	return SnapTeam{ID: t.ID, Name: t.Name, ShortCode: t.ShortCode, Color: t.Color, LogoURL: t.LogoURL,
		Purse: t.Purse, Squad: t.Squad, MaxBid: MaxBid(e.auction.Rules, *t)}
}

func (e *Engine) snapTeams() []SnapTeam {
	out := make([]SnapTeam, len(e.teams))
	for i := range e.teams {
		out[i] = e.snapTeam(&e.teams[i])
	}
	return out
}

func (e *Engine) snapLot() *SnapLot {
	if e.lot == nil || e.player == nil {
		return nil
	}
	n := min(len(e.bids), snapshotBids)
	bids := make([]SnapBid, 0, n)
	for i := len(e.bids) - 1; i >= 0 && len(bids) < n; i-- {
		bids = append(bids, snapBid(&e.bids[i]))
	}
	return &SnapLot{
		ID: e.lot.ID, LotNo: e.lot.LotNo, Round: e.lot.Round, Status: e.lot.Status, OpenedAt: e.lot.OpenedAt,
		Player: card(e.player), Top: e.lot.Top,
		NextMin: MinNext(e.auction.Rules.Increments, e.lot.Top, e.player.BasePrice),
		Bids:    bids,
	}
}

// canBid reports whether the peer may place bids under the bid mode.
func (e *Engine) canBid(p realtime.Peer) bool {
	mode := e.auction.Rules.BidMode
	switch p.Role {
	case realtime.RoleOwner:
		return p.TeamID != nil && (mode == auction.BidOwners || mode == auction.BidBoth)
	case realtime.RoleAdmin:
		return mode == auction.BidAuctioneer || mode == auction.BidBoth
	}
	return false
}

// Snapshot builds the state p sees.
func (e *Engine) Snapshot(p realtime.Peer) any {
	var pausedAt *time.Time
	if ls := e.auction.LiveState; ls != nil {
		pausedAt = ls.PausedAt
	}
	return &Snapshot{
		Auction: SnapAuction{ID: e.auction.ID, Name: e.auction.Name, Status: e.auction.Status, Round: e.round(),
			PausedAt: pausedAt, Counts: e.auction.Counts, Rules: e.auction.Rules},
		Lot:        e.snapLot(),
		LastClosed: e.lastClosed,
		Teams:      e.snapTeams(),
		Me: SnapMe{UserID: p.UserID, Role: p.Role, TeamID: p.TeamID, CanBid: e.canBid(p),
			CanAdmin: p.Role == realtime.RoleAdmin},
		Media: SnapMedia{Project: servedProject(e.media.Project, e.d.MediaFallback), MicsLocked: e.media.MicsLocked,
			Configured: e.d.MediaConfigured},
	}
}

// EvTeamsUpdated carries every team after a change made outside the room.
const EvTeamsUpdated = "teams.updated"

type teamsData struct {
	Teams []SnapTeam `json:"teams"`
}

// Notice reacts to a change made outside the room. A "teams" notice (a REST
// team edit or player release while live) reloads the teams, so purse, squad
// and maxBid are current for the next bid, and pushes them to every client.
// The sold count is refreshed too, since a release lowers it.
func (e *Engine) Notice(ctx context.Context, n realtime.Notice) []realtime.Event {
	switch n.Kind {
	case realtime.NoticeTeams:
	case realtime.NoticeMedia:
		return e.mediaNotice(ctx)
	case realtime.NoticeMuted:
		return []realtime.Event{{T: EvMediaMuted, Data: n.Data}}
	default:
		return nil
	}
	ctx, cancel := context.WithTimeout(dbCtx(ctx), opBudget)
	defer cancel()
	var (
		teams []team.Team
		a     auction.Auction
		err   error
	)
	for attempt := 0; attempt < 2; attempt++ {
		g, gctx := errgroup.WithContext(ctx)
		g.Go(func() (err error) { teams, err = e.d.Teams.List(gctx, e.auctionID); return err })
		g.Go(func() (err error) { a, err = e.d.Auctions.Get(gctx, e.auctionID); return err })
		if err = g.Wait(); err == nil {
			break
		}
	}
	if err != nil {
		// Clients would keep stale purses; have them refetch the snapshot,
		// which reads the database itself.
		e.log.Error("team reload on notice failed after retry; asking clients to resync", zap.Error(err))
		return []realtime.Event{{T: EvResync, Data: struct{}{}}}
	}
	e.teams = teams
	e.auction.Counts = a.Counts
	return []realtime.Event{{T: EvTeamsUpdated, Data: teamsData{Teams: e.snapTeams()}}}
}

// mediaNotice re-reads the media state a REST call changed (the database is
// the order of truth when changes race) and broadcasts media.state. A read
// failure is logged only: tokens and LiveKit permissions come from the
// database, so only the UI hint is stale until the next notice or room load
// (a resync would serve the same cached state).
func (e *Engine) mediaNotice(ctx context.Context) []realtime.Event {
	var (
		m   MediaState
		err error
	)
	for attempt := 0; attempt < 2; attempt++ {
		if m, err = e.repo.mediaState(dbCtx(ctx), e.auctionID); err == nil {
			break
		}
	}
	if err != nil {
		e.log.Error("media reload on notice failed after retry", zap.Error(err))
		return nil
	}
	e.media = m
	return []realtime.Event{{T: EvMediaState, Data: view(m, e.d.MediaFallback)}}
}

// Tick runs on the room's housekeeping ticker. inCall is the number of
// distinct users in the call; their time is accumulated and written once a
// minute (whole minutes only, the remainder is kept). No write happens while
// nobody is in a call. A stale room retries its reload first and, once it
// succeeds, tells clients to resync.
func (e *Engine) Tick(ctx context.Context, now time.Time, inCall int) []realtime.Event {
	var ev []realtime.Event
	if e.stale {
		if !e.refresh(ctx) {
			e.flushActivity(ctx)
			e.meter(ctx, now, inCall)
			return nil
		}
		ev = []realtime.Event{{T: EvResync, Data: struct{}{}}}
	}
	if e.bidSinceTick {
		e.bidSinceTick = false // debounce: flush once bidding pauses for a tick
	} else {
		e.flushTop(ctx)
	}
	e.flushActivity(ctx)
	e.meter(ctx, now, inCall)
	return ev
}

// meter adds elapsed x inCall to the tally. While anyone is in the call it
// flushes every minute (counted from when the call became active); when the
// last participant leaves it flushes once more. Idle rooms write nothing.
func (e *Engine) meter(ctx context.Context, now time.Time, inCall int) {
	if !e.d.MediaConfigured {
		return
	}
	switch {
	case inCall > 0:
		if !e.meterOn {
			e.meterOn, e.meterFlush = true, now
		}
		if !e.meterAt.IsZero() {
			if d := now.Sub(e.meterAt); d > 0 {
				e.meterAcc += d * time.Duration(inCall)
			}
		}
		if now.Sub(e.meterFlush) >= usageFlushEvery {
			e.meterFlush = now
			e.flushUsage(ctx, now, false)
		}
	case e.meterOn:
		e.meterOn = false
		e.flushUsage(ctx, now, true)
	}
	e.meterAt = now
}

// flushUsage writes whole minutes to the served project's monthly tally and
// keeps the remainder. With final set (the last user left, or the room is
// closing) the remainder is rounded up too, so short calls are never
// undercounted. A failed write keeps everything for the next flush.
func (e *Engine) flushUsage(ctx context.Context, now time.Time, final bool) {
	mins := e.meterAcc / time.Minute
	if final && e.meterAcc%time.Minute > 0 {
		mins++
	}
	if mins < 1 {
		return
	}
	project := servedProject(e.media.Project, e.d.MediaFallback)
	if err := e.repo.addUsage(dbCtx(ctx), project, now.UTC().Format("2006-01"), int64(mins)); err != nil {
		e.log.Warn("call minutes flush failed; will retry", zap.Error(err))
		return
	}
	e.meterAcc = max(0, e.meterAcc-mins*time.Minute)
}

// Close runs once when the room exits.
func (e *Engine) Close(ctx context.Context) {
	e.flushTop(ctx)
	e.flushActivity(ctx)
	e.flushUsage(ctx, time.Now(), true)
}
