package live

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/player"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/realtime"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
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
			return lotDiverged()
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

// Lot-closing ops and their events.
const (
	OpSold     = "sold"
	OpUnsold   = "unsold"
	OpUndoSale = "undoSale"

	EvLotSold    = "lot.sold"
	EvLotUnsold  = "lot.unsold"
	EvSaleUndone = "sale.undone"

	// closeBudget bounds sold, unsold and undoSale: one transaction (spec 5.2).
	closeBudget = 10 * time.Second
)

const onlyLastSale = "Only the last sale can be undone here. Use Release on the player for older sales."

// lotDiverged reports that Mongo no longer holds the lot in the state the room
// believes (an earlier op committed with an unknown result and the reload
// after it failed too, or a second room ran briefly during a deploy). It is INTERNAL on purpose: Handle then runs recover,
// which reloads the room and, when the op's effect is already there, answers
// with its normal event instead of an error the admin can never get past.
func lotDiverged() error {
	return apperr.Internal(errors.New("lot state diverged from the room"))
}

type soldData struct {
	LotID      bson.ObjectID  `json:"lotId"`
	LotNo      int            `json:"lotNo"`
	PlayerID   bson.ObjectID  `json:"playerId"`
	PlayerName string         `json:"playerName"`
	TeamID     bson.ObjectID  `json:"teamId"`
	Price      money.Cr       `json:"price"`
	Team       *SnapTeam      `json:"team"`
	Counts     auction.Counts `json:"counts"`
}

type unsoldData struct {
	LotID      bson.ObjectID  `json:"lotId"`
	LotNo      int            `json:"lotNo"`
	PlayerID   bson.ObjectID  `json:"playerId"`
	PlayerName string         `json:"playerName"`
	Counts     auction.Counts `json:"counts"`
}

type saleUndoneData struct {
	Lot    *SnapLot       `json:"lot"`
	Team   *SnapTeam      `json:"team"`
	Counts auction.Counts `json:"counts"`
}

// saleActivity is the data of a lot.sold or lot.sale_undone entry. The price
// is stored as crore text ("0.25"): activity data is a free-form document, and
// a raw money.Cr would read back as hundredths.
func saleActivity(name string, number int, teamName string, price money.Cr) bson.M {
	b, _ := price.MarshalJSON()
	return bson.M{"name": name, "number": number, "team": teamName, "price": string(b)}
}

func (e *Engine) teamName(id bson.ObjectID) string {
	if t := e.teamByID(id); t != nil {
		return t.Name
	}
	return ""
}

func (e *Engine) snapTeamByID(id bson.ObjectID) *SnapTeam {
	if t := e.teamByID(id); t != nil {
		st := e.snapTeam(t)
		return &st
	}
	return nil
}

func (e *Engine) soldEvent(lc *LastClosed) realtime.Event {
	return realtime.Event{T: EvLotSold, Data: soldData{
		LotID: lc.LotID, LotNo: lc.LotNo, PlayerID: lc.PlayerID, PlayerName: lc.PlayerName, TeamID: *lc.TeamID,
		Price: lc.Price, Team: e.snapTeamByID(*lc.TeamID), Counts: e.auction.Counts,
	}}
}

func (e *Engine) unsoldEvent(lc *LastClosed) realtime.Event {
	return realtime.Event{T: EvLotUnsold, Data: unsoldData{
		LotID: lc.LotID, LotNo: lc.LotNo, PlayerID: lc.PlayerID, PlayerName: lc.PlayerName, Counts: e.auction.Counts,
	}}
}

func (e *Engine) saleUndoneEvent(teamID bson.ObjectID) realtime.Event {
	return realtime.Event{T: EvSaleUndone, Data: saleUndoneData{
		Lot: e.snapLot(), Team: e.snapTeamByID(teamID), Counts: e.auction.Counts,
	}}
}

// bookSquadChange mirrors a committed team.ApplySquadChange on the room's
// copy of the team, so the next bid check and every maxBid see the new purse
// and squad. Its guarded $inc succeeded inside the transaction, so applying
// the same delta here is exact. A team the room does not know (created over
// REST while live) makes it reload all teams instead.
func (e *Engine) bookSquadChange(ctx context.Context, teamID bson.ObjectID, spentDelta money.Cr, role cricket.Role, overseas bool, sign int) {
	t := e.teamByID(teamID)
	if t == nil {
		if teams, err := e.d.Teams.List(ctx, e.auctionID); err == nil {
			e.teams = teams
		} else {
			e.log.Warn("team reload after a squad change failed; using cached teams", zap.Error(err))
		}
		return
	}
	t.Purse.Spent += spentDelta
	t.Squad.Count += sign
	switch role.SquadField() {
	case "bat":
		t.Squad.Bat += sign
	case "bowl":
		t.Squad.Bowl += sign
	case "ar":
		t.Squad.AR += sign
	case "wk":
		t.Squad.WK += sign
	}
	if overseas {
		t.Squad.Overseas += sign
	}
}

// requireRunning gates the lot-closing ops, which also work while paused.
func (e *Engine) requireRunning() error {
	if e.auction.Status == auction.StatusLive || e.auction.Status == auction.StatusPaused {
		return nil
	}
	return apperr.New(http.StatusConflict, apperr.NotLive, "The auction is not live.")
}

func parseID(field, hex string) (bson.ObjectID, error) {
	if hex == "" {
		return bson.ObjectID{}, apperr.Validation(map[string]string{field: "required"})
	}
	id, err := bson.ObjectIDFromHex(hex)
	if err != nil {
		return bson.ObjectID{}, apperr.Validation(map[string]string{field: "invalid id"})
	}
	return id, nil
}

// sold sells the open lot to its top bidder at the top amount. in.BidID is the
// top bid the admin saw: a newer top means a bid landed first, and the admin
// decides again. The sale is one transaction (spec 5.2); any failure, a team
// guard included, aborts all of it and leaves the lot open.
func (e *Engine) sold(ctx context.Context, p realtime.Peer, in *realtime.Inbound) ([]realtime.Event, bool, error) {
	lotID, err := parseID("lotId", in.LotID)
	if err != nil {
		return nil, false, err
	}
	bidID, err := parseID("bidId", in.BidID)
	if err != nil {
		return nil, false, err
	}
	// A repeat of the sale that just went through (double-click, two admins).
	if lc := e.lastClosed; lc != nil && lc.LotID == lotID && lc.Status == LotSold {
		return nil, true, nil
	}
	if err := e.requireRunning(); err != nil {
		return nil, false, err
	}
	if e.lot == nil || e.player == nil || e.lot.ID != lotID {
		return nil, false, apperr.New(http.StatusConflict, apperr.LotClosed, "This lot is closed.")
	}
	if e.lot.Top == nil {
		return nil, false, apperr.New(http.StatusConflict, apperr.NoBids, "There are no bids on this lot.")
	}
	if e.lot.Top.BidID != bidID {
		return nil, false, apperr.Conflict("A new bid just came in.")
	}

	lot, top := *e.lot, *e.lot.Top
	now := mongox.Now()
	sale := player.Sale{TeamID: top.TeamID, LotID: lot.ID, Price: top.Amount, SoldAt: now}
	next := e.liveStateOf()
	next.LotID = nil

	var sold player.Player
	err = mongox.WithTx(ctx, e.d.DB.Client(), func(ctx context.Context) error {
		ok, err := e.repo.closeLot(ctx, lot.ID, LotOpen, LotSold, &top, &now)
		if err != nil {
			return apperr.Internal(err)
		}
		if !ok {
			return lotDiverged()
		}
		// The bids collection, not memory, is the truth: if another room
		// (overlapping deploy) or an unknown write moved the lot's latest live
		// bid, this room is behind and must not sell at its own top.
		latest, ok, err := e.repo.latestBid(ctx, lot.ID)
		if err != nil {
			return apperr.Internal(err)
		}
		if !ok || latest.ID != top.BidID || latest.Amount != top.Amount || latest.TeamID != top.TeamID {
			return lotDiverged()
		}
		if sold, err = e.d.Players.Transition(ctx, e.auctionID, lot.PlayerID,
			[]string{player.StatusOnBlock}, player.StatusSold, &sale); err != nil {
			return err
		}
		if err := e.d.Teams.ApplySquadChange(ctx, e.auctionID, top.TeamID, top.Amount, sold.Role, sold.Overseas, 1); err != nil {
			return err
		}
		if err := e.d.Auctions.IncCounts(ctx, e.auctionID, map[string]int{"sold": 1}); err != nil {
			return err
		}
		return e.d.Auctions.SetLiveState(ctx, e.auctionID, next)
	})
	if err != nil {
		return nil, false, apperr.As(err)
	}

	e.bookSquadChange(ctx, sale.TeamID, sale.Price, sold.Role, sold.Overseas, 1)
	e.auction.LiveState = &next
	e.auction.Counts.Sold++
	e.lastClosed = &LastClosed{LotID: lot.ID, LotNo: lot.LotNo, PlayerID: lot.PlayerID, PlayerName: sold.Name,
		Status: LotSold, TeamID: &sale.TeamID, Price: sale.Price}
	e.lot, e.player, e.bids, e.topDirty = nil, nil, nil, false
	e.queueActivity(p, activity.TypeLotSold, saleActivity(sold.Name, sold.Number, e.teamName(sale.TeamID), sale.Price))
	return []realtime.Event{e.soldEvent(e.lastClosed)}, false, nil
}

// unsold closes the open lot without a sale. It needs a lot with no live
// bids: the admin undoes them or sells to the top bidder.
func (e *Engine) unsold(ctx context.Context, p realtime.Peer, in *realtime.Inbound) ([]realtime.Event, bool, error) {
	lotID, err := parseID("lotId", in.LotID)
	if err != nil {
		return nil, false, err
	}
	if lc := e.lastClosed; lc != nil && lc.LotID == lotID && lc.Status == LotUnsold {
		return nil, true, nil
	}
	if err := e.requireRunning(); err != nil {
		return nil, false, err
	}
	if e.lot == nil || e.player == nil || e.lot.ID != lotID {
		return nil, false, apperr.New(http.StatusConflict, apperr.LotClosed, "This lot is closed.")
	}
	if len(e.bids) > 0 {
		return nil, false, apperr.Conflict("Undo bids or sell to the top bidder.")
	}

	lot := *e.lot
	now := mongox.Now()
	next := e.liveStateOf()
	next.LotID = nil
	var out player.Player
	err = mongox.WithTx(ctx, e.d.DB.Client(), func(ctx context.Context) error {
		ok, err := e.repo.closeLot(ctx, lot.ID, LotOpen, LotUnsold, nil, &now)
		if err != nil {
			return apperr.Internal(err)
		}
		if !ok {
			return lotDiverged()
		}
		if out, err = e.d.Players.Transition(ctx, e.auctionID, lot.PlayerID,
			[]string{player.StatusOnBlock}, player.StatusUnsold, nil); err != nil {
			return err
		}
		if err := e.d.Auctions.IncCounts(ctx, e.auctionID, map[string]int{"unsold": 1}); err != nil {
			return err
		}
		return e.d.Auctions.SetLiveState(ctx, e.auctionID, next)
	})
	if err != nil {
		return nil, false, apperr.As(err)
	}

	e.auction.LiveState = &next
	e.auction.Counts.Unsold++
	e.lastClosed = &LastClosed{LotID: lot.ID, LotNo: lot.LotNo, PlayerID: lot.PlayerID, PlayerName: out.Name, Status: LotUnsold}
	e.lot, e.player, e.bids, e.topDirty = nil, nil, nil, false
	e.queueActivity(p, activity.TypeLotUnsold, bson.M{"name": out.Name, "number": out.Number})
	return []realtime.Event{e.unsoldEvent(e.lastClosed)}, false, nil
}

// undoSale reverses the auction's latest lot when it was sold: the lot opens
// again with its bids and top, the player goes back on the block and the team
// gets the price and the squad slot back, all in one transaction. Older sales
// go through REST release.
func (e *Engine) undoSale(ctx context.Context, p realtime.Peer, in *realtime.Inbound) ([]realtime.Event, bool, error) {
	lotID, err := parseID("lotId", in.LotID)
	if err != nil {
		return nil, false, err
	}
	if e.lot != nil {
		if e.lot.ID == lotID && e.reopened == lotID {
			return nil, true, nil // a repeat of the undo that reopened it
		}
		return nil, false, apperr.New(http.StatusConflict, apperr.LotOpen, "Close or skip the open lot first.")
	}
	if err := e.requireRunning(); err != nil {
		return nil, false, err
	}
	// Every lot is opened and closed by this room, and Load derives
	// lastClosed from the highest-numbered lot, so lastClosed is the
	// auction's last lot whenever it is set (a skip clears it). reopenLot
	// re-checks the status inside the transaction.
	lc := e.lastClosed
	if lc == nil || lc.LotID != lotID || lc.Status != LotSold || lc.TeamID == nil {
		return nil, false, apperr.Conflict(onlyLastSale)
	}
	// A closed lot's bids no longer change, so they load next to the
	// transaction instead of inside it (one round trip fewer).
	var (
		bids    []Bid
		lot     Lot
		onBlock player.Player
		sale    Top
	)
	g, gctx := errgroup.WithContext(dbCtx(ctx))
	g.Go(func() (err error) {
		if bids, err = e.repo.lotBids(gctx, lotID); err != nil {
			return apperr.Internal(err)
		}
		return nil
	})

	next := e.liveStateOf()
	next.LotID = &lotID
	err = mongox.WithTx(ctx, e.d.DB.Client(), func(ctx context.Context) error {
		var (
			ok  bool
			err error
		)
		if lot, ok, err = e.repo.reopenLot(ctx, lotID); err != nil {
			return apperr.Internal(err)
		}
		if !ok {
			return lotDiverged()
		}
		// The refund is the stored top, which the sell transaction wrote
		// together with the player's sale and the team's spend.
		if lot.Top == nil || lot.Top.TeamID != *lc.TeamID || lot.Top.Amount != lc.Price {
			return apperr.Internal(errors.New("sold lot has no top or it disagrees with the room"))
		}
		sale = *lot.Top
		if onBlock, err = e.d.Players.UndoSale(ctx, e.auctionID, lc.PlayerID, lotID); err != nil {
			if apperr.As(err).Code == apperr.ConflictCode {
				return apperr.Conflict("This player was released after the sale, so there is nothing to undo.")
			}
			return err
		}
		if err := e.d.Teams.ApplySquadChange(ctx, e.auctionID, sale.TeamID, -sale.Amount, onBlock.Role, onBlock.Overseas, -1); err != nil {
			return err
		}
		if err := e.d.Auctions.IncCounts(ctx, e.auctionID, map[string]int{"sold": -1}); err != nil {
			return err
		}
		// The reopened lot's round wins: an unsold round may have started
		// after this sale.
		next.Round = lot.Round
		return e.d.Auctions.SetLiveState(ctx, e.auctionID, next)
	})
	berr := g.Wait()
	if err != nil {
		return nil, false, apperr.As(err)
	}
	if berr != nil {
		return nil, false, berr // committed: recover reloads the reopened lot
	}

	stored := lot.Top
	lot.Top = topOf(bids) // bids are the source of truth; normally the sold top
	e.topDirty = lot.Top == nil || stored == nil || *lot.Top != *stored
	e.bookSquadChange(ctx, sale.TeamID, -sale.Amount, onBlock.Role, onBlock.Overseas, -1)
	e.auction.LiveState = &next
	e.auction.Counts.Sold--
	e.lot, e.player, e.bids, e.lastClosed = &lot, &onBlock, bids, nil
	e.reopened = lot.ID
	e.queueActivity(p, activity.TypeLotSaleUndone, saleActivity(onBlock.Name, onBlock.Number, e.teamName(sale.TeamID), sale.Amount))
	return []realtime.Event{e.saleUndoneEvent(sale.TeamID)}, false, nil
}
