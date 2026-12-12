package live

import (
	"context"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

// Bid events and the undo op.
const (
	EvBid       = "bid"
	EvBidUndone = "bid.undone"
	OpUndo      = "undo"

	bidSlowAfter   = 50 * time.Millisecond
	bidRetryBudget = 1500 * time.Millisecond
	topFlushBudget = time.Second
)

type bidData struct {
	Bid     SnapBid  `json:"bid"`
	Top     *Top     `json:"top"`
	NextMin money.Cr `json:"nextMin"`
}

type undoneData struct {
	BidID   bson.ObjectID `json:"bidId"`
	Top     *Top          `json:"top"`
	NextMin money.Cr      `json:"nextMin"`
}

// topOf is the top bid of a list of live bids, oldest first; nil when empty.
func topOf(bids []Bid) *Top {
	if n := len(bids); n > 0 {
		b := &bids[n-1]
		return &Top{TeamID: b.TeamID, BidID: b.ID, Amount: b.Amount}
	}
	return nil
}

func (e *Engine) teamByID(id bson.ObjectID) *team.Team {
	for i := range e.teams {
		if e.teams[i].ID == id {
			return &e.teams[i]
		}
	}
	return nil
}

// bid validates and records one bid. The only Mongo write before the reply is
// the bid insert.
func (e *Engine) bid(ctx context.Context, p realtime.Peer, in *realtime.Inbound) ([]realtime.Event, bool, error) {
	start := time.Now()
	if !e.canBid(p) {
		return nil, false, apperr.Forbidden()
	}

	// The bidding team: an owner's own, or the one an admin names.
	var teamID bson.ObjectID
	if p.Role == realtime.RoleOwner {
		teamID = *p.TeamID // canBid guarantees it is set
		if in.TeamID != "" {
			id, err := bson.ObjectIDFromHex(in.TeamID)
			if err != nil {
				return nil, false, apperr.Validation(map[string]string{"teamId": "invalid id"})
			}
			if id != teamID {
				return nil, false, apperr.Forbidden()
			}
		}
	} else {
		if in.TeamID == "" {
			return nil, false, apperr.Validation(map[string]string{"teamId": "required"})
		}
		id, err := bson.ObjectIDFromHex(in.TeamID)
		if err != nil {
			return nil, false, apperr.Validation(map[string]string{"teamId": "invalid id"})
		}
		teamID = id
	}
	lotID, err := bson.ObjectIDFromHex(in.LotID)
	if err != nil {
		return nil, false, apperr.Validation(map[string]string{"lotId": "invalid id"})
	}

	if err := e.requireLive(); err != nil {
		return nil, false, err
	}
	if e.lot == nil || e.player == nil || e.lot.Status != LotOpen || e.lot.ID != lotID {
		return nil, false, apperr.New(http.StatusConflict, apperr.LotClosed, "This lot is closed.")
	}
	t := e.teamByID(teamID)
	if t == nil {
		return nil, false, apperr.NotFound("team")
	}
	if e.lot.Top != nil && e.lot.Top.TeamID == teamID {
		return nil, false, apperr.New(http.StatusConflict, apperr.AlreadyTop, t.Name+" already has the top bid.")
	}
	rules := e.auction.Rules
	if err := CheckBid(rules, *t, e.player.Role, e.player.Overseas, in.Amount, MinNext(rules.Increments, e.lot.Top, e.player.BasePrice)); err != nil {
		return nil, false, err
	}

	source := SourceAuctioneer
	if p.Role == realtime.RoleOwner {
		source = SourceOwner
	}
	b := Bid{
		ID: bson.NewObjectID(), AuctionID: e.auctionID, LotID: lotID, TeamID: teamID, PlacedBy: p.UserID,
		Amount: in.Amount, Source: source, CreatedAt: mongox.Now(),
	}
	pre := e.stateOf()
	insertStart := time.Now()
	if err := e.repo.insertBid(dbCtx(ctx), b); err != nil {
		// The write may have committed before the error (timeout, dropped
		// connection). Retry once with the same _id: success or a duplicate
		// key both mean the bid is stored.
		rctx, cancel := context.WithTimeout(dbCtx(ctx), bidRetryBudget)
		err2 := e.repo.insertBid(rctx, b)
		cancel()
		if err2 != nil && !mongo.IsDuplicateKeyError(err2) {
			return e.recoverBid(ctx, b.ID, pre, apperr.Internal(err2))
		}
		e.log.Warn("bid insert needed a retry", zap.Error(err))
	}
	insertDur := time.Since(insertStart)
	e.bidSinceTick = true

	e.bids = append(e.bids, b)
	e.lot.Top = &Top{TeamID: teamID, BidID: b.ID, Amount: b.Amount}
	e.topDirty = true
	ev := []realtime.Event{{T: EvBid, Data: bidData{
		Bid: snapBid(&b), Top: e.lot.Top, NextMin: MinNext(rules.Increments, e.lot.Top, e.player.BasePrice),
	}}}
	d := time.Since(start)
	lvl, msg := zap.DebugLevel, "bid accepted"
	if d > bidSlowAfter {
		lvl, msg = zap.WarnLevel, "bid accepted slowly"
	}
	if ce := e.log.Check(lvl, msg); ce != nil { // no field allocation when the level is off
		ce.Write(zap.Float64("durationMs", float64(d.Microseconds())/1000),
			zap.Float64("insertMs", float64(insertDur.Microseconds())/1000))
	}
	return ev, false, nil
}

// undo retracts the lot's last live bid. It is allowed while paused. An
// optional bidId pins the bid the admin meant to undo.
func (e *Engine) undo(ctx context.Context, in *realtime.Inbound) ([]realtime.Event, error) {
	lotID, err := bson.ObjectIDFromHex(in.LotID)
	if err != nil {
		return nil, apperr.Validation(map[string]string{"lotId": "invalid id"})
	}
	if e.lot == nil || e.lot.Status != LotOpen || e.lot.ID != lotID {
		return nil, apperr.New(http.StatusConflict, apperr.LotClosed, "This lot is closed.")
	}
	n := len(e.bids)
	if n == 0 {
		return nil, apperr.New(http.StatusConflict, apperr.NoBids, "There are no bids to undo.")
	}
	last := e.bids[n-1]
	// bidId is the bid the admin saw on top. When it no longer is (a new bid
	// landed, or a double press already undid it) nothing is undone.
	if in.BidID != "" {
		seen, err := parseID("bidId", in.BidID)
		if err != nil {
			return nil, err
		}
		if seen != last.ID {
			return nil, apperr.Conflict("A new bid just came in.")
		}
	}
	if err := e.repo.markUndone(ctx, last.ID); err != nil {
		return nil, apperr.Internal(err)
	}
	e.bids = e.bids[:n-1]
	e.lot.Top = topOf(e.bids)
	e.topDirty = true
	e.bidSinceTick = true
	return []realtime.Event{e.undoneEvent(last.ID)}, nil
}

func (e *Engine) undoneEvent(bidID bson.ObjectID) realtime.Event {
	return realtime.Event{T: EvBidUndone, Data: undoneData{
		BidID: bidID, Top: e.lot.Top, NextMin: MinNext(e.auction.Rules.Increments, e.lot.Top, e.player.BasePrice),
	}}
}

// recoverBid settles a bid whose insert failed twice. The bid may still be in
// Mongo, so the room reloads: if the bid is the last live bid it landed and
// goes out as normal; otherwise, when the reloaded state differs, clients are
// told to resync next to the error ack.
func (e *Engine) recoverBid(ctx context.Context, bidID bson.ObjectID, pre opState, opErr error) ([]realtime.Event, bool, error) {
	rctx, cancel := context.WithTimeout(dbCtx(ctx), opBudget)
	defer cancel()
	if err := e.Load(rctx); err != nil {
		e.markStale(err)
		return nil, false, opErr
	}
	post := e.stateOf()
	if post.topBid == bidID && e.lot != nil && e.player != nil {
		n := len(e.bids)
		return []realtime.Event{{T: EvBid, Data: bidData{
			Bid: snapBid(&e.bids[n-1]), Top: e.lot.Top,
			NextMin: MinNext(e.auction.Rules.Increments, e.lot.Top, e.player.BasePrice),
		}}}, false, nil
	}
	if post != pre {
		return []realtime.Event{{T: EvResync, Data: struct{}{}}}, false, opErr
	}
	return nil, false, opErr
}

// flushTop writes the denormalised top bid of the open lot. It runs after the
// bid event went out (next admin op, tick or close); the bids collection, not
// this cache, is what a reload trusts, so a failure only logs.
func (e *Engine) flushTop(ctx context.Context) {
	if !e.topDirty {
		return
	}
	// Clearing the flag before the write is fine: lots.top is only a cache,
	// reload derives the top from the bids, and the next bid marks it dirty
	// again. A failed write is not retried.
	e.topDirty = false
	if e.lot == nil {
		return
	}
	ctx, cancel := context.WithTimeout(dbCtx(ctx), topFlushBudget)
	defer cancel()
	if err := e.repo.setTop(ctx, e.lot.ID, e.lot.Top); err != nil {
		e.log.Warn("storing the top bid failed", zap.Error(err))
	}
}
