package scoring

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
)

const duckDetail = "Duck (-2)"

// Breakdown shows how a player's points were made.
type Breakdown struct {
	Batting  int      `json:"batting"`
	Bowling  int      `json:"bowling"`
	Fielding int      `json:"fielding"`
	Bonus    int      `json:"bonus"`
	Details  []string `json:"details"`
}

// Result is one player's points for one scorecard.
type Result struct {
	CricbuzzID int       `json:"cricbuzzId"`
	Name       string    `json:"name"`
	TeamShort  string    `json:"teamShort"`
	Points     int       `json:"points"`
	Breakdown  Breakdown `json:"breakdown"`
	Duck       bool      `json:"duck"`
}

// WithoutDuck returns the result with the -2 duck penalty taken back (the
// duck does not apply to players whose role is bowler).
func (r Result) WithoutDuck() Result {
	if !r.Duck {
		return r
	}
	r.Duck = false
	r.Points += 2
	r.Breakdown.Batting += 2
	d := make([]string, 0, len(r.Breakdown.Details))
	for _, s := range r.Breakdown.Details {
		if s != duckDetail {
			d = append(d, s)
		}
	}
	r.Breakdown.Details = d
	return r
}

type seenKey struct{ name, team string }

type computer struct {
	res []Result
	idx map[string]int
}

func (c *computer) get(name string, id int, team string) *Result {
	k := strings.ToLower(name)
	i, ok := c.idx[k]
	if !ok {
		i = len(c.res)
		c.res = append(c.res, Result{CricbuzzID: id, Name: name, TeamShort: team})
		c.idx[k] = i
	}
	r := &c.res[i]
	if r.CricbuzzID == 0 {
		r.CricbuzzID = id
	}
	return r
}

func (c *computer) appear(r *Result) {
	if r.Breakdown.Bonus == 0 {
		r.Breakdown.Bonus = 4
		r.Breakdown.Details = append(r.Breakdown.Details, "Playing in match (+4)")
	}
}

// Ambiguity marks an outdec name that fits more than one player on the
// scorecard (for example "b Sharma" with two Sharmas bowling). Nobody is
// credited for it; the caller can surface it so an admin can fix points.
type Ambiguity struct {
	Role   string `json:"role"` // "bowler" or "fielder"
	Name   string `json:"name"` // as written in the outdec
	Outdec string `json:"outdec"`
}

// Compute returns the fantasy points of every player in the scorecard, in
// order of first appearance.
func Compute(sc cricbuzz.Scorecard) []Result {
	res, _ := ComputeWithNotes(sc)
	return res
}

// resolveBowler finds the bowling line a dismissal belongs to: an exact
// case-insensitive full name first, else the single line whose last word
// matches. It returns -1 for none and amb=true when several lines match.
func resolveBowler(bowlers []cricbuzz.Bowler, name string) (idx int, amb bool) {
	for j, b := range bowlers {
		if strings.EqualFold(strings.TrimSpace(b.Name), name) {
			return j, false
		}
	}
	idx = -1
	for j, b := range bowlers {
		if namesMatch(name, b.Name) {
			if idx >= 0 {
				return -1, true
			}
			idx = j
		}
	}
	return idx, false
}

// ComputeWithNotes is Compute plus the ambiguous outdec names (nil when
// there are none).
func ComputeWithNotes(sc cricbuzz.Scorecard) ([]Result, []Ambiguity) {
	var notes []Ambiguity
	// Parse every outdec exactly once.
	nBat, nBowl := 0, 0
	for _, in := range sc.Innings {
		nBat += len(in.Batters)
		nBowl += len(in.Bowlers)
	}
	dis := make([][]Dismissal, len(sc.Innings))
	allDis := make([]Dismissal, 0, nBat)
	batNames := make([]string, 0, nBat)
	bowlNames := make([]string, 0, nBowl)
	for i, in := range sc.Innings {
		dis[i] = make([]Dismissal, len(in.Batters))
		for j, b := range in.Batters {
			dis[i][j] = ParseDismissal(b.OutDesc)
			batNames = append(batNames, b.Name)
		}
		allDis = append(allDis, dis[i]...)
		for _, b := range in.Bowlers {
			bowlNames = append(bowlNames, b.Name)
		}
	}
	aliases := buildAliases(batNames, bowlNames, allDis)

	// Which bowling line took each wicket (flat, aligned with the batters).
	who := make([]int, 0, nBat)
	for i, in := range sc.Innings {
		for j, b := range in.Batters {
			d := dis[i][j]
			idx := -1
			if d.Bowler != "" && d.Kind != RunOut {
				var amb bool
				if idx, amb = resolveBowler(in.Bowlers, d.Bowler); amb {
					notes = append(notes, Ambiguity{"bowler", d.Bowler, b.OutDesc})
				}
			}
			who = append(who, idx)
		}
	}
	off := 0

	c := &computer{res: make([]Result, 0, nBat+nBowl), idx: make(map[string]int, nBat+nBowl)}
	seen := make(map[seenKey]struct{}, nBat)

	for i, in := range sc.Innings {
		team := teamOf(in)
		other := otherTeam(sc.Innings, i)

		for j, b := range in.Batters {
			name, _ := aliases.resolve(b.Name)
			k := seenKey{strings.ToLower(name), team}
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			r := c.get(name, b.ID, team)
			pts, details, duck := calcBatting(b, dis[i][j])
			r.Breakdown.Batting += pts
			r.Breakdown.Details = append(r.Breakdown.Details, details...)
			r.Duck = r.Duck || duck
			c.appear(r)
		}

		for bi, b := range in.Bowlers {
			name, _ := aliases.resolve(b.Name)
			r := c.get(name, b.ID, other)
			pts, details := calcBowling(b, bi, dis[i], who[off:off+len(dis[i])])
			r.Breakdown.Bowling += pts
			r.Breakdown.Details = append(r.Breakdown.Details, details...)
			c.appear(r)
		}
		off += len(dis[i])
	}

	// Fielding: the fielders belong to the team that was not batting. A name
	// that fits several players is credited to nobody and reported.
	catches := make(map[int]int)
	foff := 0
	for i, in := range sc.Innings {
		other := otherTeam(sc.Innings, i)
		for j, d := range dis[i] {
			field := func(name string, pts int, detail string) *Result {
				if name == "" {
					return nil
				}
				canon, ok := aliases.resolve(name)
				if !ok {
					notes = append(notes, Ambiguity{"fielder", name, in.Batters[j].OutDesc})
					return nil
				}
				r := c.get(canon, 0, other)
				r.Breakdown.Fielding += pts
				r.Breakdown.Details = append(r.Breakdown.Details, detail)
				return r
			}
			switch d.Kind {
			case Caught:
				if r := field(d.Fielder, 8, "Catch (+8)"); r != nil {
					catches[c.idx[strings.ToLower(r.Name)]]++
				}
			case CaughtAndBowled:
				// The catcher is the bowler of this dismissal; an ambiguous
				// bowler was already reported once.
				if bi := who[foff+j]; bi >= 0 {
					if r := field(in.Bowlers[bi].Name, 8, "Catch (+8)"); r != nil {
						catches[c.idx[strings.ToLower(r.Name)]]++
					}
				}
			case Stumped:
				field(d.Fielder, 12, "Stumping (+12)")
			case RunOut:
				if d.Direct {
					field(d.Thrower, 12, "Run out direct hit (+12)")
					continue
				}
				field(d.Thrower, 6, "Run out throw (+6)")
				field(d.Assist, 6, "Run out assist (+6)")
			}
		}
		foff += len(dis[i])
	}
	for i := range c.res {
		if n := catches[i]; n >= 3 {
			c.res[i].Breakdown.Fielding += 4
			c.res[i].Breakdown.Details = append(c.res[i].Breakdown.Details, fmt.Sprintf("%d catches bonus (+4)", n))
		}
	}

	for i := range c.res {
		r := &c.res[i]
		if r.Breakdown.Details == nil {
			r.Breakdown.Details = []string{}
		}
		r.Points = r.Breakdown.Batting + r.Breakdown.Bowling + r.Breakdown.Fielding + r.Breakdown.Bonus
	}
	return c.res, notes
}

func teamOf(in cricbuzz.Innings) string {
	if in.BatTeamShort != "" {
		return in.BatTeamShort
	}
	return in.BatTeam
}

// otherTeam (a single-innings scorecard has no second team, and Scorecard
// carries no match teams, so it returns "") is the batting team of the first other innings with a different
// team: the side that bowled and fielded in innings i.
func otherTeam(all []cricbuzz.Innings, i int) string {
	t := teamOf(all[i])
	for j, in := range all {
		if j != i && teamOf(in) != t {
			return teamOf(in)
		}
	}
	return ""
}

func calcBatting(b cricbuzz.Batter, d Dismissal) (int, []string, bool) {
	pts := 0
	var det []string
	if b.Runs > 0 {
		pts += b.Runs
		det = append(det, fmt.Sprintf("%d runs (+%d)", b.Runs, b.Runs))
	}
	if b.Fours > 0 {
		n := b.Fours * 4
		pts += n
		det = append(det, fmt.Sprintf("%dx4s (+%d)", b.Fours, n))
	}
	if b.Sixes > 0 {
		n := b.Sixes * 6
		pts += n
		det = append(det, fmt.Sprintf("%dx6s (+%d)", b.Sixes, n))
	}
	switch {
	case b.Runs >= 100:
		pts += 16
		det = append(det, "Century bonus (+16)")
	case b.Runs >= 75:
		pts += 12
		det = append(det, "75-run bonus (+12)")
	case b.Runs >= 50:
		pts += 8
		det = append(det, "Half-century bonus (+8)")
	case b.Runs >= 25:
		pts += 4
		det = append(det, "25-run bonus (+4)")
	}
	duck := false
	if b.Runs == 0 && d.Kind != NotOut && d.Kind != Retired && b.Balls > 0 {
		duck = true
		pts -= 2
		det = append(det, duckDetail)
	}
	if b.Balls >= 10 {
		// runs*100/balls keeps band edges exact (runs/balls*100 can drift).
		sr := float64(b.Runs*100) / float64(b.Balls)
		if n := strikeRateBonus(sr); n != 0 {
			pts += n
			det = append(det, fmt.Sprintf("SR %.1f (%+d)", sr, n))
		}
	}
	return pts, det, duck
}

func strikeRateBonus(sr float64) int {
	switch {
	case sr > 170:
		return 6
	case sr > 150:
		return 4
	case sr >= 130:
		return 2
	case sr >= 70.01:
		return 0
	case sr >= 60:
		return -2
	case sr >= 50:
		return -4
	}
	return -6
}

func calcBowling(b cricbuzz.Bowler, bi int, dis []Dismissal, who []int) (int, []string) {
	pts := 0
	var det []string
	wickets, lbwBowled := 0, 0
	for k, d := range dis {
		if who[k] != bi {
			continue
		}
		wickets++
		if d.Kind == LBW || d.Kind == Bowled {
			lbwBowled++
		}
	}
	if wickets > 0 {
		n := wickets * 30
		pts += n
		det = append(det, fmt.Sprintf("%d wickets (+%d)", wickets, n))
	}
	if lbwBowled > 0 {
		n := lbwBowled * 8
		pts += n
		det = append(det, fmt.Sprintf("%dx LBW/Bowled bonus (+%d)", lbwBowled, n))
	}
	switch {
	case wickets >= 5:
		pts += 12
		det = append(det, "5-wicket bonus (+12)")
	case wickets >= 4:
		pts += 8
		det = append(det, "4-wicket bonus (+8)")
	case wickets >= 3:
		pts += 4
		det = append(det, "3-wicket bonus (+4)")
	}
	if b.Maidens > 0 {
		n := b.Maidens * 12
		pts += n
		det = append(det, fmt.Sprintf("%d maiden(s) (+%d)", b.Maidens, n))
	}
	// Economy needs at least 2 overs (12 balls). "3.4" is 3 overs and 4 balls.
	if balls := oversToBalls(b.Overs); balls >= 12 {
		if eco, err := strconv.ParseFloat(strings.TrimSpace(b.Economy), 64); err == nil {
			if n := economyBonus(eco); n != 0 {
				pts += n
				det = append(det, fmt.Sprintf("Economy %.1f (%+d)", eco, n))
			}
		} else if n := economyBonusRat(b.Runs*6, balls); n != 0 {
			// Economy missing upstream: derive it from runs and balls.
			pts += n
			det = append(det, fmt.Sprintf("Economy %.1f (%+d)", float64(b.Runs*6)/float64(balls), n))
		}
	}
	return pts, det
}

// economyBonus includes the dot-ball proxy (the upstream gives no dot data).
func economyBonus(eco float64) int {
	switch {
	case eco < 5:
		return 22
	case eco < 6:
		return 16
	case eco <= 7:
		return 10
	case eco < 10:
		return 7
	case eco <= 11:
		return 0
	case eco <= 12:
		return -4
	}
	return -6
}

// oversToBalls converts an overs string ("3.4" is 22 balls); -1 if unusable.
func oversToBalls(s string) int {
	s = strings.TrimSpace(s)
	whole, frac, _ := strings.Cut(s, ".")
	w, err := strconv.Atoi(whole)
	if err != nil || w < 0 {
		return -1
	}
	f := 0
	if frac != "" {
		f, err = strconv.Atoi(frac)
		if err != nil || len(frac) != 1 || f > 5 {
			return -1
		}
	}
	return w*6 + f
}

// economyBonusRat is economyBonus for the exact rate num/den (den > 0), so
// band edges are decided in integers.
func economyBonusRat(num, den int) int {
	switch {
	case num < 5*den:
		return 22
	case num < 6*den:
		return 16
	case num <= 7*den:
		return 10
	case num < 10*den:
		return 7
	case num <= 11*den:
		return 0
	case num <= 12*den:
		return -4
	}
	return -6
}
