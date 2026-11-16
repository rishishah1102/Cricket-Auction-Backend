//go:build ignore

// cbrecord records ONE real Cricbuzz (RapidAPI) response as a fixture. Each
// invocation makes exactly one request. It reads .env like the server does,
// strips key/token/appIndex fields, refuses to write output that contains the
// API key and never prints the key.
//
//	go run scripts/smoke/cbrecord/main.go -recent -out scripts/smoke/fixtures/cricbuzz
//	go run scripts/smoke/cbrecord/main.go -scorecard 12345 -out scripts/smoke/fixtures/cricbuzz
//
// -base overrides https://<host> (only for testing against a local server).
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

const defaultHost = "crickbuzz-official-apis.p.rapidapi.com"

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", a...)
	os.Exit(1)
}

// scrub deletes every object key whose name contains key, token or appIndex.
func scrub(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			l := strings.ToLower(k)
			if strings.Contains(l, "key") || strings.Contains(l, "token") || strings.Contains(l, "appindex") {
				delete(t, k)
				continue
			}
			t[k] = scrub(child)
		}
	case []any:
		for i, child := range t {
			t[i] = scrub(child)
		}
	}
	return v
}

func main() {
	recent := flag.Bool("recent", false, "record GET /matches/recent")
	scorecard := flag.Int("scorecard", 0, "record GET /match/{id}/scorecard")
	out := flag.String("out", "", "output directory")
	base := flag.String("base", "", "override the https://<host> base URL (testing only)")
	flag.Parse()
	if (*recent) == (*scorecard != 0) || *out == "" {
		fail("usage: cbrecord (-recent | -scorecard ID) -out DIR")
	}
	_ = godotenv.Load()
	apiKey := strings.TrimSpace(os.Getenv("CRICBUZZ_API_KEY"))
	host := strings.TrimSpace(os.Getenv("CRICBUZZ_API_HOST"))
	if host == "" {
		host = defaultHost
	}
	if apiKey == "" {
		fail("CRICBUZZ_API_KEY is not set")
	}
	root := "https://" + host
	if *base != "" {
		root = strings.TrimRight(*base, "/")
	}

	path, file := "/matches/recent", "recent.json"
	if *scorecard != 0 {
		id := strconv.Itoa(*scorecard)
		path, file = "/match/"+id+"/scorecard", "scorecard-"+id+".json"
	}

	req, err := http.NewRequest(http.MethodGet, root+path, nil)
	if err != nil {
		fail("build request failed")
	}
	req.Header.Set("x-rapidapi-key", apiKey)
	req.Header.Set("x-rapidapi-host", host)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		fail("request failed (no response)")
	}
	defer resp.Body.Close()
	fmt.Printf("GET %s -> %d\n", path, resp.StatusCode)
	fmt.Printf("x-ratelimit-requests-remaining: %s\n", resp.Header.Get("x-ratelimit-requests-remaining"))
	if resp.StatusCode != http.StatusOK {
		fail("not recording: status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		fail("read body failed")
	}

	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		fail("response is not JSON")
	}
	pretty, err := json.MarshalIndent(scrub(doc), "", "  ")
	if err != nil {
		fail("encode failed")
	}
	if bytes.Contains(pretty, []byte(apiKey)) {
		fail("output contains the API key; not writing")
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fail("create output dir failed")
	}
	dst := filepath.Join(*out, file)
	if err := os.WriteFile(dst, append(pretty, '\n'), 0o644); err != nil {
		fail("write failed")
	}
	fmt.Printf("wrote %s (%d bytes)\n", dst, len(pretty))
}
