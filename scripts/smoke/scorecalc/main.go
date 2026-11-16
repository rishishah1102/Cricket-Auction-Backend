//go:build ignore

// scorecalc runs the scoring engine over a recorded scorecard.
//
//	go run scripts/smoke/scorecalc/main.go FILE.json [EXPECTED.json [AMBIGUITIES.json]]
//
// It prints "name team points batting bowling fielding bonus" per player. With
// EXPECTED it compares each player and exits 1 on any difference.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/season/scoring"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
)

type expect struct {
	Name     string `json:"name"`
	Team     string `json:"team"`
	Points   int    `json:"points"`
	Batting  int    `json:"batting"`
	Bowling  int    `json:"bowling"`
	Fielding int    `json:"fielding"`
	Bonus    int    `json:"bonus"`
	Duck     bool   `json:"duck"`
	Note     string `json:"_note"`
}

func fatal(format string, a ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", a...)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 || len(os.Args) > 4 {
		fatal("usage: scorecalc FILE.json [EXPECTED.json]")
	}
	body, err := os.ReadFile(os.Args[1])
	if err != nil {
		fatal("read: %v", err)
	}
	sc, err := cricbuzz.DecodeScorecard(body)
	if err != nil {
		fatal("decode: %v", err)
	}
	res, notes := scoring.ComputeWithNotes(sc)
	if len(os.Args) == 2 {
		for _, r := range res {
			b := r.Breakdown
			fmt.Printf("%s %s %d %d %d %d %d\n", strings.ReplaceAll(r.Name, " ", "_"), r.TeamShort, r.Points, b.Batting, b.Bowling, b.Fielding, b.Bonus)
		}
		for _, n := range notes {
			fmt.Printf("ambiguous %s %q in %q\n", n.Role, n.Name, n.Outdec)
		}
		return
	}
	raw, err := os.ReadFile(os.Args[2])
	if err != nil {
		fatal("read expected: %v", err)
	}
	var want []expect
	if err := json.Unmarshal(raw, &want); err != nil {
		fatal("expected json: %v", err)
	}
	got := make(map[string]scoring.Result, len(res))
	for _, r := range res {
		got[strings.ToLower(r.Name)] = r
	}
	fails := 0
	seen := map[string]bool{}
	for _, w := range want {
		k := strings.ToLower(w.Name)
		seen[k] = true
		r, ok := got[k]
		if !ok {
			fmt.Printf("FAIL %s: missing from result\n", w.Name)
			fails++
			continue
		}
		b := r.Breakdown
		exp := fmt.Sprintf("%s %d %d %d %d %d duck=%v", w.Team, w.Points, w.Batting, w.Bowling, w.Fielding, w.Bonus, w.Duck)
		act := fmt.Sprintf("%s %d %d %d %d %d duck=%v", r.TeamShort, r.Points, b.Batting, b.Bowling, b.Fielding, b.Bonus, r.Duck)
		if exp != act {
			fmt.Printf("FAIL %s: want [%s] got [%s]\n", w.Name, exp, act)
			fails++
			continue
		}
		fmt.Printf("ok   %s %d\n", w.Name, r.Points)
	}
	for _, r := range res {
		if !seen[strings.ToLower(r.Name)] {
			fmt.Printf("FAIL %s: not in expected\n", r.Name)
			fails++
		}
	}
	if len(os.Args) == 4 {
		var wantAmb []scoring.Ambiguity
		raw, err := os.ReadFile(os.Args[3])
		if err == nil {
			err = json.Unmarshal(raw, &wantAmb)
		}
		if err != nil {
			fatal("ambiguities: %v", err)
		}
		if len(wantAmb) != len(notes) {
			fmt.Printf("FAIL ambiguities: want %d got %d\n", len(wantAmb), len(notes))
			fails++
		} else {
			for i := range wantAmb {
				if wantAmb[i] != notes[i] {
					fmt.Printf("FAIL ambiguity %d: want %+v got %+v\n", i, wantAmb[i], notes[i])
					fails++
				}
			}
		}
	} else if len(notes) > 0 {
		fmt.Printf("note: %d ambiguous names (pass AMBIGUITIES.json to check)\n", len(notes))
	}
	if fails > 0 {
		os.Exit(1)
	}
	fmt.Printf("all %d ok\n", len(want))
}
