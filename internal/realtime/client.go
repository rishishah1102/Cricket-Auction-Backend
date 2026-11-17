package realtime

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/coder/websocket"
	"go.uber.org/zap"
)

// client is one socket. The read pump is the HTTP handler goroutine; it
// starts the write pump, and both share ctx. Only the room goroutine touches
// the fields marked "room-owned".
type client struct {
	conn   *websocket.Conn
	peer   Peer
	send   chan []byte
	ctx    context.Context
	cancel context.CancelFunc
	log    *zap.Logger

	kickOnce   sync.Once
	kicked     chan struct{} // closed by kick
	kickCode   websocket.StatusCode
	kickReason string
	kickFlush  bool

	// reply carries the room's answer to register: 0 = accepted, else a close code.
	reply chan websocket.StatusCode

	// room-owned
	lastReact  time.Time
	lastResync time.Time
	inCall     bool
}

func newClient(conn *websocket.Conn, p Peer, log *zap.Logger) *client {
	ctx, cancel := context.WithCancel(context.Background())
	return &client{
		conn:   conn,
		peer:   p,
		send:   make(chan []byte, sendBuffer),
		ctx:    ctx,
		cancel: cancel,
		log:    log,
		kicked: make(chan struct{}),
		reply:  make(chan websocket.StatusCode, 1),
	}
}

// kick asks the write pump to close the socket with code. flush delivers what
// is already queued first (a final event such as server.restarting); a slow
// consumer is closed without flushing. Only the first kick counts.
func (c *client) kick(code websocket.StatusCode, reason string, flush bool) {
	c.kickOnce.Do(func() {
		c.kickCode, c.kickReason, c.kickFlush = code, reason, flush
		close(c.kicked)
	})
}

// kickedCode returns the kick code, or -1 when the client was not kicked.
func (c *client) kickedCode() websocket.StatusCode {
	select {
	case <-c.kicked:
		return c.kickCode
	default:
		return -1
	}
}

// offer queues msg without blocking; false means the buffer is full.
func (c *client) offer(msg []byte) bool {
	select {
	case c.send <- msg:
		return true
	default:
		return false
	}
}

// ackIfOpen queues an ack from the read pump unless the client is already
// being closed. A full buffer drops the ack: the room evicts slow clients.
func (c *client) ackIfOpen(msg []byte) {
	if c.kickedCode() == -1 {
		c.offer(msg)
	}
}

// writePump owns every write to the socket. It exits on ctx cancel, on a
// kick (after the close handshake) or on a write/ping failure.
func (c *client) writePump(done chan<- struct{}) {
	defer close(done)
	defer func() {
		if v := recover(); v != nil {
			c.log.Error("ws write pump panic", zap.Any("panic", v), zap.Stack("stack"))
			c.cancel()
		}
	}()

	ping := time.NewTicker(pingEvery)
	defer ping.Stop()

	for {
		// A kick wins over queued messages.
		select {
		case <-c.kicked:
			c.closeKicked()
			return
		default:
		}

		select {
		case <-c.ctx.Done():
			return
		case <-c.kicked:
			c.closeKicked()
			return
		case msg := <-c.send:
			if !c.write(msg) {
				c.cancel()
				return
			}
		case <-ping.C:
			pctx, cancel := context.WithTimeout(c.ctx, pongTimeout)
			err := c.conn.Ping(pctx)
			cancel()
			if err != nil {
				c.cancel()
				return
			}
		}
	}
}

func (c *client) write(msg []byte) bool {
	wctx, cancel := context.WithTimeout(c.ctx, writeTimeout)
	defer cancel()
	return c.conn.Write(wctx, websocket.MessageText, msg) == nil
}

// closeKicked flushes (when asked) and runs the close handshake. The read
// pump keeps reading meanwhile, so the peer's close frame is consumed.
func (c *client) closeKicked() {
	if c.kickFlush {
		// One deadline for the whole flush, not one per message.
		fctx, cancel := context.WithTimeout(c.ctx, writeTimeout)
		defer cancel()
		for n := len(c.send); n > 0; n-- {
			if c.conn.Write(fctx, websocket.MessageText, <-c.send) != nil {
				c.cancel()
				return
			}
		}
	}
	_ = c.conn.Close(c.kickCode, c.kickReason)
}

// ack builds an acknowledgement for ref.
func ackOK(ref string, dup bool) []byte {
	b, _ := json.Marshal(ackMsg{T: "ack", Ref: ref, OK: true, Dup: dup})
	return b
}

func ackFail(ref, code, msg string, fields map[string]string) []byte {
	b, _ := json.Marshal(ackMsg{T: "ack", Ref: ref, Error: &ackErr{Code: code, Message: msg, Fields: fields}})
	return b
}
