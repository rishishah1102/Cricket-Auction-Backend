// Package season owns the fantasy-season data: the Cricbuzz usage meter and
// match cache, and (in later tasks) fixtures, lineups and points.
package season

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
)

// Collections.
const (
	collRounds   = "rounds"
	collFixtures = "fixtures"
	collLineups  = "lineups"       // owned by the lineup task
	collPoints   = "player_points" // owned by the scoring task
	collScores   = "team_round_scores"

	collUsage      = "cricbuzz_usage"
	collCache      = "cricbuzz_cache"
	collScorecards = "cricbuzz_scorecards"
)

const (
	recentCacheID  = "recent"
	recentCacheTTL = 30 * time.Minute
	fixturePrefix  = "fixture:"
)

// usageDoc is one month's counter. _id is "YYYY-MM" or "fixture:YYYY-MM".
type usageDoc struct {
	ID                string     `bson:"_id"`
	Calls             int        `bson:"calls"`
	LastCallAt        time.Time  `bson:"lastCallAt"`
	UpstreamRemaining *int       `bson:"upstreamRemaining,omitempty"`
	Exhausted         bool       `bson:"exhausted"`
	ExhaustedAt       *time.Time `bson:"exhaustedAt,omitempty"`
}

// Usage is the monthly Cricbuzz usage shown to admins.
type Usage struct {
	Month             string    `json:"month"`
	Calls             int       `json:"calls"`
	Quota             int       `json:"quota"`
	UpstreamRemaining *int      `json:"upstreamRemaining"`
	Exhausted         bool      `json:"exhausted"`
	ResetsAt          time.Time `json:"resetsAt"`
}

// recentCache is the cached recent-matches list (one document).
type recentCache struct {
	ID        string           `bson:"_id"`
	Matches   []cricbuzz.Match `bson:"matches"`
	FetchedAt time.Time        `bson:"fetchedAt"`
	UpdatedAt time.Time        `bson:"updatedAt"`
}

// MatchList is the response of GET /cricbuzz/matches.
type MatchList struct {
	Matches   []cricbuzz.Match `json:"matches"`
	FetchedAt time.Time        `json:"fetchedAt"`
	Cached    bool             `json:"cached"`
}

// Round statuses. Only open and scored are stored; locked is derived.
const (
	RoundOpen   = "open"
	RoundLocked = "locked"
	RoundScored = "scored"
)

// Fixture statuses.
const (
	FixtureScheduled = "scheduled"
	FixtureScored    = "scored"
)

// Round is one gameweek. Owners set lineups from OpensAt (or straight away
// when it is unset) until LocksAt; admins may set them at any time.
type Round struct {
	ID        bson.ObjectID `bson:"_id,omitempty" json:"id"`
	AuctionID bson.ObjectID `bson:"auctionId" json:"auctionId"`
	Number    int           `bson:"number" json:"number"`
	Name      string        `bson:"name" json:"name"`
	OpensAt   *time.Time    `bson:"opensAt,omitempty" json:"opensAt"`
	LocksAt   time.Time     `bson:"locksAt" json:"locksAt"`
	Status    string        `bson:"status" json:"status"` // stored: open|scored; the API reports the derived value
	FrozenAt  *time.Time    `bson:"frozenAt,omitempty" json:"frozenAt"`
	Rev       int64         `bson:"rev" json:"rev"`
	CreatedAt time.Time     `bson:"createdAt" json:"createdAt"`
	UpdatedAt time.Time     `bson:"updatedAt" json:"updatedAt"`
}

// Derived returns the status the API reports at now.
func (r Round) Derived(now time.Time) string {
	switch {
	case r.Status == RoundScored:
		return RoundScored
	case !now.Before(r.LocksAt):
		return RoundLocked
	default:
		return RoundOpen
	}
}

// RoundView is a round as the API returns it.
type RoundView struct {
	Round
	Fixtures int `json:"fixtures"`
}

// Lease guards a fixture while one request syncs it.
type Lease struct {
	Until time.Time `bson:"until" json:"until"`
	By    string    `bson:"by" json:"by"`
}

// UnmatchedName is a scorecard name that no player could be matched to.
type UnmatchedName struct {
	CricbuzzID int             `bson:"cricbuzzId" json:"cricbuzzId"`
	Name       string          `bson:"name" json:"name"`
	Team       string          `bson:"team" json:"team"`
	Reason     string          `bson:"reason" json:"reason"` // unmatched|ambiguous|conflict
	Points     int             `bson:"points" json:"points"`
	Candidates []bson.ObjectID `bson:"candidates,omitempty" json:"candidates,omitempty"`
	// CandidateNames are the names of Candidates, in the same order.
	CandidateNames []string `bson:"candidateNames,omitempty" json:"candidateNames,omitempty"`
}

// Unmatched reasons.
const (
	ReasonUnmatched = "unmatched"
	ReasonAmbiguous = "ambiguous"
	ReasonConflict  = "conflict"
)

// scorecardDoc is one cached scorecard, shared by every auction. _id is the
// match id (an int), or "fixture:<id>" in fixture mode so recorded cards
// never mix with real ones.
type scorecardDoc struct {
	ID        any                `bson:"_id"`
	Card      cricbuzz.Scorecard `bson:"card"`
	Complete  bool               `bson:"complete"`
	Hash      string             `bson:"hash"`
	FetchedAt time.Time          `bson:"fetchedAt"`
}

// Fixture is one real match inside a round.
type Fixture struct {
	ID              bson.ObjectID   `bson:"_id,omitempty" json:"id"`
	AuctionID       bson.ObjectID   `bson:"auctionId" json:"auctionId"`
	RoundID         bson.ObjectID   `bson:"roundId" json:"roundId"`
	Number          int             `bson:"number" json:"number"`
	Title           string          `bson:"title" json:"title"`
	StartsAt        time.Time       `bson:"startsAt" json:"startsAt"`
	CricbuzzMatchID int             `bson:"cricbuzzMatchId" json:"cricbuzzMatchId"` // 0 = none
	Teams           []string        `bson:"teams" json:"teams"`
	Status          string          `bson:"status" json:"status"`
	Source          string          `bson:"source" json:"source"` // ""|cricbuzz|manual|mixed
	ScorecardHash   string          `bson:"scorecardHash,omitempty" json:"-"`
	LastSyncAt      *time.Time      `bson:"lastSyncAt,omitempty" json:"lastSyncAt"`
	ScoredAt        *time.Time      `bson:"scoredAt,omitempty" json:"scoredAt"`
	RecheckAt       *time.Time      `bson:"recheckAt,omitempty" json:"recheckAt"`
	Rechecked       bool            `bson:"rechecked" json:"rechecked"`
	SyncAttempts    int             `bson:"syncAttempts" json:"syncAttempts"`
	SyncNote        string          `bson:"syncNote,omitempty" json:"syncNote"`
	Unmatched       []UnmatchedName `bson:"unmatched,omitempty" json:"unmatched"`
	Lease           *Lease          `bson:"lease,omitempty" json:"-"`
	PointsRev       int64           `bson:"pointsRev" json:"-"` // bumped by every points write of this fixture
	CreatedAt       time.Time       `bson:"createdAt" json:"createdAt"`
	UpdatedAt       time.Time       `bson:"updatedAt" json:"updatedAt"`
}

// TeamRoundScore is one team's score for one round, derived from the points.
type TeamRoundScore struct {
	ID          bson.ObjectID `bson:"_id,omitempty"`
	AuctionID   bson.ObjectID `bson:"auctionId"`
	RoundID     bson.ObjectID `bson:"roundId"`
	TeamID      bson.ObjectID `bson:"teamId"`
	RoundNumber int           `bson:"roundNumber"`
	Earned      int           `bson:"earned"`
	Benched     int           `bson:"benched"`
	Total       int           `bson:"total"`
	UpdatedAt   time.Time     `bson:"updatedAt"`
}
