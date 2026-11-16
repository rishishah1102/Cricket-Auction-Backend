# Backend Core Implementation Plan (Plan 1 of 5)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A deployable Go service with email-OTP auth, auctions with role-based members, teams, players with Excel import, and the workspace hub endpoint, all behind one error envelope, zap logging with masking, and graceful shutdown.

**Architecture:** Modular monolith. `cmd/server` loads config and signals, `internal/app` wires logger, Mongo and modules into a Gin router. Each module under `internal/modules/<name>` has `model.go`, `repo.go`, `service.go`, `handler.go`, `routes.go`. Handlers return errors; one adapter writes the envelope. Cross-module needs are small interfaces declared by the consumer.

**Tech Stack:** Go 1.27, Gin v1, MongoDB Go driver v2 (`go.mongodb.org/mongo-driver/v2`), `go.uber.org/zap`, `github.com/golang-jwt/jwt/v5`, `github.com/xuri/excelize/v2`, `github.com/go-playground/validator/v10` (via Gin), `golang.org/x/sync/errgroup`, `github.com/joho/godotenv` (development only: loads `.env` when `APP_ENV` is unset or `development`).

**Spec:** `docs/superpowers/specs/2026-11-16-cric-auction-rewrite-design.md`

**Plan sequence:** 1 Backend core (this) → 2 Live room → 3 Season → 4 Frontend foundation → 5 Frontend live and season. Later plans are written after the previous one ships.

## Global Constraints

- Module path `github.com/rishishah1102/Cricket-Auction-Backend`; Go `1.27`.
- All routes under `/api/v1` except `/healthz`, `/readyz` and dev-only `/debug/goroutines`.
- Success: `{"data": ...}`; lists: `{"data": [...], "next": "<cursor>"|null}`; error: `{"error":{"code","message","fields"?},"requestId"}`.
- Money: crore only. JSON numbers with at most 2 decimals (`1.25`); stored as `money.Cr` (`int64` hundredths of a crore). Display format `₹1.25 Cr`. No floats in arithmetic.
- Every collection has `createdAt`, `updatedAt` (UTC, ms precision). Auctions, teams, players carry `version int64`; updates require the client's `version`, else 409 `CONFLICT`.
- Every Mongo read uses a typed struct or projection with only needed fields; every query is backed by an index declared in the module's `Indexes()`.
- Every outbound call has a context timeout: Mongo ops 5 s, mail 10 s.
- Logging: zap. Never log tokens, OTP codes, secrets, passwords or `Authorization`; emails and mobiles masked; Mongo URIs logged without credentials.
- No rate limiting. No Makefile. No automated test files (`*_test.go`) in this plan.
- No goroutine without an owner that stops it via `context.Context`.
- Commit messages: Conventional Commits, no `Co-Authored-By` or other attribution trailers.
- Never `source` `.env` in a shell; the server loads it with godotenv.
- Must run unchanged on Koyeb and Render: listen on `$PORT`, health `/healthz`, handle SIGTERM, mail over HTTPS by default.

## Functional Testing Approach

No `*_test.go` files. Each task ends with a **Verify** step: build, run the real server against the `auction-refactor` database (`go run ./cmd/server` with the local `.env`, `MAIL_PROVIDER=log`), and exercise the task's behaviour with the curl scripts in `scripts/smoke/`. A step passes only when every listed request returns the listed status and body fields.

`scripts/smoke/lib.sh` (created in Task 6) provides:
- `BASE` (default `http://localhost:8080`)
- `req METHOD PATH [JSON] [TOKEN]`: prints the status code and body; fails loudly when `jq` can't parse the body
- `login EMAIL`: requests an OTP, reads the code from the server log file `$SERVER_LOG` (dev log mailer line `otp email`), verifies it, and exports `TOKEN` and `REFRESH`
- `expect STATUS JQ_FILTER EXPECTED`: asserts on the last response

The server is started with `go run ./cmd/server 2>&1 | tee $SERVER_LOG`.

## Review Focus

1. **Two admins edit the same auction/team/player at once:** the second save gets 409 `CONFLICT` and nothing is silently overwritten. Verified in Tasks 8, 9, 10.
2. **Email variants** (`" Rishi@Gmail.COM "` vs `"rishi@gmail.com"`): same user, same OTP record. Verified in Task 6.
3. **Messy Excel:** blank rows, header case/spacing, numbers stored as text, `₹`/`Cr` in prices, duplicate names, more than 1000 rows. Blank rows are skipped, the rest get per-row errors, and nothing is written on `dryRun` or on any error. Verified in Task 11.
4. **Double-tap join:** two simultaneous joins create one member and one linked player. Verified in Task 8 (two parallel curls).
5. **Removing or demoting the last admin:** 422 `LAST_ADMIN`. Verified in Task 8.

---

## File Structure

```
cmd/server/main.go                          signals + config + app.Build + serve + shutdown
internal/app/app.go                         Build(ctx, cfg, log) → handler, cleanup
internal/config/config.go                   Config, Load(getenv)
internal/apperr/apperr.go                   Error type, constructors, codes
internal/http/respond/respond.go            OK, Created, List, NoContent, Error
internal/http/handler.go                    H adapter: func(*gin.Context) error → gin.HandlerFunc
internal/http/bind.go                       BindJSON (strict, validation → fields)
internal/http/server.go                     NewServer(addr, handler) *http.Server
internal/http/router.go                     NewRouter(deps) *gin.Engine
internal/http/middleware/{requestid,logger,recover,cors,bodylimit}.go
internal/platform/logx/{logx,mask}.go       zap setup, context logger, masking fields
internal/platform/mongox/{mongox,tx,index,ids}.go
internal/platform/mail/{mail,brevo,smtp,logmailer,otp_template}.go
pkg/money/money.go                          Cr type, JSON, Format
pkg/cricket/role.go                         Role enum, ParseRole, SquadField
internal/modules/auth/{model,otp,tokens,sessions,service,handler,routes,middleware}.go
internal/modules/user/{model,repo,service,handler,routes}.go
internal/modules/activity/{model,repo}.go
internal/modules/auction/{model,rules,code,repo,members_repo,service,members_service,handler,routes,middleware}.go
internal/modules/team/{model,repo,service,handler,routes}.go
internal/modules/player/{model,repo,service,import,handler,routes}.go
internal/modules/workspace/{service,handler,routes}.go
scripts/smoke/{lib.sh,auth.sh,auction.sh,team.sh,player.sh,import.sh,hub.sh,authz.sh}
deploy/{Dockerfile,render.yaml,KOYEB.md}
.env.example, README.md
```

---

### Task 1: Error model and response envelope

**Files:** Create `internal/apperr/apperr.go`, `internal/http/respond/respond.go`, `internal/http/handler.go`, `internal/http/bind.go`

**Interfaces (produces):**
- `apperr.Error{Code string; Status int; Message string; Fields map[string]string; Cause error}`, with `Error()`, `Unwrap()`, `WithCause(error) *Error` and `WithFields(map[string]string) *Error`.
- `apperr.New(status int, code, msg string) *Error`.
- Helpers:

  | Helper | Status | Message |
  |---|---|---|
  | `Validation(fields)` | 422 | `"Some fields need fixing."` |
  | `NotFound(what)` | 404 | `"<What> not found."` |
  | `Forbidden()` | 403 | `"You don't have access to do that."` |
  | `Unauthenticated(code)` | 401 | `"Please sign in again."` |
  | `Conflict(msg)` | 409 | `msg`, or `"This was changed by someone else. Refresh and try again."` when empty |
  | `Internal(cause)` | 500 | `"Something went wrong. Please try again."` |
  | `Upstream(service, cause)` | 502 | `"<Service> is not responding. Please try again."` |

- Code constants: spec §6.1 list plus `LAST_ADMIN`, `ALREADY_EXISTS`, `METHOD_NOT_ALLOWED`.
- `apperr.As(err) *Error`: unwraps with `errors.As`, else returns `Internal(err)`.
- Response writers:
  - `respond.OK(c, data)` (200); `respond.Created(c, data)` (201); `respond.NoContent(c)` (204).
  - `respond.List(c, data any, next string)`: empty `next` → `null`; nil slice → `[]`.
  - `respond.Error(c, err)`: writes the envelope with `requestId` from `c.GetString("requestId")` and calls `c.Error(err)` so the logger sees the cause. 5xx responses never include the cause text.
- `httpx.HandlerFunc func(*gin.Context) error`; `httpx.H(fn) gin.HandlerFunc` (package `httpx` at `internal/http`).
- `httpx.BindJSON(c, dst any) error`:
  - strict decode with `DisallowUnknownFields`
  - unknown field → `fields{"<name>":"unknown field"}`; malformed JSON → `fields{"body":"invalid JSON"}`
  - validator errors keyed by JSON name; messages for tags `required, min, max, len, oneof, email, gte, lte, url, hexcolor`, anything else `"is invalid"`

- [ ] **Step 1:** Implement the four files.
- [ ] **Step 2: Verify.** `go build ./... && go vet ./...` succeeds. (Behaviour is exercised from Task 3 onward via real routes.)
- [ ] **Step 3: Commit** `feat: add error model and response envelope`

---

### Task 2: zap logging, masking and core middleware

**Files:** Create `internal/platform/logx/{logx.go,mask.go}`, `internal/http/middleware/{requestid,logger,recover,cors,bodylimit}.go`

**Interfaces (produces):**
- `logx.New(env, level string) (*zap.Logger, error)`: production JSON encoder (ISO8601 time, `msg`, `level`, `caller`) when env ≠ development; development console encoder with color otherwise; level from `LOG_LEVEL`.
- `logx.With(ctx, *zap.Logger) context.Context`; `logx.From(ctx) *zap.Logger` (falls back to the global `zap.L()`).
- Masking helpers (`mask.go`):
  - `logx.Email(key, v string) zap.Field` → `r***@gmail.com`; no `@` → `***`
  - `logx.Mobile(key, v string) zap.Field` → all but the last 4 digits starred (`******3210`)
  - `logx.Secret(key string) zap.Field` → `[REDACTED]`
  - `logx.URI(key, v string) zap.Field`: removes userinfo (`mongodb+srv://***@host/...`)
  - `logx.MaskEmail(v string) string`, `logx.MaskMobile(v string) string`
- Middleware:
  - `middleware.RequestID()`: accepts `X-Request-ID` matching `^[A-Za-z0-9._-]{1,64}$`, else generates 16 random bytes as hex. Sets `c.Set("requestId")`, the response header, and a request logger (`requestId` field) in the request context.
  - `middleware.Logger(l *zap.Logger)`: one line per request: `method, route (c.FullPath()), status, durationMs, bytes, userId`. Error level for ≥ 500 with `zap.Error(c.Errors.Last())`, warn for 4xx, info otherwise. Skips `/healthz` and `/readyz`. Never logs headers or bodies.
  - `middleware.Recover(l)`: logs `zap.Any("panic", v)` and `zap.Stack("stack")`, then `respond.Error(c, apperr.Internal(...))`.
  - `middleware.CORS(origins []string)`: exact-match allow-list; preflight 204; allow headers `Authorization, Content-Type, X-Request-ID`; methods `GET, POST, PUT, PATCH, DELETE`; exposes `X-Request-ID`; `Access-Control-Max-Age: 600`; `Vary: Origin`.
  - `middleware.BodyLimit(n int64)`: `http.MaxBytesReader`. An oversized body surfaces through `BindJSON` as 413 `VALIDATION_FAILED` `fields{"body":"is too large"}`.

- [ ] **Step 1:** Implement.
- [ ] **Step 2: Verify.** `go build ./... && go vet ./...` succeeds.
- [ ] **Step 3: Commit** `feat: add zap logging with masking and core middleware`

---

### Task 3: Config, server, health, entry point, Docker, env files

**Files:**
- Create: `internal/config/config.go`, `internal/http/server.go`, `internal/http/router.go`, `internal/app/app.go`, `cmd/server/main.go`, `deploy/Dockerfile`, `.dockerignore`
- Modify: `.env.example` (full variable list, placeholder values, one comment per group), `.env` (keys aligned with `.env.example`, real values kept)
- Remove: every `.gitkeep` in a folder that now has files

**Interfaces (produces):**
- `config.Config`:
  - `Port, Env, LogLevel string; CORSOrigins []string`
  - `MongoURI, DBName string`
  - `JWTSecret, OTPSecret []byte`
  - `Mail MailConfig`, `LiveKit LiveKitConfig`, `Cricbuzz CricbuzzConfig`
  - `CloudinaryHost string`
- `config.MailConfig{Provider /*brevo|smtp|log*/, BrevoAPIKey, From, FromName, SMTPHost string; SMTPPort int; SMTPUser, SMTPPass string}`; `LiveKitConfig{URL, APIKey, APISecret}`; `CricbuzzConfig{APIKey, APIHost}` (LiveKit and Cricbuzz are optional in this plan).
- `config.Load(getenv func(string) string) (Config, error)`:
  - collects every problem into one error naming the variables, never their values
  - defaults: `PORT=8080`, `APP_ENV=production`, `LOG_LEVEL=info`, `MAIL_PROVIDER=brevo`, `CLOUDINARY_HOST=res.cloudinary.com`
  - `JWT_SECRET` and `OTP_SECRET` must each be ≥ 32 bytes
  - `MAIL_PROVIDER=log` is allowed only when `APP_ENV=development`
- `(Config).IsDev() bool`.
- `httpx.NewServer(addr string, h http.Handler) *http.Server`: `ReadHeaderTimeout 5s, ReadTimeout 15s, WriteTimeout 30s, IdleTimeout 120s, MaxHeaderBytes 16 KiB`.
- `httpx.RouteRegistrar interface{ Register(api *gin.RouterGroup) }`; `httpx.Deps{Log *zap.Logger; Cfg config.Config; Ready func(context.Context) error; Modules []RouteRegistrar}`.
- `httpx.NewRouter(d Deps) *gin.Engine`:
  - gin release mode; middleware order RequestID → Recover → Logger → CORS → BodyLimit(1 MiB)
  - `GET /healthz` → `{"data":{"status":"ok"}}`
  - `GET /readyz` → 200, or 503 `UPSTREAM_UNAVAILABLE`
  - when `IsDev()`, `GET /debug/goroutines` (only from loopback `RemoteIP`) → `{"data":{"goroutines":N}}`
  - `NoRoute` → 404 `NOT_FOUND`; `NoMethod` → 405 `METHOD_NOT_ALLOWED` (`HandleMethodNotAllowed = true`)
- `app.Build(ctx, cfg config.Config, log *zap.Logger) (http.Handler, func(context.Context), error)`: the only place modules are constructed; the returned cleanup disconnects Mongo.
- `main.go`:
  1. godotenv loads `.env` if present and `APP_ENV` is not `production`
  2. `signal.NotifyContext(SIGINT, SIGTERM)`
  3. `config.Load(os.Getenv)`; on error, print it and exit 1
  4. `logx.New`
  5. `app.Build`
  6. `ListenAndServe` in a goroutine; wait for ctx done or a server error
  7. `Shutdown(10s)`, cleanup, `log.Sync()`, log `"shutdown complete"`
- `deploy/Dockerfile`:
  - builder `golang:1.27`: `go mod download` layer, then `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server`
  - runtime `gcr.io/distroless/static-debian12:nonroot`, `ENV APP_ENV=production GOMEMLIMIT=400MiB`, `EXPOSE 8080`, `ENTRYPOINT ["/server"]`
- `.dockerignore`: `.env*`, `.git`, `docs`, `scripts`.

- [ ] **Step 1:** Implement (Mongo connect arrives in Task 4; until then `Ready` returns nil).
- [ ] **Step 2: Verify.**
  - `go run ./cmd/server`:
    - `curl -s localhost:8080/healthz` → `{"data":{"status":"ok"}}`
    - `curl -s -i localhost:8080/api/v1/nope` → 404 with `"code":"NOT_FOUND"` and an `X-Request-ID` header
    - `curl -s -X DELETE localhost:8080/healthz` → 405 `METHOD_NOT_ALLOWED`
    - `curl -s localhost:8080/debug/goroutines` → a number
  - Ctrl+C logs `shutdown complete`.
  - `JWT_SECRET=short go run ./cmd/server` exits 1 with a message naming `JWT_SECRET` and no secret values.
  - `docker build -f deploy/Dockerfile -t cric-backend .` succeeds.
- [ ] **Step 3: Commit** `feat: add config, http server, health checks and Dockerfile`

---

### Task 4: Mongo platform

**Files:** Create `internal/platform/mongox/{mongox.go,tx.go,index.go,ids.go}`. Modify `internal/app/app.go`.

**Interfaces (produces):**
- `mongox.Connect(ctx, uri string) (*mongo.Client, error)`: `maxPoolSize 20`, `minPoolSize 0`, `serverSelectionTimeout 5s`, `retryWrites true`, `appName cric-auction`, then ping.
- `mongox.WithTx(ctx, c *mongo.Client, fn func(ctx context.Context) error) error`: session `WithTransaction`, majority write concern; returns `fn`'s error unchanged.
- `mongox.IndexSpec{Collection string; Models []mongo.IndexModel}`; `mongox.EnsureIndexes(ctx, db, specs ...IndexSpec) error` (idempotent; logs each collection with its index count).
- `mongox.IsDuplicateKey(err) bool`.
- `mongox.ParseID(s, field string) (bson.ObjectID, error)`: invalid → `apperr.Validation{field:"is not a valid id"}`.
- `mongox.Now() time.Time`: UTC, ms truncated.
- `app.Build` connects (10 s timeout), logs `logx.URI("mongo", uri)` and the DB name, sets `Ready` to a 2 s ping, and runs `EnsureIndexes` for all modules' `Indexes()`.

- [ ] **Step 1:** Implement.
- [ ] **Step 2: Verify.**
  - `go run ./cmd/server`: startup log shows the masked URI (no password) and `auction-refactor`; `curl localhost:8080/readyz` → 200.
  - Temporarily set `MONGODB_URI` to a bad host in the shell: the server exits within ~10 s with a clear error, and no credentials appear in the output.
- [ ] **Step 3: Commit** `feat: add mongo platform helpers`

---

### Task 5: Mailer

**Files:** Create `internal/platform/mail/{mail.go,brevo.go,smtp.go,logmailer.go,otp_template.go}`.

**Interfaces (produces):**
- `mail.Message{To, Subject, HTML, Text string}`; `mail.Mailer interface{ Send(ctx, Message) error }`.
- `mail.NewBrevo(apiKey, from, fromName string, hc *http.Client) Mailer`:
  - `POST https://api.brevo.com/v3/smtp/email`, header `api-key`
  - body `{sender:{email,name}, to:[{email}], subject, htmlContent, textContent}`
  - non-2xx → `apperr.Upstream("email", fmt.Errorf("brevo status %d", code))`
- `mail.NewSMTP(host string, port int, user, pass, from, fromName string) Mailer`: port 465 uses implicit TLS, otherwise STARTTLS; dial deadline taken from the context.
- `mail.NewLog(l *zap.Logger) Mailer`: dev only. Logs message `"otp email"` with fields `to` (masked) and `text`. This is the only place an OTP appears in logs, and it exists only in development.
- `mail.FromConfig(cfg config.MailConfig, l *zap.Logger) (Mailer, error)`.
- `mail.OTPMessage(to, code string) Message`:
  - subject `"<code> is your Cric Auction code"`
  - text and HTML both say the code expires in 10 minutes
  - inline-styled HTML: background `#0b1622`, code digits `#f4e76a` in a monospace stack, red-ball emoji 🏏 in the header

- [ ] **Step 1:** Implement.
- [ ] **Step 2: Verify.** `go build ./... && go vet ./...`. Sending is exercised in Task 6 through the log mailer. Brevo is checked once a key exists: set `MAIL_PROVIDER=brevo` and repeat Task 6's OTP request; the email arrives.
- [ ] **Step 3: Commit** `feat: add brevo, smtp and dev log mailers`

---

### Task 6: Users and email-OTP auth

**Files:**
- Create: `pkg/money/money.go`, `pkg/cricket/role.go`
- Create: `internal/modules/user/{model,repo,service,handler,routes}.go`
- Create: `internal/modules/auth/{model,otp,tokens,sessions,service,handler,routes,middleware}.go`
- Create: `scripts/smoke/{lib.sh,auth.sh}`
- Modify: `internal/app/app.go`

**Interfaces (produces):**
- `pkg/money`:
  - `type Cr int64` (hundredths of a crore)
  - `MarshalJSON` writes `%d.%02d` with no float, e.g. `125` → `1.25`, `5` → `0.05`
  - `UnmarshalJSON` parses decimal text exactly: >2 decimals or negative → error `"must be in crore with at most 2 decimals"`
  - `money.ParseCr(s string) (Cr, error)`: same rules, accepts `"1.5"`, `"1.50"`, `"2"`
  - `money.Format(Cr) string` → `"₹1.25 Cr"`, `"₹0.05 Cr"`, `"₹120.00 Cr"`
  - BSON stores the plain int64
- `pkg/cricket`:
  - `type Role string`: `Batter="batter"`, `Bowler="bowler"`, `AllRounder="allrounder"`, `Keeper="keeper"`
  - `ParseRole(s) (Role, bool)`: case-insensitive, accepts `bat, batsman, batter, bowl, bowler, ar, all-rounder, allrounder, all rounder, wk, keeper, wicket-keeper, wicketkeeper, wicket keeper`
  - `(Role).SquadField()` → `"bat"|"bowl"|"ar"|"wk"`
- `user`:
  - `User{ID bson.ObjectID; Email, Name, Mobile, PhotoURL string; Profile Profile; Onboarded bool; CreatedAt, UpdatedAt}`
  - `Profile{Role, BattingHand, BattingOrder, BattingStyle, BowlingArm, BowlingType string}` with the enums from spec §5.1 (empty allowed)
  - `user.NormalizeEmail(s) (string, error)`: trim, lowercase, `net/mail.ParseAddress` (bare address only)
  - `(*Service).FindOrCreate(ctx, email) (User, bool, error)`: `FindOneAndUpdate` upsert with `$setOnInsert`
  - `(*Service).Get(ctx, id)`
  - `(*Service).UpdateProfile(ctx, id, UpdateInput) (User, error)`:
    - pointer fields; only non-nil fields are `$set`
    - `mobile` must match `^[0-9+ -]{7,16}$`
    - `photoUrl` must be https with host `CloudinaryHost`
    - `onboarded` becomes true once `name` and `profile.role` are both set
  - Routes: `GET /me`, `PATCH /me`
  - Indexes: `{email:1}` unique
- `auth`:
  - `tokens.Issuer` (secret, TTL 15 min, `now func() time.Time`):
    - `Issue(userID, sessionID) (string, time.Time, error)`
    - `Verify(token) (Claims, error)`: expired → `Unauthenticated("TOKEN_EXPIRED")`; any other failure → `Unauthenticated("UNAUTHENTICATED")`; only HS256 accepted
    - `Claims{UserID, SessionID bson.ObjectID}`
  - OTP:
    - 6 digits from `crypto/rand`; hash = HMAC-SHA256(OTPSecret, email+":"+code)
    - expiry 10 min; cooldown 45 s; max 5 sends per rolling hour; max 5 attempts; `hmac.Equal`
    - a successful verify deletes the doc
    - indexes `{email:1}` unique and `{expiresAt:1}` TTL 0
  - Sessions:
    - refresh token = 32 bytes `crypto/rand` base64url; stored as SHA-256 hex; 30 days
    - rotation revokes the old session and creates a new one
    - presenting a revoked token revokes all of that user's sessions → `UNAUTHENTICATED`
    - indexes `{tokenHash:1}` unique, `{userId:1}`, `{expiresAt:1}` TTL 0
  - `auth.SignInHook interface{ OnSignIn(ctx, userID bson.ObjectID, email string) error }` (set in Task 8; nil-safe; a hook error is logged and does not fail sign-in)
  - `(*Service).RequestOTP(ctx, email) error`: cooldown → `apperr.New(429, RATE_LIMITED, "Wait a few seconds before asking for another code.")`; mail failure → `Upstream`
  - `(*Service).Verify(ctx, email, code, ua, ip) (Result, error)`:
    - `Result{AccessToken, RefreshToken string; ExpiresAt time.Time; User user.User; IsNew bool}`
    - errors: `OTP_INVALID` 422 `"That code isn't right."`, `OTP_EXPIRED` 422 `"That code has expired. Ask for a new one."`, `OTP_TOO_MANY_ATTEMPTS` 429 `"Too many tries. Ask for a new code."`
  - `(*Service).Refresh(ctx, token, ua, ip) (Result, error)`; `(*Service).Logout(ctx, token) error`
  - `auth.RequireAuth(iss *tokens.Issuer) gin.HandlerFunc`: `Authorization: Bearer <t>`; sets `c.Set("userId", hex)` and the context value
  - `auth.UserID(c) bson.ObjectID`
  - Routes (public): `POST /auth/otp/request` → 202 `{"data":{"sent":true}}`; `POST /auth/otp/verify`; `POST /auth/refresh`; `POST /auth/logout` → 204
  - Logs: `otp requested` and `otp verified` with a masked email; never the code
- `scripts/smoke/lib.sh` as described in Functional Testing Approach; `auth.sh` runs the checks below.

- [ ] **Step 1:** Implement.
- [ ] **Step 2: Verify** with `scripts/smoke/auth.sh` against the running server:
  - `POST /auth/otp/request {"email":" Rishi.Test@Example.COM "}` → 202. An immediate repeat → 429 `RATE_LIMITED`.
  - Verify with a wrong code 5× → `OTP_INVALID` each time; the 6th try → 429 `OTP_TOO_MANY_ATTEMPTS`.
  - Wait 46 s, request again, verify with the logged code → 200 with `accessToken`, `refreshToken`, `isNew:true`, `user.email:"rishi.test@example.com"`. Verifying the same code again → `OTP_INVALID`.
  - Repeat with `rishi.test@example.com` → `isNew:false`, same `user.id`.
  - `GET /me` without a token → 401 `UNAUTHENTICATED`; with a token → 200.
  - `PATCH /me {"name":"Kabir","profile":{"role":"batter"}}` → `onboarded:true`. `PATCH /me {"mobile":"98765 43210"}` keeps the name. `PATCH /me {"photoUrl":"https://evil.test/x.png"}` → 422 `fields.photoUrl`. `PATCH /me {"bogus":1}` → 422 `fields.bogus:"unknown field"`.
  - `POST /auth/refresh` → new pair. Reusing the old refresh token → 401, and the new one is now also rejected.
  - Server log: no 6-digit code outside the `otp email` dev line; no `Bearer`, no refresh tokens; emails masked.
- [ ] **Step 3: Commit** `feat: add users and email OTP auth with rotating sessions`

---

### Task 7: Activity log

**Files:** Create `internal/modules/activity/{model.go,repo.go}`.

**Interfaces (produces):**
- `activity.Entry{ID, AuctionID, ActorID bson.ObjectID; ActorName string; Type string; Data bson.M; CreatedAt time.Time}`
- `(*Repo).Record(ctx, auctionID, actorID bson.ObjectID, typ string, data bson.M)`: best-effort; logs warn on failure; returns nothing. `ActorName` is filled at write time by the caller through `data["actorName"]`, avoiding a join on read.
- `(*Repo).Recent(ctx, auctionID, limit int) ([]Entry, error)`: limit clamped to 1..50, newest first.
- Indexes: `{auctionId:1, createdAt:-1}`; TTL 180 days on `createdAt`.
- Type constants: `auction.created, auction.updated, member.joined, member.invited, member.role_changed, member.removed, team.created, team.updated, team.deleted, player.created, player.updated, player.deleted, player.released, players.imported`.

- [ ] **Step 1:** Implement.
- [ ] **Step 2: Verify.** `go build ./...`. Behaviour is verified through the hub in Task 12.
- [ ] **Step 3: Commit** `feat: add workspace activity log`

---

### Task 8: Auctions and members

**Files:** Create `internal/modules/auction/{model,rules,code,repo,members_repo,service,members_service,handler,routes,middleware}.go`, `scripts/smoke/auction.sh`. Modify `internal/app/app.go` (the auction service becomes `auth.SignInHook`).

**Interfaces:**
- Consumes: `user.Service.Get`, `activity.Repo.Record`, `mongox.WithTx`.
- Consumer-declared (implemented in Tasks 9–10):
  - `TeamPurseSyncer{ SyncPurse(ctx, auctionID, purse money.Cr) error }`
  - `MemberPlayerEnsurer{ EnsureForMember(ctx, auctionID, u user.User) error }`
  - `Cascader{ DeleteByAuction(ctx, auctionID) error }`
  - `TeamChecker{ Exists(ctx, auctionID, teamID) (bool, error) }`
- Produces:
  - `Auction`: spec §5.1 fields plus `WentLiveAt *time.Time`
  - `Rules{Purse, BasePrice money.Cr; SquadMin, SquadMax, OverseasMax int; BidMode string; Increments []Increment; ReserveForMinSquad bool}`; `Increment{UpTo money.Cr /*0 = no limit*/; Step money.Cr}`
  - `DefaultRules()`: purse 12000 (₹120 Cr), base 20 (₹0.20 Cr), squad 18–25, overseas 8, bidMode `owners`, increments `[{100,5},{200,10},{500,20},{0,25}]`, reserve true
  - `ValidateRules(r) error` (every failing field reported):
    - purse ₹1–₹10,000 Cr; base > 0 and ≤ purse
    - squadMin 1..50; squadMax between squadMin and 50; overseasMax 0..squadMax
    - bidMode `owners|auctioneer|both`
    - increments ascending by `UpTo` with exactly one final `UpTo==0`, each step > 0
    - purse ≥ base × squadMin
  - `Member{ID, AuctionID bson.ObjectID; UserID *bson.ObjectID; Email string; Role Role; TeamID *bson.ObjectID; JoinedAt time.Time; InvitedBy bson.ObjectID}`; roles `admin|owner|viewer`
  - `GenerateCode(name string) string`:
    - initials of up to 3 alphanumeric words, uppercased; single word → first 3 letters; nothing usable → `AUC`
    - then `-` and 4 digits from `crypto/rand`
  - `(*Service).Create(ctx, userID, CreateInput{Name, ImageURL, Kind string; ScheduledAt *time.Time; Rules *Rules}) (Auction, error)`:
    - name 2–60 chars; kind `fantasy|local`; rules default when nil
    - transaction: insert auction (code retried up to 5× on duplicate) and admin member; record `auction.created`
  - `Get(ctx, auctionID)`
  - `Update(ctx, actorID, auctionID, UpdateInput{Version int64; Name, ImageURL *string; ScheduledAt *time.Time; Rules *Rules}) (Auction, error)`:
    - stale version → `CONFLICT`
    - any rules change after `WentLiveAt` → `RULES_LOCKED` 422 `"Rules are locked once the auction has gone live."`
    - purse change → `SyncPurse` in the same transaction
  - `Delete(ctx, actorID, auctionID) error`: only `status == draft`, else 409 `"Only draft auctions can be deleted."`; cascades in a transaction
  - `Join(ctx, userID, code) (Auction, Member, error)`:
    - code normalized (trim, upper); unknown → 404 `"No auction with that code."`
    - idempotent through the unique `{auctionId,userId}` index (duplicate key → re-read)
    - new member role viewer; `kind == local` → `EnsureForMember`
    - `member.joined` recorded only on first join
  - `ListMine(ctx, userID) ([]MyAuction, error)`: members by `{userId:1, joinedAt:-1}`, then one `$in` on auctions with a projection. `MyAuction{ID, Name, ImageURL, Code, Kind, Status, ScheduledAt, Counts, Role, TeamID}`.
  - `OnSignIn(ctx, userID, email)`: sets `userId` on pending invites with that email
  - `MembersService`:
    - `List(ctx, auctionID) ([]MemberView, error)`: adds `Name, PhotoURL, TeamName`; users and teams fetched with one `$in` each
    - `Invite(ctx, actorID, auctionID, InviteInput{Email string; Role Role; TeamID *string}) (Member, error)`: an existing user's id is set immediately; existing member → 409 `ALREADY_EXISTS`; owner requires a valid `teamId`
    - `Update(ctx, actorID, auctionID, memberID, UpdateMemberInput{Role *Role; TeamID *string})`: switching away from owner clears `teamId`
    - `Remove(ctx, actorID, auctionID, memberID)`
    - last-admin guard on demote and remove → 422 `LAST_ADMIN` `"An auction needs at least one admin."`
  - Middleware:
    - `RequireMember(reader) gin.HandlerFunc`: parses `:auctionId`, loads the member; not a member → 404 `NOT_FOUND` "Auction not found."
    - `RequireRole(roles ...Role)` → 403
    - `CurrentMember(c) Member`
  - `(*Module).Scoped(api *gin.RouterGroup) *gin.RouterGroup` returns `/auctions/:auctionId` with auth and membership applied, for later modules to mount on
  - Routes: `POST /auctions`, `POST /auctions/join`, `GET /me/auctions`; scoped `GET ""`, `PATCH ""` admin, `DELETE ""` admin, `GET /members`, `POST /members` admin, `PATCH /members/:memberId` admin, `DELETE /members/:memberId` admin
  - Indexes: `auctions {code:1}` unique; members per spec §5.1

- [ ] **Step 1:** Implement.
- [ ] **Step 2: Verify** with `scripts/smoke/auction.sh` (users A = admin, B, C, D signed in through `login`):
  - A creates "Weekend Premier League" → 201; code matches `^WPL-\d{4}$`; rules equal the defaults with `purse:120`, `basePrice:0.2`.
  - Create with `rules.purse:1` and `basePrice:0.2`, `squadMin:18` → 422 with `fields.purse`. `rules.basePrice:0.123` → 422 `fields["rules.basePrice"]` "at most 2 decimals".
  - B joins with a lowercase code and spaces → 200 role viewer. B joins twice in parallel (`&` + `wait`) → both 200, same member id; `GET /members` shows B once.
  - A local auction: C joins → `GET /players` (after Task 10) shows exactly one player linked to C. Recheck after Task 10.
  - D (outsider) `GET /auctions/:id` → 404. B `PATCH` → 403.
  - A and a second admin both `PATCH` with the same `version` → the first gets 200, the second 409 `CONFLICT`.
  - A demotes self while the only admin → 422 `LAST_ADMIN`. After promoting B to admin, A's demotion succeeds.
  - A invites `new@x.test` as viewer; `new@x.test` signs in → `GET /me/auctions` lists it.
  - Set `wentLiveAt` directly in Mongo (shell one-liner in the script) → `PATCH rules` → 422 `RULES_LOCKED`.
  - A deletes a draft auction → 204, and its members are gone.
- [ ] **Step 3: Commit** `feat: add auctions, members and role middleware`

---

### Task 9: Teams

**Files:** Create `internal/modules/team/{model,repo,service,handler,routes}.go`, `scripts/smoke/team.sh`.

**Interfaces:**
- Consumes: `AuctionReader{ Get(ctx, id) (auction.Auction, error) }`, `auction.Module.Scoped`, `auction.RequireRole`, `activity.Repo`, `SquadReader{ ListByTeam(ctx, auctionID, teamID) ([]PlayerSummary, error) }` (Task 10).
- Produces:
  - `Team{ID, AuctionID; Name, ShortCode, Color, LogoURL string; Purse Purse{Total, Spent money.Cr}; Squad Squad{Count, Overseas, Bat, Bowl, AR, WK int}; Version int64; timestamps}`. JSON includes `purse.left`.
  - `team.SquadInc(role cricket.Role, overseas bool, sign int) bson.M` → `$inc` doc for `squad.count`, `squad.<field>`, and `squad.overseas` when overseas.
  - Service:
    - `Create(ctx, actorID, auctionID, CreateInput{Name, ShortCode, Color, LogoURL string}) (Team, error)`:
      - name 2–40; `ShortCode` 2–3 uppercase letters/digits, derived from initials when empty (`"Thunder XI"` → `TX`)
      - `Color` `^#[0-9a-fA-F]{6}$`, default picked from a fixed 8-colour Floodlights palette by team count
      - `Purse.Total` = auction purse
      - duplicates → 409 `ALREADY_EXISTS` with `fields.name` or `fields.shortCode`
    - `List(ctx, auctionID)`: sorted by name
    - `Get(ctx, auctionID, teamID) (TeamDetail, error)`: `TeamDetail{Team; Owners []OwnerView; Players []PlayerSummary}`
    - `Update(ctx, actorID, auctionID, teamID, UpdateInput{Version; Name, ShortCode, Color, LogoURL *string})`
    - `Delete(ctx, actorID, auctionID, teamID)`: `squad.count > 0` → 409 `TEAM_HAS_PLAYERS` `"Release this team's players before deleting it."`; in a transaction, owner members of the team become viewers with `teamId` cleared
    - `SyncPurse`, `DeleteByAuction`, `Exists`: implement the auction interfaces
  - Routes (scoped): `GET /teams`, `GET /teams/:teamId`, `POST /teams` admin, `PATCH /teams/:teamId` admin, `DELETE /teams/:teamId` admin
  - Indexes: `{auctionId,name}` unique, `{auctionId,shortCode}` unique

- [ ] **Step 1:** Implement.
- [ ] **Step 2: Verify** with `scripts/smoke/team.sh`:
  - Create "Thunder XI" → `shortCode:"TX"`, `purse.total:120`, `purse.left:120`. Same name again → 409 `ALREADY_EXISTS fields.name`.
  - Viewer `POST /teams` → 403.
  - Update with a stale version → 409.
  - Invite B as owner of the team → OK. Delete the team → 204, and B is now a viewer with no team.
  - Change the auction purse to 100 → `GET /teams` shows `purse.total:100`.
  - Seed `squad.count:1` in Mongo → `DELETE` → 409 `TEAM_HAS_PLAYERS`.
- [ ] **Step 3: Commit** `feat: add teams with purse and squad counters`

---

### Task 10: Players

**Files:** Create `internal/modules/player/{model,repo,service,handler,routes}.go`, `scripts/smoke/player.sh`. Modify `internal/app/app.go` (player service is team's `SquadReader` and auction's `MemberPlayerEnsurer` and `Cascader`).

**Interfaces (produces):**
- `Player`: spec §5.1 fields, money as `money.Cr`, stored `nameLower`, `Sale *Sale{TeamID, LotID bson.ObjectID; Price money.Cr; SoldAt time.Time}`. Statuses: `upcoming, onBlock, sold, unsold`.
- Service:
  - `Create(ctx, actorID, auctionID, Input) (Player, error)`:
    - `Input{Name, Role, Country string; Overseas bool; BasePrice *money.Cr; Set, RealTeam, BattingStyle, BowlingStyle, CricbuzzName, PhotoURL string; Stats Stats{Matches, Runs, Wickets int; StrikeRate float64}}`
    - base price defaults from the rules; number = max+1, retried on duplicate key
    - `$inc counts.players`
  - `List(ctx, auctionID, Filter{Status, Role, Set string; TeamID *bson.ObjectID; Q string; After, Limit int}) ([]Player, string, error)`:
    - sorted by `number`; `Limit` default 50, max 100; `next` = last number when the page is full
    - `Q` lowercased, `regexp.QuoteMeta`, prefix match on `nameLower`
  - `Get`
  - `Update(ctx, actorID, auctionID, playerID, Patch)`: pointer fields plus `Version`; sold players cannot change `basePrice`, `role`, `overseas` (422 on the field)
  - `Delete`: sold → 409 `"Release this player before deleting."`; `$inc counts.players -1`
  - `Release(ctx, actorID, auctionID, playerID) (Player, error)`:
    - transaction: player `sold → upcoming`, `$unset sale`
    - team `$inc` of `purse.spent -price` plus `SquadInc(role, overseas, -1)`
    - auction `$inc counts.sold -1`
    - not sold → 409
  - `ListByTeam`, `EnsureForMember` (upsert on `{auctionId,userId}`; name and styles from the profile; role defaults to batter), `DeleteByAuction`
- Routes (scoped): `GET /players` (query `status, role, set, teamId, q, after, limit`), `GET /players/:playerId`, `POST /players` admin, `PATCH /players/:playerId` admin, `DELETE /players/:playerId` admin, `POST /players/:playerId/release` admin.
- Indexes: `{auctionId,number}` unique; `{auctionId,status,number}`; `{auctionId,"sale.teamId"}`; `{auctionId,userId}` unique partial (`userId` exists); `{auctionId,nameLower}`.

- [ ] **Step 1:** Implement.
- [ ] **Step 2: Verify** with `scripts/smoke/player.sh`:
  - Create 3 → numbers 1, 2, 3. 5 parallel creates → 5 distinct numbers. No `basePrice` → `0.2`. `basePrice:1.255` → 422.
  - Seed 120 players in a loop:
    - `?limit=50` → `next:"50"`; `?after=50&limit=50` → numbers 51–100
    - `?q=kab` matches "Kabir Rao" but not "Akab"; `?q=a.*` → only literal prefix matches
  - Update with a stale version → 409.
  - Seed a sold player (price 2.6) and team (`purse.spent` 2.6, `squad.count` 1) in Mongo:
    - `DELETE` → 409
    - `release` → player `upcoming` with no `sale`; team `purse.left` back to full, `squad.count` 0
  - Local auction: user C's join created exactly one player (re-run join → still one).
  - `GET /teams/:teamId` shows the squad players.
- [ ] **Step 3: Commit** `feat: add players with cursor listing and release`

---

### Task 11: Excel import and template

**Files:** Create `internal/modules/player/import.go`, `scripts/smoke/import.sh`, `scripts/smoke/fixtures/make_sheets.go` (a `//go:build ignore` program that writes the test `.xlsx` files with excelize). Modify `internal/modules/player/{handler,routes}.go`.

**Interfaces (produces):**
- `player.ParseSheet(r io.Reader, defaultBase money.Cr) ([]Input, []RowError, error)`:
  - `RowError{Row int; Field, Message string}`
  - first sheet; header = first non-empty row, matched case-insensitively ignoring spaces and punctuation
  - blank rows skipped; >1000 data rows → 422 `IMPORT_INVALID` "Max 1000 players per file."
  - streams with `Rows()` and closes it
- Columns (`*` = required):

  | Header | Field |
  |---|---|
  | `Name*` (aliases `Player`, `Player name`) | name |
  | `Role*` | role (`cricket.ParseRole`) |
  | `Country` | country |
  | `Overseas` (`Y/Yes/True/1`) | overseas |
  | `Base price (Cr)` (aliases `Base`, `Base price`) | basePrice |
  | `Set` | set |
  | `Real team` | realTeam |
  | `Batting style` | battingStyle |
  | `Bowling style` | bowlingStyle |
  | `Matches` | stats.matches |
  | `Runs` | stats.runs |
  | `Strike rate` | stats.strikeRate |
  | `Wickets` | stats.wickets |
  | `Cricbuzz name` | cricbuzzName |
  | `Photo URL` | photoUrl |

- Price cell: accepts `"2"`, `"1.5"`, `"₹1.5 Cr"`, `"1.5cr"`; empty → `defaultBase`; ≤ 0, more than 2 decimals or unparsable → row error `basePrice`.
- Integer cells accept thousands separators (`"1,206"`).
- Duplicate names in the file (case-insensitive) → row error on the later row: `"duplicate in file"`.
- `(*Service).Import(ctx, actorID, auctionID, r, dryRun bool) (ImportResult{Valid, Invalid, Inserted int; Errors []RowError}, error)`:
  - names already in the auction → `"already exists"`
  - inserts nothing when there are errors or on dry run
  - otherwise `InsertMany` in batches of 500 with sequential numbers; `$inc counts.players`; records `players.imported {count}`
- `player.Template() ([]byte, error)`: bold header, 2 example rows, set column widths.
- Routes (admin):
  - `POST /players/import?dryRun=true|false`: multipart `file`, `.xlsx` only (extension and `PK\x03\x04` signature), 2 MiB limit on this route
  - `GET /players/import/template`: `Content-Disposition: attachment; filename="cric-auction-players.xlsx"`, `Cache-Control: private, max-age=86400`

- [ ] **Step 1:** Implement.
- [ ] **Step 2: Verify** with `scripts/smoke/import.sh` (run `go run scripts/smoke/fixtures/make_sheets.go` first):
  - Download the template, re-upload it with `dryRun=true` → `valid:2, inserted:0`; with `dryRun=false` → `inserted:2`.
  - `messy.xlsx` (headers `player name`/`ROLE`/`Base Price (Cr)`, a blank row, `"1,206"` runs, `"₹1.5 Cr"` price, role `WK`) → all rows valid.
  - `bad.xlsx` (duplicate name, price `abc`, role `spinner`, 1 valid row) → `inserted:0` and 3 errors with correct row numbers and fields.
  - `big.xlsx` (1001 rows) → 422 `IMPORT_INVALID`. `x.csv` → 422 `fields.file`. A 3 MiB file → 413.
- [ ] **Step 3: Commit** `feat: add excel player import and template`

---

### Task 12: Workspace hub endpoint

**Files:** Create `internal/modules/workspace/{service,handler,routes}.go`, `scripts/smoke/hub.sh`.

**Interfaces:**
- Consumes (consumer-declared): `Auctions{Get}`, `Teams{List}`, `Members{List}`, `Activity{Recent}`.
- Produces `GET /auctions/:auctionId/hub` (member):
  - `Hub{Auction; Readiness []Check; Teams []TeamPurse; Activity []activity.Entry /*10*/}`
  - `Check{Key, Label string; Done bool; Detail, Action string}`
  - `TeamPurse{ID, Name, ShortCode, Color string; Total, Spent, Left money.Cr; SquadCount, Owners int}`
- Readiness:

  | Key | Done when |
  |---|---|
  | `players` | `counts.players ≥ teams × squadMin`; detail `"140 players · 44 overseas"` |
  | `teams` | `≥ 2` |
  | `owners` | every team has ≥ 1 owner; included only when bidMode ≠ `auctioneer` |
  | `rules` | always done; detail `"Owners bid live · ₹120 Cr purse"` |
  | `schedule` | `scheduledAt` set |

- The four reads run concurrently with `errgroup.WithContext`; all goroutines finish before returning.

- [ ] **Step 1:** Implement.
- [ ] **Step 2: Verify** with `scripts/smoke/hub.sh`:
  - New auction → `players` and `teams` not done, `rules` done.
  - Add 2 teams and import players ≥ 2 × squadMin → both done.
  - Switch bidMode to `auctioneer` → no `owners` check.
  - `activity` lists the latest actions, newest first, with actor names.
  - `/debug/goroutines` is the same before and after 50 hub calls.
- [ ] **Step 3: Commit** `feat: add workspace hub endpoint`

---

### Task 13: Authorization sweep and deploy files

**Files:** Create `scripts/smoke/authz.sh`, `deploy/render.yaml`, `deploy/KOYEB.md`. Modify `README.md` (run, env, smoke scripts, deploy).

- [ ] **Step 1:** Write `authz.sh`. It seeds one auction with an admin, an owner (with a team), a viewer and an outsider, then calls every scoped route from Tasks 8–12 as each role, plus with no token. Expected:
  - outsider → 404
  - viewer and owner → 403 on admin routes, 2xx on reads
  - admin → 2xx
  - no token → 401

  It prints a table and exits non-zero on any mismatch.
- [ ] **Step 2:** Write the deploy files.
  - `render.yaml`: `services: - type: web, name: cric-auction-api, runtime: docker, dockerfilePath: ./deploy/Dockerfile, plan: free, healthCheckPath: /healthz`, and every env key with `sync: false`.
  - `KOYEB.md`: Dockerfile builder, port 8080, health check `/healthz`, env list, and a note that the free instance sleeps after 1 h idle.
  - README run section: `go run ./cmd/server`.
- [ ] **Step 3: Verify.**
  - Run every smoke script in order: all pass.
  - `docker build -f deploy/Dockerfile -t cric-backend . && docker run --env-file .env -e APP_ENV=production -e MAIL_PROVIDER=smtp -p 8080:8080 cric-backend`; then `curl localhost:8080/healthz` and `/readyz` → 200.
  - `docker stop` (SIGTERM) → logs `shutdown complete` within 10 s.
  - Image size < 30 MB.
- [ ] **Step 4: Commit** `chore: add authorization sweep and deploy guides`
