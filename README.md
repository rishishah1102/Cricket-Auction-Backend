# Cricket Auction Backend

Go backend for the Cric Auction app: email OTP auth, auction workspaces, players and teams, real-time bidding over WebSockets, live video via LiveKit, and season points.

> **Status:** `refactor` branch, fresh rewrite. Folder skeleton only; no code yet. The previous version lives on `master`.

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

## Setup

```bash
cp .env.example .env   # fill in the values
```

Run instructions will be added with the first code.
