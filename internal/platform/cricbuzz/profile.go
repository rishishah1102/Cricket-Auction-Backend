package cricbuzz

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The squad endpoint carries no nationality. The public player page on
// cricbuzz.com does ("intlTeam", filled for uncapped players too), and it is
// not a RapidAPI call, so it costs nothing against the monthly quota.
const (
	profileBase     = "https://www.cricbuzz.com/profiles/"
	profileTimeout  = 10 * time.Second
	profileMaxBytes = 4 << 20
	// placeholderImageID is Cricbuzz's blank silhouette.
	placeholderImageID = 174146
)

var (
	intlTeamRe  = regexp.MustCompile(`intlTeam\\?"\s*:\s*\\?"([^"\\]{0,60})`)
	profileHTTP = &http.Client{Timeout: profileTimeout}
)

// ErrNoProfile means the player page had no international team.
var ErrNoProfile = errors.New("cricbuzz profile has no country")

// PlayerCountry returns the player's international team (e.g. "India",
// "England") from the public profile page. Fixture mode never goes online.
func (c *Client) PlayerCountry(ctx context.Context, playerID int) (string, error) {
	if c.FixtureMode() {
		return "", ErrNoProfile
	}
	ctx, cancel := context.WithTimeout(ctx, profileTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, profileBase+strconv.Itoa(playerID)+"/p", nil)
	if err != nil {
		return "", errors.New("build request")
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; CricAuction/1.0)")
	req.Header.Set("Accept", "text/html")
	resp, err := profileHTTP.Do(req)
	if err != nil {
		return "", errors.New("profile request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("profile status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, profileMaxBytes))
	if err != nil {
		return "", errors.New("read profile failed")
	}
	m := intlTeamRe.FindSubmatch(body)
	if m == nil {
		return "", ErrNoProfile
	}
	country := strings.TrimSpace(string(m[1]))
	if country == "" {
		return "", ErrNoProfile
	}
	return country, nil
}

// PhotoURL is the Cricbuzz CDN headshot for an image id, or "" for none or
// the blank silhouette.
func PhotoURL(imageID int) string {
	if imageID <= 0 || imageID == placeholderImageID {
		return ""
	}
	return "https://static.cricbuzz.com/a/img/v1/152x152/i1/c" + strconv.Itoa(imageID) + "/i.jpg"
}
