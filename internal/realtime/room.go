package realtime

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.uber.org/zap"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
)

// cmd is one client message queued for the room.
type cmd struct {
	c  *client
	in *Inbound
}

// snapReq asks the room for a snapshot on behalf of a REST caller.
type snapReq struct {
	peer  Peer
	reply chan json.RawMessage // buffered 1
}

// flood is the dev-only debug stream. It is paced by the requester's own
// buffer, so the requester keeps up while a client that stops reading falls
// behind and is evicted.
type flood struct {
	by    *client
	left  int
	next  int
	pad   string
	timer *time.Timer
}

// room is the actor of one auction. Everything below "loop-owned" is touched
// only by the run goroutine.
type room struct {
	hub       *Hub
	auctionID bson.ObjectID
	log       *zap.Logger
	h         Handler
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}

	cmds       chan cmd
	register   chan *client
	unregister chan *client
	pend       pending
	snaps      chan snapReq

	// loop-owned
	epoch      int64
	seq        int64
	clients    map[*client]struct{}
	emptySince time.Time
	presDirty  bool
	presJSON   []byte
	inCallN    int // distinct users in the call, counted with presence
	flood      *flood
	changed    map[bson.ObjectID]time.Time // users whose membership changed recently
}

func newRoom(h *Hub, auctionID bson.ObjectID) *room {
	ctx, cancel := context.WithCancel(h.ctx)
	return &room{
		hub:        h,
		auctionID:  auctionID,
		log:        h.log.With(zap.String("auctionId", auctionID.Hex())),
		h:          h.factory(auctionID),
		ctx:        ctx,
		cancel:     cancel,
		done:       make(chan struct{}),
		cmds:       make(chan cmd, cmdQueue),
		register:   make(chan *client),
		unregister: make(chan *client),
		pend:       pending{wake: make(chan struct{}, 1), users: map[bson.ObjectID]time.Time{}},
		changed:    map[bson.ObjectID]time.Time{},
		snaps:      make(chan snapReq),
		clients:    make(map[*client]struct{}),
	}
}

// run is the room goroutine. It always removes the room from the hub and
// closes done on the way out.
func (r *room) run() {
	defer r.hub.wg.Done()
	defer r.cancel()
	defer func() {
		if v := recover(); v != nil {
			r.log.Error("live room panic", zap.Any("panic", v), zap.Stack("stack"))
			r.kickAll(CloseInternal, closeReasonInternal, false)
		}
		r.stopFlood()
		r.hub.remove(r)
		close(r.done)
		r.log.Debug("live room stopped")
	}()

	start := time.Now()
	r.epoch = start.UnixMilli()
	r.emptySince = start
	if err := r.h.Load(r.ctx); err != nil {
		if r.ctx.Err() != nil { // shutdown raced the load
			r.log.Info("live room load aborted by shutdown", zap.Error(err))
			r.refuseWaiting(CloseUnavailable)
			return
		}
		r.log.Error("live room load failed", zap.Error(err))
		r.refuseWaiting(CloseInternal)
		return
	}
	r.log.Debug("live room started", zap.Int64("loadMs", time.Since(start).Milliseconds()))

	tick := time.NewTicker(tickEvery)
	defer tick.Stop()

	for {
		var floodC <-chan time.Time
		if r.flood != nil {
			floodC = r.flood.timer.C
		}
		select {
		case <-r.ctx.Done():
			r.shutdown()
			return
		case c := <-r.register:
			r.join(c)
		case c := <-r.unregister:
			r.leave(c)
		case m := <-r.cmds:
			r.handle(m)
		case <-r.pend.wake:
			r.drainNotices()
		case s := <-r.snaps:
			s.reply <- r.snapshot(s.peer)
		case <-floodC:
			r.pumpFlood()
		case now := <-tick.C:
			if r.presDirty {
				r.flushPresence()
			}
			for u, t := range r.changed {
				if now.Sub(t) > changedKeep {
					delete(r.changed, u)
				}
			}
			for _, e := range r.h.Tick(r.ctx, now, r.inCallN) {
				r.broadcast(e.T, e.Data)
			}
			if len(r.clients) == 0 && now.Sub(r.emptySince) >= r.hub.opts.IdleAfter {
				r.h.Close(r.ctx)
				return
			}
		}
	}
}

// refuseWaiting answers clients already blocked on register (used when Load fails).
func (r *room) refuseWaiting(code websocket.StatusCode) {
	for {
		select {
		case c := <-r.register:
			c.reply <- code
		default:
			return
		}
	}
}

func (r *room) shutdown() {
	r.broadcast("server.restarting", struct{}{})
	r.h.Close(context.WithoutCancel(r.ctx))
	r.kickAll(CloseShutdown, "server restarting", true)
}

func (r *room) kickAll(code websocket.StatusCode, reason string, flush bool) {
	for c := range r.clients {
		c.kick(code, reason, flush)
		delete(r.clients, c)
	}
}

func (r *room) join(c *client) {
	if len(r.clients) >= maxClients || r.socketsOf(c.peer.UserID) >= maxPerUser {
		c.reply <- CloseUnavailable
		return
	}
	if t, ok := r.changed[c.peer.UserID]; ok && t.After(c.peer.AuthAt) {
		// Membership changed between authorize and register: the role in
		// c.peer may be stale, so make the client reconnect.
		c.reply <- CloseMemberChanged
		return
	}
	r.clients[c] = struct{}{}
	r.presDirty = true
	c.reply <- 0
	r.unicast(c, r.snapshotMsg(c.peer))
}

func (r *room) socketsOf(userID bson.ObjectID) int {
	n := 0
	for c := range r.clients {
		if c.peer.UserID == userID {
			n++
		}
	}
	return n
}

func (r *room) leave(c *client) {
	if _, ok := r.clients[c]; !ok {
		return
	}
	delete(r.clients, c)
	r.presDirty = true
	if len(r.clients) == 0 {
		r.emptySince = time.Now()
	}
	if r.flood != nil && r.flood.by == c {
		r.stopFlood()
	}
}

// evict drops a client from the room and closes it without blocking.
func (r *room) evict(c *client, code websocket.StatusCode, reason string, flush bool) {
	c.kick(code, reason, flush)
	r.leave(c)
}

// unicast queues msg for one client; a full buffer evicts it.
func (r *room) unicast(c *client, msg []byte) {
	if _, ok := r.clients[c]; !ok {
		return
	}
	if !c.offer(msg) {
		r.slow(c)
	}
}

func (r *room) slow(c *client) {
	if c.kickedCode() != -1 { // already closing (e.g. bad message): just drop it
		r.leave(c)
		return
	}
	r.log.Warn("ws slow consumer evicted", zap.String("userId", c.peer.UserID.Hex()), zap.String("role", c.peer.Role))
	r.evict(c, CloseSlowConsumer, "slow consumer", false)
}

// broadcast marshals once and offers the same bytes to every client.
func (r *room) broadcast(t string, data any) {
	b, err := json.Marshal(eventMsg{T: t, Seq: r.seq + 1, Epoch: r.epoch, Data: data})
	if err != nil {
		r.log.Error("marshal event", zap.String("t", t), zap.Error(err))
		return
	}
	r.seq++ // only events that are sent consume a seq
	for c := range r.clients {
		if !c.offer(b) {
			r.slow(c)
		}
	}
}

// snapshot returns the handler's snapshot with the room's presence spliced in.
func (r *room) snapshot(p Peer) json.RawMessage {
	b, err := json.Marshal(r.h.Snapshot(p))
	if err != nil {
		r.log.Error("marshal snapshot", zap.Error(err))
		return json.RawMessage(`{}`)
	}
	if r.presJSON == nil || r.presDirty {
		r.presJSON = r.presenceJSON()
	}
	if n := len(b); n >= 2 && b[0] == '{' && b[n-1] == '}' {
		out := make([]byte, 0, n+len(r.presJSON)+13)
		out = append(out, b[:n-1]...)
		if n > 2 {
			out = append(out, ',')
		}
		out = append(out, `"presence":`...)
		out = append(out, r.presJSON...)
		out = append(out, '}')
		return out
	}
	return b
}

// snapshotMsg builds the envelope by appending, so the data is not re-compacted.
func (r *room) snapshotMsg(p Peer) []byte {
	data := r.snapshot(p)
	b := make([]byte, 0, len(data)+64)
	b = append(b, `{"t":"snapshot","seq":`...)
	b = strconv.AppendInt(b, r.seq, 10)
	b = append(b, `,"epoch":`...)
	b = strconv.AppendInt(b, r.epoch, 10)
	b = append(b, `,"data":`...)
	b = append(b, data...)
	return append(b, '}')
}

func (r *room) handle(m cmd) {
	c, in := m.c, m.in
	if _, ok := r.clients[c]; !ok {
		return // left or evicted while queued
	}
	switch in.T {
	case TResync:
		// Each snapshot is a full marshal on the room goroutine; extra
		// requests within resyncEvery are dropped quietly.
		if now := time.Now(); now.Sub(c.lastResync) >= resyncEvery {
			c.lastResync = now
			r.unicast(c, r.snapshotMsg(c.peer))
		}
	case TReact:
		r.react(c, in.Emoji)
	case TDebug:
		r.debug(c, in)
	case TCall:
		// Call membership is the room's own state: no handler, no ack. A
		// disconnect counts as on:false (leave drops the client).
		if in.On == nil {
			r.evict(c, CloseBadMessage, "call needs on:true|false", true)
			return
		}
		if c.inCall != *in.On {
			c.inCall = *in.On
			r.presDirty = true
		}
	case TBid, TAdmin:
		ev, dup, err := r.h.Handle(r.ctx, c.peer, in)
		if err != nil {
			ae := apperr.As(err)
			if ae.Code == apperr.InternalCode {
				r.log.Error("live op failed", zap.String("t", in.T), zap.String("op", in.Op), zap.Error(err))
			}
			r.unicast(c, ackFail(in.Ref, ae.Code, ae.Message, ae.Fields))
			for _, e := range ev { // e.g. a resync after a failed write
				r.broadcast(e.T, e.Data)
			}
			return
		}
		r.unicast(c, ackOK(in.Ref, dup))
		for _, e := range ev {
			r.broadcast(e.T, e.Data)
		}
	default:
		r.evict(c, CloseBadMessage, "unknown message type", true)
	}
}

func (r *room) react(c *client, emoji string) {
	if !allowedEmoji(emoji) {
		return
	}
	now := time.Now()
	if now.Sub(c.lastReact) < reactEvery {
		return
	}
	c.lastReact = now
	r.broadcast("react", reactData{UserID: c.peer.UserID, Name: c.peer.Name, Emoji: emoji})
}

func (r *room) debug(c *client, in *Inbound) {
	if !r.hub.opts.Dev || c.peer.Role != RoleAdmin {
		if in.Ref != "" {
			r.unicast(c, ackFail(in.Ref, apperr.ForbiddenCode, "You don't have access to do that.", nil))
		}
		return
	}
	if in.Op != "flood" || in.N < 1 || in.N > floodMaxN || in.Bytes < 0 || in.Bytes > floodMaxBytes {
		if in.Ref != "" {
			r.unicast(c, ackFail(in.Ref, apperr.ValidationFailed, "flood needs n 1..20000 and bytes 0..4096.", nil))
		}
		return
	}
	r.stopFlood()
	r.flood = &flood{by: c, left: in.N, pad: strings.Repeat("x", in.Bytes), timer: time.NewTimer(0)}
	if in.Ref != "" {
		r.unicast(c, ackOK(in.Ref, false))
	}
}

// pumpFlood broadcasts flood events while the requester's buffer is at most
// half full, then waits floodPace for it to drain.
func (r *room) pumpFlood() {
	f := r.flood
	for f.left > 0 {
		if _, ok := r.clients[f.by]; !ok {
			r.stopFlood()
			return
		}
		if len(f.by.send) > sendBuffer/2 {
			break
		}
		f.next++
		f.left--
		r.broadcast("debug", debugData{I: f.next, Pad: f.pad})
	}
	if f.left == 0 || r.flood == nil {
		r.stopFlood()
		return
	}
	f.timer.Reset(floodPace)
}

func (r *room) stopFlood() {
	if r.flood != nil {
		r.flood.timer.Stop()
		r.flood = nil
	}
}

// pending coalesces notices pushed from REST handlers so none is ever lost
// and the pusher never blocks: a team change is one flag, member changes are
// a set of user ids, a media change is one flag (the handler re-reads the
// state), and the room is woken through a one-slot channel. others holds
// mute-all notices, at most one per admin REST call.
type pending struct {
	mu     sync.Mutex
	teams  bool
	media  bool
	users  map[bson.ObjectID]time.Time
	others []Notice
	wake   chan struct{}
}

func (p *pending) add(n Notice) {
	p.mu.Lock()
	switch n.Kind {
	case NoticeTeams:
		p.teams = true
	case NoticeMedia:
		p.media = true
	case NoticeMember:
		p.users[n.UserID] = time.Now()
	default:
		p.others = append(p.others, n)
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (r *room) drainNotices() {
	p := &r.pend
	p.mu.Lock()
	teams, media, users, others := p.teams, p.media, p.users, p.others
	p.teams, p.media, p.users, p.others = false, false, map[bson.ObjectID]time.Time{}, nil
	p.mu.Unlock()
	for u, t := range users {
		r.changed[u] = t
		r.notice(Notice{Kind: NoticeMember, UserID: u})
	}
	if teams {
		r.notice(Notice{Kind: NoticeTeams})
	}
	if media {
		r.notice(Notice{Kind: NoticeMedia})
	}
	for _, n := range others {
		r.notice(n)
	}
}

func (r *room) notice(n Notice) {
	if n.Kind == NoticeMember {
		for c := range r.clients {
			if c.peer.UserID == n.UserID {
				r.evict(c, CloseMemberChanged, "membership changed", true)
			}
		}
	}
	for _, e := range r.h.Notice(r.ctx, n) {
		r.broadcast(e.T, e.Data)
	}
}

// presenceJSON counts distinct users per role; people lists admins and owners.
func (r *room) presenceJSON() []byte {
	type agg struct {
		p      Peer
		inCall bool
	}
	users := make(map[bson.ObjectID]*agg, len(r.clients))
	order := make([]bson.ObjectID, 0, len(r.clients))
	for c := range r.clients {
		a, ok := users[c.peer.UserID]
		if !ok {
			a = &agg{p: c.peer}
			users[c.peer.UserID] = a
			order = append(order, c.peer.UserID)
		}
		a.inCall = a.inCall || c.inCall
	}
	pr := presence{People: []presencePeer{}}
	for _, id := range order {
		a := users[id]
		switch a.p.Role {
		case RoleAdmin:
			pr.Admins++
		case RoleOwner:
			pr.Owners++
		default:
			pr.Viewers++
		}
		if a.inCall {
			pr.InCall++
		}
		if a.p.Role == RoleAdmin || a.p.Role == RoleOwner {
			pr.People = append(pr.People, presencePeer{UserID: id, Name: a.p.Name, Role: a.p.Role, TeamID: a.p.TeamID, InCall: a.inCall})
		}
	}
	sort.Slice(pr.People, func(i, j int) bool {
		if pr.People[i].Role != pr.People[j].Role {
			return pr.People[i].Role == RoleAdmin
		}
		return pr.People[i].Name < pr.People[j].Name
	})
	r.inCallN = pr.InCall
	b, _ := json.Marshal(pr)
	return b
}

func (r *room) flushPresence() {
	r.presJSON = r.presenceJSON()
	r.presDirty = false
	r.broadcast("presence", json.RawMessage(r.presJSON))
}
