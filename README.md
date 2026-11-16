# Cricket Auction Backend

Go backend for the Cric Auction app: email OTP auth, auction workspaces, players and teams, real-time bidding over WebSockets, live video via LiveKit, and season points.

> **Status:** `refactor` branch, fresh rewrite. Auth, users, auctions and members, teams, players (with Excel import) and the workspace hub are done. Bidding, points and LiveKit are next. The previous version lives on `master`.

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
| LiveKit | `LIVEKIT_URL`, `LIVEKIT_API_KEY`, `LIVEKIT_API_SECRET` |
| Points | `CRICBUZZ_API_KEY`, `CRICBUZZ_API_HOST` |
| Images | `CLOUDINARY_HOST` |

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
