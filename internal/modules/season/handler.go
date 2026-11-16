package season

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/http/respond"
	"github.com/rishishah1102/Cricket-Auction-Backend/internal/platform/cricbuzz"
)

type handler struct {
	cb    *cricbuzz.Client
	meter *Meter
	repo  *repo
}

// mapErr turns Cricbuzz client errors into API errors.
func (h *handler) mapErr(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, cricbuzz.ErrNotConfigured):
		return apperr.New(http.StatusServiceUnavailable, apperr.NotConfigured,
			"Cricbuzz is not set up on this server. You can still enter points by hand.").WithCause(err)
	case errors.Is(err, cricbuzz.ErrMeter):
		return apperr.Internal(err)
	case errors.Is(err, cricbuzz.ErrQuota):
		msg := "Cricbuzz monthly limit reached. You can still enter points by hand."
		if u, uerr := h.meter.Usage(ctx); uerr == nil && u.Exhausted {
			msg = fmt.Sprintf("Cricbuzz has used up its allowance for this month. It resets on %s. You can still enter points by hand.",
				u.ResetsAt.Format("2 Jan"))
		} else if uerr == nil {
			msg = fmt.Sprintf("Cricbuzz monthly limit reached (%d/%d). It resets on %s. You can still enter points by hand.",
				u.Calls, u.Quota, u.ResetsAt.Format("2 Jan"))
		}
		return apperr.New(http.StatusServiceUnavailable, apperr.QuotaExhausted, msg).WithCause(err)
	case errors.As(err, new(*apperr.Error)):
		return err
	default:
		return apperr.Upstream("Cricbuzz", err)
	}
}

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
