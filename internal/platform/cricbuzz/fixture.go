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

// readFixture mimics request with files; .429 and .500 markers fake those
// statuses, and a .remaining0 marker serves the file with
// x-ratelimit-requests-remaining: 0.
func (c *Client) readFixture(ctx context.Context, name, what string) (body []byte, status, remaining int, err error) {
	if d := c.o.FixtureDelay; d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return nil, 0, -1, ctx.Err()
		}
	}
	for _, m := range [...]int{http.StatusTooManyRequests, http.StatusInternalServerError} {
		if _, serr := os.Stat(filepath.Join(c.o.FixtureDir, name+"."+strconv.Itoa(m))); serr == nil {
			return nil, m, -1, nil
		}
	}
	body, rerr := os.ReadFile(filepath.Join(c.o.FixtureDir, name+".json"))
	if rerr != nil {
		return nil, 0, -1, fmt.Errorf("no fixture for %s", what)
	}
	if len(body) > maxBodyBytes {
		return nil, 0, -1, errors.New("fixture too large")
	}
	remaining = -1
	if _, serr := os.Stat(filepath.Join(c.o.FixtureDir, name+".remaining0")); serr == nil {
		remaining = 0
	}
	return body, http.StatusOK, remaining, nil
}
