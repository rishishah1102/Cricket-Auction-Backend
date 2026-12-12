package live

import (
	"net/http"
	"strings"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

// fallbackStep is the step used if increments are empty, which Plan 1
// validation (ValidateRules) rules out; it only keeps bids moving.
const fallbackStep money.Cr = 5

// StepFor returns the bid step that applies above top: the first band whose
// limit is open or strictly above top (so 1.00 steps by the next band). If no
// band matches it uses the last band's step.
func StepFor(incs []auction.Increment, top money.Cr) money.Cr {
	for i := range incs {
		if incs[i].UpTo == 0 || top < incs[i].UpTo {
			return incs[i].Step
		}
	}
	if n := len(incs); n > 0 {
		return incs[n-1].Step
	}
	return fallbackStep
}

// MinNext is the lowest acceptable next bid: base when nobody has bid, else
// the top plus one step.
func MinNext(incs []auction.Increment, top *Top, base money.Cr) money.Cr {
	if top == nil {
		return base
	}
	return top.Amount + StepFor(incs, top.Amount)
}

// Reserve is the purse a team must keep to fill its minimum squad at base
// price after buying one more player.
func Reserve(r auction.Rules, squadCount int) money.Cr {
	if !r.ReserveForMinSquad {
		return 0
	}
	n := r.SquadMin - squadCount - 1
	if n <= 0 {
		return 0
	}
	return r.BasePrice * money.Cr(n)
}

// MaxBid is the most the team can bid right now: purse left minus the
// reserve, never below zero, and zero when the squad is full.
func MaxBid(r auction.Rules, t team.Team) money.Cr {
	if t.Squad.Count >= r.SquadMax {
		return 0
	}
	m := t.Purse.Total - t.Purse.Spent - Reserve(r, t.Squad.Count)
	if m < 0 {
		return 0
	}
	return m
}

// RoleShort reports the role minimums a team could no longer meet after
// buying one more player of role: the open slots left (squadMax minus the new
// count) must cover every role still under its minimum. It returns the role
// labels that would be short, or nil when the buy is fine.
func RoleShort(r auction.Rules, sq team.Squad, role cricket.Role) []string {
	type need struct {
		label     string
		min, have int
		role      cricket.Role
	}
	needs := []need{
		{"wicket-keepers", r.MinWK, sq.WK, cricket.Keeper},
		{"batters", r.MinBat, sq.Bat, cricket.Batter},
		{"all-rounders", r.MinAR, sq.AR, cricket.AllRounder},
		{"bowlers", r.MinBowl, sq.Bowl, cricket.Bowler},
	}
	total, short := 0, []string{}
	for _, n := range needs {
		have := n.have
		if n.role == role {
			have++
		}
		if n.min > have {
			total += n.min - have
			short = append(short, n.label)
		}
	}
	if sq.Count+1+total <= r.SquadMax {
		return nil
	}
	return short
}

// CheckBid validates a bid by team t on a player, in a fixed order: minimum,
// squad size, overseas cap, role minimums, purse.
func CheckBid(r auction.Rules, t team.Team, role cricket.Role, overseas bool, amount, minNext money.Cr) error {
	if amount < minNext {
		return apperr.New(http.StatusUnprocessableEntity, apperr.BidTooLow,
			"Minimum bid is "+r.Fmt(minNext)+".")
	}
	if t.Squad.Count >= r.SquadMax {
		return apperr.New(http.StatusUnprocessableEntity, apperr.SquadFull, t.Name+"'s squad is full.")
	}
	if overseas && t.Squad.Overseas >= r.OverseasMax {
		return apperr.New(http.StatusUnprocessableEntity, apperr.OverseasLimit,
			t.Name+" has reached its overseas player limit.")
	}
	if short := RoleShort(r, t.Squad, role); short != nil {
		return apperr.New(http.StatusUnprocessableEntity, apperr.RoleMinimums,
			t.Name+" must keep its remaining slots for "+strings.Join(short, " and ")+" to meet the role minimums.")
	}
	if max := MaxBid(r, t); amount > max {
		msg := t.Name + " can bid at most " + r.Fmt(max) + "."
		if res := Reserve(r, t.Squad.Count); res > 0 {
			msg = t.Name + " can bid at most " + r.Fmt(max) + " (" + r.Fmt(res) +
				" is reserved to fill the minimum squad)."
		}
		return apperr.New(http.StatusUnprocessableEntity, apperr.PurseExceeded, msg)
	}
	return nil
}
