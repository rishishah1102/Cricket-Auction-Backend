// Package realtime is the live-room transport: a hub of per-auction room
// actors, each owning its clients and delegating auction logic to a Handler.
package realtime

import (
	"context"
	"time"

	"github.com/coder/websocket"
	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/rishishah1102/Cricket-Auction-Backend/pkg/money"
)

// Transport values (spec 7.2).
const (
	sendBuffer     = 64
	cmdQueue       = 256
	changedKeep    = time.Minute
	maxClients     = 300
	maxPerUser     = 5 // sockets of one user in one room (tabs, devices)
	readLimit      = 4096
	handshakeAfter = 5 * time.Second
	writeTimeout   = 10 * time.Second
	pingEvery      = 25 * time.Second
	pongTimeout    = 10 * time.Second
	tickEvery      = 2 * time.Second
	snapshotWait   = 3 * time.Second
	reactEvery     = 500 * time.Millisecond
	resyncEvery    = time.Second // client resync requests above this rate are dropped
	floodMaxN      = 20000
	floodMaxBytes  = 4096
	floodPace      = 2 * time.Millisecond
)

// Close codes.
const (
	CloseShutdown       = websocket.StatusGoingAway // 1001, after server.restarting
	CloseInternal       = websocket.StatusInternalError
	CloseBadMessage     = websocket.StatusCode(4400)
	CloseUnauthorized   = websocket.StatusCode(4401)
	CloseNotFound       = websocket.StatusCode(4404)
	CloseHandshake      = websocket.StatusCode(4408)
	CloseMemberChanged  = websocket.StatusCode(4409)
	CloseSlowConsumer   = websocket.StatusCode(4429)
	CloseUnavailable    = websocket.StatusCode(4503)
	closeReasonInternal = "internal error"
)

// Roles as carried in Peer.Role.
const (
	RoleAdmin  = "admin"
	RoleOwner  = "owner"
	RoleViewer = "viewer"
)

// Client message types.
const (
	TAuth   = "auth"
	TJoin   = "join"
	TBid    = "bid"
	TAdmin  = "admin"
	TReact  = "react"
	TCall   = "call"
	TResync = "resync"
	TDebug  = "debug"
)

// Peer is an authorised member connected to a room.
type Peer struct {
	UserID bson.ObjectID
	Name   string
	Role   string
	TeamID *bson.ObjectID
	// AuthAt is when authorization began; a membership change after it
	// means the role above may be stale.
	AuthAt time.Time
}

// Inbound is every client message, decoded into one flat struct.
type Inbound struct {
	T         string   `json:"t"`
	Ref       string   `json:"ref"`
	Op        string   `json:"op"`
	Token     string   `json:"token"`
	AuctionID string   `json:"auctionId"`
	LotID     string   `json:"lotId"`
	PlayerID  string   `json:"playerId"`
	TeamID    string   `json:"teamId"`
	BidID     string   `json:"bidId"`
	Emoji     string   `json:"emoji"`
	Amount    money.Cr `json:"amount"`
	On        *bool    `json:"on"`
	N         int      `json:"n"`
	Bytes     int      `json:"bytes"`
}

// Event is one broadcast; the room adds seq and epoch.
type Event struct {
	T    string
	Data any
}

// Notice is pushed into a running room from outside (REST side effects).
type Notice struct {
	Kind   string // member | teams | media | muted
	UserID bson.ObjectID
	Data   any
}

// Notice kinds.
const (
	NoticeMember = "member"
	NoticeTeams  = "teams"
	NoticeMedia  = "media"
	NoticeMuted  = "muted"
)

// Authorizer turns the first-message token into a Peer of auctionID.
type Authorizer interface {
	Authorize(ctx context.Context, token string, auctionID bson.ObjectID) (Peer, error)
}

// Handler is the auction logic of one room. Every call happens on the room
// goroutine, so implementations need no locks.
type Handler interface {
	Load(ctx context.Context) error
	Snapshot(p Peer) any
	Handle(ctx context.Context, p Peer, in *Inbound) (ev []Event, dup bool, err error)
	Notice(ctx context.Context, n Notice) []Event
	// Tick runs on the room's ticker; its events are broadcast.
	Tick(ctx context.Context, now time.Time, inCall int) []Event
	Close(ctx context.Context)
}

// Factory builds the Handler of one auction's room.
type Factory func(auctionID bson.ObjectID) Handler

// Options tune the hub.
type Options struct {
	IdleAfter time.Duration // room exits after this long with 0 clients
	Origins   []string      // allowed browser origins (full URLs from CORS_ORIGINS)
	Dev       bool          // enables the debug flood
}

// Wire envelopes.

type eventMsg struct {
	T     string `json:"t"`
	Seq   int64  `json:"seq"`
	Epoch int64  `json:"epoch"`
	Data  any    `json:"data"`
}

type ackErr struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

type ackMsg struct {
	T     string  `json:"t"`
	Ref   string  `json:"ref"`
	OK    bool    `json:"ok"`
	Dup   bool    `json:"dup,omitempty"`
	Error *ackErr `json:"error,omitempty"`
}

// presence is the room's people summary. People lists admins and owners only.
type presence struct {
	Admins  int            `json:"admins"`
	Owners  int            `json:"owners"`
	Viewers int            `json:"viewers"`
	InCall  int            `json:"inCall"`
	People  []presencePeer `json:"people"`
}

type presencePeer struct {
	UserID bson.ObjectID  `json:"userId"`
	Name   string         `json:"name"`
	Role   string         `json:"role"`
	TeamID *bson.ObjectID `json:"teamId"`
	InCall bool           `json:"inCall"`
}

type reactData struct {
	UserID bson.ObjectID `json:"userId"`
	Name   string        `json:"name"`
	Emoji  string        `json:"emoji"`
}

type debugData struct {
	I   int    `json:"i"`
	Pad string `json:"pad"`
}

// reactions is the emoji allow-list.
var reactions = [...]string{"🔥", "👏", "😮", "😂", "💸", "🏏"}

func allowedEmoji(e string) bool {
	for _, r := range reactions {
		if r == e {
			return true
		}
	}
	return false
}
