package season

import (
	"sort"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/player"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/season/scoring"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
)

// How a scorecard player was matched.
const (
	MatchExact    = "exact"
	MatchLastName = "lastName"

	minLastWord = 3 // a last-name match needs a last word longer than 2 characters
)

// Matched is a scorecard result tied to an auction player. Result already has
// the duck taken back for bowlers.
type Matched struct {
	Candidate player.Candidate
	Result    scoring.Result
	How       string
}

// teamAliases maps IPL team names, short names and cities to one key
// (ported from master). Anything else compares case-insensitively.
var teamAliases = func() map[string]string {
	groups := map[string][]string{
		"csk":  {"csk", "chennai super kings", "chennai"},
		"mi":   {"mi", "mumbai indians", "mumbai"},
		"rcb":  {"rcb", "royal challengers bengaluru", "royal challengers bangalore", "bengaluru", "bangalore"},
		"rr":   {"rr", "rajasthan royals", "rajasthan"},
		"kkr":  {"kkr", "kolkata knight riders", "kolkata"},
		"srh":  {"srh", "sunrisers hyderabad", "hyderabad"},
		"dc":   {"dc", "delhi capitals", "delhi", "delhi daredevils"},
		"pbks": {"pbks", "punjab kings", "punjab", "kxip", "kings xi punjab"},
		"gt":   {"gt", "gujarat titans", "gujarat"},
		"lsg":  {"lsg", "lucknow super giants", "lucknow"},
	}
	m := map[string]string{}
	for k, names := range groups {
		for _, n := range names {
			m[n] = k
		}
	}
	return m
}()

func normName(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

func lastWord(s string) string {
	f := strings.Fields(normName(s))
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

func teamKey(s string) string {
	n := normName(s)
	if k, ok := teamAliases[n]; ok {
		return k
	}
	return n
}

// teamMatches reports whether a scorecard team and a player's real team are
// the same side.
func teamMatches(a, b string) bool {
	ka, kb := teamKey(a), teamKey(b)
	return ka != "" && ka == kb
}

// matchPlayers ties scorecard results to auction players in passes: Cricbuzz
// id, Cricbuzz name, name (all exact), then a unique same-team last name.
// Every scorecard player and every candidate is used at most once. Anything
// else is returned as unmatched (with a substring suggestion when exactly one
// same-team candidate fits), ambiguous, or conflict (the candidate is bound
// to another Cricbuzz id). The result is deterministic.
func matchPlayers(results []scoring.Result, cands []player.Candidate, fixtureTeams []string) ([]Matched, []UnmatchedName) {
	usedC := make([]bool, len(cands))
	done := make([]bool, len(results))
	type hit struct {
		i int
		m Matched
	}
	var got []hit
	um := map[int]UnmatchedName{}

	take := func(i, j int, how string) {
		r, c := results[i], cands[j]
		if c.Role == cricket.Bowler && r.Duck {
			r = r.WithoutDuck()
		}
		got = append(got, hit{i, Matched{Candidate: c, Result: r, How: how}})
		usedC[j], done[i] = true, true
	}
	stop := func(i int, reason string, js []int) {
		r := results[i]
		u := UnmatchedName{CricbuzzID: r.CricbuzzID, Name: r.Name, Team: r.TeamShort, Reason: reason, Points: r.Points}
		for _, j := range js {
			u.Candidates = append(u.Candidates, cands[j].ID)
			u.CandidateNames = append(u.CandidateNames, cands[j].Name)
		}
		um[i] = u
		done[i] = true
	}
	conflicts := func(r scoring.Result, c player.Candidate) bool {
		return c.CricbuzzID > 0 && r.CricbuzzID > 0 && c.CricbuzzID != r.CricbuzzID
	}
	teamOK := func(r scoring.Result, c player.Candidate) bool {
		if r.TeamShort != "" {
			return teamMatches(r.TeamShort, c.RealTeam)
		}
		for _, t := range fixtureTeams {
			if teamMatches(t, c.RealTeam) {
				return true
			}
		}
		return false
	}

	// Pass 1: Cricbuzz id.
	byID := map[int]int{}
	for j, c := range cands {
		if c.CricbuzzID > 0 {
			byID[c.CricbuzzID] = j
		}
	}
	for i, r := range results {
		if r.CricbuzzID <= 0 {
			continue
		}
		if j, ok := byID[r.CricbuzzID]; ok && !usedC[j] {
			take(i, j, MatchExact)
		}
	}

	// namePass matches a result only when exactly one candidate qualifies and
	// that candidate qualifies for no other result in the pass.
	namePass := func(how string, fits func(r scoring.Result, c player.Candidate) bool) {
		type hits struct{ ok, bad []int }
		per := map[int]hits{}
		perCand := map[int]int{}
		for i, r := range results {
			if done[i] {
				continue
			}
			var h hits
			for j, c := range cands {
				if usedC[j] || !fits(r, c) {
					continue
				}
				if conflicts(r, c) {
					h.bad = append(h.bad, j)
				} else {
					h.ok = append(h.ok, j)
				}
			}
			if len(h.ok)+len(h.bad) > 0 {
				per[i] = h
				for _, j := range h.ok {
					perCand[j]++
				}
			}
		}
		for i := range results {
			h, ok := per[i]
			if !ok {
				continue
			}
			switch {
			case len(h.ok) == 1 && perCand[h.ok[0]] == 1:
				take(i, h.ok[0], how)
			case len(h.ok) > 0:
				stop(i, ReasonAmbiguous, h.ok)
			default:
				stop(i, ReasonConflict, h.bad)
			}
		}
	}

	// Pass 2: Cricbuzz name. Pass 3: name. Pass 4: same-team last name.
	namePass(MatchExact, func(r scoring.Result, c player.Candidate) bool {
		return c.CricbuzzName != "" && normName(c.CricbuzzName) == normName(r.Name)
	})
	namePass(MatchExact, func(r scoring.Result, c player.Candidate) bool {
		return normName(c.Name) == normName(r.Name)
	})
	namePass(MatchLastName, func(r scoring.Result, c player.Candidate) bool {
		lw := lastWord(r.Name)
		if len([]rune(lw)) < minLastWord || !teamOK(r, c) {
			return false
		}
		return lastWord(c.Name) == lw || (c.CricbuzzName != "" && lastWord(c.CricbuzzName) == lw)
	})

	// Pass 5: a substring guess is only a suggestion.
	for i, r := range results {
		if done[i] {
			continue
		}
		rn := normName(r.Name)
		var sug []int
		for j, c := range cands {
			if usedC[j] || !teamOK(r, c) || len(rn) < minLastWord {
				continue
			}
			for _, n := range []string{c.Name, c.CricbuzzName} {
				cn := normName(n)
				if len(cn) >= minLastWord && (strings.Contains(cn, rn) || strings.Contains(rn, cn)) {
					sug = append(sug, j)
					break
				}
			}
		}
		if len(sug) != 1 {
			sug = nil
		}
		stop(i, ReasonUnmatched, sug)
	}

	sort.Slice(got, func(a, b int) bool { return got[a].i < got[b].i })
	matched := make([]Matched, len(got))
	for k, h := range got {
		matched[k] = h.m
	}
	idx := make([]int, 0, len(um))
	for i := range um {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	unmatched := make([]UnmatchedName, 0, len(idx))
	for _, i := range idx {
		unmatched = append(unmatched, um[i])
	}
	return matched, unmatched
}

// unmatchedMentions reports whether an unmatched list names one of the ids
// (or, for scorecard rows without an id, one of the lower-cased names).
func unmatchedMentions(list []UnmatchedName, ids map[int]bool, names map[string]bool) bool {
	for _, u := range list {
		if (u.CricbuzzID > 0 && ids[u.CricbuzzID]) || names[normName(u.Name)] {
			return true
		}
	}
	return false
}

// newCricbuzzIDs returns the ids to persist: matches of players that had none.
func newCricbuzzIDs(ms []Matched) map[bson.ObjectID]int {
	out := map[bson.ObjectID]int{}
	for _, m := range ms {
		if m.Candidate.CricbuzzID == 0 && m.Result.CricbuzzID > 0 {
			out[m.Candidate.ID] = m.Result.CricbuzzID
		}
	}
	return out
}
