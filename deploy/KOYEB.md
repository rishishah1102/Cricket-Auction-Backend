# Deploying to Koyeb

Koyeb is the primary host for the backend. The frontend is on Cloudflare Pages.

## Service settings

| Setting | Value |
| --- | --- |
| Source | This GitHub repo, branch `refactor` (later `main`) |
| Builder | Dockerfile |
| Dockerfile location | `deploy/Dockerfile` |
| Exposed port | `8080` (HTTP, public route `/`) |
| Health check | HTTP `GET /healthz` on port 8080 |
| Instance | Free (eco) |

The server listens on `$PORT` and defaults to 8080. It handles SIGTERM: live rooms close their sockets (`1001`, clients reconnect to the new instance) right away and in-flight requests finish within 10 s.

**Don't deploy during a live auction.** Rolling deploys overlap instances for a few seconds, so for that window two rooms can serve one auction. The sale transaction re-checks the latest bid and refuses a sale that disagrees, but bidders see errors and resyncs. Run one instance only.

**Region:** pick the region closest to the MongoDB Atlas cluster (same cloud region if possible); every bid and sale is a round trip to Atlas.

The free instance goes to sleep after 1 hour without traffic and wakes on the next request (a few seconds of cold start). Pointing an uptime pinger at `/healthz` keeps it awake if that matters.

## Environment variables

Set these as service environment variables (mark secrets as secrets). The same keys are in `.env.example`.

| Key | Notes |
| --- | --- |
| `APP_ENV` | `production` |
| `LOG_LEVEL` | `info` |
| `TRUST_PROXY_HOPS` | `1` (Koyeb's edge appends the client IP to `X-Forwarded-For`; the rightmost hop is used for the session IP. Check a real request after deploy and raise it if another proxy sits in front) |
| `CORS_ORIGINS` | The Cloudflare Pages origin(s), comma-separated, e.g. `https://cric-auction.pages.dev` |
| `MONGODB_URI` | MongoDB Atlas connection string (allow Koyeb's egress in the Atlas network access list) |
| `DATABASE_NAME` | e.g. `auction-refactor` |
| `JWT_SECRET` | 32+ random bytes (`openssl rand -base64 48`) |
| `OTP_SECRET` | 32+ random bytes, different from `JWT_SECRET` |
| `MAIL_PROVIDER` | `smtp` on Koyeb (Gmail). `brevo` also works. Never `log` in production |
| `SMTP_HOST` | `smtp.gmail.com` |
| `SMTP_PORT` | `587` |
| `SMTP_USERNAME` | The Gmail address |
| `SMTP_PASSWORD` | A Gmail app password (needs 2-step verification), not the account password |
| `MAIL_FROM` | Optional. Defaults to `SMTP_USERNAME`, which Gmail requires |
| `MAIL_FROM_NAME` | `Cric Auction` |
| `BREVO_API_KEY` | Only when `MAIL_PROVIDER=brevo` |
| `LIVEKIT_URL` | `wss://<project>.livekit.cloud` |
| `LIVEKIT_API_KEY` | From LiveKit Cloud |
| `LIVEKIT_API_SECRET` | From LiveKit Cloud |
| `LIVEKIT_URL_2`, `LIVEKIT_API_KEY_2`, `LIVEKIT_API_SECRET_2` | Optional fallback LiveKit project (a second free account). All three or none; needs the primary group |
| `LIVEKIT_MONTHLY_MINUTES` | Optional. Participant-minutes budget per project per month (default 5000) |
| `LIVE_ROOM_IDLE_SECONDS` | Optional. Seconds an empty live room stays in memory (default 120) |
| `CRICBUZZ_API_KEY` | RapidAPI key |
| `CRICBUZZ_API_HOST` | RapidAPI host for the Cricbuzz API |
| `CRICBUZZ_MONTHLY_QUOTA` | Your RapidAPI plan's monthly limit minus a margin. Default `90` (free plan: 100) |
| `SEASON_CRON_SECRET` | Optional, 32+ random bytes. Enables `POST /api/v1/internal/season/sync` for an external cron; the endpoint is off (404) when empty |
| `SEASON_SYNC_EVERY_MINUTES` | In-process season sync ticker. Default `30`, `0` turns it off |
| `CLOUDINARY_HOST` | `res.cloudinary.com` |

## Email

Koyeb allows outbound SMTP, so Gmail works: `MAIL_PROVIDER=smtp` plus the four `SMTP_*` keys above.

Render's free plan blocks SMTP ports. If you move there, switch to `MAIL_PROVIDER=brevo` and set `BREVO_API_KEY` and a verified `MAIL_FROM`. See `deploy/render.yaml`.

## Season sync

Koyeb's free instance sleeps after 1 hour without traffic, so the in-process ticker (`SEASON_SYNC_EVERY_MINUTES`) is a bonus, not a guarantee. During the season, point a free external cron (for example cron-job.org) at `POST https://<your-app>.koyeb.app/api/v1/internal/season/sync` with the header `X-Cron-Secret: <SEASON_CRON_SECRET>` every 30 minutes and a 60 s timeout. It also wakes the instance. Between cron runs, opening standings triggers a background sync at most every 30 minutes per auction, and admins can press "Sync now". Quota math: about 1 Cricbuzz call per match plus at most 1 correction re-check, so a 74-match season is about 150 calls; set `CRICBUZZ_MONTHLY_QUOTA` to your plan's limit minus a margin.

## Check the deploy

```bash
curl https://<your-app>.koyeb.app/healthz   # 200
curl https://<your-app>.koyeb.app/readyz    # 200 once MongoDB is reachable
```
