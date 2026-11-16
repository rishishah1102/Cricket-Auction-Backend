// Package cricbuzz is the Cricbuzz (RapidAPI) client. Every request first
// reserves one unit on the monthly usage meter; the API key is never logged.
// With FixtureDir set (development only) files replace the HTTP calls.
package cricbuzz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"go.uber.org/zap"
)

const (
	requestTimeout = 10 * time.Second
	maxBodyBytes   = 2 << 20
	defaultHost    = "crickbuzz-official-apis.p.rapidapi.com"
)

// Sentinel errors; the season module maps them to API errors.
var (
	ErrNotConfigured = errors.New("cricbuzz is not configured")
	ErrQuota         = errors.New("cricbuzz monthly quota reached")
	// ErrMeter wraps a failure of the usage meter itself (a database problem, not an upstream one).
	ErrMeter = errors.New("cricbuzz usage meter failed")
)

// Meter counts requests against the monthly quota. It is declared here, by
// its consumer, and implemented by the season module.
type Meter interface {
	// Reserve takes one unit before a request and returns the usage period it
	// counted in; it returns ErrQuota when none is left.
	Reserve(ctx context.Context, fixtureMode bool) (period string, err error)
	// Observe records what the upstream reported after a request, in the period Reserve returned.
	Observe(ctx context.Context, fixtureMode bool, period string, upstreamRemaining int, exhausted bool)
}

// Options configures a Client.
type Options struct {
	APIKey       string
	APIHost      string
	FixtureDir   string
	FixtureDelay time.Duration
}

// Client talks to Cricbuzz. It starts no goroutines.
type Client struct {
	o    Options
	m    Meter
	log  *zap.Logger
	http *http.Client
}

// New builds a Client.
func New(o Options, m Meter, log *zap.Logger) *Client {
	if o.APIHost == "" {
		o.APIHost = defaultHost
	}
	// Never follow redirects: the key header would be forwarded to another host.
	hc := &http.Client{Timeout: requestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Client{o: o, m: m, log: log, http: hc}
}

// Enabled reports whether a key or a fixture directory is set.
func (c *Client) Enabled() bool { return c.o.APIKey != "" || c.o.FixtureDir != "" }

// FixtureMode reports whether responses come from files.
func (c *Client) FixtureMode() bool { return c.o.FixtureDir != "" }

// RecentMatches returns every recent match, flattened (no filtering).
func (c *Client) RecentMatches(ctx context.Context) ([]Match, error) {
	body, err := c.fetch(ctx, "/matches/recent", "/matches/recent", "recent", "recent matches")
	if err != nil {
		return nil, err
	}
	return decodeRecent(body)
}

// Scorecard returns the scorecard of one match.
func (c *Client) Scorecard(ctx context.Context, matchID int) (Scorecard, error) {
	id := strconv.Itoa(matchID)
	body, err := c.fetch(ctx, "/match/"+id+"/scorecard", "/match/{id}/scorecard", "scorecard-"+id, "match "+id)
	if err != nil {
		return Scorecard{}, err
	}
	return decodeScorecard(body)
}

// fetch runs one metered call. path is the real URL path, logPath the form
// that is safe to log, fixture the fixture file's base name and what the
// subject named in a missing-fixture error.
func (c *Client) fetch(ctx context.Context, path, logPath, fixture, what string) ([]byte, error) {
	if !c.Enabled() {
		return nil, ErrNotConfigured
	}
	fixtureMode := c.FixtureMode()
	period, err := c.m.Reserve(ctx, fixtureMode)
	if err != nil {
		if errors.Is(err, ErrQuota) {
			return nil, fmt.Errorf("cricbuzz %s: %w", logPath, ErrQuota)
		}
		return nil, fmt.Errorf("%w: %v", ErrMeter, err)
	}

	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	start := time.Now()
	var (
		body      []byte
		status    int
		remaining = -1
	)
	if fixtureMode {
		body, status, remaining, err = c.readFixture(ctx, fixture, what)
	} else {
		body, status, remaining, err = c.request(ctx, path)
	}
	log := c.log.With(zap.String("path", logPath), zap.Int("status", status),
		zap.Int64("durationMs", time.Since(start).Milliseconds()), zap.Int("upstreamRemaining", remaining))
	if err != nil {
		log.Warn("cricbuzz call failed", zap.Error(err))
		return nil, err
	}
	log.Info("cricbuzz call")

	if status == http.StatusTooManyRequests {
		c.m.Observe(ctx, fixtureMode, period, remaining, true)
		return nil, fmt.Errorf("cricbuzz %s: %w", logPath, ErrQuota)
	}
	// A 200 with nothing remaining is still a good response: keep the body,
	// mark the month exhausted so the next Reserve is refused.
	if remaining >= 0 {
		c.m.Observe(ctx, fixtureMode, period, remaining, remaining == 0)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("cricbuzz %s: upstream status %d", logPath, status)
	}
	return body, nil
}

// request performs the HTTP call. A non-nil error means no usable response.
func (c *Client) request(ctx context.Context, path string) (body []byte, status, remaining int, err error) {
	remaining = -1
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+c.o.APIHost+path, nil)
	if err != nil {
		return nil, 0, remaining, errors.New("build request")
	}
	req.Header.Set("x-rapidapi-key", c.o.APIKey)
	req.Header.Set("x-rapidapi-host", c.o.APIHost)
	resp, err := c.http.Do(req)
	if err != nil {
		// The transport error embeds the URL; keep only its kind.
		if ctx.Err() != nil {
			return nil, 0, remaining, errors.New("request timed out")
		}
		return nil, 0, remaining, errors.New("request failed")
	}
	defer resp.Body.Close()
	if v := resp.Header.Get("x-ratelimit-requests-remaining"); v != "" {
		if n, perr := strconv.Atoi(v); perr == nil && n >= 0 {
			remaining = n
		}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, remaining, nil // the body is never read or kept
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, resp.StatusCode, remaining, errors.New("read body failed")
	}
	if len(body) > maxBodyBytes {
		return nil, resp.StatusCode, remaining, errors.New("response too large")
	}
	return body, resp.StatusCode, remaining, nil
}

func decodeJSON(body []byte, into any, what string) error {
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("decode %s: %w", what, err)
	}
	return nil
}
