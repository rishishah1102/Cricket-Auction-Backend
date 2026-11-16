// Package scoring is the pure fantasy points engine, ported rule for rule
// from the old app. It touches neither the network nor the database.
package scoring

import (
	"regexp"
	"strings"
)

// Kind is how a batter's innings ended.
type Kind uint8

// Dismissal kinds.
const (
	NotOut Kind = iota
	Retired
	Caught
	CaughtAndBowled
	Bowled
	LBW
	Stumped
	RunOut
	HitWicket
	Other
)

// Dismissal is a parsed outdec string.
type Dismissal struct {
	Kind    Kind
	Fielder string // catcher or stumper; empty for a substitute
	Bowler  string
	Thrower string // run out: first name (the only one on a direct hit)
	Assist  string // run out: second name
	Direct  bool   // run out by a single name
}

var (
	reHitWicket    = regexp.MustCompile(`^hit wicket b (.+)$`)
	reCaughtBowled = regexp.MustCompile(`^c (?:and|&) b (.+)$`)
	reCaught       = regexp.MustCompile(`^c (.+?) b (.+)$`)
	reStumped      = regexp.MustCompile(`^st (.+?) b (.+)$`)
	reRunOut2      = regexp.MustCompile(`^run out \((.+?)/(.+?)\)$`)
	reRunOut1      = regexp.MustCompile(`^run out \((.+?)\)$`)
	reLBW          = regexp.MustCompile(`^lbw b (.+)$`)
	reBowled       = regexp.MustCompile(`^b (.+)$`)
)

// ParseDismissal parses an outdec string; the first matching pattern wins.
func ParseDismissal(s string) Dismissal {
	s = strings.TrimSpace(s)
	switch {
	case s == "" || s == "not out":
		return Dismissal{Kind: NotOut}
	case strings.HasPrefix(s, "retired"):
		return Dismissal{Kind: Retired}
	}
	if m := reHitWicket.FindStringSubmatch(s); m != nil {
		return Dismissal{Kind: HitWicket, Bowler: strings.TrimSpace(m[1])}
	}
	if m := reCaughtBowled.FindStringSubmatch(s); m != nil {
		b := strings.TrimSpace(m[1])
		return Dismissal{Kind: CaughtAndBowled, Fielder: b, Bowler: b}
	}
	if m := reCaught.FindStringSubmatch(s); m != nil {
		return Dismissal{Kind: Caught, Fielder: fielderName(m[1]), Bowler: strings.TrimSpace(m[2])}
	}
	if m := reStumped.FindStringSubmatch(s); m != nil {
		return Dismissal{Kind: Stumped, Fielder: fielderName(m[1]), Bowler: strings.TrimSpace(m[2])}
	}
	if m := reRunOut2.FindStringSubmatch(s); m != nil {
		return Dismissal{Kind: RunOut, Thrower: fielderName(m[1]), Assist: fielderName(m[2])}
	}
	if m := reRunOut1.FindStringSubmatch(s); m != nil {
		return Dismissal{Kind: RunOut, Thrower: fielderName(m[1]), Direct: true}
	}
	if m := reLBW.FindStringSubmatch(s); m != nil {
		return Dismissal{Kind: LBW, Bowler: strings.TrimSpace(m[1])}
	}
	if m := reBowled.FindStringSubmatch(s); m != nil {
		return Dismissal{Kind: Bowled, Bowler: strings.TrimSpace(m[1])}
	}
	return Dismissal{Kind: Other}
}

// fielderName trims a name and drops substitutes ("sub (Name)", "sub"), who
// are not part of the squad and earn nothing.
func fielderName(s string) string {
	s = strings.TrimSpace(s)
	l := strings.ToLower(s)
	if l == "sub" || strings.HasPrefix(l, "sub (") || strings.HasPrefix(l, "sub(") || strings.HasSuffix(l, "(sub)") {
		return ""
	}
	return s
}

func lastWord(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

// namesMatch: case-insensitive equal, or the same last word longer than 2 characters.
func namesMatch(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if strings.EqualFold(a, b) {
		return true
	}
	al := lastWord(a)
	return len(al) > 2 && strings.EqualFold(al, lastWord(b))
}
