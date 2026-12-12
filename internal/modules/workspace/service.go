// Package workspace composes the auction workspace hub from other modules.
package workspace

import (
	"context"
	"fmt"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"golang.org/x/sync/errgroup"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/activity"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/team"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

const recentLimit = 10

// Auctions reads an auction.
type Auctions interface {
	Get(ctx context.Context, auctionID bson.ObjectID) (auction.Auction, error)
}

// Teams lists an auction's teams.
type Teams interface {
	List(ctx context.Context, auctionID bson.ObjectID) ([]team.Team, error)
}

// Members lists an auction's owners.
type Members interface {
	Owners(ctx context.Context, auctionID bson.ObjectID, teamID *bson.ObjectID) ([]auction.MemberView, error)
}

// Activity reads the newest activity entries.
type Activity interface {
	Recent(ctx context.Context, auctionID bson.ObjectID, limit int) ([]activity.Entry, error)
}

// Players counts players.
type Players interface {
	CountOverseas(ctx context.Context, auctionID bson.ObjectID) (int, error)
}

// Deps are the services the hub reads.
type Deps struct {
	Auctions Auctions
	Teams    Teams
	Members  Members
	Activity Activity
	Players  Players
}

// Service builds hubs.
type Service struct{ d Deps }

// NewService returns a hub service.
func NewService(d Deps) *Service { return &Service{d: d} }

// Check is one readiness checklist item.
type Check struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Done   bool   `json:"done"`
	Detail string `json:"detail"`
	Action string `json:"action"`
}

// TeamPurse is a team's purse and squad summary.
type TeamPurse struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	ShortCode  string   `json:"shortCode"`
	Color      string   `json:"color"`
	Total      money.Cr `json:"total"`
	Spent      money.Cr `json:"spent"`
	Left       money.Cr `json:"left"`
	SquadCount int      `json:"squadCount"`
	Owners     int      `json:"owners"`
}

// Hub is the workspace overview.
type Hub struct {
	auction.Auction
	Readiness []Check          `json:"readiness"`
	Teams     []TeamPurse      `json:"teams"`
	Activity  []activity.Entry `json:"activity"`
}

// Get loads the hub; the reads run concurrently and all finish before return.
func (s *Service) Get(ctx context.Context, auctionID bson.ObjectID) (Hub, error) {
	var (
		a        auction.Auction
		teams    []team.Team
		members  []auction.MemberView
		recent   []activity.Entry
		overseas int
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { a, err = s.d.Auctions.Get(gctx, auctionID); return })
	g.Go(func() (err error) { teams, err = s.d.Teams.List(gctx, auctionID); return })
	g.Go(func() (err error) { members, err = s.d.Members.Owners(gctx, auctionID, nil); return })
	g.Go(func() (err error) { recent, err = s.d.Activity.Recent(gctx, auctionID, recentLimit); return })
	g.Go(func() (err error) { overseas, err = s.d.Players.CountOverseas(gctx, auctionID); return })
	if err := g.Wait(); err != nil {
		return Hub{}, err
	}

	owners := map[bson.ObjectID]int{}
	total := 0
	for _, m := range members {
		if m.TeamID != nil {
			owners[*m.TeamID]++
			total++
		}
	}
	tp := make([]TeamPurse, len(teams))
	allOwned := len(teams) > 0
	for i, t := range teams {
		n := owners[t.ID]
		if n == 0 {
			allOwned = false
		}
		tp[i] = TeamPurse{ID: t.ID.Hex(), Name: t.Name, ShortCode: t.ShortCode, Color: t.Color,
			Total: t.Purse.Total, Spent: t.Purse.Spent, Left: t.Purse.Total - t.Purse.Spent,
			SquadCount: t.Squad.Count, Owners: n}
	}

	r := a.Rules
	checks := []Check{
		{Key: "players", Label: "Add players",
			Done:   a.Counts.Players > 0 && a.Counts.Players >= len(teams)*r.SquadMin,
			Detail: playersDetail(a, overseas),
			Action: "players"},
		{Key: "teams", Label: "Create at least 2 teams", Done: len(teams) >= 2,
			Detail: fmt.Sprintf("%d teams", len(teams)), Action: "teams"},
	}
	if r.BidMode != auction.BidAuctioneer {
		checks = append(checks, Check{Key: "owners", Label: "Assign an owner to every team",
			Done: allOwned, Detail: fmt.Sprintf("%d owners", total), Action: "members"})
	}
	mode := "Owners bid live"
	switch r.BidMode {
	case auction.BidAuctioneer:
		mode = "Auctioneer bids"
	case auction.BidBoth:
		mode = "Owners and auctioneer bid"
	}
	checks = append(checks,
		Check{Key: "rules", Label: "Review rules", Done: true,
			Detail: mode + " · " + strings.Replace(money.Format(r.Purse), ".00 Cr", " Cr", 1) + " purse", Action: "rules"},
		Check{Key: "schedule", Label: "Schedule the auction", Done: a.ScheduledAt != nil,
			Action: "schedule"})
	return Hub{Auction: a, Readiness: checks, Teams: tp, Activity: recent}, nil
}

// playersDetail is the readiness line for players. Only IPL auctions have
// overseas players, so local auctions show the count alone.
func playersDetail(a auction.Auction, overseas int) string {
	if a.Kind == auction.KindLocal {
		return fmt.Sprintf("%d players", a.Counts.Players)
	}
	return fmt.Sprintf("%d players · %d overseas", a.Counts.Players, overseas)
}
