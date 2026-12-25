package player

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

// SourceCricbuzz marks players imported from a Cricbuzz series squad.
const SourceCricbuzz = "cricbuzz"

const maxCricbuzzImport = 400

// CricbuzzRow is one squad player the admin chose to import.
type CricbuzzRow struct {
	CricbuzzID   int       `json:"cricbuzzId"`
	Name         string    `json:"name"`
	Role         string    `json:"role"`
	RealTeam     string    `json:"realTeam"`
	BattingStyle string    `json:"battingStyle"`
	BowlingStyle string    `json:"bowlingStyle"`
	Overseas     bool      `json:"overseas"`
	Country      string    `json:"country"`
	ImageID      int       `json:"imageId"`
	BasePrice    *money.Cr `json:"basePrice"`
	Set          string    `json:"set"`
}

// CricbuzzImportResult counts what an import did.
type CricbuzzImportResult struct {
	Inserted int      `json:"inserted"`
	Skipped  int      `json:"skipped"`
	Names    []string `json:"skippedNames"`
}

// ImportCricbuzz adds squad players with their Cricbuzz ids, so scorecards
// match them by id. A player already in the auction (same Cricbuzz id or
// name), or repeated in the request, is skipped, not an error.
func (s *Service) ImportCricbuzz(ctx context.Context, actorID, auctionID bson.ObjectID, rows []CricbuzzRow) (CricbuzzImportResult, error) {
	a, err := s.auctions.Get(ctx, auctionID)
	if err != nil {
		return CricbuzzImportResult{}, err
	}
	if a.Kind != auction.KindFantasy {
		return CricbuzzImportResult{}, apperr.New(http.StatusConflict, apperr.ValidationFailed, "Cricbuzz import is for IPL auctions only.")
	}
	if len(rows) == 0 {
		return CricbuzzImportResult{}, apperr.Validation(map[string]string{"players": "pick at least one player"})
	}
	if len(rows) > maxCricbuzzImport {
		return CricbuzzImportResult{}, apperr.Validation(map[string]string{"players": "at most 400 players at a time"})
	}
	fields := map[string]string{}
	for i, r := range rows {
		k := "players." + strconv.Itoa(i)
		if r.CricbuzzID <= 0 {
			fields[k+".cricbuzzId"] = "is required"
		}
		if !validName(strings.TrimSpace(r.Name)) {
			fields[k+".name"] = "must be 2 to 100 characters"
		}
		if _, ok := cricket.ParseRole(r.Role); !ok {
			fields[k+".role"] = "must be one of: batter, bowler, allrounder, keeper"
		}
		if t := strings.TrimSpace(r.RealTeam); t == "" || len(t) > 40 {
			fields[k+".realTeam"] = "must be 1 to 40 characters"
		}
		if r.BasePrice != nil && *r.BasePrice <= 0 {
			fields[k+".basePrice"] = "must be more than 0"
		}
		if len(r.Set) > 40 || len(strings.TrimSpace(r.Country)) > 60 || r.ImageID < 0 || len(r.BattingStyle) > 60 || len(r.BowlingStyle) > 60 {
			fields[k] = "has a value that is too long"
		}
	}
	if len(fields) > 0 {
		return CricbuzzImportResult{}, apperr.Validation(fields)
	}

	cands, err := s.MatchCandidates(ctx, auctionID)
	if err != nil {
		return CricbuzzImportResult{}, err
	}
	haveID, haveName := map[int]bool{}, map[string]bool{}
	for _, c := range cands {
		if c.CricbuzzID > 0 {
			haveID[c.CricbuzzID] = true
		}
		haveName[strings.ToLower(c.Name)] = true
	}

	res := CricbuzzImportResult{Names: []string{}}
	now := mongox.Now()
	players := make([]Player, 0, len(rows))
	for _, r := range rows {
		name := strings.TrimSpace(r.Name)
		lower := strings.ToLower(name)
		if haveID[r.CricbuzzID] || haveName[lower] {
			res.Skipped++
			res.Names = append(res.Names, name)
			continue
		}
		haveID[r.CricbuzzID], haveName[lower] = true, true
		role, _ := cricket.ParseRole(r.Role)
		base := a.Rules.BasePrice
		if r.BasePrice != nil {
			base = *r.BasePrice
		}
		players = append(players, Player{
			ID: bson.NewObjectID(), AuctionID: auctionID, Name: name, NameLower: lower,
			Overseas: r.Overseas, Country: strings.TrimSpace(r.Country), PhotoURL: cricbuzz.PhotoURL(r.ImageID), Role: role, BattingStyle: strings.TrimSpace(r.BattingStyle),
			BowlingStyle: strings.TrimSpace(r.BowlingStyle), BasePrice: base, Set: strings.TrimSpace(r.Set),
			RealTeam: strings.ToUpper(strings.TrimSpace(r.RealTeam)), CricbuzzName: name, CricbuzzID: r.CricbuzzID,
			Source: SourceCricbuzz, Status: StatusUpcoming, Version: 1, CreatedAt: now, UpdatedAt: now,
		})
	}
	if len(players) > 0 {
		if err := s.insertBatch(ctx, auctionID, players); err != nil {
			return CricbuzzImportResult{}, err
		}
		s.record(ctx, auctionID, actorID, activity.TypePlayersImported, bson.M{"count": len(players), "from": "cricbuzz"})
	}
	res.Inserted = len(players)
	return res, nil
}
