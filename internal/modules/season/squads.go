package season

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/mongox"
	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/cricket"
)

// Squads rarely change once a tournament starts; keep them a week so a
// re-opened import costs no calls.
const squadCacheTTL = 7 * 24 * time.Hour

// iplShort holds the usual short codes of IPL sides, by lowercase name.
var iplShort = map[string]string{
	"chennai super kings": "CSK", "mumbai indians": "MI", "royal challengers bengaluru": "RCB",
	"royal challengers bangalore": "RCB", "kolkata knight riders": "KKR", "sunrisers hyderabad": "SRH",
	"delhi capitals": "DC", "punjab kings": "PBKS", "rajasthan royals": "RR", "gujarat titans": "GT",
	"lucknow super giants": "LSG",
}

// SquadTeam is one squad in the import picker.
type SquadTeam struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	TeamID int    `json:"teamId"`
	Short  string `json:"short"`
}

// SquadList is a series' squads.
type SquadList struct {
	SeriesID  int         `json:"seriesId"`
	Name      string      `json:"name"`
	Squads    []SquadTeam `json:"squads"`
	FetchedAt time.Time   `json:"fetchedAt"`
	Cached    bool        `json:"cached"`
}

// SquadPick is one squad player in the import picker.
type SquadPick struct {
	CricbuzzID   int          `json:"cricbuzzId"`
	Name         string       `json:"name"`
	Role         cricket.Role `json:"role"`
	CricbuzzRole string       `json:"cricbuzzRole"`
	BattingStyle string       `json:"battingStyle"`
	BowlingStyle string       `json:"bowlingStyle"`
	Captain      bool         `json:"captain"`
	Exists       bool         `json:"exists"`
	ImageID      int          `json:"imageId"`
	PhotoURL     string       `json:"photoUrl"`
	// Country is the player's international team from Cricbuzz ("" when the
	// lookup failed); Overseas is true for any country but India.
	Country  string `json:"country"`
	Overseas bool   `json:"overseas"`
}

// SquadPlayers is one squad's players.
type SquadPlayers struct {
	SquadID   int         `json:"squadId"`
	Players   []SquadPick `json:"players"`
	FetchedAt time.Time   `json:"fetchedAt"`
	Cached    bool        `json:"cached"`
}

type squadsDoc struct {
	ID        string          `bson:"_id"`
	Series    cricbuzz.Series `bson:"series"`
	FetchedAt time.Time       `bson:"fetchedAt"`
}

type squadDoc struct {
	ID        string                 `bson:"_id"`
	Players   []cricbuzz.SquadPlayer `bson:"players"`
	FetchedAt time.Time              `bson:"fetchedAt"`
}

func (s *Service) squadKey(parts ...int) string {
	k := "squads"
	for _, p := range parts {
		k += ":" + strconv.Itoa(p)
	}
	if s.cb != nil && s.cb.FixtureMode() {
		return fixturePrefix + k
	}
	return k
}

func (r *repo) getDoc(ctx context.Context, id string, into any) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	err := r.cache.FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(into)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

func (r *repo) getDocs(ctx context.Context, ids bson.A) ([]countryDoc, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	cur, err := r.cache.Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}})
	if err != nil {
		return nil, err
	}
	var out []countryDoc
	err = cur.All(ctx, &out)
	return out, err
}

func (r *repo) putDoc(ctx context.Context, id string, doc any) error {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	_, err := r.cache.ReplaceOne(ctx, bson.D{{Key: "_id", Value: id}}, doc, options.Replace().SetUpsert(true))
	return err
}

// SeriesSquads lists a series' squads, from the cache when fresh (one call otherwise).
func (s *Service) SeriesSquads(ctx context.Context, seriesID int, refresh bool) (SquadList, error) {
	if s.cb == nil || !s.cb.Enabled() {
		return SquadList{}, cricbuzzErr(ctx, s.meter, cricbuzz.ErrNotConfigured)
	}
	key := s.squadKey(seriesID)
	var doc squadsDoc
	ok, err := s.repo.getDoc(ctx, key, &doc)
	if err != nil {
		return SquadList{}, apperr.Internal(err)
	}
	cached := ok && !refresh && time.Since(doc.FetchedAt) < squadCacheTTL
	if !cached {
		ser, err := s.cb.SeriesSquads(ctx, seriesID)
		if err != nil {
			return SquadList{}, cricbuzzErr(ctx, s.meter, err)
		}
		doc = squadsDoc{ID: key, Series: ser, FetchedAt: mongox.Now()}
		if err := s.repo.putDoc(ctx, key, doc); err != nil {
			return SquadList{}, apperr.Internal(err)
		}
	}
	if len(doc.Series.Squads) == 0 {
		return SquadList{}, apperr.NotFound("Cricbuzz has no squads for that series yet. Check the series id.")
	}
	shorts := s.knownShorts(ctx)
	out := SquadList{SeriesID: seriesID, Name: doc.Series.Name, FetchedAt: doc.FetchedAt, Cached: cached, Squads: []SquadTeam{}}
	for _, q := range doc.Series.Squads {
		out.Squads = append(out.Squads, SquadTeam{ID: q.ID, Name: q.Name, TeamID: q.TeamID, Short: shortFor(q, shorts)})
	}
	return out, nil
}

// SquadPlayers lists one squad's players, marking those already in the auction.
func (s *Service) SquadPlayers(ctx context.Context, auctionID bson.ObjectID, seriesID, squadID int, refresh bool) (SquadPlayers, error) {
	if s.cb == nil || !s.cb.Enabled() {
		return SquadPlayers{}, cricbuzzErr(ctx, s.meter, cricbuzz.ErrNotConfigured)
	}
	key := s.squadKey(seriesID, squadID)
	var doc squadDoc
	ok, err := s.repo.getDoc(ctx, key, &doc)
	if err != nil {
		return SquadPlayers{}, apperr.Internal(err)
	}
	// Squads cached before image ids were kept are refetched once.
	cached := ok && !refresh && time.Since(doc.FetchedAt) < squadCacheTTL && hasImageIDs(doc.Players)
	if !cached {
		ps, err := s.cb.SquadPlayers(ctx, seriesID, squadID)
		if err != nil {
			return SquadPlayers{}, cricbuzzErr(ctx, s.meter, err)
		}
		doc = squadDoc{ID: key, Players: ps, FetchedAt: mongox.Now()}
		if err := s.repo.putDoc(ctx, key, doc); err != nil {
			return SquadPlayers{}, apperr.Internal(err)
		}
	}
	cands, err := s.players.MatchCandidates(ctx, auctionID)
	if err != nil {
		return SquadPlayers{}, err
	}
	ids, names := map[int]bool{}, map[string]bool{}
	for _, c := range cands {
		if c.CricbuzzID > 0 {
			ids[c.CricbuzzID] = true
		}
		names[strings.ToLower(c.Name)] = true
	}
	pids := make([]int, 0, len(doc.Players))
	for _, p := range doc.Players {
		pids = append(pids, p.ID)
	}
	countries := s.Countries(ctx, pids)
	out := SquadPlayers{SquadID: squadID, FetchedAt: doc.FetchedAt, Cached: cached, Players: []SquadPick{}}
	for _, p := range doc.Players {
		c := countries[p.ID]
		out.Players = append(out.Players, SquadPick{
			CricbuzzID: p.ID, Name: p.Name, Role: roleFrom(p.Role), CricbuzzRole: p.Role,
			BattingStyle: p.BattingStyle, BowlingStyle: p.BowlingStyle, Captain: p.Captain,
			Exists:  ids[p.ID] || names[strings.ToLower(p.Name)],
			ImageID: p.ImageID, PhotoURL: cricbuzz.PhotoURL(p.ImageID),
			Country: c, Overseas: IsOverseas(c),
		})
	}
	return out, nil
}

func hasImageIDs(ps []cricbuzz.SquadPlayer) bool {
	for _, p := range ps {
		if p.ImageID > 0 {
			return true
		}
	}
	return len(ps) == 0
}

// IsOverseas reports whether a Cricbuzz international team makes a player
// overseas in the IPL (anyone not from India; unknown is not overseas).
func IsOverseas(country string) bool {
	return country != "" && !strings.EqualFold(country, "India")
}

// A player's country never changes; lookups are kept a year.
const countryCacheTTL = 365 * 24 * time.Hour

type countryDoc struct {
	ID        string    `bson:"_id"`
	Country   string    `bson:"country"`
	FetchedAt time.Time `bson:"fetchedAt"`
}

func countryKey(id int) string { return "country:" + strconv.Itoa(id) }

// Countries maps Cricbuzz player ids to their international team, from the
// cache or the public profile pages (no RapidAPI quota). Players whose page
// fails are left out; the admin can still set overseas by hand.
func (s *Service) Countries(ctx context.Context, playerIDs []int) map[int]string {
	out := map[int]string{}
	if s.cb == nil || len(playerIDs) == 0 {
		return out
	}
	keys := make(bson.A, 0, len(playerIDs))
	for _, id := range playerIDs {
		keys = append(keys, countryKey(id))
	}
	if docs, err := s.repo.getDocs(ctx, keys); err == nil {
		for _, d := range docs {
			if time.Since(d.FetchedAt) < countryCacheTTL {
				if id, err := strconv.Atoi(strings.TrimPrefix(d.ID, "country:")); err == nil {
					out[id] = d.Country
				}
			}
		}
	}
	var missing []int
	for _, id := range playerIDs {
		if _, ok := out[id]; !ok && id > 0 {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	type res struct {
		id      int
		country string
	}
	jobs, results := make(chan int), make(chan res, len(missing))
	const workers = 8
	for range min(workers, len(missing)) {
		go func() {
			for id := range jobs {
				c, err := s.cb.PlayerCountry(ctx, id)
				if err != nil {
					c = ""
				}
				results <- res{id, c}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, id := range missing {
			select {
			case jobs <- id:
			case <-ctx.Done():
				return
			}
		}
	}()
	now := mongox.Now()
	for range missing {
		var r res
		select {
		case r = <-results:
		case <-ctx.Done():
			return out
		}
		if r.country == "" {
			continue
		}
		out[r.id] = r.country
		_ = s.repo.putDoc(context.WithoutCancel(ctx), countryKey(r.id), countryDoc{ID: countryKey(r.id), Country: r.country, FetchedAt: now})
	}
	return out
}

// roleFrom maps Cricbuzz's role text to ours.
func roleFrom(r string) cricket.Role {
	l := strings.ToLower(r)
	switch {
	case strings.Contains(l, "wk"), strings.Contains(l, "keeper"):
		return cricket.Keeper
	case strings.Contains(l, "allrounder"), strings.Contains(l, "all-rounder"), strings.Contains(l, "all rounder"):
		return cricket.AllRounder
	case strings.Contains(l, "bowl"):
		return cricket.Bowler
	default:
		return cricket.Batter
	}
}

// knownShorts maps Cricbuzz team ids to the short codes seen in the cached
// recent matches (no call).
func (s *Service) knownShorts(ctx context.Context) map[int]string {
	out := map[int]string{}
	c, ok, err := s.repo.getRecent(ctx, s.cb != nil && s.cb.FixtureMode())
	if err != nil || !ok {
		return out
	}
	for _, m := range c.Matches {
		for _, t := range []cricbuzz.Team{m.Team1, m.Team2} {
			if t.ID > 0 && t.Short != "" {
				out[t.ID] = t.Short
			}
		}
	}
	return out
}

// shortFor picks a squad's short code: known IPL code, the code Cricbuzz used
// in a recent match, else initials (or the first three letters of one word).
func shortFor(q cricbuzz.Squad, known map[int]string) string {
	if v, ok := iplShort[strings.ToLower(q.Name)]; ok {
		return v
	}
	if v := known[q.TeamID]; v != "" {
		return strings.ToUpper(v)
	}
	words := strings.FieldsFunc(q.Name, func(r rune) bool { return !unicode.IsLetter(r) })
	if len(words) == 1 {
		w := []rune(strings.ToUpper(words[0]))
		return string(w[:min(3, len(w))])
	}
	var b strings.Builder
	for _, w := range words {
		b.WriteRune(unicode.ToUpper([]rune(w)[0]))
		if b.Len() >= 4 {
			break
		}
	}
	return b.String()
}
