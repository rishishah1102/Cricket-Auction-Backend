package season

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	httpx "github.com/rishishah1102/Cricket-Auction-Backend/internal/http"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auction"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/modules/auth"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
)

type handler struct {
	cb    *cricbuzz.Client
	meter *Meter
	repo  *repo
	svc   *Service
}

type roundCreateBody struct {
	Name    string    `json:"name" binding:"required"`
	LocksAt time.Time `json:"locksAt" binding:"required"`
}

type roundUpdateBody struct {
	Name    *string    `json:"name"`
	LocksAt *time.Time `json:"locksAt"`
}

type fixtureCreateBody struct {
	RoundID         string    `json:"roundId" binding:"required"`
	Title           string    `json:"title"`
	StartsAt        time.Time `json:"startsAt" binding:"required"`
	CricbuzzMatchID int       `json:"cricbuzzMatchId"`
	Teams           []string  `json:"teams"`
}

type fixtureUpdateBody struct {
	RoundID         *string    `json:"roundId"`
	Title           *string    `json:"title"`
	StartsAt        *time.Time `json:"startsAt"`
	CricbuzzMatchID *int       `json:"cricbuzzMatchId"`
	Teams           *[]string  `json:"teams"`
}

type lineupBody struct {
	PlayerIDs []string `json:"playerIds"`
}

func (h *handler) listLineups(c *gin.Context) error {
	rid, err := pathID(c, "roundId", "round")
	if err != nil {
		return err
	}
	es, err := h.svc.ListLineups(c.Request.Context(), auction.CurrentMember(c), auction.AuctionID(c), rid)
	if err != nil {
		return err
	}
	respond.List(c, es, "")
	return nil
}

func (h *handler) saveLineup(c *gin.Context) error {
	rid, err := pathID(c, "roundId", "round")
	if err != nil {
		return err
	}
	tid, err := pathID(c, "teamId", "team")
	if err != nil {
		return err
	}
	var b lineupBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	ids := make([]bson.ObjectID, 0, len(b.PlayerIDs))
	for _, s := range b.PlayerIDs {
		id, err := bson.ObjectIDFromHex(s)
		if err != nil {
			return apperr.New(http.StatusUnprocessableEntity, apperr.LineupInvalid, "That XI breaks the lineup rules.").
				WithFields(map[string]string{"playerIds": "contains an invalid id"})
		}
		ids = append(ids, id)
	}
	l, err := h.svc.SaveLineup(c.Request.Context(), auction.CurrentMember(c), auth.UserID(c), auction.AuctionID(c), rid, tid, ids)
	if err != nil {
		return err
	}
	// Unfrozen lineups store no bench/dropped lists; send [] rather than null.
	if l.BenchIDs == nil {
		l.BenchIDs = []bson.ObjectID{}
	}
	if l.Dropped == nil {
		l.Dropped = []bson.ObjectID{}
	}
	respond.OK(c, l)
	return nil
}

func pathID(c *gin.Context, param, what string) (bson.ObjectID, error) {
	id, err := bson.ObjectIDFromHex(c.Param(param))
	if err != nil {
		return bson.ObjectID{}, apperr.NotFound(what)
	}
	return id, nil
}

func bodyID(hex, field string) (bson.ObjectID, error) {
	id, err := bson.ObjectIDFromHex(hex)
	if err != nil {
		return bson.ObjectID{}, apperr.Validation(map[string]string{field: "is not a valid id"})
	}
	return id, nil
}

func (h *handler) listRounds(c *gin.Context) error {
	rs, err := h.svc.ListRounds(c.Request.Context(), auction.AuctionID(c))
	if err != nil {
		return err
	}
	respond.List(c, rs, "")
	return nil
}

func (h *handler) createRound(c *gin.Context) error {
	var b roundCreateBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	r, err := h.svc.CreateRound(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), b.Name, b.LocksAt)
	if err != nil {
		return err
	}
	respond.Created(c, r)
	return nil
}

func (h *handler) updateRound(c *gin.Context) error {
	id, err := pathID(c, "roundId", "round")
	if err != nil {
		return err
	}
	var b roundUpdateBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	r, err := h.svc.UpdateRound(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), id,
		RoundPatch{Name: b.Name, LocksAt: b.LocksAt})
	if err != nil {
		return err
	}
	respond.OK(c, r)
	return nil
}

func (h *handler) deleteRound(c *gin.Context) error {
	id, err := pathID(c, "roundId", "round")
	if err != nil {
		return err
	}
	if err := h.svc.DeleteRound(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), id); err != nil {
		return err
	}
	respond.NoContent(c)
	return nil
}

func (h *handler) listFixtures(c *gin.Context) error {
	var roundID *bson.ObjectID
	if q := c.Query("roundId"); q != "" {
		id, err := bodyID(q, "roundId")
		if err != nil {
			return err
		}
		roundID = &id
	}
	fs, err := h.svc.ListFixtures(c.Request.Context(), auction.AuctionID(c), roundID)
	if err != nil {
		return err
	}
	respond.List(c, fs, "")
	return nil
}

func (h *handler) createFixture(c *gin.Context) error {
	var b fixtureCreateBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	rid, err := bodyID(b.RoundID, "roundId")
	if err != nil {
		return err
	}
	f, err := h.svc.CreateFixture(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), FixtureInput{
		RoundID: rid, Title: b.Title, StartsAt: b.StartsAt, CricbuzzMatchID: b.CricbuzzMatchID, Teams: b.Teams,
	})
	if err != nil {
		return err
	}
	respond.Created(c, f)
	return nil
}

func (h *handler) updateFixture(c *gin.Context) error {
	id, err := pathID(c, "fixtureId", "fixture")
	if err != nil {
		return err
	}
	var b fixtureUpdateBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	p := FixturePatch{Title: b.Title, StartsAt: b.StartsAt, CricbuzzMatchID: b.CricbuzzMatchID, Teams: b.Teams}
	if b.RoundID != nil {
		rid, err := bodyID(*b.RoundID, "roundId")
		if err != nil {
			return err
		}
		p.RoundID = &rid
	}
	f, err := h.svc.UpdateFixture(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), id, p)
	if err != nil {
		return err
	}
	respond.OK(c, f)
	return nil
}

func (h *handler) deleteFixture(c *gin.Context) error {
	id, err := pathID(c, "fixtureId", "fixture")
	if err != nil {
		return err
	}
	if err := h.svc.DeleteFixture(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), id); err != nil {
		return err
	}
	respond.NoContent(c)
	return nil
}

// mapErr turns Cricbuzz client errors into API errors.
func (h *handler) mapErr(ctx context.Context, err error) error { return cricbuzzErr(ctx, h.meter, err) }

// matches serves the recent matches from cache, or from Cricbuzz when the
// cache is stale or refresh is set.
func (h *handler) matches(c *gin.Context) error {
	ctx := c.Request.Context()
	if !h.cb.Enabled() {
		return h.mapErr(ctx, cricbuzz.ErrNotConfigured)
	}
	fixtureMode := h.cb.FixtureMode()
	refresh := c.Query("refresh") == "true"

	cached, ok, err := h.repo.getRecent(ctx, fixtureMode)
	if err != nil {
		return apperr.Internal(err)
	}
	var list MatchList
	if ok && !refresh && time.Since(cached.FetchedAt) < recentCacheTTL {
		list = MatchList{Matches: cached.Matches, FetchedAt: cached.FetchedAt, Cached: true}
	} else {
		ms, err := h.cb.RecentMatches(ctx)
		if err != nil {
			return h.mapErr(ctx, err)
		}
		saved, err := h.repo.putRecent(ctx, fixtureMode, ms)
		if err != nil {
			return apperr.Internal(err)
		}
		list = MatchList{Matches: saved.Matches, FetchedAt: saved.FetchedAt}
	}
	list.Matches = filterMatches(list.Matches, c.Query("q"))
	respond.OK(c, list)
	return nil
}

// filterMatches keeps matches whose series or team names contain q (case-insensitive).
func filterMatches(ms []cricbuzz.Match, q string) []cricbuzz.Match {
	q = strings.ToLower(strings.TrimSpace(q))
	out := make([]cricbuzz.Match, 0, len(ms))
	for _, m := range ms {
		if q == "" || strings.Contains(strings.ToLower(m.SeriesName), q) ||
			strings.Contains(strings.ToLower(m.Team1.Name), q) || strings.Contains(strings.ToLower(m.Team2.Name), q) {
			out = append(out, m)
		}
	}
	return out
}

func (h *handler) usage(c *gin.Context) error {
	u, err := h.meter.Usage(c.Request.Context())
	if err != nil {
		return apperr.Internal(err)
	}
	respond.OK(c, u)
	return nil
}

type pointsBody struct {
	Points []struct {
		PlayerID string          `json:"playerId"`
		Points   json.RawMessage `json:"points"`
		Note     string          `json:"note"`
	} `json:"points"`
}

func (h *handler) putPoints(c *gin.Context) error {
	fid, err := pathID(c, "fixtureId", "fixture")
	if err != nil {
		return err
	}
	var b pointsBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	in := make([]PointInput, len(b.Points))
	for i, p := range b.Points {
		in[i] = PointInput{PlayerID: p.PlayerID, Points: p.Points, Note: p.Note}
	}
	ctx := c.Request.Context()
	if err := h.svc.SetManualPoints(ctx, auth.UserID(c), auction.AuctionID(c), fid, in); err != nil {
		return err
	}
	fp, err := h.svc.FixturePoints(ctx, auction.AuctionID(c), fid)
	if err != nil {
		return err
	}
	respond.OK(c, fp)
	return nil
}

func (h *handler) getPoints(c *gin.Context) error {
	fid, err := pathID(c, "fixtureId", "fixture")
	if err != nil {
		return err
	}
	fp, err := h.svc.FixturePoints(c.Request.Context(), auction.AuctionID(c), fid)
	if err != nil {
		return err
	}
	respond.OK(c, fp)
	return nil
}

func (h *handler) standings(c *gin.Context) error {
	st, err := h.svc.Standings(c.Request.Context(), auction.AuctionID(c))
	if err != nil {
		return err
	}
	respond.OK(c, st)
	return nil
}

func (h *handler) playerStandings(c *gin.Context) error {
	var teamID *bson.ObjectID
	if q := c.Query("teamId"); q != "" {
		id, err := bodyID(q, "teamId")
		if err != nil {
			return err
		}
		teamID = &id
	}
	limit := 0
	if q := c.Query("limit"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 {
			return apperr.Validation(map[string]string{"limit": "must be a positive whole number"})
		}
		limit = n
	}
	rows, err := h.svc.PlayerStandings(c.Request.Context(), auction.AuctionID(c), teamID, limit)
	if err != nil {
		return err
	}
	respond.List(c, rows, "")
	return nil
}

func queryBool(c *gin.Context, key string, fields map[string]string) bool {
	raw := c.Query(key)
	if raw == "" {
		return false
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		fields[key] = "must be true or false"
	}
	return v
}

func (h *handler) cricbuzzPoints(c *gin.Context) error {
	fid, err := pathID(c, "fixtureId", "fixture")
	if err != nil {
		return err
	}
	fields := map[string]string{}
	o := IngestOptions{
		Apply: queryBool(c, "apply", fields), Refresh: queryBool(c, "refresh", fields),
		OverwriteManual: queryBool(c, "overwriteManual", fields), Trigger: TriggerAdmin,
		Hash: strings.TrimSpace(c.Query("hash")),
	}
	if len(fields) > 0 {
		return apperr.Validation(fields)
	}
	res, err := h.svc.IngestFixture(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), fid, o)
	if err != nil {
		return err
	}
	respond.OK(c, res)
	return nil
}

type mappingsBody struct {
	Mappings []struct {
		PlayerID     string  `json:"playerId"`
		CricbuzzID   int     `json:"cricbuzzId"`
		CricbuzzName *string `json:"cricbuzzName"`
	} `json:"mappings"`
}

func (h *handler) putMappings(c *gin.Context) error {
	var b mappingsBody
	if err := httpx.BindJSON(c, &b); err != nil {
		return err
	}
	in := make([]MappingInput, len(b.Mappings))
	for i, m := range b.Mappings {
		in[i] = MappingInput{PlayerID: m.PlayerID, CricbuzzID: m.CricbuzzID, CricbuzzName: m.CricbuzzName}
	}
	res, err := h.svc.PutMappings(c.Request.Context(), auth.UserID(c), auction.AuctionID(c), in)
	if err != nil {
		return err
	}
	respond.OK(c, res)
	return nil
}
