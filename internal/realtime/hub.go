package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coder/websocket"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
)

var errClosing = errors.New("hub is shutting down")

// Hub owns the rooms (one per live auction) and serves GET /ws.
type Hub struct {
	log     *zap.Logger
	factory Factory
	authz   Authorizer
	opts    Options
	origins []string

	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	rooms   map[bson.ObjectID]*room
	closing bool
	// wg covers every room goroutine and every connection handler.
	wg sync.WaitGroup
}

// NewHub builds the hub. f and a are required.
func NewHub(log *zap.Logger, f Factory, a Authorizer, o Options) *Hub {
	if log == nil || f == nil || a == nil {
		panic("realtime: NewHub is missing a required dependency")
	}
	if o.IdleAfter <= 0 {
		o.IdleAfter = 120 * time.Second
	}
	var origins []string
	for _, raw := range o.Origins {
		if u, err := url.Parse(raw); err == nil && u.Scheme != "" && u.Host != "" {
			origins = append(origins, u.Scheme+"://"+u.Host)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Hub{log: log, factory: f, authz: a, opts: o, origins: origins,
		ctx: ctx, cancel: cancel, rooms: make(map[bson.ObjectID]*room)}
}

// enter registers a connection handler with the wait group unless the hub is closing.
func (h *Hub) enter() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closing {
		return false
	}
	h.wg.Add(1)
	return true
}

// room returns the running room of auctionID, starting it when needed.
func (h *Hub) room(auctionID bson.ObjectID) (*room, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closing {
		return nil, errClosing
	}
	r := h.rooms[auctionID]
	if r == nil {
		r = newRoom(h, auctionID)
		h.rooms[auctionID] = r
		h.wg.Add(1)
		go r.run()
	}
	return r, nil
}

// running returns the room of auctionID only when it is running.
func (h *Hub) running(auctionID bson.ObjectID) *room {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rooms[auctionID]
}

// remove is called by an exiting room before it closes done.
func (h *Hub) remove(r *room) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rooms[r.auctionID] == r {
		delete(h.rooms, r.auctionID)
	}
}

// ServeHTTP upgrades GET /ws and runs the connection until it closes.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.enter() {
		http.Error(w, "server is shutting down", http.StatusServiceUnavailable)
		return
	}
	defer h.wg.Done()

	// http.Server's ReadTimeout/WriteTimeout would otherwise kill every socket.
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Time{}); err != nil {
		h.log.Warn("ws clear read deadline", zap.Error(err))
	}
	if err := rc.SetWriteDeadline(time.Time{}); err != nil {
		h.log.Warn("ws clear write deadline", zap.Error(err))
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns:  h.origins,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		h.log.Info("ws upgrade rejected", zap.String("origin", r.Header.Get("Origin")), zap.Error(err))
		return
	}
	conn.SetReadLimit(readLimit)

	start := time.Now()
	var (
		peer      Peer
		auctionID bson.ObjectID
		code      websocket.StatusCode = -1
	)
	defer func() {
		if v := recover(); v != nil {
			h.log.Error("ws handler panic", zap.Any("panic", v), zap.Stack("stack"))
			code = CloseInternal
			_ = conn.CloseNow()
		}
		h.log.Info("ws connection closed",
			zap.String("auctionId", auctionID.Hex()),
			zap.String("userId", peer.UserID.Hex()),
			zap.String("role", peer.Role),
			zap.Int64("durationMs", time.Since(start).Milliseconds()),
			zap.Int("closeCode", int(code)),
		)
	}()

	var ok bool
	peer, auctionID, code, ok = h.handshake(conn)
	if !ok {
		return
	}
	code = h.serve(conn, peer, auctionID)
}

// handshake reads auth then join within handshakeAfter and authorises the
// peer. On failure it has already closed the socket with the returned code.
func (h *Hub) handshake(conn *websocket.Conn) (Peer, bson.ObjectID, websocket.StatusCode, bool) {
	hsCtx, cancel := context.WithTimeout(h.ctx, handshakeAfter)
	defer cancel()
	timedOut := make(chan websocket.StatusCode, 1)
	stop := context.AfterFunc(hsCtx, func() {
		code, reason := CloseHandshake, "handshake timeout"
		if h.ctx.Err() != nil {
			code, reason = CloseUnavailable, "server shutting down"
		}
		_ = conn.Close(code, reason)
		timedOut <- code
	})

	fail := func(code websocket.StatusCode, reason string) (Peer, bson.ObjectID, websocket.StatusCode, bool) {
		if !stop() {
			return Peer{}, bson.ObjectID{}, <-timedOut, false
		}
		if code == -1 { // read failed: peer gone, or the library already sent 1009
			_ = conn.CloseNow()
			return Peer{}, bson.ObjectID{}, code, false
		}
		_ = conn.Close(code, reason)
		return Peer{}, bson.ObjectID{}, code, false
	}

	auth, code, reason := readHandshake(conn, TAuth)
	if code != 0 {
		return fail(code, reason)
	}
	join, code, reason := readHandshake(conn, TJoin)
	if code != 0 {
		return fail(code, reason)
	}
	if !stop() {
		return Peer{}, bson.ObjectID{}, <-timedOut, false
	}

	auctionID, err := bson.ObjectIDFromHex(join.AuctionID)
	if err != nil {
		_ = conn.Close(CloseNotFound, apperr.NotFoundCode)
		return Peer{}, bson.ObjectID{}, CloseNotFound, false
	}
	if auth.Token == "" {
		_ = conn.Close(CloseUnauthorized, apperr.UnauthenticatedCode)
		return Peer{}, auctionID, CloseUnauthorized, false
	}
	actx, acancel := context.WithTimeout(h.ctx, handshakeAfter)
	defer acancel()
	p, err := h.authz.Authorize(actx, auth.Token, auctionID)
	if err != nil {
		ae := apperr.As(err)
		switch ae.Code {
		case apperr.UnauthenticatedCode, apperr.TokenExpired:
			_ = conn.Close(CloseUnauthorized, ae.Code)
			return Peer{}, auctionID, CloseUnauthorized, false
		case apperr.NotFoundCode:
			_ = conn.Close(CloseNotFound, apperr.NotFoundCode)
			return Peer{}, auctionID, CloseNotFound, false
		default:
			if h.ctx.Err() != nil { // shutting down mid-authorize
				_ = conn.Close(CloseUnavailable, "server shutting down")
				return Peer{}, auctionID, CloseUnavailable, false
			}
			h.log.Error("ws authorize failed", zap.String("auctionId", auctionID.Hex()), zap.Error(err))
			_ = conn.Close(CloseInternal, closeReasonInternal)
			return Peer{}, auctionID, CloseInternal, false
		}
	}
	return p, auctionID, 0, true
}

// readHandshake reads one text message that must have type want.
func readHandshake(conn *websocket.Conn, want string) (Inbound, websocket.StatusCode, string) {
	typ, data, err := conn.Read(context.Background())
	if err != nil {
		return Inbound{}, -1, ""
	}
	var in Inbound
	if typ != websocket.MessageText || json.Unmarshal(data, &in) != nil || in.T != want {
		return Inbound{}, CloseBadMessage, "expected " + want
	}
	return in, 0, ""
}

// serve runs an authorised connection: write pump, room registration, then
// the read pump on this goroutine. It returns the close code for the log.
func (h *Hub) serve(conn *websocket.Conn, p Peer, auctionID bson.ObjectID) websocket.StatusCode {
	c := newClient(conn, p, h.log)
	wdone := make(chan struct{})
	go c.writePump(wdone)

	r, code := h.attach(c, auctionID)
	if r == nil {
		c.kick(code, "unavailable", false)
		<-wdone
		c.cancel()
		_ = conn.CloseNow()
		return code
	}

	// Deferred so a panic in the read pump still stops the write pump and
	// leaves the room.
	defer func() {
		c.cancel()
		select {
		case r.unregister <- c:
		case <-r.done:
		}
		<-wdone
		_ = conn.CloseNow()
	}()

	peerCode := c.readPump(r)
	if k := c.kickedCode(); k != -1 {
		return k
	}
	return peerCode
}

// attach registers c with the auction's room. A room that exits while c is
// waiting is retried once.
func (h *Hub) attach(c *client, auctionID bson.ObjectID) (*room, websocket.StatusCode) {
	for attempt := 0; attempt < 2; attempt++ {
		r, err := h.room(auctionID)
		if err != nil {
			return nil, CloseUnavailable
		}
		select {
		case r.register <- c:
			// The room answers right after receiving; done covers a room
			// that dies in between.
			select {
			case code := <-c.reply:
				if code != 0 {
					return nil, code
				}
				return r, 0
			case <-r.done:
				select {
				case code := <-c.reply:
					if code == 0 {
						return r, 0 // accepted; the exiting room has kicked c
					}
					return nil, code
				default:
				}
			}
		case <-r.done:
		}
	}
	if h.ctx.Err() != nil {
		return nil, CloseUnavailable
	}
	return nil, CloseInternal
}

// readPump reads until the socket fails and queues messages for the room.
// It returns the peer's close code, or -1.
func (c *client) readPump(r *room) websocket.StatusCode {
	for {
		typ, data, err := c.conn.Read(c.ctx)
		if err != nil {
			return websocket.CloseStatus(err)
		}
		if c.kickedCode() != -1 {
			continue // closing: drain until the handshake completes
		}
		if typ != websocket.MessageText {
			c.kick(CloseBadMessage, "bad message", true)
			continue
		}
		in := new(Inbound)
		if err := json.Unmarshal(data, in); err != nil {
			// A well-formed command with a bad field (an amount with 3
			// decimals, "n":"x") gets a VALIDATION_FAILED ack; anything that
			// is not a JSON object with "t" is a protocol error.
			var env struct {
				T   string `json:"t"`
				Ref string `json:"ref"`
			}
			if json.Unmarshal(data, &env) != nil || env.T == "" {
				c.kick(CloseBadMessage, "bad message", true)
				continue
			}
			c.ackIfOpen(ackFail(env.Ref, apperr.ValidationFailed, "Some fields are invalid. Amounts are in crore with at most 2 decimals.", nil))
			continue
		}
		if in.T == "" {
			c.kick(CloseBadMessage, "bad message", true)
			continue
		}
		select {
		case r.cmds <- cmd{c: c, in: in}:
		default:
			c.ackIfOpen(ackFail(in.Ref, apperr.Busy, "The room is busy. Try again.", nil))
		}
	}
}

// Snapshot returns the snapshot data of auctionID as seen by p, starting the
// room when needed.
func (h *Hub) Snapshot(ctx context.Context, auctionID bson.ObjectID, p Peer) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, snapshotWait)
	defer cancel()
	busy := apperr.New(http.StatusServiceUnavailable, apperr.Busy, "The live room is busy. Try again.")
	for attempt := 0; attempt < 2; attempt++ {
		r, err := h.room(auctionID)
		if err != nil {
			return nil, busy.WithCause(err)
		}
		req := snapReq{peer: p, reply: make(chan json.RawMessage, 1)}
		select {
		case r.snaps <- req:
			select {
			case b := <-req.reply:
				return b, nil
			case <-r.done:
				return nil, busy
			case <-ctx.Done():
				return nil, busy.WithCause(ctx.Err())
			}
		case <-r.done:
		case <-ctx.Done():
			return nil, busy.WithCause(ctx.Err())
		}
	}
	return nil, apperr.Internal(errors.New("live room failed to start"))
}

// Notify delivers n to the auction's room when it is running.
func (h *Hub) Notify(ctx context.Context, auctionID bson.ObjectID, n Notice) {
	r := h.running(auctionID)
	if r == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, noticeWait)
	defer cancel()
	select {
	case r.notices <- n:
	case <-r.done:
	case <-ctx.Done():
		h.log.Error("live notice dropped", zap.String("auctionId", auctionID.Hex()), zap.String("kind", n.Kind), zap.Error(ctx.Err()))
	}
}

// MemberChanged closes the user's sockets in the auction's room (4409).
func (h *Hub) MemberChanged(auctionID, userID bson.ObjectID) {
	h.Notify(context.Background(), auctionID, Notice{Kind: NoticeMember, UserID: userID})
}

// TeamsChanged makes the auction's room reload its teams.
func (h *Hub) TeamsChanged(auctionID bson.ObjectID) {
	h.Notify(context.Background(), auctionID, Notice{Kind: NoticeTeams})
}

// Shutdown stops accepting sockets, makes every room announce
// server.restarting and close its clients with 1001, and waits for rooms and
// connections to finish, bounded by ctx.
func (h *Hub) Shutdown(ctx context.Context) error {
	h.mu.Lock()
	h.closing = true
	h.mu.Unlock()
	h.cancel()

	done := make(chan struct{})
	go func() { // exits when wg drains; on ctx expiry the process is exiting anyway
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
