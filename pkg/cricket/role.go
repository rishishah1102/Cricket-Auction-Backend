// Package cricket holds cricket-domain vocabulary shared by modules.
package cricket

import "strings"

// Role is a player's primary role.
type Role string

const (
	Batter     Role = "batter"
	Bowler     Role = "bowler"
	AllRounder Role = "allrounder"
	Keeper     Role = "keeper"
)

// ParseRole maps the many spellings used in sheets and forms to a Role.
func ParseRole(s string) (Role, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "bat", "batsman", "batter":
		return Batter, true
	case "bowl", "bowler":
		return Bowler, true
	case "ar", "all-rounder", "allrounder", "all rounder":
		return AllRounder, true
	case "wk", "keeper", "wicket-keeper", "wicketkeeper", "wicket keeper":
		return Keeper, true
	}
	return "", false
}

// SquadField is the short key used in squad count documents.
func (r Role) SquadField() string {
	switch r {
	case Batter:
		return "bat"
	case Bowler:
		return "bowl"
	case AllRounder:
		return "ar"
	case Keeper:
		return "wk"
	}
	return ""
}
