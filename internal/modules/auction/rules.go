package auction

import (
	"fmt"
	"strconv"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

const (
	minPurse money.Cr = 100       // ₹1 Cr
	maxPurse money.Cr = 1_000_000 // ₹10,000 Cr
	maxSquad          = 50
)

// DefaultRules returns the rules a new auction starts with.
func DefaultRules() Rules {
	return Rules{
		Purse:       12000,
		BasePrice:   20,
		SquadMin:    18,
		SquadMax:    25,
		OverseasMax: 8,
		BidMode:     BidOwners,
		Increments: []Increment{
			{UpTo: 100, Step: 5},
			{UpTo: 200, Step: 10},
			{UpTo: 500, Step: 20},
			{UpTo: 0, Step: 25},
		},
		ReserveForMinSquad: true,
		Unit:               money.UnitCrore,
	}
}

// ValidateRules checks every rule and reports all failing fields at once
// (keys are prefixed, e.g. "rules.purse", "rules.increments[1].step").
func ValidateRules(r Rules) error {
	f := map[string]string{}

	if r.Purse < minPurse || r.Purse > maxPurse {
		f["purse"] = "must be between " + r.Fmt(minPurse) + " and " + r.Fmt(maxPurse)
	}
	if r.BasePrice <= 0 {
		f["basePrice"] = "must be greater than 0"
	} else if r.BasePrice > r.Purse {
		f["basePrice"] = "must not exceed the purse"
	}
	if r.SquadMin < 1 || r.SquadMin > maxSquad {
		f["squadMin"] = "must be between 1 and 50"
	}
	if r.SquadMax < r.SquadMin || r.SquadMax > maxSquad {
		f["squadMax"] = fmt.Sprintf("must be between squadMin (%d) and 50", r.SquadMin)
	}
	if r.OverseasMax < 0 || r.OverseasMax > r.SquadMax {
		f["overseasMax"] = "must be between 0 and squadMax"
	}
	if !money.ValidUnit(r.Unit) {
		f["unit"] = "must be one of: cr, l, k"
	}
	mins := 0
	for k, v := range map[string]int{"minBat": r.MinBat, "minBowl": r.MinBowl, "minAr": r.MinAR, "minWk": r.MinWK} {
		if v < 0 || v > maxSquad {
			f[k] = "must be between 0 and 50"
		}
		mins += v
	}
	if mins > r.SquadMax {
		f["minBat"] = fmt.Sprintf("role minimums add up to %d, more than squadMax (%d)", mins, r.SquadMax)
	}
	switch r.BidMode {
	case BidOwners, BidAuctioneer, BidBoth:
	default:
		f["bidMode"] = "must be one of: owners, auctioneer, both"
	}

	validateIncrements(r.Increments, f)

	// Teams must be able to afford a minimum squad at base price.
	if _, bad := f["purse"]; !bad && r.BasePrice > 0 && r.SquadMin >= 1 {
		if need := int64(r.BasePrice) * int64(r.SquadMin); int64(r.Purse) < need {
			f["purse"] = "must cover basePrice x squadMin (" + r.Fmt(money.Cr(need)) + ")"
		}
	}

	if len(f) > 0 {
		prefixed := make(map[string]string, len(f))
		for k, v := range f {
			prefixed["rules."+k] = v
		}
		return apperr.Validation(prefixed)
	}
	return nil
}

func validateIncrements(inc []Increment, f map[string]string) {
	if len(inc) == 0 {
		f["increments"] = "must have at least one band"
		return
	}
	var prev money.Cr
	for i, b := range inc {
		key := "increments[" + strconv.Itoa(i) + "]"
		if b.Step <= 0 {
			f[key+".step"] = "must be greater than 0"
		}
		last := i == len(inc)-1
		switch {
		case last && b.UpTo != 0:
			f[key+".upTo"] = "must be 0 (no limit) on the final band"
		case !last && b.UpTo == 0:
			f[key+".upTo"] = "only the final band may have no limit"
		case !last && b.UpTo <= prev:
			f[key+".upTo"] = "must be greater than the previous band"
		}
		if b.UpTo > 0 {
			prev = b.UpTo
		}
	}
}

func rulesEqual(a, b Rules) bool {
	if a.Purse != b.Purse || a.BasePrice != b.BasePrice || a.SquadMin != b.SquadMin ||
		a.SquadMax != b.SquadMax || a.OverseasMax != b.OverseasMax || a.BidMode != b.BidMode ||
		a.ReserveForMinSquad != b.ReserveForMinSquad || len(a.Increments) != len(b.Increments) ||
		a.MoneyUnit() != b.MoneyUnit() || a.MinBat != b.MinBat || a.MinBowl != b.MinBowl || a.MinAR != b.MinAR || a.MinWK != b.MinWK {
		return false
	}
	for i := range a.Increments {
		if a.Increments[i] != b.Increments[i] {
			return false
		}
	}
	return true
}

// rulesFor shapes rules to the auction kind. A local auction has no overseas
// players (the cap is set to the squad size so it never binds) and no role
// minimums, and may count in crore, lakh or thousand. An IPL-style auction
// always counts in crore.
func rulesFor(kind string, r Rules) Rules {
	if kind == KindLocal {
		r.OverseasMax = r.SquadMax
		r.MinBat, r.MinBowl, r.MinAR, r.MinWK = 0, 0, 0, 0
		if r.Unit == "" {
			r.Unit = money.UnitCrore
		}
		return r
	}
	r.Unit = money.UnitCrore
	return r
}
