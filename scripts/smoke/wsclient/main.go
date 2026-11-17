//go:build ignore

// wsclient drives the live room over WebSocket for the smoke scripts
// (websocat is not installed). It reads a line-oriented scenario from stdin:
//
//	go run scripts/smoke/wsclient/main.go -base ws://localhost:8080 [-dump FILE] [-origin URL] < scenario
//	go run scripts/smoke/wsclient/main.go -mint-expired USER_ID   # prints an expired HS256 token (reads .env)
//
// Blank lines and lines starting with # are ignored; ${VAR} expands from
// saved variables, then the environment. Commands:
//
//	conn NAME TOKEN AUCTION_ID [noread]  dial, auth, join, wait <= 5 s for snapshot.
//	                                      noread: SO_RCVBUF=2048 and stop reading after the
//	                                      snapshot until a `closed` on NAME resumes reading
//	dial NAME                            dial only (handshake tests); then use send/closed
//	dialfail NAME STATUS                 assert the upgrade is refused with HTTP STATUS
//	send NAME JSON...                    send the rest of the line as one text message
//	sendbig NAME BYTES                   send a JSON text message of BYTES bytes
//	race NAME JSON NAME JSON ...         send all at the same instant (one barrier)
//	expect NAME TYPE [PATH=VAL|PATH!=VAL|PATH?]...
//	                                      wait <= 3 s for the next TYPE message (others stay queued);
//	                                      a same-type message that does not match is a FAIL
//	check NAME ASSERT...                 assert on NAME's last matched message (e.g. the conn snapshot)
//	none NAME TYPE [MS]                  no TYPE message queued or arriving within MS (500)
//	save NAME VAR PATH                   store PATH of NAME's last matched message
//	closed NAME CODE [REASON]            wait <= 5 s for the server to close NAME with CODE
//	close NAME / drop NAME               normal close (1000) / TCP close, no close frame
//	reconnect NAME                       dial again with the same token and auction; expect snapshot
//	goroutines N                         the minimum of 10 reads of GET /debug/goroutines must equal N
//	sleep MS / log TEXT
//
// Every received event's seq is checked per connection: inside one epoch it
// must be the previous seq + 1, else a FAIL is reported. Exit status is 1 when
// anything failed; the last line is "passed: N failed: M".
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/golang-jwt/jwt/v5"
	"github.com/joho/godotenv"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// expectWait bounds each `expect`: 3 s, or WS_EXPECT_MS (or -wait MS) for
// scenarios with slow ops, such as transactions against a remote Atlas.
var expectWait = 3 * time.Second

const (
	snapshotWait = 5 * time.Second // a cold room loads from Mongo first
	closedWait   = 5 * time.Second
)

var (
	base   = flag.String("base", "ws://localhost:8080", "server origin (ws:// or wss://)")
	dump   = flag.String("dump", "", "write every received message as a JSON line to FILE")
	origin = flag.String("origin", "", "Origin header to send")
	mint   = flag.String("mint-expired", "", "print an HS256 token for USER_ID that expired 1 minute ago and exit")
	waitMS = flag.Int("wait", 0, "expect wait in ms (default 3000, or $WS_EXPECT_MS)")

	passed, failed int
	vars           = map[string]string{}
	conns          = map[string]*wconn{}

	dumpMu sync.Mutex
	dumpW  *bufio.Writer
)

type msg struct {
	raw []byte
	v   map[string]any
	t   string
	rtt time.Duration // acks: time since the matching send
}

type wconn struct {
	name, token, auction string
	noread               bool

	c *websocket.Conn

	mu        sync.Mutex
	queue     []*msg
	notify    chan struct{} // closed and replaced on every change
	ended     bool
	closeCode int
	reason    string
	readerOut chan struct{}

	gate     chan struct{} // noread: closed when reading resumes
	gateOnce sync.Once

	sent map[string]time.Time // ref -> when it was sent (guarded by mu)

	last  *msg
	epoch int64
	seq   int64
}

var countMu sync.Mutex // the readers report seq gaps concurrently

func ok(format string, a ...any) {
	countMu.Lock()
	defer countMu.Unlock()
	passed++
	fmt.Printf("   ok   "+format+"\n", a...)
}

func fail(format string, a ...any) {
	countMu.Lock()
	defer countMu.Unlock()
	failed++
	fmt.Printf("   FAIL "+format+"\n", a...)
}

var varRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func expand(s string) string {
	return varRe.ReplaceAllStringFunc(s, func(m string) string {
		k := m[2 : len(m)-1]
		if v, ok := vars[k]; ok {
			return v
		}
		return os.Getenv(k)
	})
}

func main() {
	flag.Parse()
	if ms, err := strconv.Atoi(os.Getenv("WS_EXPECT_MS")); err == nil && ms > 0 {
		expectWait = time.Duration(ms) * time.Millisecond
	}
	if *waitMS > 0 {
		expectWait = time.Duration(*waitMS) * time.Millisecond
	}
	if *mint != "" {
		mintExpired(*mint)
		return
	}
	os.Exit(scenario())
}

func scenario() int {
	if *dump != "" {
		f, err := os.Create(*dump)
		if err != nil {
			fmt.Fprintln(os.Stderr, "dump:", err)
			return 2
		}
		defer f.Close()
		dumpW = bufio.NewWriterSize(f, 1<<16)
		defer func() { dumpMu.Lock(); dumpW.Flush(); dumpMu.Unlock() }()
	}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		run(expand(line))
	}
	for _, c := range conns {
		if c.c != nil {
			c.openGate()
			c.c.CloseNow()
			c.waitEnded(closedWait)
		}
	}
	countMu.Lock()
	defer countMu.Unlock()
	fmt.Printf("passed: %d failed: %d\n", passed, failed)
	if failed > 0 {
		return 1
	}
	return 0
}

func run(line string) {
	f := strings.Fields(line)
	cmd, args := f[0], f[1:]
	need := func(n int) bool {
		if len(args) < n {
			fail("%s: needs %d arguments: %s", cmd, n, line)
			return false
		}
		return true
	}
	switch cmd {
	case "conn":
		if need(3) {
			c := &wconn{name: args[0], token: args[1], auction: args[2], noread: len(args) > 3 && args[3] == "noread"}
			conns[c.name] = c
			c.connect("conn")
		}
	case "dial":
		if need(1) {
			c := &wconn{name: args[0]}
			conns[c.name] = c
			if err := c.dial(); err != nil {
				fail("dial %s: %v", c.name, err)
			} else {
				ok("dial %s", c.name)
			}
		}
	case "dialfail":
		if need(2) {
			c := &wconn{name: args[0]}
			err := c.dial()
			want, _ := strconv.Atoi(args[1])
			if err == nil {
				c.c.CloseNow()
				fail("dialfail %s: upgrade succeeded, want HTTP %d", c.name, want)
			} else if strings.HasPrefix(err.Error(), "status code "+strconv.Itoa(want)+":") {
				ok("dialfail %s refused with HTTP %d", c.name, want)
			} else {
				fail("dialfail %s: want HTTP %d, got %v", c.name, want, err)
			}
		}
	case "send":
		if need(2) {
			payload := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(line, "send")), args[0]))
			if c := get(args[0]); c != nil {
				if err := c.write(payload); err != nil {
					fail("send %s: %v", c.name, err)
				}
			}
		}
	case "sendbig":
		if need(2) {
			n, _ := strconv.Atoi(args[1])
			pad := strings.Repeat("x", max(0, n-len(`{"t":"react","emoji":""}`)))
			if c := get(args[0]); c != nil {
				if err := c.write(`{"t":"react","emoji":"` + pad + `"}`); err != nil {
					fail("sendbig %s: %v", c.name, err)
				} else {
					ok("sendbig %s %d bytes", c.name, n)
				}
			}
		}
	case "race":
		race(args)
	case "expect":
		if need(2) {
			if c := get(args[0]); c != nil {
				c.expect(args[1], args[2:])
			}
		}
	case "check":
		if need(1) {
			c := get(args[0])
			if c == nil {
				return
			}
			if c.last == nil {
				fail("check %s: no matched message yet", c.name)
				return
			}
			c.assert("check", c.last, args[1:])
		}
	case "none":
		if need(2) {
			ms := 500
			if len(args) > 2 {
				ms, _ = strconv.Atoi(args[2])
			}
			if c := get(args[0]); c != nil {
				c.none(args[1], time.Duration(ms)*time.Millisecond)
			}
		}
	case "save":
		if need(3) {
			c := get(args[0])
			if c == nil {
				return
			}
			if c.last == nil {
				fail("save %s: no matched message yet", c.name)
				return
			}
			v, found := lookup(c.last.v, args[2])
			if !found {
				fail("save %s %s: path %s missing", c.name, args[1], args[2])
				return
			}
			vars[args[1]] = v
			ok("save %s=%s", args[1], v)
		}
	case "closed":
		if need(2) {
			if c := get(args[0]); c != nil {
				want, _ := strconv.Atoi(args[1])
				reason := ""
				if len(args) > 2 {
					reason = args[2]
				}
				c.closed(want, reason)
			}
		}
	case "close":
		if need(1) {
			if c := get(args[0]); c != nil && c.c != nil {
				c.openGate()
				c.c.Close(websocket.StatusNormalClosure, "")
				c.waitEnded(closedWait)
				ok("close %s", c.name)
			}
		}
	case "drop":
		if need(1) {
			if c := get(args[0]); c != nil && c.c != nil {
				c.openGate()
				c.c.CloseNow()
				c.waitEnded(closedWait)
				ok("drop %s", c.name)
			}
		}
	case "reconnect":
		if need(1) {
			if c := get(args[0]); c != nil {
				if c.c != nil {
					c.openGate()
					c.c.CloseNow()
					c.waitEnded(closedWait)
				}
				c.connect("reconnect")
			}
		}
	case "goroutines":
		if need(1) {
			goroutines(args[0])
		}
	case "sleep":
		if need(1) {
			ms, _ := strconv.Atoi(args[0])
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
	case "log":
		fmt.Println("== " + strings.TrimSpace(strings.TrimPrefix(line, "log")))
	default:
		fail("unknown command: %s", line)
	}
}

func get(name string) *wconn {
	c := conns[name]
	if c == nil || c.c == nil {
		fail("no connection named %s", name)
		return nil
	}
	return c
}

func (c *wconn) dial() error {
	h := http.Header{}
	if *origin != "" {
		h.Set("Origin", *origin)
	}
	d := &net.Dialer{Timeout: 5 * time.Second}
	if c.noread {
		d.Control = func(_, _ string, rc syscall.RawConn) error {
			var serr error
			if err := rc.Control(func(fd uintptr) {
				serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 2048)
			}); err != nil {
				return err
			}
			return serr
		}
	}
	hc := &http.Client{Transport: &http.Transport{DialContext: d.DialContext}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, *base+"/ws", &websocket.DialOptions{HTTPClient: hc, HTTPHeader: h})
	if err != nil {
		if resp != nil {
			return fmt.Errorf("status code %d: %w", resp.StatusCode, err)
		}
		return err
	}
	conn.SetReadLimit(1 << 20)
	c.c = conn
	c.mu.Lock()
	c.queue, c.ended, c.closeCode, c.reason = nil, false, 0, ""
	c.notify = make(chan struct{})
	c.readerOut = make(chan struct{})
	c.mu.Unlock()
	c.gate = make(chan struct{})
	c.gateOnce = sync.Once{}
	if !c.noread {
		c.openGate()
	}
	go c.reader(conn, c.readerOut)
	return nil
}

func (c *wconn) openGate() { c.gateOnce.Do(func() { close(c.gate) }) }

func (c *wconn) connect(verb string) {
	if err := c.dial(); err != nil {
		fail("%s %s: %v", verb, c.name, err)
		return
	}
	if err := c.write(`{"t":"auth","token":` + strconv.Quote(c.token) + `}`); err != nil {
		fail("%s %s: auth: %v", verb, c.name, err)
		return
	}
	if err := c.write(`{"t":"join","auctionId":` + strconv.Quote(c.auction) + `}`); err != nil {
		fail("%s %s: join: %v", verb, c.name, err)
		return
	}
	m, err := c.next("snapshot", snapshotWait)
	if err != nil {
		fail("%s %s: no snapshot: %v", verb, c.name, err)
		return
	}
	c.last = m
	ok("%s %s snapshot epoch=%v seq=%v", verb, c.name, m.v["epoch"], m.v["seq"])
}

func (c *wconn) write(s string) error {
	if strings.Contains(s, `"ref"`) {
		var r struct {
			Ref string `json:"ref"`
		}
		if json.Unmarshal([]byte(s), &r) == nil && r.Ref != "" {
			c.mu.Lock()
			if c.sent == nil {
				c.sent = map[string]time.Time{}
			}
			c.sent[r.Ref] = time.Now()
			c.mu.Unlock()
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.c.Write(ctx, websocket.MessageText, []byte(s))
}

// reader appends every message to the queue. A noread connection stops after
// its first snapshot until the gate opens.
func (c *wconn) reader(conn *websocket.Conn, out chan struct{}) {
	defer close(out)
	gotSnapshot := false
	for {
		if gotSnapshot {
			<-c.gate
		}
		_, data, err := conn.Read(context.Background())
		if err != nil {
			c.mu.Lock()
			c.ended = true
			c.closeCode = int(websocket.CloseStatus(err))
			var ce websocket.CloseError
			if errors.As(err, &ce) {
				c.reason = ce.Reason
			}
			c.signal()
			c.mu.Unlock()
			return
		}
		m := &msg{raw: data}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if err := dec.Decode(&m.v); err != nil {
			fail("%s: non-JSON message %q", c.name, trunc(data))
			continue
		}
		m.t, _ = m.v["t"].(string)
		if *dump != "" {
			dumpMu.Lock()
			fmt.Fprintf(dumpW, `{"conn":%s,"msg":%s}`+"\n", strconv.Quote(c.name), data)
			dumpW.Flush() // scripts that keep the client running read the file while it runs
			dumpMu.Unlock()
		}
		recv := time.Now()
		c.mu.Lock()
		if m.t == "ack" {
			ref, _ := m.v["ref"].(string)
			if at, found := c.sent[ref]; found {
				m.rtt = recv.Sub(at)
				delete(c.sent, ref)
			}
		}
		c.checkSeq(m)
		c.queue = append(c.queue, m)
		c.signal()
		c.mu.Unlock()
		if m.t == "snapshot" && c.noread {
			gotSnapshot = true
		}
	}
}

func (c *wconn) signal() {
	close(c.notify)
	c.notify = make(chan struct{})
}

func num(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}

// checkSeq reports a gap inside one epoch. Called with mu held.
func (c *wconn) checkSeq(m *msg) {
	seq, ok1 := num(m.v["seq"])
	epoch, ok2 := num(m.v["epoch"])
	if !ok1 || !ok2 {
		return // acks carry no seq
	}
	if m.t == "snapshot" {
		c.epoch, c.seq = epoch, seq
		return
	}
	if epoch == c.epoch && seq != c.seq+1 {
		fail("%s: seq gap in epoch %d: %d after %d", c.name, epoch, seq, c.seq)
	}
	c.epoch, c.seq = epoch, seq
}

// next removes and returns the first queued message of type t, waiting up to d.
func (c *wconn) next(t string, d time.Duration) (*msg, error) {
	deadline := time.Now().Add(d)
	for {
		c.mu.Lock()
		for i, m := range c.queue {
			if m.t == t {
				c.queue = append(c.queue[:i:i], c.queue[i+1:]...)
				c.mu.Unlock()
				return m, nil
			}
		}
		ended, code, reason, ch := c.ended, c.closeCode, c.reason, c.notify
		c.mu.Unlock()
		if ended {
			return nil, fmt.Errorf("connection closed (code %d %s)", code, reason)
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil, errors.New("timed out")
		}
		select {
		case <-ch:
		case <-time.After(left):
		}
	}
}

func (c *wconn) expect(t string, asserts []string) {
	m, err := c.next(t, expectWait)
	if err != nil {
		fail("expect %s %s: %v", c.name, t, err)
		return
	}
	c.last = m
	c.assert("expect", m, asserts)
}

func (c *wconn) assert(verb string, m *msg, asserts []string) {
	var bad []string
	for _, a := range asserts {
		if msg := check(m.v, a); msg != "" {
			bad = append(bad, msg)
		}
	}
	if len(bad) > 0 {
		fail("%s %s %s: %s in %s", verb, c.name, m.t, strings.Join(bad, "; "), trunc(m.raw))
		return
	}
	ok("%s %s %s %s", verb, c.name, m.t, strings.Join(asserts, " "))
	if m.t == "ack" && m.rtt > 0 {
		if good, _ := m.v["ok"].(bool); good {
			fmt.Printf("   rtt  %s ref=%v %.2fms\n", c.name, m.v["ref"], float64(m.rtt.Microseconds())/1000)
		}
	}
}

func (c *wconn) none(t string, d time.Duration) {
	m, err := c.next(t, d)
	if err == nil {
		fail("none %s %s: got %s", c.name, t, trunc(m.raw))
		return
	}
	ok("none %s %s within %v", c.name, t, d)
}

func (c *wconn) waitEnded(d time.Duration) bool {
	select {
	case <-c.readerOut:
		return true
	case <-time.After(d):
		return false
	}
}

func (c *wconn) closed(want int, reason string) {
	c.openGate()
	if !c.waitEnded(closedWait) {
		fail("closed %s: still open after %v", c.name, closedWait)
		return
	}
	c.mu.Lock()
	code, got := c.closeCode, c.reason
	c.mu.Unlock()
	if code != want || (reason != "" && got != reason) {
		fail("closed %s: want %d %s, got %d %q", c.name, want, reason, code, got)
		return
	}
	ok("closed %s %d %s", c.name, code, got)
}

func race(args []string) {
	if len(args) == 0 || len(args)%2 != 0 {
		fail("race needs NAME JSON pairs")
		return
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, len(args)/2)
	for i := 0; i < len(args); i += 2 {
		c := get(args[i])
		if c == nil {
			return
		}
		wg.Add(1)
		go func(k int, c *wconn, payload string) {
			defer wg.Done()
			<-start
			errs[k] = c.write(payload)
		}(i/2, c, args[i+1])
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			fail("race %s: %v", args[2*i], err)
			return
		}
	}
	ok("race sent %d messages", len(errs))
}

// lookup walks a dotted path (numeric parts index arrays) and formats the value.
func lookup(v any, path string) (string, bool) {
	cur := v
	for _, part := range strings.Split(path, ".") {
		switch x := cur.(type) {
		case map[string]any:
			n, ok := x[part]
			if !ok {
				return "", false
			}
			cur = n
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(x) {
				return "", false
			}
			cur = x[i]
		default:
			return "", false
		}
	}
	switch x := cur.(type) {
	case nil:
		return "null", true
	case string:
		return x, true
	case json.Number:
		return x.String(), true
	case bool:
		return strconv.FormatBool(x), true
	default:
		b, _ := json.Marshal(x)
		return string(b), true
	}
}

// check returns "" when assertion a holds on v.
func check(v map[string]any, a string) string {
	if strings.HasSuffix(a, "?") {
		if _, found := lookup(v, strings.TrimSuffix(a, "?")); !found {
			return a + " missing"
		}
		return ""
	}
	i := strings.Index(a, "=")
	if i <= 0 {
		return "bad assertion " + a
	}
	path, want, neg := a[:i], a[i+1:], false
	if strings.HasSuffix(path, "!") {
		path, neg = path[:len(path)-1], true
	}
	got, found := lookup(v, path)
	switch {
	case neg && found && got == want:
		return fmt.Sprintf("%s is %s", path, got)
	case !neg && !found:
		return path + " missing"
	case !neg && got != want:
		return fmt.Sprintf("%s=%s want %s", path, got, want)
	}
	return ""
}

func trunc(b []byte) string {
	if len(b) > 300 {
		return string(b[:300]) + "..."
	}
	return string(b)
}

func goroutines(wantS string) {
	want, err := strconv.Atoi(wantS)
	if err != nil {
		fail("goroutines: bad number %q", wantS)
		return
	}
	url := "http" + strings.TrimPrefix(*base, "ws") + "/debug/goroutines"
	hc := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	// The minimum of 10 reads: Mongo heartbeats add goroutines for a moment,
	// never remove them, so the minimum is the settled count.
	got := -1
	for i := 0; i < 10; i++ {
		if i > 0 {
			time.Sleep(200 * time.Millisecond)
		}
		resp, err := hc.Get(url)
		if err != nil {
			continue
		}
		var body struct {
			Data struct {
				Goroutines int `json:"goroutines"`
			} `json:"data"`
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if json.Unmarshal(b, &body) == nil && (got == -1 || body.Data.Goroutines < got) {
			got = body.Data.Goroutines
		}
	}
	if got != want {
		fail("goroutines: want %d got %d", want, got)
		return
	}
	ok("goroutines %d", got)
}

// mintExpired prints an HS256 access token for userID that expired 1 minute
// ago, signed with JWT_SECRET from the environment or .env.
func mintExpired(userID string) {
	_ = godotenv.Load()
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		fmt.Fprintln(os.Stderr, "JWT_SECRET is not set")
		os.Exit(2)
	}
	now := time.Now()
	claims := jwt.MapClaims{
		"sub": userID,
		"sid": bson.NewObjectID().Hex(),
		"iat": now.Add(-16 * time.Minute).Unix(),
		"exp": now.Add(-time.Minute).Unix(),
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		fmt.Fprintln(os.Stderr, "sign failed")
		os.Exit(1)
	}
	fmt.Println(s)
}
