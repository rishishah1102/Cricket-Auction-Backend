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

type pendingActivity struct {
	typ   string
	actor bson.ObjectID
	data  bson.M
}

// queueActivity remembers an entry; flushActivity writes it after the room
// has broadcast the event (on the next tick, or when the room closes).
func (e *Engine) queueActivity(p realtime.Peer, typ string, data bson.M) {
	if data == nil {
		data = bson.M{}
	}
	data["actorName"] = p.Name
	e.acts = append(e.acts, pendingActivity{typ: typ, actor: p.UserID, data: data})
}

func (e *Engine) flushActivity(ctx context.Context) {
	if len(e.acts) == 0 {
		return
	}
	acts := e.acts
	e.acts = nil
	ctx = dbCtx(ctx)
	for _, a := range acts {
		e.d.Activity.Record(ctx, e.auctionID, a.actor, a.typ, a.data)
	}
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

// Handle runs a bid, admin or call message. Bids and calls arrive in later
// tasks; until then they answer NOT_LIVE.
func (e *Engine) Handle(ctx context.Context, p realtime.Peer, in *realtime.Inbound) ([]realtime.Event, bool, error) {
	if in.T != realtime.TAdmin {
		return nil, false, apperr.New(http.StatusConflict, apperr.NotLive, "The auction is not live.")
	}
	if p.Role != realtime.RoleAdmin {
		return nil, false, apperr.Forbidden()
	}
	ctx, cancel := context.WithTimeout(dbCtx(ctx), opBudget)
	defer cancel()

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
	default:
		return nil, false, apperr.Validation(map[string]string{"op": "unknown op"})
	}
	if err != nil && apperr.As(err).Code == apperr.InternalCode {
		// A failed or timed-out write may still have committed; resync from
		// the database so memory never disagrees with it.
		rctx, rcancel := context.WithTimeout(dbCtx(ctx), opBudget)
		if lerr := e.Load(rctx); lerr != nil {
			e.log.Warn("reload after failed op", zap.Error(lerr))
		}
		rcancel()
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
