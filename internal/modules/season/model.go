// Package season owns the fantasy-season data: the Cricbuzz usage meter and
// match cache, and (in later tasks) fixtures, lineups and points.
package season

import (
	"time"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
)

// Collections.
const (
	collUsage = "cricbuzz_usage"
	collCache = "cricbuzz_cache"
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
