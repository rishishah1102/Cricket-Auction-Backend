package cricbuzz

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Squad is one team's squad in a series. Players is empty from SeriesSquads.
type Squad struct {
	ID      int           `json:"id" bson:"id"`
	Name    string        `json:"name" bson:"name"`
	TeamID  int           `json:"teamId" bson:"teamId"`
	Players []SquadPlayer `json:"players,omitempty" bson:"players,omitempty"`
}

// SquadPlayer is one player of a squad. Role is Cricbuzz's text, e.g.
// "Batsman", "WK-Batsman", "Batting Allrounder", "Bowler".
type SquadPlayer struct {
	ID           int    `json:"id" bson:"id"`
	Name         string `json:"name" bson:"name"`
	Role         string `json:"role" bson:"role"`
	BattingStyle string `json:"battingStyle" bson:"battingStyle"`
	BowlingStyle string `json:"bowlingStyle" bson:"bowlingStyle"`
	Captain      bool   `json:"captain" bson:"captain"`
	ImageID      int    `json:"imageId" bson:"imageId"`
}

// Series is a series' name and squads.
type Series struct {
	ID     int     `json:"id" bson:"id"`
	Name   string  `json:"name" bson:"name"`
	Squads []Squad `json:"squads" bson:"squads"`
}

// SeriesSquads lists the squads of a series (one call).
func (c *Client) SeriesSquads(ctx context.Context, seriesID int) (Series, error) {
	id := strconv.Itoa(seriesID)
	body, err := c.fetch(ctx, "/series/"+id+"/squads", "/series/{id}/squads", "squads-"+id, "series "+id)
	if err != nil {
		return Series{}, err
	}
	return decodeSquads(body, seriesID)
}

// SquadPlayers lists the players of one squad of a series (one call).
func (c *Client) SquadPlayers(ctx context.Context, seriesID, squadID int) ([]SquadPlayer, error) {
	sid, qid := strconv.Itoa(seriesID), strconv.Itoa(squadID)
	body, err := c.fetch(ctx, "/series/"+sid+"/squads/"+qid, "/series/{id}/squads/{squadId}",
		"squad-"+sid+"-"+qid, "squad "+qid)
	if err != nil {
		return nil, err
	}
	return decodeSquadPlayers(body)
}

func decodeSquads(body []byte, seriesID int) (Series, error) {
	var raw struct {
		SeriesID   flexInt `json:"seriesId"`
		SeriesName string  `json:"seriesName"`
		Squads     []struct {
			SquadID  flexInt `json:"squadId"`
			Name     string  `json:"squadType"`
			TeamID   flexInt `json:"teamId"`
			IsHeader bool    `json:"isHeader"`
		} `json:"squads"`
	}
	if err := decodeJSON(body, &raw, "squads"); err != nil {
		return Series{}, err
	}
	out := Series{ID: seriesID, Name: strings.TrimSpace(raw.SeriesName), Squads: []Squad{}}
	for _, s := range raw.Squads {
		if s.IsHeader || s.SquadID <= 0 || strings.TrimSpace(s.Name) == "" {
			continue
		}
		out.Squads = append(out.Squads, Squad{ID: int(s.SquadID), Name: strings.TrimSpace(s.Name), TeamID: int(s.TeamID)})
	}
	return out, nil
}

func decodeSquadPlayers(body []byte) ([]SquadPlayer, error) {
	var raw struct {
		Player []struct {
			ID           flexInt `json:"id"`
			Name         string  `json:"name"`
			Role         string  `json:"role"`
			BattingStyle string  `json:"battingStyle"`
			BowlingStyle string  `json:"bowlingStyle"`
			Captain      bool    `json:"captain"`
			ImageID      flexInt `json:"imageId"`
			IsHeader     bool    `json:"isHeader"`
		} `json:"player"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode squad: %w", err)
	}
	out := []SquadPlayer{}
	for _, p := range raw.Player {
		if p.IsHeader || p.ID <= 0 || strings.TrimSpace(p.Name) == "" {
			continue
		}
		out = append(out, SquadPlayer{ID: int(p.ID), Name: strings.TrimSpace(p.Name), Role: strings.TrimSpace(p.Role),
			BattingStyle: strings.TrimSpace(p.BattingStyle), BowlingStyle: strings.TrimSpace(p.BowlingStyle), Captain: p.Captain, ImageID: int(p.ImageID)})
	}
	return out, nil
}
