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

The server listens on `$PORT` and defaults to 8080. It handles SIGTERM and finishes in-flight requests within 10 s, so rolling deploys are clean.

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
| `CRICBUZZ_API_KEY` | RapidAPI key |
| `CRICBUZZ_API_HOST` | RapidAPI host for the Cricbuzz API |
| `CLOUDINARY_HOST` | `res.cloudinary.com` |

## Email

Koyeb allows outbound SMTP, so Gmail works: `MAIL_PROVIDER=smtp` plus the four `SMTP_*` keys above.

Render's free plan blocks SMTP ports. If you move there, switch to `MAIL_PROVIDER=brevo` and set `BREVO_API_KEY` and a verified `MAIL_FROM`. See `deploy/render.yaml`.

## Check the deploy

```bash
curl https://<your-app>.koyeb.app/healthz   # 200
curl https://<your-app>.koyeb.app/readyz    # 200 once MongoDB is reachable
```
