// Package livekit is a small LiveKit client: participant access tokens and the
// few RoomService calls the live room needs (Twirp JSON over net/http). It
// does not use server-sdk-go, which pulls in pion/WebRTC. It starts no
// long-lived goroutines, and never logs or returns tokens or secrets in errors.
package livekit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/rishishah1102/Cricket-Auction-Backend/internal/apperr"
)

// Project names.
const (
	Primary  = "primary"
	Fallback = "fallback"
)

const (
	callTimeout  = 5 * time.Second
	apiTokenTTL  = time.Minute
	maxBodyBytes = 1 << 20
	errBodyBytes = 200
	// callFanout bounds the concurrent per-participant calls of one request.
	callFanout = 4
	roleAdmin  = "admin"
	roleMember = "member"
	service    = "LiveKit"
)

// ErrNotConfigured is returned for a project that has no keys.
var ErrNotConfigured = errors.New("livekit project is not configured")

// errNotFound marks a Twirp not_found reply (room or participant gone).
var errNotFound = errors.New("livekit: not found")

// Project is one LiveKit Cloud project.
type Project struct {
	Name      string // primary | fallback
	URL       string // wss:// or https://, as clients connect to it
	APIKey    string
	APISecret string
}

type project struct {
	Project
	api    string // https base for RoomService
	secret []byte
}

// Client mints tokens and calls RoomService. A nil Client, or one built from
// zero projects, returns ErrNotConfigured from every call.
type Client struct {
	projects []project
	hc       *http.Client
}

// New builds a Client from the configured projects.
func New(projects ...Project) *Client {
	c := &Client{hc: &http.Client{
		Timeout: callTimeout,
		// Never follow redirects: the bearer token would go along.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	for _, p := range projects {
		api := strings.TrimRight(p.URL, "/")
		if rest, ok := strings.CutPrefix(api, "wss://"); ok {
			api = "https://" + rest
		}
		c.projects = append(c.projects, project{Project: p, api: api, secret: []byte(p.APISecret)})
	}
	return c
}

func (c *Client) get(name string) (*project, error) {
	if c == nil {
		return nil, ErrNotConfigured
	}
	for i := range c.projects {
		if c.projects[i].Name == name {
			return &c.projects[i], nil
		}
	}
	return nil, ErrNotConfigured
}

// Has reports whether the named project is configured.
func (c *Client) Has(name string) bool {
	_, err := c.get(name)
	return err == nil
}

// Token sources as LiveKit's access-token grant spells them.
var (
	sourcesMic   = []string{"camera", "microphone"}
	sourcesNoMic = []string{"camera"}
	// Permission sources as the RoomService proto enum spells them.
	permMic   = []string{"CAMERA", "MICROPHONE"}
	permNoMic = []string{"CAMERA"}
)

// participantGrant is the video grant of a participant token. The booleans
// are always written, so a false is explicit rather than a server default.
type participantGrant struct {
	Room                 string   `json:"room"`
	RoomJoin             bool     `json:"roomJoin"`
	CanSubscribe         bool     `json:"canSubscribe"`
	CanPublish           bool     `json:"canPublish"`
	CanPublishData       bool     `json:"canPublishData"`
	CanUpdateOwnMetadata bool     `json:"canUpdateOwnMetadata"`
	CanPublishSources    []string `json:"canPublishSources"`
	RoomAdmin            bool     `json:"roomAdmin,omitempty"`
}

type participantClaims struct {
	jwt.RegisteredClaims
	Name       string            `json:"name,omitempty"`
	Video      participantGrant  `json:"video"`
	Attributes map[string]string `json:"attributes"`
}

// apiGrant authorises our own RoomService calls.
type apiGrant struct {
	Room      string `json:"room,omitempty"`
	RoomAdmin bool   `json:"roomAdmin"`
	RoomList  bool   `json:"roomList"`
}

type apiClaims struct {
	jwt.RegisteredClaims
	Video apiGrant `json:"video"`
}

// Token mints an HS256 participant token for room on the named project and
// returns it with the URL clients connect to and its expiry. Admins get
// roomAdmin; the microphone is publishable only when micAllowed.
func (c *Client) Token(projectName, room, identity, name string, admin, micAllowed bool, ttl time.Duration) (string, string, time.Time, error) {
	p, err := c.get(projectName)
	if err != nil {
		return "", "", time.Time{}, err
	}
	now := time.Now().UTC().Truncate(time.Second)
	exp := now.Add(ttl)
	role, sources := roleMember, sourcesNoMic
	if admin {
		role = roleAdmin
	}
	if micAllowed {
		sources = sourcesMic
	}
	claims := participantClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    p.APIKey,
			Subject:   identity,
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
		Name: name,
		Video: participantGrant{
			Room: room, RoomJoin: true, CanSubscribe: true, CanPublish: true,
			CanPublishSources: sources, RoomAdmin: admin,
		},
		Attributes: map[string]string{"role": role},
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(p.secret)
	if err != nil {
		return "", "", time.Time{}, apperr.Internal(fmt.Errorf("sign livekit token: %w", err))
	}
	return tok, p.URL, exp, nil
}

// TrackSource is LiveKit's track source enum. Twirp JSON may carry it as its
// name ("MICROPHONE") or its number (2).
type TrackSource int

// Track sources.
const (
	SourceUnknown TrackSource = iota
	SourceCamera
	SourceMicrophone
	SourceScreenShare
	SourceScreenShareAudio
)

var sourceNames = [...]string{"UNKNOWN", "CAMERA", "MICROPHONE", "SCREEN_SHARE", "SCREEN_SHARE_AUDIO"}

// UnmarshalJSON accepts the enum name or number; unknown values map to SourceUnknown.
func (s *TrackSource) UnmarshalJSON(b []byte) error {
	*s = SourceUnknown
	if len(b) > 0 && b[0] == '"' {
		name, err := strconv.Unquote(string(b))
		if err != nil {
			return err
		}
		for i, n := range sourceNames {
			if n == name {
				*s = TrackSource(i)
			}
		}
		return nil
	}
	if string(b) == "null" {
		return nil
	}
	n, err := strconv.Atoi(string(b))
	if err != nil {
		return err
	}
	if n >= 0 && n < len(sourceNames) {
		*s = TrackSource(n)
	}
	return nil
}

// Track is one published track.
type Track struct {
	Sid    string      `json:"sid"`
	Source TrackSource `json:"source"`
	Muted  bool        `json:"muted"`
}

// Participant is one participant of a room.
type Participant struct {
	Identity   string            `json:"identity"`
	Attributes map[string]string `json:"attributes"`
	Tracks     []Track           `json:"tracks"`
}

func (p *Participant) admin() bool { return p.Attributes["role"] == roleAdmin }

// ListParticipants lists the room's participants; a room that does not exist
// (nobody has joined) has none.
func (c *Client) ListParticipants(ctx context.Context, projectName, room string) ([]Participant, error) {
	p, err := c.get(projectName)
	if err != nil {
		return nil, err
	}
	var out struct {
		Participants []Participant `json:"participants"`
	}
	err = c.call(ctx, p, "ListParticipants", room, struct {
		Room string `json:"room"`
	}{room}, &out)
	if errors.Is(err, errNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, apperr.Upstream(service, err)
	}
	return out.Participants, nil
}

// MuteMics mutes every unmuted microphone track of every non-admin
// participant and returns how many tracks it muted. A participant who left
// in the meantime is skipped.
func (c *Client) MuteMics(ctx context.Context, projectName, room string) (int, error) {
	parts, err := c.ListParticipants(ctx, projectName, room)
	if err != nil {
		return 0, err
	}
	p, _ := c.get(projectName)
	type job struct{ identity, sid string }
	var jobs []job
	for i := range parts {
		if parts[i].admin() {
			continue
		}
		for _, t := range parts[i].Tracks {
			if t.Source == SourceMicrophone && !t.Muted {
				jobs = append(jobs, job{parts[i].Identity, t.Sid})
			}
		}
	}
	type muteReq struct {
		Room     string `json:"room"`
		Identity string `json:"identity"`
		TrackSid string `json:"trackSid"`
		Muted    bool   `json:"muted"`
	}
	n, err := c.fanout(ctx, len(jobs), func(i int) error {
		return c.call(ctx, p, "MutePublishedTrack", room,
			muteReq{Room: room, Identity: jobs[i].identity, TrackSid: jobs[i].sid, Muted: true}, nil)
	})
	return n, err
}

// SetMicPermission sets every non-admin participant's publish permission so
// the microphone is allowed or not (LiveKit unpublishes a revoked source) and
// returns how many participants it updated.
func (c *Client) SetMicPermission(ctx context.Context, projectName, room string, allowed bool) (int, error) {
	parts, err := c.ListParticipants(ctx, projectName, room)
	if err != nil {
		return 0, err
	}
	p, _ := c.get(projectName)
	var ids []string
	for i := range parts {
		if !parts[i].admin() {
			ids = append(ids, parts[i].Identity)
		}
	}
	type permission struct {
		CanSubscribe      bool     `json:"canSubscribe"`
		CanPublish        bool     `json:"canPublish"`
		CanPublishData    bool     `json:"canPublishData"`
		CanPublishSources []string `json:"canPublishSources"`
	}
	type updateReq struct {
		Room       string     `json:"room"`
		Identity   string     `json:"identity"`
		Permission permission `json:"permission"`
	}
	perm := permission{CanSubscribe: true, CanPublish: true, CanPublishSources: permNoMic}
	if allowed {
		perm.CanPublishSources = permMic
	}
	return c.fanout(ctx, len(ids), func(i int) error {
		return c.call(ctx, p, "UpdateParticipant", room, updateReq{Room: room, Identity: ids[i], Permission: perm}, nil)
	})
}

// Ping checks the project's credentials and reachability with ListRooms.
func (c *Client) Ping(ctx context.Context, projectName string) error {
	p, err := c.get(projectName)
	if err != nil {
		return err
	}
	if err := c.call(ctx, p, "ListRooms", "", struct{}{}, nil); err != nil {
		return apperr.Upstream(service, err)
	}
	return nil
}

// fanout runs fn for 0..n-1 with at most callFanout in flight, all finished
// before it returns. A not_found reply (the participant left) is skipped. It
// stops starting calls once ctx is done or a call has failed, and returns
// how many calls succeeded and the first error.
func (c *Client) fanout(ctx context.Context, n int, fn func(i int) error) (int, error) {
	if n == 0 {
		return 0, nil
	}
	var (
		ok       atomic.Int64
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
		sem      = make(chan struct{}, callFanout)
	)
	failed := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return firstErr != nil
	}
	for i := 0; i < n && !failed(); i++ {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			mu.Lock()
			if firstErr == nil {
				firstErr = ctx.Err()
			}
			mu.Unlock()
			break // a slot taken here is never released; sem is discarded
		}
		if failed() { // a call failed while we waited for the slot
			break
		}
		wg.Add(1)
		go func(i int) { // owned by this call: wg.Wait below
			defer func() { <-sem; wg.Done() }()
			err := fn(i)
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, errNotFound):
			default:
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if firstErr != nil {
		return int(ok.Load()), apperr.Upstream(service, firstErr)
	}
	return int(ok.Load()), nil
}

// twirpError is a non-200 Twirp reply. Msg holds at most errBodyBytes of the
// body, which carries the Twirp code and message only.
type twirpError struct {
	method string
	status int
	body   string
}

func (e *twirpError) Error() string {
	return fmt.Sprintf("livekit %s: status %d: %s", e.method, e.status, e.body)
}

// call POSTs in as JSON to RoomService/method with a short-lived admin token
// and decodes the reply into out (when non-nil).
func (c *Client) call(ctx context.Context, p *project, method, room string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	now := time.Now().UTC()
	auth, err := jwt.NewWithClaims(jwt.SigningMethodHS256, apiClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    p.APIKey,
			NotBefore: jwt.NewNumericDate(now.Add(-5 * time.Second)),
			ExpiresAt: jwt.NewNumericDate(now.Add(apiTokenTTL)),
		},
		Video: apiGrant{Room: room, RoomAdmin: true, RoomList: true},
	}).SignedString(p.secret)
	if err != nil {
		return fmt.Errorf("sign livekit api token: %w", err)
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.api+"/twirp/livekit.RoomService/"+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+auth)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("livekit %s: %w", method, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return fmt.Errorf("livekit %s: read reply: %w", method, err)
	}
	if resp.StatusCode != http.StatusOK {
		var te struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(data, &te) == nil && te.Code == "not_found" {
			return errNotFound
		}
		if len(data) > errBodyBytes {
			data = data[:errBodyBytes]
		}
		return &twirpError{method: method, status: resp.StatusCode, body: string(data)}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("livekit %s: decode reply: %w", method, err)
	}
	return nil
}
