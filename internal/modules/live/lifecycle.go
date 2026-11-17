package live

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
)

// Event types.
const (
	EvAuctionLive  = "auction.live"
	EvAuctionEnded = "auction.ended"
	EvLotPaused    = "lot.paused"
	EvLotResumed   = "lot.resumed"
	EvLotOpened    = "lot.opened"
	EvLotSkipped   = "lot.skipped"
	EvRoundUnsold  = "round.unsold"
	// EvResync tells clients to ask for a fresh snapshot (send t:"resync").
	EvResync = "resync"
)

// Admin ops.
const (
	OpGoLive      = "goLive"
	OpPause       = "pause"
	OpResume      = "resume"
	OpNext        = "next"
	OpRandom      = "random"
	OpSkip        = "skip"
	OpUnsoldRound = "unsoldRound"
	OpEnd         = "end"
)

// opBudget bounds the database work of one admin op, so a slow Mongo cannot
// hold the room goroutine for long.
const opBudget = 5 * time.Second

// maxPendingActivity caps the activity buffer; the oldest entries go first.
const maxPendingActivity = 64

// queueActivity remembers an entry; flushActivity writes it after the room
// has broadcast the event (on the next tick, or when the room closes).
func (e *Engine) queueActivity(p realtime.Peer, typ string, data bson.M) {
	if data == nil {
		data = bson.M{}
	}
	data["actorName"] = p.Name
	if len(e.acts) >= maxPendingActivity {
		e.log.Warn("activity buffer full; dropping oldest entry", zap.String("type", e.acts[0].Type))
		e.acts = e.acts[1:]
	}
	e.acts = append(e.acts, activity.Item{ActorID: p.UserID, Type: typ, Data: data})
}

// flushActivity writes the buffered entries with one insert.
func (e *Engine) flushActivity(ctx context.Context) {
	if len(e.acts) == 0 {
		return
	}
	acts := e.acts
	e.acts = nil
	e.d.Activity.RecordMany(dbCtx(ctx), e.auctionID, acts)
}

type liveData struct {
	WentLiveAt *time.Time `json:"wentLiveAt"`
}

type pausedData struct {
	PausedAt *time.Time `json:"pausedAt"`
}

type endedData struct {
	Auto bool `json:"auto,omitempty"`
}

type roundData struct {
	Count int64 `json:"count"`
}

// Handle runs a bid or admin message (the room routes only those here).
// While the room is stale it first reloads; if that fails the message is
// refused with BUSY and nothing else happens. A successful reload prepends a
// resync event, so clients drop the state they got from the stale room.
func (e *Engine) Handle(ctx context.Context, p realtime.Peer, in *realtime.Inbound) ([]realtime.Event, bool, error) {
	if e.stale {
		if !e.refresh(ctx) {
			return nil, false, apperr.New(http.StatusServiceUnavailable, apperr.Busy, "Reconnecting to the database. Try again.")
		}
		ev, dup, err := e.handle(ctx, p, in)
		return append([]realtime.Event{{T: EvResync, Data: struct{}{}}}, ev...), dup, err
	}
	return e.handle(ctx, p, in)
}

// refresh reloads a stale room and clears the flag on success.
func (e *Engine) refresh(ctx context.Context) bool {
	rctx, cancel := context.WithTimeout(dbCtx(ctx), opBudget)
	defer cancel()
	if err := e.Load(rctx); err != nil {
		e.log.Warn("reload of stale room failed", zap.Error(err))
		return false
	}
	e.stale = false
	e.log.Info("stale room reloaded")
	return true
}

// markStale records that an op's outcome is unknown and the reload that would
// have settled it failed: memory may be behind Mongo.
func (e *Engine) markStale(err error) {
	e.stale = true
	e.log.Error("room state may be behind the database; refusing ops until a reload succeeds", zap.Error(err))
}

func (e *Engine) handle(ctx context.Context, p realtime.Peer, in *realtime.Inbound) ([]realtime.Event, bool, error) {
	if in.T == realtime.TBid {
		return e.bid(ctx, p, in)
	}
	if p.Role != realtime.RoleAdmin {
		return nil, false, apperr.Forbidden()
	}
	// A pending lots.top cache write goes out first, on its own short budget,
	// so it can never eat into or fail the op. Ops that rewrite the lot
	// themselves skip it: skip, and sold/unsold, whose transaction writes the
	// final top (closeLot) and clears topDirty only when it commits.
	budget := opBudget
	switch in.Op {
	case OpSkip:
		e.topDirty = false
	case OpSold, OpUnsold, OpUndoSale:
		budget = closeBudget
	default:
		e.flushTop(ctx)
	}
	ctx, cancel := context.WithTimeout(dbCtx(ctx), budget)
	defer cancel()

	pre := e.stateOf()
	var (
		ev  []realtime.Event
		dup bool
		err error
	)
	switch in.Op {
	case OpGoLive:
		ev, dup, err = e.goLive(ctx, p)
	case OpPause:
		ev, dup, err = e.pause(ctx, p)
	case OpResume:
		ev, dup, err = e.resume(ctx, p)
	case OpNext:
		ev, err = e.openLot(ctx, p, in.PlayerID, false)
	case OpRandom:
		ev, err = e.openLot(ctx, p, "", true)
	case OpSkip:
		ev, err = e.skip(ctx, p)
	case OpUnsoldRound:
		ev, err = e.unsoldRound(ctx, p)
	case OpEnd:
		ev, dup, err = e.end(ctx, p)
	case OpUndo:
		ev, err = e.undo(ctx, in)
	case OpSold:
		ev, dup, err = e.sold(ctx, p, in)
	case OpUnsold:
		ev, dup, err = e.unsold(ctx, p, in)
	case OpUndoSale:
		ev, dup, err = e.undoSale(ctx, p, in)
	default:
		return nil, false, apperr.Validation(map[string]string{"op": "unknown op"})
	}
	if err != nil && apperr.As(err).Code == apperr.InternalCode {
		ev, dup, err = e.recover(ctx, p, in, pre, err)
	}
	return ev, dup, err
}

// requireLive gates ops that need a running auction.
func (e *Engine) requireLive() error {
	switch e.auction.Status {
	case auction.StatusLive:
		return nil
	case auction.StatusPaused:
		return apperr.New(http.StatusConflict, apperr.AuctionPaused, "The auction is paused.")
	}
	return apperr.New(http.StatusConflict, apperr.NotLive, "The auction is not live.")
}

func (e *Engine) goLive(ctx context.Context, p realtime.Peer) ([]realtime.Event, bool, error) {
	if e.auction.Status == auction.StatusLive {
		return nil, true, nil
	}
	if e.auction.Status != auction.StatusDraft && e.auction.Status != auction.StatusReady {
		return nil, false, apperr.Conflict("Auction is " + e.auction.Status + ".")
	}
	// Teams and players are edited over REST while the room sits in draft.
	fresh, err := e.d.Auctions.Get(ctx, e.auctionID)
	if err != nil {
		return nil, false, err
	}
	var missing []string
	if fresh.Counts.Teams < 2 {
		missing = append(missing, fmt.Sprintf("at least 2 teams (has %d)", fresh.Counts.Teams))
	}
	if fresh.Counts.Players < 1 {
		missing = append(missing, "at least 1 player (has 0)")
	}
	if len(missing) > 0 {
		e.auction = fresh
		return nil, false, apperr.New(http.StatusConflict, apperr.NotReady, "Not ready to go live: needs "+strings.Join(missing, " and ")+".")
	}
	a, err := e.d.Auctions.SetStatus(ctx, e.auctionID, []string{auction.StatusDraft, auction.StatusReady}, auction.StatusLive)
	if err != nil {
		return nil, false, err
	}
	e.auction = a
	if teams, err := e.d.Teams.List(ctx, e.auctionID); err == nil {
		e.teams = teams
	} else {
		e.log.Warn("team reload on go live failed; using cached teams", zap.Error(err))
	}
	e.queueActivity(p, activity.TypeAuctionLive, nil)
	return []realtime.Event{{T: EvAuctionLive, Data: liveData{WentLiveAt: a.WentLiveAt}}}, false, nil
}

func (e *Engine) pause(ctx context.Context, p realtime.Peer) ([]realtime.Event, bool, error) {
	switch e.auction.Status {
	case auction.StatusPaused:
		return nil, true, nil
	case auction.StatusLive:
	default:
		return nil, false, apperr.New(http.StatusConflict, apperr.NotLive, "The auction is not live.")
	}
	a, err := e.d.Auctions.SetStatus(ctx, e.auctionID, []string{auction.StatusLive}, auction.StatusPaused)
	if err != nil {
		return nil, false, err
	}
	e.auction = a
	var at *time.Time
	if a.LiveState != nil {
		at = a.LiveState.PausedAt
	}
	e.queueActivity(p, activity.TypeAuctionPaused, nil)
	return []realtime.Event{{T: EvLotPaused, Data: pausedData{PausedAt: at}}}, false, nil
}

func (e *Engine) resume(ctx context.Context, p realtime.Peer) ([]realtime.Event, bool, error) {
	switch e.auction.Status {
	case auction.StatusLive:
		return nil, true, nil
	case auction.StatusPaused:
	default:
		return nil, false, apperr.New(http.StatusConflict, apperr.NotLive, "The auction is not live.")
	}
	a, err := e.d.Auctions.SetStatus(ctx, e.auctionID, []string{auction.StatusPaused}, auction.StatusLive)
	if err != nil {
		return nil, false, err
	}
	e.auction = a
	e.queueActivity(p, activity.TypeAuctionResumed, nil)
	return []realtime.Event{{T: EvLotResumed, Data: struct{}{}}}, false, nil
}

func (e *Engine) end(ctx context.Context, p realtime.Peer) ([]realtime.Event, bool, error) {
	switch e.auction.Status {
	case auction.StatusCompleted:
		return nil, true, nil
	case auction.StatusLive, auction.StatusPaused:
	default:
		return nil, false, apperr.New(http.StatusConflict, apperr.NotLive, "The auction is not live.")
	}
	if e.lot != nil {
		return nil, false, apperr.New(http.StatusConflict, apperr.LotOpen, "Close or skip the open lot first.")
	}
	ev, err := e.complete(ctx, p, false)
	return ev, false, err
}

// complete moves the auction to completed and returns the auction.ended event.
func (e *Engine) complete(ctx context.Context, p realtime.Peer, auto bool) ([]realtime.Event, error) {
	a, err := e.d.Auctions.SetStatus(ctx, e.auctionID, []string{auction.StatusLive, auction.StatusPaused}, auction.StatusCompleted)
	if err != nil {
		return nil, err
	}
	e.auction = a
	var data bson.M
	if auto {
		data = bson.M{"auto": true}
	}
	e.queueActivity(p, activity.TypeAuctionEnded, data)
	return []realtime.Event{{T: EvAuctionEnded, Data: endedData{Auto: auto}}}, nil
}

// opState is the part of the room state an admin op can change.
type opState struct {
	lotID  bson.ObjectID // zero when no lot is open
	lotNo  int
	status string
	round  string
	bids   int           // live bids on the open lot
	topBid bson.ObjectID // id of the last live bid; zero when none
}

func (e *Engine) stateOf() opState {
	st := opState{status: e.auction.Status, round: e.round()}
	if ls := e.auction.LiveState; ls != nil {
		st.lotNo = ls.LotNo
	}
	if e.lot != nil {
		st.lotID = e.lot.ID
	}
	if n := len(e.bids); n > 0 {
		st.bids, st.topBid = n, e.bids[n-1].ID
	}
	return st
}

// recover handles an op that failed with an INTERNAL error. The write may
// still have committed, so it reloads from Mongo. When the intended effect
// landed the op succeeds with its normal event; otherwise, if the reloaded
// state differs from the state before the op, every client is told to fetch a
// fresh snapshot ("resync") next to the error ack.
func (e *Engine) recover(ctx context.Context, p realtime.Peer, in *realtime.Inbound, pre opState, opErr error) ([]realtime.Event, bool, error) {
	rctx, cancel := context.WithTimeout(dbCtx(ctx), opBudget)
	defer cancel()
	if err := e.Load(rctx); err != nil {
		e.markStale(err)
		return nil, false, opErr
	}
	post := e.stateOf()
	if ev, ok := e.landed(rctx, p, in, pre, post); ok {
		return ev, false, nil
	}
	if post != pre {
		return []realtime.Event{{T: EvResync, Data: struct{}{}}}, false, opErr
	}
	return nil, false, opErr
}

// landed reports whether the reloaded state shows the op's intended effect
// and returns the event the op would have produced. Lot-closing ops also
// queue their activity entry.
func (e *Engine) landed(ctx context.Context, p realtime.Peer, in *realtime.Inbound, pre, post opState) ([]realtime.Event, bool) {
	switch in.Op {
	case OpGoLive:
		if post.status == auction.StatusLive && pre.status != post.status {
			return []realtime.Event{{T: EvAuctionLive, Data: liveData{WentLiveAt: e.auction.WentLiveAt}}}, true
		}
	case OpPause:
		if post.status == auction.StatusPaused && pre.status == auction.StatusLive {
			var at *time.Time
			if ls := e.auction.LiveState; ls != nil {
				at = ls.PausedAt
			}
			return []realtime.Event{{T: EvLotPaused, Data: pausedData{PausedAt: at}}}, true
		}
	case OpResume:
		if post.status == auction.StatusLive && pre.status == auction.StatusPaused {
			return []realtime.Event{{T: EvLotResumed, Data: struct{}{}}}, true
		}
	case OpEnd:
		if post.status == auction.StatusCompleted && pre.status != post.status {
			return []realtime.Event{{T: EvAuctionEnded, Data: endedData{}}}, true
		}
	case OpNext, OpRandom:
		if e.lot != nil && pre.lotID.IsZero() && post.lotNo > pre.lotNo {
			if in.Op == OpNext && in.PlayerID != "" && e.lot.PlayerID.Hex() != in.PlayerID {
				return nil, false
			}
			return []realtime.Event{{T: EvLotOpened, Data: openedData{Lot: e.snapLot(), Teams: e.snapTeams()}}}, true
		}
	case OpSkip:
		if !pre.lotID.IsZero() && e.lot == nil {
			l, ok, err := e.repo.getLot(ctx, pre.lotID)
			if err == nil && ok && l.Status == LotCancelled {
				return []realtime.Event{{T: EvLotSkipped, Data: skippedData{LotID: l.ID, PlayerID: l.PlayerID}}}, true
			}
		}
	case OpUndo:
		if e.lot != nil && e.lot.ID == pre.lotID && !pre.topBid.IsZero() && post.bids == pre.bids-1 {
			return []realtime.Event{e.undoneEvent(pre.topBid)}, true
		}
	case OpSold, OpUnsold:
		want := LotSold
		if in.Op == OpUnsold {
			want = LotUnsold
		}
		lc := e.lastClosed
		if pre.lotID.IsZero() || e.lot != nil || lc == nil || lc.LotID != pre.lotID || lc.Status != want {
			return nil, false
		}
		var number int
		if pl, err := e.d.Players.Get(ctx, e.auctionID, lc.PlayerID); err == nil {
			number = pl.Number
		}
		if want == LotUnsold {
			e.queueActivity(p, activity.TypeLotUnsold, bson.M{"name": lc.PlayerName, "number": number})
			return []realtime.Event{e.unsoldEvent(lc)}, true
		}
		if lc.TeamID == nil {
			return nil, false
		}
		e.queueActivity(p, activity.TypeLotSold, saleActivity(lc.PlayerName, number, e.teamName(*lc.TeamID), lc.Price))
		return []realtime.Event{e.soldEvent(lc)}, true
	case OpUndoSale:
		if pre.lotID.IsZero() && e.lot != nil && e.player != nil && e.lot.Top != nil && e.lot.ID.Hex() == in.LotID &&
			post.lotNo == pre.lotNo {
			e.reopened = e.lot.ID
			top := *e.lot.Top
			e.queueActivity(p, activity.TypeLotSaleUndone,
				saleActivity(e.player.Name, e.player.Number, e.teamName(top.TeamID), top.Amount))
			return []realtime.Event{e.saleUndoneEvent(top.TeamID)}, true
		}
	case OpUnsoldRound:
		if pre.round != RoundUnsold && post.round == RoundUnsold {
			// The count is not recoverable here; clients refetch.
			return []realtime.Event{{T: EvResync, Data: struct{}{}}}, true
		}
	}
	return nil, false
}
