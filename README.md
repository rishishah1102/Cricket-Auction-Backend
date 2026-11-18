# Cricket Auction Backend

Go backend for the Cric Auction app: email OTP auth, auction workspaces, players and teams, real-time bidding over WebSockets, live video via LiveKit, and season points.

> **Status:** `refactor` branch, fresh rewrite. Auth, users, auctions and members, teams, players (with Excel import), the workspace hub and the live room (bidding, sales, LiveKit call) are done. Season points are in progress. The previous version lives on `master`.

## Stack

- Go, Gin, MongoDB
- WebSockets for real-time bidding
- LiveKit Cloud for in-app audio and video

## Structure

```
cmd/server/            entry point (main.go)
internal/
  config/              environment loading
  platform/            mongo, logger, mailer, livekit, cricbuzz clients
  http/                router and middleware (auth, cors, admin checks)
  realtime/            websocket hub and auction rooms
  modules/             one folder per feature: handler, service, repository, model
    auth/  user/  workspace/  player/  team/  bidding/  points/
pkg/                   small shared helpers
deploy/                Dockerfile and deployment config
```

Each module owns its HTTP handlers, business logic and database access, so one feature lives in one place. The app deploys as a single service (modular monolith); a module can be split out later if it ever needs to scale on its own.

## Run

```bash
cp .env.example .env   # fill in the values; never commit .env
go run ./cmd/server    # listens on $PORT (default 8080)
```

For local development set `MAIL_PROVIDER=log`: OTP emails are printed in the server log instead of being sent. The server loads `.env` itself, so do not `source` it.

Health checks: `GET /healthz` (always 200) and `GET /readyz` (200 once MongoDB answers).

## Environment

All keys are listed, with comments, in `.env.example`.

| Group | Keys |
| --- | --- |
| Server | `PORT`, `APP_ENV`, `LOG_LEVEL`, `CORS_ORIGINS`, `TRUST_PROXY_HOPS` |
| Database | `MONGODB_URI`, `DATABASE_NAME` |
| Auth | `JWT_SECRET`, `OTP_SECRET` (32+ random bytes each) |
| Email | `MAIL_PROVIDER` (`smtp`, `brevo`, `log`), `MAIL_FROM`, `MAIL_FROM_NAME`, `BREVO_API_KEY`, `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD` |
| LiveKit | `LIVEKIT_URL`, `LIVEKIT_API_KEY`, `LIVEKIT_API_SECRET`; the same with `_2` for the optional fallback project; `LIVEKIT_MONTHLY_MINUTES` |
| Live room | `LIVE_ROOM_IDLE_SECONDS` |
| Points | `CRICBUZZ_API_KEY`, `CRICBUZZ_API_HOST`, `CRICBUZZ_MONTHLY_QUOTA`, `SEASON_CRON_SECRET`, `SEASON_SYNC_EVERY_MINUTES` |
| Images | `CLOUDINARY_HOST` |

## Live room

One actor (goroutine) per live auction owns its clients and state; state is rebuilt from MongoDB when a room starts, so a restart or a sleeping instance only costs clients a reconnect and resync. The room exits `LIVE_ROOM_IDLE_SECONDS` after its last client leaves.

**`/ws` protocol** (JSON text frames). The first message is `{"t":"auth","token":"<access token>"}`, the second `{"t":"join","auctionId":"..."}`; the server then sends a `snapshot`. Events are `{"t","seq","epoch","data"}`; `seq` rises by one per event inside an `epoch` (a new epoch means the room restarted: resync). Client messages:

| Message | Meaning |
| --- | --- |
| `{"t":"bid","ref","lotId","amount","teamId?"}` | owners bid for their team; admins name `teamId` |
| `{"t":"admin","op","ref",...}` | `goLive`, `pause`, `resume`, `next`, `random`, `skip`, `undo`, `sold`, `unsold`, `undoSale`, `unsoldRound`, `end` (admins) |
| `{"t":"react","emoji"}` | reaction, rate limited |
| `{"t":"call","on":true\|false}` | in or out of the LiveKit call; no ack. Presence `inCall` counts distinct users; a disconnect counts as `on:false` |
| `{"t":"resync"}` | server replies with a fresh `snapshot` (at most one per second; extras are dropped) |

A frame that is not JSON, has no `t`, or has an unknown `t` closes the socket with `4400`. A known message with a bad field value (an amount with 3 decimals, `"n":"x"`) gets a `VALIDATION_FAILED` ack instead. `ref` must be a string. One user can hold at most 5 sockets in a room.

**Server events:** `snapshot`, `presence`, `react`, `auction.live`, `auction.ended`, `lot.paused`, `lot.resumed`, `lot.opened`, `lot.skipped`, `round.unsold`, `bid`, `bid.undone`, `lot.sold`, `lot.unsold`, `sale.undone`, `teams.updated` (full team list, replace), `media.state`, `media.muted`, `resync` (fetch a fresh snapshot: send `{"t":"resync"}`), `server.restarting` (then close `1001`), `debug` (dev only). A `BUSY` ack means the room is reconnecting to the database or its queue is full: retry.

**REST** (under `/api/v1/auctions/:id`, members): `GET /live` (snapshot plus presence, no `seq`/`epoch`), `POST /live/media-token`. Admins only: `POST /live/media/mute-all`, `POST /live/media/mics`, `POST /live/media/project`, `GET /live/media/usage`.

`bid` and `admin` messages are acked with `{"t":"ack","ref","ok","dup?","error?"}`. Presence (`admins`, `owners`, `viewers`, `inCall`, `people[]` with `inCall`) is part of every snapshot and is broadcast as a `presence` event.

**Close codes:** `1001` server restarting, `1011` internal error, `4400` bad message, `4401` unauthorized, `4404` auction not found or not a member, `4408` handshake timeout, `4409` membership changed (reconnect), `4429` slow consumer, `4503` room unavailable or full.

**Env keys:** `LIVE_ROOM_IDLE_SECONDS` (default 120); `LIVEKIT_URL`, `LIVEKIT_API_KEY`, `LIVEKIT_API_SECRET` for the primary project; the same with a `_2` suffix for the optional fallback project; `LIVEKIT_MONTHLY_MINUTES` (default 5000, the participant-minutes budget per project per month).

**Call minutes.** The meter is client-reported over the WebSocket (`call`), not LiveKit webhooks: Render's free tier sleeps, so events would be lost, and webhooks cannot reach a local server. The room adds elapsed time times the number of users in the call on its 2 s tick, and writes whole minutes to MongoDB every 60 s while a call is running, when the last user leaves, and when the room closes. Idle rooms write nothing. `GET /api/v1/auctions/:id/live/media/usage` (admin) returns `{month, limit, projects:[{name, configured, active, minutes, reachable}]}`; `reachable` is a 3 s LiveKit ping per project, run concurrently. `minutes` is approximate and shared by every auction on that LiveKit project; it is also client-reported, so a member could inflate it by claiming to be in the call.

**Keep-warm.** Render sleeps without inbound HTTP, so the external `/healthz` monitor stays. Clients reconnect and resync either way.

**Client notes (Plan 5).** Viewer video is capped at 360p / 15 fps. The client leaves the call after 5 minutes with the tab hidden (and sends `call on:false`). LiveKit is lazy-loaded. After a token or connection error the client retries `POST /live/media-token` with `failedProject`, which lets the server fail over to the fallback project.

## Season

Fantasy auctions score players per real match. Admins create rounds and fixtures, owners set an XI per round, and points come from Cricbuzz (via RapidAPI) or are typed in by hand. Manual rows beat Cricbuzz rows unless an admin overwrites them.

**How scheduled sync works on sleeping hosts.** Render free sleeps after 15 min idle, so an in-process ticker cannot be relied on. Configure a free external cron (for example cron-job.org) to `POST https://<host>/api/v1/internal/season/sync` with header `X-Cron-Secret: <secret>` every 30 min during the season. The first request wakes the instance (cold start up to about 30 s; set the cron's timeout to 60 s). The response is a report `{processed, applied, corrected, pending, remaining, notes, quotaExhausted}`; `remaining > 0` means more fixtures are due and the cron may call again. Between cron runs, any user opening standings, rounds or fixtures triggers a background sync at most every 30 min per auction, and admins can press "Sync now" (`POST /auctions/:id/season/sync`, `GET /auctions/:id/season/status`). All triggers share per-fixture leases and are idempotent. On Koyeb, which does not sleep soon, the in-process ticker (`SEASON_SYNC_EVERY_MINUTES`, default 30, 0 turns it off) also helps, but nothing depends on it.

- The cron endpoint exists only when `SEASON_CRON_SECRET` is set (32+ bytes, for example `openssl rand -base64 36`). A wrong or missing secret returns 404, the same as an unknown route.
- A fixture is due 3 h 30 min after its start. It is tried at most every 30 min and at most 6 times while the match is still in progress. One correction re-check runs 12 h after the first complete scorecard. A run handles at most 5 fixtures within 25 s.
- Each fixture commits on its own under a 60 s lease, so a crash or sleep loses at most the fixture in flight; its lease expires and the next run redoes it.
- On shutdown the syncer stops first (waits up to 4 s), then the live hub, then MongoDB.

**Quota math.** About 1 Cricbuzz call per match when synced after completion, plus at most 1 correction re-check, plus in-progress retries only when a match overruns. A 74-match season is about 150 calls. The recent-matches helper costs 1 call per 30 min of admin use. Every call is reserved on a monthly meter before it is sent and never refunded. RapidAPI's free plan allows 100 calls a month, so set `CRICBUZZ_MONTHLY_QUOTA` to your plan's limit minus a margin (default 90). When the meter is full, syncs stop with a note and points can still be entered by hand.

## Smoke tests

There are no Go test files. Behaviour is checked with curl scripts in `scripts/smoke/` against a running server (needs `jq`, `curl`, and `.env` in the repo root):

```bash
go run ./cmd/server 2>&1 | tee /tmp/server.log     # with MAIL_PROVIDER=log
export SERVER_LOG=/tmp/server.log BASE=http://localhost:8080
for s in auth auction team player import hub authz; do scripts/smoke/$s.sh || break; done
```

`authz.sh` calls every auction-scoped route as admin, owner, viewer, outsider and with no token, prints a table and exits non-zero on any mismatch. `import.sh` needs the fixtures: `go run scripts/smoke/fixtures/make_sheets.go`.

## Deploy

The image is built from `deploy/Dockerfile` (distroless static, about 11 MB compressed):

```bash
docker build -f deploy/Dockerfile -t cric-backend .
docker run --env-file .env -e APP_ENV=production -p 8080:8080 cric-backend
```

- **Koyeb (primary):** see `deploy/KOYEB.md`. Email through Gmail SMTP (`MAIL_PROVIDER=smtp`) works there.
- **Render:** `deploy/render.yaml`. The free plan blocks SMTP, so use `MAIL_PROVIDER=brevo`.
- **Frontend:** Cloudflare Pages. Put its origin in `CORS_ORIGINS`.
- **Region:** deploy in the same region as the Atlas cluster. Every bid is one insert and every sale a 7-round-trip transaction on the room goroutine, so latency to Mongo is the room's latency.
- **Single instance, and don't deploy during a live auction.** Each auction's room lives in one process. Deploys overlap old and new instances for a few seconds; the old one closes its sockets (`1001`) at once and the sale transaction refuses to sell when the bids collection disagrees with the room, but bids can bounce during the switch.
