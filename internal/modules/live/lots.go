package live

import (
	"context"
	"math/rand/v2"
	"net/http"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/player"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
)

type openedData struct {
	Lot   *SnapLot   `json:"lot"`
	Teams []SnapTeam `json:"teams"`
}

type skippedData struct {
	LotID    bson.ObjectID `json:"lotId"`
	PlayerID bson.ObjectID `json:"playerId"`
}

// liveStateOf returns a copy of the current live state (zero when none).
func (e *Engine) liveStateOf() auction.LiveState {
	if ls := e.auction.LiveState; ls != nil {
		c := *ls
		c.Skipped = slices.Clone(ls.Skipped)
		return c
	}
	return auction.LiveState{}
}

// currentSet returns the set of the last lot's player, which NextPlayer
// finishes before moving on. It is read once and then kept up to date as lots
// open.
func (e *Engine) currentSet(ctx context.Context) string {
	if e.lastSetOK {
		return e.lastSet
	}
	if e.auction.LiveState == nil || e.auction.LiveState.LotNo == 0 {
		e.lastSetOK = true // genuinely no lot yet
		return ""
	}
	l, ok, err := e.repo.lastLot(ctx, e.auctionID)
	if err != nil || !ok {
		return "" // unknown; ask again next time
	}
	p, err := e.d.Players.Get(ctx, e.auctionID, l.PlayerID)
	if err != nil {
		return ""
	}
	e.lastSet, e.lastSetOK = p.Set, true
	return e.lastSet
}

// openLot puts a player on the block: the given one, a random upcoming one or
// the next in order. With nothing left it ends the auction or reports
// NO_PLAYERS.
func (e *Engine) openLot(ctx context.Context, p realtime.Peer, playerHex string, random bool) ([]realtime.Event, error) {
	if err := e.requireLive(); err != nil {
		return nil, err
	}
	if e.lot != nil {
		return nil, apperr.New(http.StatusConflict, apperr.LotOpen, "A lot is already open.")
	}

	var (
		pickID     bson.ObjectID
		fromUnsold bool
	)
	if playerHex != "" {
		id, err := bson.ObjectIDFromHex(playerHex)
		if err != nil {
			return nil, apperr.Validation(map[string]string{"playerId": "invalid id"})
		}
		cur, err := e.d.Players.Get(ctx, e.auctionID, id)
		if err != nil {
			return nil, err
		}
		if cur.Status != player.StatusUpcoming && cur.Status != player.StatusUnsold {
			return nil, apperr.Conflict("Player is no longer available.")
		}
		pickID, fromUnsold = id, cur.Status == player.StatusUnsold
	} else {
		items, err := e.d.Players.Queue(ctx, e.auctionID, player.StatusUpcoming)
		if err != nil {
			return nil, err
		}
		ls := e.liveStateOf()
		switch {
		case len(items) == 0:
			return e.queueEmpty(ctx, p)
		case random:
			pickID = items[rand.IntN(len(items))].ID
		default:
			var ok bool
			if pickID, ok = NextPlayer(e.auctionID, items, ls.Skipped, e.currentSet(ctx)); !ok {
				return e.queueEmpty(ctx, p)
			}
		}
	}

	ls := e.liveStateOf()
	round := ls.Round
	if round == "" {
		round = RoundMain
	}
	now := mongox.Now()
	lot := Lot{
		ID: bson.NewObjectID(), AuctionID: e.auctionID, PlayerID: pickID, LotNo: ls.LotNo + 1,
		Round: round, Status: LotOpen, OpenedAt: now, FromUnsold: fromUnsold,
	}
	from := []string{player.StatusUpcoming}
	if fromUnsold {
		from = []string{player.StatusUnsold}
	}
	next := auction.LiveState{LotID: &lot.ID, LotNo: lot.LotNo, Round: round,
		Skipped: slices.DeleteFunc(ls.Skipped, func(s bson.ObjectID) bool { return s == pickID })}
	if len(next.Skipped) == 0 {
		next.Skipped = nil
	}

	var onBlock player.Player
	err := mongox.WithTx(ctx, e.d.DB.Client(), func(ctx context.Context) error {
		var err error
		if onBlock, err = e.d.Players.Transition(ctx, e.auctionID, pickID, from, player.StatusOnBlock, nil); err != nil {
			return err
		}
		if fromUnsold {
			if err := e.d.Auctions.IncCounts(ctx, e.auctionID, map[string]int{"unsold": -1}); err != nil {
				return err
			}
		}
		if err := e.repo.insertLot(ctx, lot); err != nil {
			return apperr.Internal(err)
		}
		return e.d.Auctions.SetLiveState(ctx, e.auctionID, next)
	})
	if err != nil {
		return nil, apperr.As(err)
	}

	if teams, err := e.d.Teams.List(ctx, e.auctionID); err == nil {
		e.teams = teams
	} else {
		e.log.Warn("team reload on lot open failed; using cached teams", zap.Error(err))
	}
	e.auction.LiveState = &next
	if fromUnsold {
		e.auction.Counts.Unsold--
	}
	e.lastSet, e.lastSetOK = onBlock.Set, true
	e.lot, e.player, e.bids, e.lastClosed = &lot, &onBlock, nil, nil
	return []realtime.Event{{T: EvLotOpened, Data: openedData{Lot: e.snapLot(), Teams: e.snapTeams()}}}, nil
}

// queueEmpty handles next/random with nothing upcoming: the auction ends when
// no unsold players remain, otherwise the admin chooses.
func (e *Engine) queueEmpty(ctx context.Context, p realtime.Peer) ([]realtime.Event, error) {
	fresh, err := e.d.Auctions.Get(ctx, e.auctionID)
	if err != nil {
		return nil, err
	}
	e.auction.Counts = fresh.Counts
	if fresh.Counts.Unsold == 0 {
		return e.complete(ctx, p, true)
	}
	return nil, apperr.New(http.StatusConflict, apperr.NoPlayers,
		"Main list done. Start the unsold round or end the auction.")
}

// skip puts the open lot's player back in the queue behind the others.
func (e *Engine) skip(ctx context.Context, _ realtime.Peer) ([]realtime.Event, error) {
	if e.lot == nil || e.player == nil {
		return nil, apperr.New(http.StatusConflict, apperr.LotClosed, "No lot is open.")
	}
	if len(e.bids) > 0 {
		return nil, apperr.Conflict("Undo bids before skipping.")
	}
	lot := *e.lot

	ls := e.liveStateOf()
	next := auction.LiveState{LotNo: ls.LotNo, Round: ls.Round, PausedAt: ls.PausedAt, Skipped: append(slices.DeleteFunc(ls.Skipped,
		func(s bson.ObjectID) bool { return s == lot.PlayerID }), lot.PlayerID)}
	prior := player.StatusUpcoming
	if lot.FromUnsold {
		prior = player.StatusUnsold
	}
	closedAt := mongox.Now()

	err := mongox.WithTx(ctx, e.d.DB.Client(), func(ctx context.Context) error {
		ok, err := e.repo.closeLot(ctx, lot.ID, LotOpen, LotCancelled, nil, &closedAt)
		if err != nil {
			return apperr.Internal(err)
		}
		if !ok {
			return apperr.Conflict("The lot is no longer open.")
		}
		if _, err := e.d.Players.Transition(ctx, e.auctionID, lot.PlayerID, []string{player.StatusOnBlock}, prior, nil); err != nil {
			return err
		}
		if lot.FromUnsold {
			if err := e.d.Auctions.IncCounts(ctx, e.auctionID, map[string]int{"unsold": 1}); err != nil {
				return err
			}
		}
		return e.d.Auctions.SetLiveState(ctx, e.auctionID, next)
	})
	if err != nil {
		return nil, apperr.As(err)
	}

	e.auction.LiveState = &next
	if lot.FromUnsold {
		e.auction.Counts.Unsold++
	}
	e.lot, e.player, e.bids, e.lastClosed = nil, nil, nil, nil
	return []realtime.Event{{T: EvLotSkipped, Data: skippedData{LotID: lot.ID, PlayerID: lot.PlayerID}}}, nil
}

// unsoldRound moves every unsold player back to upcoming for another pass.
func (e *Engine) unsoldRound(ctx context.Context, p realtime.Peer) ([]realtime.Event, error) {
	if e.auction.Status != auction.StatusLive && e.auction.Status != auction.StatusPaused {
		return nil, apperr.New(http.StatusConflict, apperr.NotLive, "The auction is not live.")
	}
	if e.lot != nil {
		return nil, apperr.New(http.StatusConflict, apperr.LotOpen, "Close or skip the open lot first.")
	}
	items, err := e.d.Players.Queue(ctx, e.auctionID, player.StatusUpcoming)
	if err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, apperr.Conflict("Finish the main list first.")
	}
	fresh, err := e.d.Auctions.Get(ctx, e.auctionID)
	if err != nil {
		return nil, err
	}
	e.auction.Counts = fresh.Counts
	if fresh.Counts.Unsold == 0 {
		return nil, apperr.New(http.StatusConflict, apperr.NoPlayers, "There are no unsold players.")
	}

	ls := e.liveStateOf()
	next := auction.LiveState{LotNo: ls.LotNo, Round: RoundUnsold, PausedAt: ls.PausedAt}
	var n int64
	err = mongox.WithTx(ctx, e.d.DB.Client(), func(ctx context.Context) error {
		var err error
		if n, err = e.d.Players.RequeueUnsold(ctx, e.auctionID); err != nil {
			return err
		}
		if err := e.d.Auctions.IncCounts(ctx, e.auctionID, map[string]int{"unsold": -int(n)}); err != nil {
			return err
		}
		return e.d.Auctions.SetLiveState(ctx, e.auctionID, next)
	})
	if err != nil {
		return nil, apperr.As(err)
	}

	e.auction.LiveState = &next
	e.auction.Counts.Unsold -= int(n)
	e.queueActivity(p, activity.TypeUnsoldRound, bson.M{"count": n})
	return []realtime.Event{{T: EvRoundUnsold, Data: roundData{Count: n}}}, nil
}
