# Cric Auction rewrite: design

Date: 2026-11-16. Covers both repos: `Cricket-Auction-Backend` and `Cric-Auction-Frontend`, `refactor` branch in each.

## 1. Why this rewrite

The current app works but is slow, hard to navigate, insecure and hard to change:

- Any logged-in user can edit any team or player, or reset points. Only one route checks ownership.
- Live bidding is request/response with no real-time push, so people refresh to see bids.
- Several data bugs: zero `_id` inserts, purse hardcoded at 100, unsold players never re-offered, deleting a team leaves its players "sold", change-XI never clears `nextX1`.
- Users "travel too far" to reach anything. Heavy UI (MUI, react-bootstrap, CRA) and unindexed or N+1 queries make it feel slow.

The goal is a highly optimized, mobile-first, animated auction app people want to be in, with a code base that stays clean as features grow.

## 2. Goals, non-goals, anti-goals

**Goals**
- Everything the old app does, plus per-auction admin workspaces, live real-time bidding, in-app audio/video, and a season (weekly XI + points) flow.
- Fast: measurable performance budgets (section 11) enforced by tests and build checks.
- Correct and safe: every route authorized by auction role; money and squad rules enforced on the server inside transactions.
- Robust: consistent error envelope, structured logs with request IDs, graceful shutdown, no goroutine leaks (verified by goroutine counts during functional testing).
- Highly responsive layout: every screen works from 320 px phones to 1920 px TV screens.
- Runs unchanged on Koyeb and Render free tiers (and Oracle or any Docker host).

**Non-goals (for now)**
- Self-registration link with expiry for players (explicitly out of scope).
- Admin hierarchy: all admins are equal.
- Horizontal scaling of the backend (one instance; see 7.6).
- Migrating old data. Fresh database.
- Payments, native mobile apps, TypeScript.

**Anti-goals (would be failure even if it "works")**
- A bid that is accepted on one screen and lost or contradicted on another.
- A team spending past its purse or squad limits.
- Users needing more than two taps to reach the live room or their squad.
- Animations that make low-end phones stutter or drain battery when idle.

## 3. Decided constraints

| Area | Decision |
|---|---|
| Backend | Go, Gin, MongoDB (official driver v2), WebSockets |
| Frontend | Vite + React, plain JavaScript (no TypeScript) |
| Design | "Floodlights" look, reference: https://claude.ai/artifact/CYUdGtsg7bLFXwJfnFznj9 (16 screens) |
| Auth | Email OTP only |
| Video/audio | LiveKit Cloud free tier; everyone can speak; any admin can mute all owners and viewers |
| Bidding mode | Per auction: owners bid live, an admin auctioneer records bids, or both. **No timers**: a lot stays open until an admin presses Sold or Unsold |
| Money | Shown and entered in crore only (₹1.25 Cr), up to 2 decimals |
| Logging | zap (JSON), sensitive fields masked |
| Testing | No automated test suites for now; every function is verified by functional testing against a running server and the real database |
| Roles | Per auction: admin (many, equal), owner (bound to one team), viewer |
| Players in | Excel import and manual add by admins |
| Hosting | Free only; host-agnostic Docker image; Koyeb and Render both supported |
| Database | New MongoDB Atlas database (URI in the user's `br.env`, copied into the gitignored backend `.env`) |
| Architecture | Modular monolith: one deployable, feature modules with clean boundaries |

## 4. Architecture overview

```
 Browser (Vite React SPA, static host: Cloudflare Pages)
   │  HTTPS JSON (REST /api/v1)        │  WSS /ws (live room)        │  WebRTC
   ▼                                   ▼                             ▼
 Go service (Gin) ──────────────── realtime hub ────────────── LiveKit Cloud
   │  modules: auth, user, auction, member, team, player, live, season, media
   ▼
 MongoDB Atlas   +   Brevo email API (HTTPS)   +   Cricbuzz via RapidAPI   +   Cloudinary (images, direct from browser)
```

### 4.1 Backend layout

```
cmd/server/main.go           wiring only: config → logger → mongo → modules → http server → graceful shutdown
internal/
  config/                    typed config from env, validated at startup (fail fast)
  platform/
    mongox/                  client, indexes bootstrap, transaction helper
    logx/                    zap setup, context logger, sensitive-field masking
    mail/                    Mailer interface; brevo (HTTPS) and smtp implementations
    livekit/                 token minting + room service (mute)
    cricbuzz/                HTTP client (timeouts, context)
  http/
    server.go                http.Server with timeouts
    router.go                route table (one file, readable)
    middleware/              request id, logging, recover, cors, auth, auction-role, body limit
    respond/                 success and error envelope writers
  apperr/                    typed application errors (code, status, message, fields)
  realtime/                  hub, room actor, client pumps, protocol types
  modules/<name>/            model.go, repo.go, service.go, handler.go, routes.go, *_test.go
pkg/money/                   money type and formatting helpers
deploy/                      Dockerfile, render.yaml, koyeb notes
```

Rules for modules:
- `handler` parses and validates input, calls `service`, writes a response. No DB code.
- `service` holds business rules, takes `context.Context`, returns domain values or `apperr`.
- `repo` holds all Mongo access for that module's collections, with explicit projections.
- Modules talk to each other through small interfaces declared by the consumer, never by reaching into another module's repo.

### 4.2 Frontend layout

```
src/
  app/            router (lazy routes), providers (QueryClient, Auth, Toasts), shells (phone, desktop rail)
  features/
    auth/         splash, sign-in, OTP
    profile/      player card editor
    lobby/        home, create-auction wizard, join by code
    workspace/    hub (readiness, purses, activity), settings, members
    players/      list, filters, add/edit sheet, Excel import
    teams/        list, squad detail
    live/         live room (desktop/TV), owner bid screen, walk-out, SOLD, video tiles
    season/       weekly XI picker, fixtures, points entry, standings
  components/
    ui/           Button, Pill, Segmented, Sheet, Field, Toast, Skeleton, EmptyState, ErrorState
    atmosphere/   Sky, Towers, Beams, Turf, Ball (SVG), FxCanvas (fireworks/flash)
  lib/
    api.js        fetch wrapper, ApiError, auth refresh (single-flight)
    ws.js         live socket with backoff reconnect and resume
    livekit.js    lazy-loaded LiveKit helpers
    format.js     money, dates
  styles/         tokens.css (Floodlights), base.css, motion.css
```

Libraries (small, chosen for size and correctness): `react`, `react-dom`, `react-router` (v7, library mode), `@tanstack/react-query` (server state, retries, cache), `livekit-client` (lazy-loaded only in the live room). No MUI, no CSS framework, no animation library: CSS transitions and keyframes plus one small canvas for fireworks.

## 5. Data model (MongoDB)

Principles applied:
- Embed what is read together and bounded in size (auction rules inside the auction, sale details inside the player).
- Reference anything unbounded or shared (members, bids, lineups, points are their own collections, never growing arrays inside a parent document).
- Denormalize the few counters the UI needs constantly (team purse spent, squad and role counts) and update them in the same transaction as the source change.
- Every query has a supporting index; compound indexes follow equality, sort, range order.
- Money is shown, entered and sent over the API in crore (JSON number, max 2 decimals, e.g. `1.25`). Internally it is stored as an `int64` count of hundredths of a crore (`money.Cr`, ₹1.25 Cr = 125) so sums never drift. Conversion happens only at the JSON boundary.
- All documents have `createdAt`, `updatedAt`. Optimistic concurrency via a `version` field where two admins could edit at once (auctions, teams, players).

### 5.1 Collections

**users**
```
_id, email (lowercased), name, mobile, photoUrl,
profile: { role: batter|bowler|allrounder|keeper,
           battingHand: left|right, battingOrder: top|middle|lower,
           battingStyle: anchor|aggressive|finisher,
           bowlingArm: left|right, bowlingType: pace|medium|off-spin|leg-spin|left-arm-spin|none },
onboarded: bool, createdAt, updatedAt
Indexes: { email: 1 } unique
```

**otp_codes** (one live code per email)
```
_id, email, codeHash (HMAC-SHA256 with server secret), attempts, sentCount,
lastSentAt, expiresAt
Indexes: { email: 1 } unique; { expiresAt: 1 } TTL expireAfterSeconds 0
```

**sessions** (refresh tokens)
```
_id, userId, tokenHash, userAgent, ip, createdAt, lastUsedAt, expiresAt, revokedAt
Indexes: { tokenHash: 1 } unique; { userId: 1 }; { expiresAt: 1 } TTL
```

**auctions**
```
_id, name, imageUrl, code (join code like "WPL-7K3Q9M": name initials + 6 Crockford base32 chars, unique), kind: fantasy|local,
status: draft|ready|live|paused|completed,
scheduledAt, createdBy,
rules: { purse, basePrice, squadMin, squadMax, overseasMax,
         bidMode: owners|auctioneer|both,
         increments: [ { upTo, step } ], reserveForMinSquad: bool },
liveState: { lotId, lotNo, pausedAt }      // pointer for crash recovery
counts: { players, teams, sold, unsold }, version, createdAt, updatedAt
Indexes: { code: 1 } unique
```
- `kind: fantasy` tracks real players and earns season points from real matches (the old "IPL auction").
- `kind: local` is a friends' tournament where members are the players. Joining a local auction also creates (idempotently) a player linked to the joining user's profile, which fixes the old duplicate-zero-id bug.
- Rules are editable until the auction first goes live, then locked.

**auction_members** (replaces the unbounded `joined_by` array)
```
_id, auctionId, userId (null for a pending email invite), email,
role: admin|owner|viewer, teamId (owners only), joinedAt, invitedBy
Indexes: { auctionId: 1, userId: 1 } unique (partial: userId exists);
         { auctionId: 1, email: 1 } unique;
         { userId: 1, joinedAt: -1 }        // "my auctions"
```
A pending invite (email, no userId) is bound to the user at their first sign-in.

**teams**
```
_id, auctionId, name, shortCode (2-3 letters), color, logoUrl,
purse: { total, spent }, squad: { count, overseas, bat, bowl, ar, wk },
version, createdAt, updatedAt
Indexes: { auctionId: 1, name: 1 } unique; { auctionId: 1, shortCode: 1 } unique
```
Owners are found through `auction_members` (role owner, teamId). A team can have more than one owner.

**players**
```
_id, auctionId, number (per auction), name, country, overseas: bool,
role: batter|bowler|allrounder|keeper, battingStyle, bowlingStyle,
basePrice, set (e.g. "Marquee", "Set 3"), realTeam (IPL franchise, fantasy only),
stats: { matches, runs, strikeRate, wickets }, photoUrl,
userId (local auctions: linked member), cricbuzzName (fantasy: name as in scorecards),
status: upcoming|onBlock|sold|unsold,
sale: { teamId, price, lotId, soldAt }     // present only when sold
version, createdAt, updatedAt
Indexes: { auctionId: 1, number: 1 } unique;
         { auctionId: 1, status: 1, set: 1, number: 1 }   // next-lot queue and filters
         { auctionId: 1, "sale.teamId": 1 }                // squads
         { auctionId: 1, userId: 1 } unique partial        // local: one player per member
         text-free search: name prefix via { auctionId: 1, nameLower: 1 }
```

**lots** (one per time a player goes under the hammer; unsold players get a new lot when re-offered)
```
_id, auctionId, lotNo, playerId, round: main|unsold,
status: open|sold|unsold|cancelled,
openedAt, pausedAt, closedAt,
top: { teamId, amount, bidId }              // current highest bid, denormalized
Indexes: { auctionId: 1, lotNo: 1 } unique; { auctionId: 1, status: 1 }
```

**bids** (append-only)
```
_id, auctionId, lotId, teamId, amount, placedBy (userId), source: owner|auctioneer,
undone: bool, createdAt
Indexes: { lotId: 1, createdAt: -1 }
```

**activity** (workspace feed)
```
_id, auctionId, actorId, type, data (small object), createdAt
Indexes: { auctionId: 1, createdAt: -1 }; TTL on createdAt 180 days
```

Season (fantasy auctions only). Replaces the old `matches` documents with prev/current/next XI flags and rollback copies:

**rounds** (a week)
```
_id, auctionId, number, name, locksAt, status: open|locked|scored
Indexes: { auctionId: 1, number: 1 } unique
```

**lineups** (a team's XI for a round)
```
_id, auctionId, roundId, teamId, playerIds [11], updatedBy, updatedAt
Indexes: { roundId: 1, teamId: 1 } unique; { auctionId: 1, teamId: 1 }
```
If a team has no lineup for a round, its previous round's lineup carries forward automatically (read-time fallback, no copy jobs).

**fixtures** (real matches)
```
_id, auctionId, roundId, number, title, startsAt, cricbuzzMatchId,
status: scheduled|scored
Indexes: { auctionId: 1, number: 1 } unique; { roundId: 1 }
```

**player_points**
```
_id, auctionId, fixtureId, roundId, playerId, points, breakdown {batting, bowling, fielding, bonus, details[]},
source: cricbuzz|manual, updatedBy, updatedAt
Indexes: { fixtureId: 1, playerId: 1 } unique; { auctionId: 1, playerId: 1 }
```

**team_round_scores** (materialized; recomputed for one round whenever its points or a lineup change)
```
_id, auctionId, roundId, teamId, earned, benched, total
Indexes: { roundId: 1, teamId: 1 } unique; { auctionId: 1, teamId: 1 }
```
- `earned` = points of players in that round's XI; `benched` = points of squad players not in the XI; `total` = earned + benched. This keeps the old meaning.
- Standings are a cheap `$group` over `team_round_scores` (teams × rounds rows), never a scan of every player.
- "Rollback XI" and "reset points" are no longer special operations: you edit the lineup or the points and the round score is recomputed.

### 5.2 Transactions

Multi-document writes that must be all-or-nothing run in a Mongo transaction (Atlas is a replica set):
- **Sell**: player `status: onBlock → sold` with `sale`, team `purse.spent += price` and squad counters with guard filters (`purse.total - purse.spent >= price`, `squad.count < squadMax`, overseas cap), lot `open → sold`, auction counts. Any guard failing aborts the transaction. This fixes the old missing match-count check.
- **Release** (admin undoes a sale): the reverse.
- **Delete team**: only allowed when its squad is empty. Otherwise the API returns `TEAM_HAS_PLAYERS` and the admin releases players first. This fixes old bug 6.
- **Points save**: upsert `player_points`, then recompute `team_round_scores` for that round.

## 6. API

Base path `/api/v1`. JSON only. Bearer access token in `Authorization`.

### 6.1 Envelope and errors

```
200/201: { "data": ... }                         lists: { "data": [...], "next": "<cursor>" | null }
4xx/5xx: { "error": { "code": "PURSE_EXCEEDED", "message": "Thunder XI has ₹1.20 Cr left.",
                      "fields": { "amount": "must be at most 120" } },
           "requestId": "01J..." }
```
- `apperr.Error{Code, Status, Message, Fields, Cause}`. Handlers return errors; one middleware writes them. Unknown errors become `INTERNAL` 500 with a generic message, and the cause is logged with the request id, never sent to the client.
- Validation errors list every bad field at once (`VALIDATION_FAILED`, 422).
- Stable codes the UI switches on: `UNAUTHENTICATED`, `TOKEN_EXPIRED`, `FORBIDDEN`, `NOT_FOUND`, `CONFLICT` (version mismatch), `RATE_LIMITED`, `OTP_INVALID`, `OTP_EXPIRED`, `OTP_TOO_MANY_ATTEMPTS`, `PURSE_EXCEEDED`, `PURSE_BELOW_SPENT`, `SQUAD_FULL`, `OVERSEAS_LIMIT`, `BID_TOO_LOW`, `LOT_CLOSED`, `RULES_LOCKED`, `TEAM_HAS_PLAYERS`, `IMPORT_INVALID`, `UPSTREAM_UNAVAILABLE`, `INTERNAL`.

### 6.2 Routes

Public:
| Method | Path | Notes |
|---|---|---|
| GET | `/healthz` | liveness, no DB, used by host health checks and keep-warm pings |
| GET | `/readyz` | pings Mongo |
| POST | `/auth/otp/request` | `{email}`. Always 202 (no account enumeration). 45 s resend cooldown, 5 per hour per email |
| POST | `/auth/otp/verify` | `{email, code}` → `{accessToken, refreshToken, user, isNew}`. Creates the user on first verify; binds pending invites |
| POST | `/auth/refresh` | `{refreshToken}` → rotated pair. Reuse of a rotated token revokes the session |
| POST | `/auth/logout` | `{refreshToken}` revokes the session |

Signed in:
| Method | Path | Who |
|---|---|---|
| GET / PATCH | `/me` | self (profile = player card fields) |
| GET | `/me/auctions` | auctions I belong to with my role, team, status, next date |
| POST | `/auctions` | anyone; creator becomes admin |
| POST | `/auctions/join` | `{code}`; joins as viewer (local: also creates linked player) |

Auction-scoped (`/auctions/:auctionId/...`). Middleware loads the caller's membership once and checks the role:
| Method | Path | Who |
|---|---|---|
| GET | `` | member |
| PATCH | `` | admin (`version` required; rules locked after first live) |
| DELETE | `` | admin, draft only |
| GET | `/hub` | member: readiness checklist, purses, recent activity (one round trip) |
| GET | `/members` | member |
| POST | `/members` | admin: invite by email with role (and team for owners) |
| PATCH / DELETE | `/members/:memberId` | admin; cannot remove the last admin |
| GET / POST | `/teams` | member / admin |
| GET | `/teams/:teamId` | member: team with squad |
| PATCH / DELETE | `/teams/:teamId` | admin |
| GET | `/players` | member. Filters `status, role, set, teamId, q`; cursor pagination; limit ≤ 100 |
| POST | `/players` | admin |
| POST | `/players/import` | admin. Multipart `.xlsx` ≤ 2 MB, max 1000 rows. `?dryRun=true` returns per-row errors without writing |
| GET | `/players/import/template` | admin: generated `.xlsx` template |
| PATCH / DELETE | `/players/:playerId` | admin (partial update with `version`; delete only when not sold) |
| POST | `/players/:playerId/release` | admin: undo a sale, refund the purse |
| GET | `/live` | member: full snapshot (lot, top bid, purses, recent bids, my permissions) |
| POST | `/live/media-token` | member: LiveKit token (admins get room-admin grants) |
| GET / POST | `/rounds` | member / admin |
| PATCH | `/rounds/:roundId` | admin |
| GET | `/rounds/:roundId/lineups` | member |
| PUT | `/rounds/:roundId/lineups/:teamId` | the team's owner or an admin; before `locksAt` (admins anytime) |
| GET / POST | `/fixtures` | member / admin |
| PATCH | `/fixtures/:fixtureId` | admin |
| GET | `/fixtures/:fixtureId/points` | member |
| PUT | `/fixtures/:fixtureId/points` | admin: manual batch `{playerId, points}[]` |
| POST | `/fixtures/:fixtureId/points/cricbuzz` | admin: fetch scorecard, compute points, return preview with unmatched names; `?apply=true` saves |
| GET | `/cricbuzz/matches` | admin helper: recent and live matches |
| GET | `/standings` | member: team leaderboard (+ per-round breakdown) |
| GET | `/standings/players` | member: player scoreboard |

The fantasy scoring rules (batting, bowling, fielding, bonuses, strike-rate and economy bands, name matching) are ported unchanged from `master` (`services/fantasy`), restructured into a pure, table-tested package.

## 7. Live auction (realtime)

### 7.1 Flow

1. An admin taps **Go live**. The auction's status becomes `live` and the room opens lot 1.
2. **Next player:** next `upcoming` player ordered by `set`, then a stable shuffle within the set (seeded per auction so all admins see the same order). Admins can also pick a specific player.
3. **Bidding:**
   - `owners` mode: owners bid from their phones.
   - `auctioneer` mode: an admin records bids on behalf of teams.
   - `both`: either.
   - There is no timer. The lot stays open until an admin closes it.
4. **Valid bid:** lot open; amount ≥ current top + increment for that price tier (or ≥ base price for the first bid); team is not already top; team can afford it: `amount ≤ purseLeft - reserve`, where `reserve = basePrice × max(0, squadMin - squad.count - 1)` when `reserveForMinSquad`; squad not full; overseas cap respected.
5. **Closing a lot:** an admin presses **Sold** (requires a top bid; runs the sell transaction in 5.2, player goes to the top bidder) or **Unsold**. Nothing closes automatically.
6. **Admin controls:** pause and resume bidding, undo last bid (marks it `undone`, restores the previous top), sold, unsold, skip, mute all.
7. **Unsold round:** after the main list ends, admins can start an unsold round. Every unsold player gets a new lot. This fixes old bug 4.
8. **Auction end:** an admin ends the auction, or it ends automatically when no players remain. Status becomes `completed`.

### 7.2 Hub and room design (no goroutine leaks)

- **Hub:** `map[auctionID]*Room` behind a mutex. `hub.Join(ctx, auctionID, client)` returns the running room or starts one. A room is removed from the map by the room itself, under the hub lock, when it exits.
- **Room (actor):** one goroutine owns all live state for one auction. It `select`s on: commands channel, client register/unregister, an idle-check timer, and `ctx.Done()`. No locks inside room state. There are no bid timers.
- A room exits when it has had 0 clients for 2 minutes, or when the server shuts down. Lot state is already persisted on every change, so nothing is lost.
- **Client:** exactly two goroutines (read pump, write pump) sharing a per-client context. If either side fails, it cancels the context, so the other exits and the client unregisters. Write pump: buffered `send` channel (64). If the buffer is full, the client is a slow consumer and is disconnected, never blocking the room. Ping every 25 s with a 10 s timeout (below Koyeb/Render proxy idle timeouts). Read limit 4 KB per message.
- **Broadcast:** an event is marshalled to JSON once and the same `[]byte` is sent to every client.
- **Persistence order:** a bid is validated in memory, inserted into `bids` and `lots.top` updated (short timeout), then broadcast. If the DB write fails, the bid is rejected with an error ack and nothing is broadcast.
- **Recovery:** on room start, state is rebuilt from `auctions.liveState` + the open lot + its bids, so a restart mid-lot loses nothing.
- **Shutdown:** SIGTERM → stop accepting new connections → every room sends `server.restarting` and stops → server closes sockets → `http.Server.Shutdown` (10 s) → Mongo disconnect.
- **Leak check:** in development a localhost-only `GET /debug/goroutines` returns `runtime.NumGoroutine()`. Functional testing confirms the count returns to baseline after clients disconnect and rooms close.

### 7.3 Protocol (JSON over WSS at `/ws`)

```
client → server: {"t":"auth","token":"..."} (must be the first message, within 5 s)
                 {"t":"join","auctionId":"..."}
                 {"t":"bid","ref":"c12","lotId":"...","amount":2.6,"teamId":"..."}    // teamId only for auctioneer bids
                 {"t":"admin","ref":"c13","op":"next|pause|resume|sold|unsold|undo|skip|end|unsoldRound|muteAll","playerId":"..."}
                 {"t":"react","emoji":"🔥"}                                              // throttled per client
server → client: {"t":"ack","ref":"c12","ok":true} | {"t":"ack","ref":"c12","ok":false,"error":{"code":"BID_TOO_LOW","message":"..."}}
                 {"t":"snapshot",...}  on join and resync
                 {"t":"lot.opened"|"bid"|"bid.undone"|"lot.paused"|"lot.resumed"|"lot.sold"|"lot.unsold"|"auction.ended"|"presence"|"react"|"server.restarting", "seq":123, ...}
```
Every event carries a per-room `seq`. A client that sees a gap asks for a fresh snapshot.

### 7.4 Audio and video (LiveKit)

- `POST /live/media-token` mints a LiveKit JWT. Room = auction id, identity = user id, name = display name. All members can publish audio/video. Admins get `roomAdmin`.
- **Mute all:** an admin sends `admin muteAll`. The room calls LiveKit `MutePublishedTrack` for every non-admin participant's microphone track. Participants can unmute themselves afterwards (like a meeting), unless an admin turns on "mics locked", which updates participant permissions so non-admins cannot publish audio until unlocked.
- `livekit-client` is loaded only when the live room opens.

### 7.5 Owner bid screen
Big hold-to-bid button (300 ms hold to prevent accidental taps), increment chips, live purse and squad slots, current top bid and who holds it. No countdown.

### 7.6 Single instance
The hub is in memory, so the backend runs as one instance. This fits the free tiers. Scaling out later means moving room events to a pub/sub (Redis, or Mongo change streams) behind the same `Room` interface.

## 8. Security

- OTP: 6 digits from `crypto/rand`, stored as an HMAC hash, 10 min expiry, max 5 attempts, constant-time compare.
- Access token: JWT HS256, 15 min, claims `sub`, `sid`, `exp`, `iat`. Secret from `JWT_SECRET` (min 32 bytes, checked at startup), which fixes the old `TOKEN_SECRET`/`TOKEN_KEY` mismatch.
- Refresh token: 32 random bytes, stored hashed in `sessions`, 30 days, rotated on every use, reuse detection.
- Tokens are kept in `localStorage` on the client. The frontend and backend run on different domains, and third-party cookie blocking makes cross-site cookies unreliable. XSS exposure is kept low by having no `dangerouslySetInnerHTML` and a strict CSP on the static host.
- Authorization: every auction route goes through membership middleware; roles are checked per route (section 6.2).
- Input: body size limit 1 MB (2 MB for import), strict JSON decoding, validator tags, ObjectID parsing in one helper.
- CORS: allow-list from `CORS_ORIGINS`. WebSocket `Origin` is checked against the same list.
- No rate limiting for now (decided). OTP abuse is limited by the per-email resend cooldown and attempt cap.
- Secrets only from env. The old hardcoded Mongo URI on `master` must be rotated by the owner.
- Image URLs are accepted only from the configured Cloudinary host.

## 9. Error handling and logging

**Backend**
- `zap` production logger (JSON) to stdout (Koyeb and Render collect stdout); console encoder in development. Each request log: `requestId, method, route, status, durationMs, userId, bytes`. 5xx logs at `error` with the cause chain. Panics are recovered, logged with a stack trace, and returned as `INTERNAL`.
- Masking: emails (`r***@gmail.com`), mobile numbers (`******3210`), and any field named like token, secret, password, code, otp or authorization (`[REDACTED]`) are masked by zap field helpers; Mongo URIs have credentials stripped before logging.
- Every outbound call (Mongo, Brevo, Cricbuzz, LiveKit) has a context timeout. Upstream failures map to `UPSTREAM_UNAVAILABLE` (502) with a human message.
- `X-Request-ID` is accepted or generated, echoed in responses and included in the error envelope so a user can report it.

**Frontend**
- `lib/api.js` throws `ApiError {status, code, message, fields, requestId}`. Network failures become `code: "NETWORK"`.
- On a 401 with `TOKEN_EXPIRED`: one shared refresh (single-flight), then retry once. If refresh fails, the user is signed out and sent to sign-in, and returns to where they were after signing in.
- React Query: retries only on `NETWORK` and 5xx (max 2, backoff); never on 4xx.
- Every route has an error element: themed "Rain stopped play" screen with Retry, plus 403 ("You're not on the team sheet"), 404 ("Lost ball") and offline variants. The request id is shown in small text.
- Mutations show toasts on failure with the server message. Forms map `fields` onto inputs.
- An offline banner listens to `online`/`offline`.
- The live socket shows a connection pill (Live, Reconnecting, Offline). It reconnects with exponential backoff and jitter, resyncs from a snapshot after reconnecting, and keeps the bid button disabled while reconnecting.
- A top-level error boundary catches render crashes and reports them to the console with the component stack.

## 10. Email

- `Mailer` interface with two implementations, picked by `MAIL_PROVIDER`:
  - `brevo` (default): HTTPS API on port 443. Needed because **Render's free tier blocks outbound SMTP ports 25, 465 and 587** (since September 2025). Brevo's free plan allows a sender verified by email address, so no domain is needed.
  - `smtp`: works on Koyeb, Oracle and paid hosts.
- The OTP email is a small HTML + text template in Floodlights colours.

## 11. Performance budgets

**Frontend**
| Metric | Budget |
|---|---|
| JS for first screen (splash, sign-in), gzip | ≤ 90 KB |
| JS for any non-live route, gzip | ≤ 150 KB |
| Live room chunk incl. LiveKit, gzip | loaded on demand only |
| LCP on mid-range phone, 4G | < 2.0 s |
| Lighthouse mobile performance | ≥ 90 on splash, home, players |
| Interaction to next paint | < 200 ms |

How:
- Route-level code splitting with `React.lazy`. LiveKit and the fireworks canvas load only when needed.
- Self-hosted, subset `woff2` fonts with `preload` and `font-display: swap`.
- Animations use only `transform` and `opacity`, pause when off screen (IntersectionObserver) or when the tab is hidden, and respect `prefers-reduced-motion`. Canvas effects cap the device pixel ratio at 2 and stop when finished.
- The live room keeps its state in an external store read with `useSyncExternalStore` and narrow selectors. A new bid re-renders only the price, the bid list and the purse row.
- Lists use `content-visibility: auto`; long lists (players) page with cursors and infinite scroll.
- Images go through Cloudinary transforms (`f_auto,q_auto,w_<size>`) with explicit width and height.
- React Query `staleTime` per resource and optimistic updates for lineups and profile.
- A size check in CI (`vite build` + gzip size script) fails the build when a budget is exceeded.

**Backend**
| Metric | Budget |
|---|---|
| p95 latency, simple reads (Atlas M0, same region) | < 80 ms |
| Bid: receive → broadcast, p95 | < 60 ms |
| Idle memory | < 60 MB; `GOMEMLIMIT` set below the instance limit |
| Allocations per bid validation | minimal: plain structs, no maps or reflection |

How:
- Every query uses a projection and an index. No N+1: lists fetch related docs with one `$in` or one aggregation.
- Cursor pagination on `_id` (no `skip`).
- The Mongo pool is sized for free hosts (`maxPoolSize 20`). Indexes are created at startup, idempotently.
- Broadcast marshals once per event.
- gzip for JSON responses > 1 KB. `Cache-Control` for the import template and static-ish reads.
- Small static binary (`CGO_ENABLED=0 -trimpath -ldflags "-s -w"`) on a distroless image: fast cold start on Koyeb and Render.

## 12. Deployment (Koyeb and Render)

- One `deploy/Dockerfile`, multi-stage, non-root, distroless static. Listens on `$PORT`.
- Health check path `/healthz` on both hosts.
- `render.yaml` blueprint (free web service, Docker runtime, env var placeholders).
- `deploy/KOYEB.md`: Docker build from repo, port, health check, env vars.
- Env vars: `PORT, APP_ENV, LOG_LEVEL, CORS_ORIGINS, MONGODB_URI, DATABASE_NAME, JWT_SECRET, OTP_SECRET, MAIL_PROVIDER, BREVO_API_KEY, MAIL_FROM, MAIL_FROM_NAME, SMTP_*, LIVEKIT_URL, LIVEKIT_API_KEY, LIVEKIT_API_SECRET, CRICBUZZ_API_KEY, CRICBUZZ_API_HOST, CLOUDINARY_HOST, GOMEMLIMIT`.
- Keep-warm on Render: an external monitor pings `/healthz` every 10 min. The splash screen also calls `/healthz` on load to wake a sleeping server while the intro plays.
- Frontend: static build. Cloudflare Pages (no Firebase): `public/_redirects` rewrites all routes to `index.html`; `public/_headers` sets the CSP and long cache on hashed `/assets/*`; HTML revalidates on every load (host default).

## 13. Testing

No automated test suites for now (decided). Every function is verified by functional testing:
- Backend: run the server against the `auction-refactor` database and exercise every route with real requests (curl scripts kept in `scripts/smoke/`), covering success paths, every documented error code, and every role (admin, owner, viewer, outsider, signed out).
- Realtime: connect several WebSocket clients, run full lots (bids, undo, sold, unsold, unsold round), disconnect clients, and confirm the goroutine count returns to baseline.
- Frontend: drive every screen in a real browser at phone (360 px), tablet (768 px), desktop (1280 px) and TV (1920 px) widths, including error states (server down, offline, expired session, forbidden, not found), and check the bundle-size budget after each build.

## 14. Calls I made (not explicitly decided by the user)

- MongoDB Go driver v2, `zap`, `github.com/coder/websocket` (context-based, fewer goroutines than gorilla), `excelize` for Excel on the server (the old client-side `xlsx@0.18.5` has a known vulnerability), LiveKit `server-sdk-go`.
- Money in crore at the API and UI; stored as integer hundredths of a crore.
- Defaults: purse ₹120 Cr, base price ₹0.20 Cr, bid increments up to ₹1 Cr +0.05, up to ₹2 Cr +0.10, up to ₹5 Cr +0.20, above +0.25. Editable per auction.
- Short access token + rotating refresh token in `localStorage`.
- Joining a local auction auto-creates a linked player (old behaviour, fixed). Joining a fantasy auction makes you a viewer until an admin makes you an owner.
- Lineups carry forward when not changed. Standings computed from a materialized per-round table.
- Teams with players cannot be deleted; release players first.
- Brevo as the default email provider because of Render's SMTP block.
- No UI component library; Floodlights components are hand-built for size.

## 15. Left to the builder

- Exact animation timings and copy, following the Floodlights reference.
- Internal helper names and file splits within a module.
- Which LiveKit UI pieces to hand-build versus reuse from `livekit-client` primitives.
