package cricbuzz

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// readFixture mimics request with files; .429 and .500 markers fake those statuses.
func (c *Client) readFixture(ctx context.Context, name, what string) (body []byte, status int, err error) {
	if d := c.o.FixtureDelay; d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
	}
	for _, m := range [...]int{http.StatusTooManyRequests, http.StatusInternalServerError} {
		if _, serr := os.Stat(filepath.Join(c.o.FixtureDir, name+"."+strconv.Itoa(m))); serr == nil {
			return nil, m, nil
		}
	}
	body, rerr := os.ReadFile(filepath.Join(c.o.FixtureDir, name+".json"))
	if rerr != nil {
		return nil, 0, fmt.Errorf("no fixture for %s", what)
	}
	if len(body) > maxBodyBytes {
		return nil, 0, errors.New("fixture too large")
	}
	return body, http.StatusOK, nil
}
