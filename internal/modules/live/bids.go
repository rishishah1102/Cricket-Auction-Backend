package live

import (
	"context"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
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

	bidSlowAfter = 50 * time.Millisecond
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
		if in.TeamID != "" && in.TeamID != teamID.Hex() {
			return nil, false, apperr.Forbidden()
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
	if err := CheckBid(rules, *t, e.player.Overseas, in.Amount, MinNext(rules.Increments, e.lot.Top, e.player.BasePrice)); err != nil {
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
	insertStart := time.Now()
	if err := e.repo.insertBid(dbCtx(ctx), b); err != nil {
		return nil, false, apperr.Internal(err)
	}
	insertDur := time.Since(insertStart)

	e.bids = append(e.bids, b)
	e.lot.Top = &Top{TeamID: teamID, BidID: b.ID, Amount: b.Amount}
	e.topDirty = true
	ev := []realtime.Event{{T: EvBid, Data: bidData{
		Bid: snapBid(&b), Top: e.lot.Top, NextMin: MinNext(rules.Increments, e.lot.Top, e.player.BasePrice),
	}}}
	d := time.Since(start)
	fields := []zap.Field{
		zap.Float64("durationMs", float64(d.Microseconds())/1000),
		zap.Float64("insertMs", float64(insertDur.Microseconds())/1000),
	}
	if d > bidSlowAfter {
		e.log.Warn("bid accepted slowly", fields...)
	} else {
		e.log.Debug("bid accepted", fields...)
	}
	return ev, false, nil
}

// undo retracts the lot's last live bid. It is allowed while paused.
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
	if err := e.repo.markUndone(ctx, last.ID); err != nil {
		return nil, apperr.Internal(err)
	}
	e.bids = e.bids[:n-1]
	e.lot.Top = topOf(e.bids)
	e.topDirty = true
	return []realtime.Event{e.undoneEvent(last.ID)}, nil
}

func (e *Engine) undoneEvent(bidID bson.ObjectID) realtime.Event {
	return realtime.Event{T: EvBidUndone, Data: undoneData{
		BidID: bidID, Top: e.lot.Top, NextMin: MinNext(e.auction.Rules.Increments, e.lot.Top, e.player.BasePrice),
	}}
}

// flushTop writes the denormalised top bid of the open lot. It runs after the
// bid event went out (next admin op, tick or close); the bids collection, not
// this cache, is what a reload trusts, so a failure only logs.
func (e *Engine) flushTop(ctx context.Context) {
	if !e.topDirty {
		return
	}
	e.topDirty = false
	if e.lot == nil {
		return
	}
	if err := e.repo.setTop(dbCtx(ctx), e.lot.ID, e.lot.Top); err != nil {
		e.log.Warn("storing the top bid failed", zap.Error(err))
	}
}
