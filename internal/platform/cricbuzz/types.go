package cricbuzz

import (
	"bytes"
	"strconv"
	"time"
)

// Public types, used by the season module.

// Team is one side of a match.
type Team struct {
	ID    int    `json:"id" bson:"id"`
	Name  string `json:"name" bson:"name"`
	Short string `json:"short" bson:"short"`
}

// Match is one entry of the recent matches list.
type Match struct {
	ID         int       `json:"id" bson:"id"`
	SeriesName string    `json:"seriesName" bson:"seriesName"`
	Desc       string    `json:"desc" bson:"desc"`
	Format     string    `json:"format" bson:"format"`
	State      string    `json:"state" bson:"state"`
	Status     string    `json:"status" bson:"status"`
	Team1      Team      `json:"team1" bson:"team1"`
	Team2      Team      `json:"team2" bson:"team2"`
	StartsAt   time.Time `json:"startsAt" bson:"startsAt"`
}

// Scorecard is the part of a match scorecard the season points need.
type Scorecard struct {
	Complete bool      `json:"complete" bson:"complete"`
	Status   string    `json:"status" bson:"status"`
	Innings  []Innings `json:"innings" bson:"innings"`
}

// Innings is one innings.
type Innings struct {
	ID           int      `json:"id" bson:"id"`
	BatTeam      string   `json:"batTeam" bson:"batTeam"`
	BatTeamShort string   `json:"batTeamShort" bson:"batTeamShort"`
	Batters      []Batter `json:"batters" bson:"batters"`
	Bowlers      []Bowler `json:"bowlers" bson:"bowlers"`
}

// Batter is one batting line.
type Batter struct {
	ID      int    `json:"id" bson:"id"`
	Name    string `json:"name" bson:"name"`
	OutDesc string `json:"outDesc" bson:"outDesc"`
	Runs    int    `json:"runs" bson:"runs"`
	Balls   int    `json:"balls" bson:"balls"`
	Fours   int    `json:"fours" bson:"fours"`
	Sixes   int    `json:"sixes" bson:"sixes"`
	Keeper  bool   `json:"keeper" bson:"keeper"`
}

// Bowler is one bowling line.
type Bowler struct {
	ID      int    `json:"id" bson:"id"`
	Name    string `json:"name" bson:"name"`
	Overs   string `json:"overs" bson:"overs"`
	Economy string `json:"economy" bson:"economy"`
	Maidens int    `json:"maidens" bson:"maidens"`
	Wickets int    `json:"wickets" bson:"wickets"`
	Runs    int    `json:"runs" bson:"runs"`
	Dots    int    `json:"dots" bson:"dots"`
}

// Upstream wire types. Their JSON tags follow the recorded fixtures.

type recentResp struct {
	TypeMatches []struct {
		SeriesMatches []struct {
			SeriesAdWrapper *struct {
				Matches []struct {
					MatchInfo struct {
						MatchID     int     `json:"matchId"`
						SeriesName  string  `json:"seriesName"`
						MatchDesc   string  `json:"matchDesc"`
						MatchFormat string  `json:"matchFormat"`
						StartDate   flexInt `json:"startDate"`
						State       string  `json:"state"`
						Status      string  `json:"status"`
						Team1       rawTeam `json:"team1"`
						Team2       rawTeam `json:"team2"`
					} `json:"matchInfo"`
				} `json:"matches"`
			} `json:"seriesAdWrapper"`
		} `json:"seriesMatches"`
	} `json:"typeMatches"`
}

type rawTeam struct {
	ID    int    `json:"teamId"`
	Name  string `json:"teamName"`
	Short string `json:"teamSName"`
}

type scorecardResp struct {
	Complete bool   `json:"ismatchcomplete"`
	Status   string `json:"status"`
	Innings  []struct {
		ID           int    `json:"inningsid"`
		BatTeam      string `json:"batteamname"`
		BatTeamShort string `json:"batteamsname"`
		Batters      []struct {
			ID      int    `json:"id"`
			Name    string `json:"name"`
			OutDesc string `json:"outdec"`
			Runs    int    `json:"runs"`
			Balls   int    `json:"balls"`
			Fours   int    `json:"fours"`
			Sixes   int    `json:"sixes"`
			Keeper  bool   `json:"iskeeper"`
		} `json:"batsman"`
		Bowlers []struct {
			ID      int    `json:"id"`
			Name    string `json:"name"`
			Overs   string `json:"overs"`
			Economy string `json:"economy"`
			Maidens int    `json:"maidens"`
			Wickets int    `json:"wickets"`
			Runs    int    `json:"runs"`
			Dots    int    `json:"dots"`
		} `json:"bowler"`
	} `json:"scorecard"`
}

// flexInt reads an integer sent as a JSON number or a quoted string.
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	b = bytes.Trim(bytes.TrimSpace(b), `"`)
	if len(b) == 0 || string(b) == "null" {
		*f = 0
		return nil
	}
	n, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return err
	}
	*f = flexInt(n)
	return nil
}

func decodeRecent(body []byte) ([]Match, error) {
	var r recentResp
	if err := decodeJSON(body, &r, "recent matches"); err != nil {
		return nil, err
	}
	out := []Match{}
	for _, tm := range r.TypeMatches {
		for _, sm := range tm.SeriesMatches {
			if sm.SeriesAdWrapper == nil {
				continue
			}
			for _, m := range sm.SeriesAdWrapper.Matches {
				i := m.MatchInfo
				match := Match{
					ID: i.MatchID, SeriesName: i.SeriesName, Desc: i.MatchDesc, Format: i.MatchFormat,
					State: i.State, Status: i.Status,
					Team1: Team(i.Team1), Team2: Team(i.Team2),
				}
				if i.StartDate > 0 {
					match.StartsAt = time.UnixMilli(int64(i.StartDate)).UTC()
				}
				out = append(out, match)
			}
		}
	}
	return out, nil
}

func decodeScorecard(body []byte) (Scorecard, error) {
	var r scorecardResp
	if err := decodeJSON(body, &r, "scorecard"); err != nil {
		return Scorecard{}, err
	}
	sc := Scorecard{Complete: r.Complete, Status: r.Status, Innings: []Innings{}}
	for _, in := range r.Innings {
		out := Innings{ID: in.ID, BatTeam: in.BatTeam, BatTeamShort: in.BatTeamShort,
			Batters: []Batter{}, Bowlers: []Bowler{}}
		for _, b := range in.Batters {
			out.Batters = append(out.Batters, Batter(b))
		}
		for _, b := range in.Bowlers {
			out.Bowlers = append(out.Bowlers, Bowler(b))
		}
		sc.Innings = append(sc.Innings, out)
	}
	return sc, nil
}

// DecodeScorecard decodes a raw upstream scorecard body (used by offline tools).
func DecodeScorecard(body []byte) (Scorecard, error) { return decodeScorecard(body) }
