# Backend Core Implementation Plan (Plan 1 of 5)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A deployable Go service with email-OTP auth, auctions with role-based members, teams, players with Excel import, and the workspace hub endpoint, all behind one error envelope, structured logging and graceful shutdown.

**Architecture:** Modular monolith. `cmd/server` wires config, logger, Mongo and modules into a Gin router. Each module under `internal/modules/<name>` has `model.go`, `repo.go`, `service.go`, `handler.go`, `routes.go`. Handlers return errors; one adapter writes the envelope. Cross-module needs are small interfaces declared by the consumer.

**Tech Stack:** Go 1.27, Gin v1, MongoDB Go driver v2 (`go.mongodb.org/mongo-driver/v2`), `log/slog`, `github.com/golang-jwt/jwt/v5`, `golang.org/x/time/rate`, `golang.org/x/sync/errgroup`, `github.com/xuri/excelize/v2`, `github.com/go-playground/validator/v10` (via Gin), `go.uber.org/goleak`, `github.com/stretchr/testify`.

**Spec:** `docs/superpowers/specs/2026-11-16-cric-auction-rewrite-design.md`

**Plan sequence:** 1 Backend core (this) → 2 Live room → 3 Season → 4 Frontend foundation → 5 Frontend live and season. Later plans are written after the previous one ships.

## Global Constraints

- Module path `github.com/rishishah1102/Cricket-Auction-Backend`; Go `1.27`.
- All routes under `/api/v1` except `/healthz` and `/readyz`.
- Success: `{"data": ...}`; lists: `{"data": [...], "next": "<cursor>"|null}`; error: `{"error":{"code","message","fields"?},"requestId"}`.
- Money is `int64` lakhs (`money.Lakhs`); ₹1 Cr = 100. No floats for money anywhere.
- Every collection has `createdAt`, `updatedAt` (UTC). Auctions, teams, players carry `version int64`; updates require the client's `version` and return `CONFLICT` (409) on mismatch.
- Every Mongo read uses a projection or a typed struct with only needed fields; every query is backed by an index declared in that module's `Indexes()`.
- Every outbound call takes a context with timeout: Mongo ops 5 s, mail 10 s.
- Logs: `log/slog` JSON to stdout; emails masked with `logx.MaskEmail`; never log tokens, OTP codes or `Authorization`.
- JSON request decoding rejects unknown fields; body limit 1 MiB (import 2 MiB).
- No goroutine started without an owner that stops it via `context.Context`; packages that start goroutines have `goleak.VerifyTestMain`.
- Integration tests use `testutil.MongoDB(t)`, which skips when `TEST_MONGODB_URI` is unset.
- Every commit ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Must run unchanged on Koyeb and Render: listen on `$PORT`, health `/healthz`, handle SIGTERM, mail over HTTPS by default (Render blocks SMTP).

## Review Focus

1. **Two admins edit the same auction/team/player at once:** the second save gets 409 `CONFLICT` and nothing is silently overwritten. Tests in Tasks 9, 10, 11.
2. **Email variants** (`" Rishi@Gmail.COM "`, `"rishi@gmail.com"`): same user, same OTP record, same session owner. Tests in Task 7.
3. **Messy Excel:** blank rows, header case/spacing differences, numbers stored as text, `₹`/`L` suffixes in price, duplicate names, more than 1000 rows. Blank rows are skipped, the rest get per-row errors, and nothing is written on `dryRun`. Tests in Task 12.
4. **Double-tap join / repeated join:** returns the same membership (200) and never creates a second member or a second linked player. Tests in Task 9.
5. **Removing or demoting the last admin:** rejected with `LAST_ADMIN` (422). Tests in Task 9.

---

## File Structure

```
cmd/server/main.go                          wiring + graceful shutdown
internal/config/config.go                   Config, Load(getenv)
internal/apperr/apperr.go                   Error type, constructors, codes
internal/http/respond/respond.go            OK, Created, List, Error writers
internal/http/handler.go                    H adapter: func(*gin.Context) error → gin.HandlerFunc
internal/http/bind.go                       BindJSON (strict, validation → fields)
internal/http/server.go                     NewServer(cfg, handler) *http.Server with timeouts
internal/http/router.go                     NewRouter(deps) *gin.Engine (route table)
internal/http/middleware/{requestid,logger,recover,cors,bodylimit,ratelimit}.go
internal/platform/logx/logx.go              New, MaskEmail, From/With context
internal/platform/mongox/{mongox,tx,index,ids}.go
internal/platform/ratelimit/ratelimit.go    keyed token buckets + janitor
internal/platform/mail/{mail,brevo,smtp,logmailer,otp_template}.go
internal/testutil/mongo.go                  MongoDB(t) test database
pkg/money/money.go                          Lakhs, Format
pkg/cricket/role.go                         Role enum, SquadField
internal/modules/auth/{model,otp,tokens,sessions,service,handler,routes,middleware}.go
internal/modules/user/{model,repo,service,handler,routes}.go
internal/modules/auction/{model,repo,members_repo,service,members_service,code,handler,routes,middleware}.go
internal/modules/team/{model,repo,service,handler,routes}.go
internal/modules/player/{model,repo,service,import,handler,routes}.go
internal/modules/activity/{model,repo}.go
internal/modules/workspace/{service,handler,routes}.go
internal/http/authz_test.go                 route × role matrix
deploy/{Dockerfile,render.yaml,KOYEB.md}
Makefile, .env.example (update), README.md (update)
```

---

### Task 1: Error model and response envelope

**Files:**
- Create: `internal/apperr/apperr.go`, `internal/http/respond/respond.go`, `internal/http/handler.go`, `internal/http/bind.go`
- Test: `internal/apperr/apperr_test.go`, `internal/http/respond/respond_test.go`, `internal/http/bind_test.go`

**Interfaces:**
- Produces:
  - `apperr.Error{Code string; Status int; Message string; Fields map[string]string; Cause error}` with `Error() string`, `Unwrap() error`
  - Constructors: `apperr.New(status int, code, msg string) *Error`, `(*Error).WithCause(error) *Error`, `(*Error).WithFields(map[string]string) *Error`
  - Helpers: `Validation(fields map[string]string)`, `NotFound(what string)`, `Forbidden()`, `Unauthenticated(code string)`, `Conflict()`, `RateLimited()`, `Internal(cause error)`, `Upstream(service string, cause error)`
  - Code constants: all codes listed in spec §6.1, plus `LAST_ADMIN` and `ALREADY_EXISTS`
  - `apperr.As(err error) *Error`: unwraps to `*Error`, otherwise wraps as `Internal(err)`
  - Response writers:
    - `respond.OK(c *gin.Context, data any)` (200)
    - `respond.Created(c, data)` (201)
    - `respond.List(c, data any, next string)` (empty `next` → `null`; nil slice → `[]`)
    - `respond.NoContent(c)`
    - `respond.Error(c, err error)`: writes the envelope with `requestId` from `c.GetString("requestId")`, records `err` with `c.Error(err)` for the logger
  - `httpx.HandlerFunc func(c *gin.Context) error`; `httpx.H(fn HandlerFunc) gin.HandlerFunc` (package name `httpx` for `internal/http`)
  - `httpx.BindJSON(c *gin.Context, dst any) error`: strict decode (unknown fields rejected), validator errors become `VALIDATION_FAILED` with fields keyed by JSON name and messages like `"is required"`, `"must be at most 100"`. Malformed JSON → `VALIDATION_FAILED` with `fields{"body":"invalid JSON"}`.

- [ ] **Step 1: Write failing tests**

```go
func TestAsWrapsUnknown(t *testing.T) {
    e := apperr.As(errors.New("boom"))
    require.Equal(t, 500, e.Status); require.Equal(t, apperr.CodeInternal, e.Code)
    require.Equal(t, "Something went wrong. Please try again.", e.Message)
}
func TestAsUnwrapsWrapped(t *testing.T) {
    inner := apperr.NotFound("team")
    e := apperr.As(fmt.Errorf("svc: %w", inner))
    require.Equal(t, 404, e.Status); require.Equal(t, "Team not found.", e.Message)
}
func TestErrorEnvelope(t *testing.T) { // respond_test.go
    // gin test context with requestId "req-1"; respond.Error(c, apperr.Validation(map[string]string{"name":"is required"}))
    // body == {"error":{"code":"VALIDATION_FAILED","message":"Some fields need fixing.","fields":{"name":"is required"}},"requestId":"req-1"}, status 422
}
func TestInternalHidesCause(t *testing.T) { // body message generic, no "db down" substring
}
func TestListNilIsEmptyArray(t *testing.T) { // respond.List(c, []int(nil), "") → {"data":[],"next":null}
}
func TestBindJSONRejectsUnknownField(t *testing.T) { // {"name":"x","extra":1} → VALIDATION_FAILED fields{"extra":"unknown field"}
}
func TestBindJSONFieldNames(t *testing.T) { // struct{ TeamName string `json:"teamName" binding:"required,max=40"` } with {} → fields{"teamName":"is required"}
}
```

- [ ] **Step 2: Run** `go test ./internal/apperr/... ./internal/http/...`. Expected: FAIL (undefined).
- [ ] **Step 3: Implement.** Register `validator.RegisterTagNameFunc` returning the `json` tag name. Message map covers tags `required, min, max, len, oneof, email, gte, lte, url, hexadecimal`; anything else gives `"is invalid"`.
- [ ] **Step 4: Run** the same command. Expected: PASS.
- [ ] **Step 5: Commit** `feat: add error model and response envelope`

---

### Task 2: Logging and core middleware

**Files:**
- Create: `internal/platform/logx/logx.go`, `internal/http/middleware/{requestid,logger,recover,cors,bodylimit}.go`
- Test: `internal/platform/logx/logx_test.go`, `internal/http/middleware/middleware_test.go`

**Interfaces:**
- Consumes: `respond.Error`, `apperr`
- Produces:
  - `logx.New(level string, w io.Writer) *slog.Logger` (JSON handler; level `debug|info|warn|error`, default info)
  - `logx.MaskEmail(email string) string` → `"r***@gmail.com"`; `""` → `""`; no `@` → `"***"`
  - `logx.With(ctx, *slog.Logger) context.Context`; `logx.From(ctx) *slog.Logger` (falls back to `slog.Default()`)
  - `middleware.RequestID()`: reads `X-Request-ID` if it matches `^[A-Za-z0-9._-]{1,64}$`, else generates 16 random bytes in hex; sets `c.Set("requestId")`, response header, and a request-scoped logger with `requestId` into the request context
  - `middleware.Logger(l *slog.Logger)`: one line per request with `method, route (c.FullPath()), status, durationMs, bytes, userId (c.GetString("userId"))`; level error for ≥500 (includes `c.Errors.Last()` as `err`), warn for 4xx, info otherwise; skips `/healthz`
  - `middleware.Recover(l)`: logs panic value and `debug.Stack()`, then `respond.Error(c, apperr.Internal(...))`
  - `middleware.CORS(origins []string)`: exact-match allow-list; handles preflight with 204; allows headers `Authorization, Content-Type, X-Request-ID`; exposes `X-Request-ID`; max-age 600
  - `middleware.BodyLimit(n int64)`: wraps `http.MaxBytesReader`

- [ ] **Step 1: Write failing tests**

```go
func TestMaskEmail(t *testing.T) {
    require.Equal(t, "r***@gmail.com", logx.MaskEmail("rishi@gmail.com"))
    require.Equal(t, "***", logx.MaskEmail("nope")); require.Equal(t, "", logx.MaskEmail(""))
}
func TestRequestIDGeneratedAndEchoed(t *testing.T)   // no header → 32-hex id in response header
func TestRequestIDRejectsBadInput(t *testing.T)      // header "a b<script>" → replaced with generated id
func TestRecoverReturnsEnvelope(t *testing.T)        // handler panics → 500 INTERNAL envelope, log contains "panic"
func TestCORSAllowsListedOrigin(t *testing.T)        // Origin http://localhost:5173 → ACAO echoed
func TestCORSBlocksUnlisted(t *testing.T)            // Origin https://evil.test → no ACAO header
func TestLoggerNeverLogsAuthorization(t *testing.T)  // request with Authorization: Bearer xyz → log output has no "xyz"
```

- [ ] **Step 2: Run** `go test ./internal/platform/logx/... ./internal/http/middleware/...`. Expected: FAIL.
- [ ] **Step 3: Implement** as specified.
- [ ] **Step 4: Run.** Expected: PASS.
- [ ] **Step 5: Commit** `feat: add logging and core middleware`

---

### Task 3: Config, server, health endpoints, entry point, Docker

**Files:**
- Create: `internal/config/config.go`, `internal/http/server.go`, `internal/http/router.go`, `cmd/server/main.go`, `deploy/Dockerfile`, `Makefile`
- Modify: `.env.example` (replace with the spec §12 variable list), `.gitignore` (keep)
- Remove: all `.gitkeep` files in folders this plan fills
- Test: `internal/config/config_test.go`, `internal/http/server_test.go`

**Interfaces:**
- Produces:
  - `config.Config{Port string; Env string; LogLevel string; CORSOrigins []string; TrustProxy bool; MongoURI, DBName string; JWTSecret, OTPSecret []byte; Mail MailConfig; LiveKit LiveKitConfig; Cricbuzz CricbuzzConfig; CloudinaryHost string}`
  - `config.MailConfig{Provider string /*brevo|smtp|log*/; BrevoAPIKey, From, FromName, SMTPHost string; SMTPPort int; SMTPUser, SMTPPass string}`
  - `config.Load(getenv func(string) string) (Config, error)`: collects ALL problems into one error listing variable names (never values)
  - `(Config).IsDev() bool`
  - `httpx.NewServer(addr string, h http.Handler) *http.Server`: `ReadHeaderTimeout 5s, ReadTimeout 15s, WriteTimeout 30s, IdleTimeout 120s, MaxHeaderBytes 16 KiB`
  - `httpx.Deps{Log *slog.Logger; Cfg config.Config; Ready func(ctx) error; Modules []RouteRegistrar}`
  - `httpx.RouteRegistrar interface{ Register(api *gin.RouterGroup) }`
  - `httpx.NewRouter(d Deps) *gin.Engine`:
    - gin in release mode, middleware order RequestID → Recover → Logger → CORS → BodyLimit(1 MiB)
    - `GET /healthz` → 200 `{"data":{"status":"ok"}}`
    - `GET /readyz` → 200, or 503 `UPSTREAM_UNAVAILABLE`
    - `NoRoute` → 404 `NOT_FOUND` envelope; `NoMethod` → 405 `METHOD_NOT_ALLOWED` envelope
- Values pinned:
  - defaults: `PORT=8080`, `APP_ENV=production`, `LOG_LEVEL=info`, `MAIL_PROVIDER=brevo`
  - `JWT_SECRET` and `OTP_SECRET` must each be ≥ 32 bytes
  - `MAIL_PROVIDER=log` allowed only when `APP_ENV=development`
- `main.go` sequence:
  1. `signal.NotifyContext(ctx, SIGINT, SIGTERM)`
  2. Load config; exit 1 with the error on failure
  3. Logger
  4. Mongo connect (Task 4) with 10 s timeout
  5. Build modules
  6. `ListenAndServe` in a goroutine; wait for ctx done or a server error
  7. `Shutdown(10s)`
  8. Mongo disconnect
  9. Log `"shutdown complete"`
- `deploy/Dockerfile`:
  - builder `golang:1.27`, `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server`
  - runtime `gcr.io/distroless/static-debian12:nonroot`, `ENV GOMEMLIMIT=400MiB`, `EXPOSE 8080`, `ENTRYPOINT ["/server"]`
- `Makefile` targets: `run`, `test` (`go test -race ./...`), `lint` (`go vet ./... && staticcheck ./...`), `build`, `docker`.

- [ ] **Step 1: Write failing tests**

```go
func TestLoadReportsAllMissing(t *testing.T) {
    _, err := config.Load(func(string) string { return "" })
    for _, k := range []string{"MONGODB_URI","DATABASE_NAME","JWT_SECRET","OTP_SECRET","BREVO_API_KEY","MAIL_FROM"} {
        require.Contains(t, err.Error(), k)
    }
}
func TestLoadRejectsShortSecret(t *testing.T)        // JWT_SECRET "short" → error mentions "JWT_SECRET must be at least 32 bytes"
func TestLogMailerOnlyInDev(t *testing.T)            // MAIL_PROVIDER=log + APP_ENV=production → error
func TestLoadSplitsCORS(t *testing.T)                // "http://a.test, http://b.test" → 2 trimmed origins
func TestHealthz(t *testing.T)                       // router GET /healthz → 200 {"data":{"status":"ok"}}
func TestReadyzDown(t *testing.T)                    // Ready returns error → 503 UPSTREAM_UNAVAILABLE
func TestUnknownRoute(t *testing.T)                  // GET /api/v1/nope → 404 NOT_FOUND envelope
```

- [ ] **Step 2: Run** `go test ./internal/config/... ./internal/http/...`. Expected: FAIL.
- [ ] **Step 3: Implement** config, server, router, main (Mongo wiring stubbed until Task 4 by a `Ready` that returns nil), Dockerfile, Makefile.
- [ ] **Step 4: Run** tests (PASS) and `docker build -f deploy/Dockerfile -t cric-backend .` (succeeds).
- [ ] **Step 5: Commit** `feat: add config, http server, health checks and Dockerfile`

---

### Task 4: Mongo platform and test helper

**Files:**
- Create: `internal/platform/mongox/{mongox.go,tx.go,index.go,ids.go}`, `internal/testutil/mongo.go`
- Modify: `cmd/server/main.go` (real connect, `Ready` = ping with 2 s timeout, disconnect on shutdown, `EnsureIndexes` at startup)
- Test: `internal/platform/mongox/mongox_test.go`

**Interfaces:**
- Produces:
  - `mongox.Connect(ctx context.Context, uri string) (*mongo.Client, error)`: `maxPoolSize 20`, `minPoolSize 0`, `serverSelectionTimeout 5s`, `retryWrites true`, then pings
  - `mongox.WithTx(ctx context.Context, c *mongo.Client, fn func(ctx context.Context) error) error`: session `WithTransaction`, majority write concern; returns `fn`'s error unchanged (so `apperr` survives)
  - `mongox.IndexSpec{Collection string; Models []mongo.IndexModel}`; `mongox.EnsureIndexes(ctx, db *mongo.Database, specs ...IndexSpec) error`
  - `mongox.IsDuplicateKey(err error) bool`
  - `mongox.ParseID(s, field string) (bson.ObjectID, error)`: invalid → `apperr.Validation{field: "is not a valid id"}`
  - `mongox.Now() time.Time`: UTC truncated to milliseconds
  - `testutil.MongoDB(t *testing.T) (*mongo.Client, *mongo.Database)`: skips when `TEST_MONGODB_URI` is unset; database `test_<16 hex>`; drops it in `t.Cleanup`

- [ ] **Step 1: Write failing tests**

```go
func TestParseIDInvalid(t *testing.T) { _, err := mongox.ParseID("xyz","teamId"); e := apperr.As(err); require.Equal(t, "is not a valid id", e.Fields["teamId"]) }
func TestWithTxRollsBack(t *testing.T) {
    c, db := testutil.MongoDB(t)
    err := mongox.WithTx(ctx, c, func(ctx context.Context) error {
        _, _ = db.Collection("x").InsertOne(ctx, bson.M{"a": 1}); return apperr.Conflict() })
    require.Equal(t, apperr.CodeConflict, apperr.As(err).Code)
    n, _ := db.Collection("x").CountDocuments(ctx, bson.M{}); require.Zero(t, n)
}
func TestEnsureIndexesIdempotent(t *testing.T)  // call twice → no error
func TestIsDuplicateKey(t *testing.T)           // unique index + 2 inserts → true
```

- [ ] **Step 2: Run** `TEST_MONGODB_URI=... go test ./internal/platform/mongox/...`. Expected: FAIL.
- [ ] **Step 3: Implement.** Create the `x` collection before the transaction in the test (implicit creation inside a transaction is version-dependent).
- [ ] **Step 4: Run.** Expected: PASS. Without the env var, the DB tests SKIP and `TestParseIDInvalid` passes.
- [ ] **Step 5: Commit** `feat: add mongo platform helpers`

---

### Task 5: Rate limiter and rate-limit middleware

**Files:**
- Create: `internal/platform/ratelimit/ratelimit.go`, `internal/http/middleware/ratelimit.go`
- Test: `internal/platform/ratelimit/ratelimit_test.go` (with `goleak.VerifyTestMain`)

**Interfaces:**
- Produces:
  - `ratelimit.New(ctx context.Context, perMinute int, burst int, idleTTL time.Duration) *Limiter`: map of `key → {*rate.Limiter, lastSeen}` behind a mutex; a janitor goroutine sweeps idle keys every `idleTTL` and exits on `ctx.Done()`
  - `(*Limiter).Allow(key string) bool`
  - `middleware.RateLimit(l *ratelimit.Limiter, trustProxy bool)`: key = client IP. When `trustProxy`, the IP comes from the first `X-Forwarded-For` entry, else `c.RemoteIP()`. Rejects with 429 `RATE_LIMITED` and a `Retry-After: 60` header.
- Values: auth group 10/min burst 5; API group 120/min burst 40; idleTTL 10 min.

- [ ] **Step 1: Write failing tests**

```go
func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }
func TestAllowsBurstThenBlocks(t *testing.T) // New(ctx, 10, 5, time.Minute): 5× true, 6th false
func TestKeysIndependent(t *testing.T)
func TestJanitorStopsOnCancel(t *testing.T) // cancel ctx; goleak verifies no leak
func TestMiddlewareUsesForwardedFor(t *testing.T) // trustProxy=true, XFF "1.2.3.4, 10.0.0.1" → key "1.2.3.4"
```

- [ ] **Step 2: Run** `go test ./internal/platform/ratelimit/... ./internal/http/middleware/...`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run.** Expected: PASS.
- [ ] **Step 5: Commit** `feat: add keyed rate limiter`

---

### Task 6: Mailer

**Files:**
- Create: `internal/platform/mail/{mail.go,brevo.go,smtp.go,logmailer.go,otp_template.go}`
- Test: `internal/platform/mail/mail_test.go`

**Interfaces:**
- Produces:
  - `mail.Message{To, Subject, HTML, Text string}`; `mail.Mailer interface{ Send(ctx context.Context, m Message) error }`
  - `mail.NewBrevo(apiKey, from, fromName string, hc *http.Client) Mailer`:
    - `POST https://api.brevo.com/v3/smtp/email`, header `api-key`
    - JSON `{sender:{email,name}, to:[{email}], subject, htmlContent, textContent}`
    - non-2xx → `apperr.Upstream("email", ...)` including the status code (not the body) in the cause
  - `mail.NewSMTP(host string, port int, user, pass, from, fromName string) Mailer`: `net/smtp`; port 465 uses implicit TLS, otherwise STARTTLS; dial with context deadline
  - `mail.NewLog(l *slog.Logger) Mailer`: dev only; logs `to` (masked), `subject` and `Text`
  - `mail.FromConfig(cfg config.MailConfig, l *slog.Logger) (Mailer, error)`
  - `mail.OTPMessage(to, code string, ttl time.Duration) Message`: subject `"<code> is your Cric Auction code"`; text and HTML say the code expires in 10 minutes; inline-styled HTML with navy `#0b1622` background and yellow `#f4e76a` code digits
- `http.Client` timeout 10 s.

- [ ] **Step 1: Write failing tests**

```go
func TestBrevoRequestShape(t *testing.T)   // httptest server asserts path, api-key header, JSON fields; returns 201 → nil
func TestBrevoErrorIsUpstream(t *testing.T) // server returns 401 → apperr code UPSTREAM_UNAVAILABLE, status 502
func TestOTPMessage(t *testing.T)          // subject "482913 is your Cric Auction code"; Text contains "10 minutes"
```

- [ ] **Step 2: Run** `go test ./internal/platform/mail/...`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run.** Expected: PASS.
- [ ] **Step 5: Commit** `feat: add brevo, smtp and dev mailers`

---

### Task 7: Users and email-OTP auth

**Files:**
- Create: `pkg/money/money.go`, `pkg/cricket/role.go` (shared enums used from Task 9 on)
- Create: `internal/modules/user/{model,repo,service,handler,routes}.go`
- Create: `internal/modules/auth/{model,otp,tokens,sessions,service,handler,routes,middleware}.go`
- Modify: `cmd/server/main.go` (register modules, `EnsureIndexes`), `internal/http/router.go` (auth group with rate limit 10/min)
- Test: `pkg/money/money_test.go`, `internal/modules/auth/{tokens_test,otp_test,service_test,handler_test}.go`, `internal/modules/user/service_test.go`

**Interfaces:**
- `pkg/money`:
  - `type Lakhs int64`
  - `Format(Lakhs) string`: `200 → "₹2.00 Cr"`, `50 → "₹50 L"`, `0 → "₹0"`, `1250 → "₹12.50 Cr"`
- `pkg/cricket`:
  - `type Role string` with consts `Batter="batter"`, `Bowler="bowler"`, `AllRounder="allrounder"`, `Keeper="keeper"`
  - `ParseRole(s string) (Role, bool)`: case-insensitive, accepts `bat, batsman, batter, bowl, bowler, ar, all-rounder, allrounder, wk, keeper, wicket-keeper, wicketkeeper`
  - `(Role).SquadField() string`: `"bat"|"bowl"|"ar"|"wk"`
- `user`:
  - `User{ID bson.ObjectID; Email, Name, Mobile, PhotoURL string; Profile Profile; Onboarded bool; CreatedAt, UpdatedAt time.Time}`
  - `Profile{Role, BattingHand, BattingOrder, BattingStyle, BowlingArm, BowlingType string}` with the enums from spec §5.1
  - `user.NormalizeEmail(s string) (string, error)`: trim + lowercase + `net/mail.ParseAddress`; invalid → `Validation{"email":"must be a valid email"}`
  - `(*user.Service).FindOrCreate(ctx, email string) (User, bool /*created*/, error)`: upsert with `$setOnInsert`
  - `(*user.Service).Get(ctx, id bson.ObjectID) (User, error)`
  - `(*user.Service).UpdateProfile(ctx, id, UpdateInput) (User, error)`: `UpdateInput` uses pointer fields; only non-nil fields are `$set`; `onboarded` becomes true when name and profile.role are set; `photoUrl` host must equal `CloudinaryHost`
  - Routes: `GET /me`, `PATCH /me`
  - `user.Indexes() []mongox.IndexSpec`
- `auth`:
  - `tokens.Issuer{secret []byte; ttl time.Duration /*15m*/; now func() time.Time}`
    - `Issue(userID, sessionID bson.ObjectID) (token string, exp time.Time, err error)`
    - `Verify(token string) (Claims, error)`: expired → `Unauthenticated("TOKEN_EXPIRED")`, other failures → `Unauthenticated("UNAUTHENTICATED")`. Only HS256 accepted.
  - `Claims{UserID, SessionID bson.ObjectID}`
  - `otp` collection model per spec §5.1. Rules:
    - 6 digits from `crypto/rand`; hash = HMAC-SHA256(OTPSecret, email+":"+code)
    - expiry 10 min; resend cooldown 45 s; max 5 sends per hour (`sentCount` window reset when `lastSentAt` older than 1 h); max 5 attempts
    - compare with `hmac.Equal`; success deletes the OTP doc
  - `sessions`: refresh token = 32 bytes `crypto/rand`, base64url; stored as SHA-256 hex; TTL 30 days; rotation sets `revokedAt` on the old session and creates a new one. Presenting a revoked token revokes every session of that user and returns `Unauthenticated("UNAUTHENTICATED")`.
  - `auth.SignInHook interface{ OnSignIn(ctx context.Context, userID bson.ObjectID, email string) error }` (implemented by the auction module in Task 9; nil-safe)
  - `(*auth.Service).RequestOTP(ctx, email, ip string) error`:
    - always nil to the caller for unknown or new emails
    - cooldown violation → `RateLimited()` with message `"Wait a few seconds before asking for another code."`
    - mail failures are returned as `Upstream`
  - `(*auth.Service).Verify(ctx, email, code, ua, ip string) (Result, error)`, with `Result{AccessToken, RefreshToken string; ExpiresAt time.Time; User user.User; IsNew bool}`. Errors: `OTP_INVALID` (422), `OTP_EXPIRED` (422), `OTP_TOO_MANY_ATTEMPTS` (429).
  - `(*auth.Service).Refresh(ctx, refreshToken, ua, ip string) (Result, error)`
  - `(*auth.Service).Logout(ctx, refreshToken string) error`
  - `auth.RequireAuth(v *tokens.Issuer) gin.HandlerFunc`: parses `Authorization: Bearer <t>`, sets `c.Set("userId", hex)` and context value
  - `auth.UserID(c *gin.Context) bson.ObjectID`
  - Routes (public, rate-limited): `POST /auth/otp/request` (202 `{"data":{"sent":true}}`), `POST /auth/otp/verify`, `POST /auth/refresh`, `POST /auth/logout` (204)
  - Services take `now func() time.Time` for tests

- [ ] **Step 1: Write failing tests**

```go
func TestFormatMoney(t *testing.T) { for in, want := range map[money.Lakhs]string{200:"₹2.00 Cr",50:"₹50 L",0:"₹0",1250:"₹12.50 Cr",105:"₹1.05 Cr"} { require.Equal(t, want, money.Format(in)) } }
func TestParseRoleAliases(t *testing.T) // "WK" → Keeper; "All-Rounder" → AllRounder; "spinner" → false
func TestTokenRoundTrip(t *testing.T)
func TestTokenExpired(t *testing.T)    // now advanced 16m → code TOKEN_EXPIRED
func TestTokenWrongAlg(t *testing.T)   // token signed with "none" → UNAUTHENTICATED
// service_test.go (Mongo; fake mailer capturing codes; fixed clock)
func TestEmailNormalizedSameUser(t *testing.T) // Request+Verify " Rishi@Gmail.COM " then "rishi@gmail.com" → same User.ID, IsNew true then false
func TestOTPWrongCodeCountsAttempts(t *testing.T) // 5 wrong → 5th OTP_INVALID, 6th OTP_TOO_MANY_ATTEMPTS, correct code now also rejected
func TestOTPExpired(t *testing.T)                // clock +11m → OTP_EXPIRED
func TestOTPResendCooldown(t *testing.T)         // second request within 45s → RATE_LIMITED; after 46s ok
func TestOTPSingleUse(t *testing.T)              // verify twice with same code → second OTP_INVALID
func TestRefreshRotates(t *testing.T)            // new refresh != old; old now rejected
func TestRefreshReuseRevokesAll(t *testing.T)    // use old token after rotation → UNAUTHENTICATED and newest token also rejected
func TestSignInHookCalled(t *testing.T)          // fake hook receives userID + normalized email
func TestRequireAuthMissingHeader(t *testing.T)  // 401 UNAUTHENTICATED envelope
func TestPatchMeRejectsForeignPhotoHost(t *testing.T) // photoUrl https://evil.test/x.png → VALIDATION_FAILED fields.photoUrl
func TestPatchMePartial(t *testing.T)            // PATCH {"name":"Kabir"} keeps existing mobile
```

- [ ] **Step 2: Run** `go test ./pkg/... ./internal/modules/auth/... ./internal/modules/user/...`. Expected: FAIL.
- [ ] **Step 3: Implement.** Indexes per spec §5.1 for `users`, `otp_codes`, `sessions`.
- [ ] **Step 4: Run.** Expected: PASS.
- [ ] **Step 5: Commit** `feat: add users and email OTP auth with rotating sessions`

---

### Task 8: Activity log

**Files:**
- Create: `internal/modules/activity/{model.go,repo.go}`
- Test: `internal/modules/activity/repo_test.go`

**Interfaces:**
- Produces:
  - `activity.Entry{ID; AuctionID; ActorID bson.ObjectID; Type string; Data bson.M; CreatedAt time.Time}`
  - `(*activity.Repo).Record(ctx, auctionID, actorID bson.ObjectID, typ string, data bson.M)`: best-effort, logs warn on failure and never returns an error
  - `(*activity.Repo).Recent(ctx, auctionID bson.ObjectID, limit int) ([]Entry, error)` (limit clamped 1..50)
  - `activity.Indexes()`: `{auctionId:1, createdAt:-1}`, TTL 180 days on `createdAt`
- Type constants: `auction.created, auction.updated, member.joined, member.invited, member.role_changed, member.removed, team.created, team.updated, team.deleted, player.created, player.updated, player.deleted, player.released, players.imported`.

- [ ] **Step 1: Test** `TestRecentNewestFirstAndClamped`: insert 3 entries, `Recent(..., 2)` returns the newest 2 in order; `Recent(..., 0)` returns 1.
- [ ] **Step 2: Run** `go test ./internal/modules/activity/...`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run.** Expected: PASS.
- [ ] **Step 5: Commit** `feat: add workspace activity log`

---

### Task 9: Auctions and members

**Files:**
- Create: `internal/modules/auction/{model,repo,members_repo,service,members_service,code,handler,routes,middleware}.go`
- Modify: `cmd/server/main.go` (pass auction service as `auth.SignInHook`)
- Test: `internal/modules/auction/{code_test,service_test,members_service_test,handler_test}.go`

**Interfaces:**
- Consumes: `user.Service.Get`, `activity.Repo.Record`, `mongox.WithTx`
- Consumer-declared interfaces (implemented in Tasks 10–11):
  - `auction.TeamPurseSyncer interface{ SyncPurse(ctx, auctionID bson.ObjectID, purse money.Lakhs) error }`
  - `auction.MemberPlayerEnsurer interface{ EnsureForMember(ctx, auctionID bson.ObjectID, u user.User) error }`
  - `auction.Cascader interface{ DeleteByAuction(ctx, auctionID bson.ObjectID) error }` (teams and players each implement it)
- Produces:
  - Model types:
    - `Auction`: fields per spec §5.1 plus `WentLiveAt *time.Time`
    - `Rules{Purse, BasePrice money.Lakhs; SquadMin, SquadMax, OverseasMax int; BidMode string; BidTimerSec, TimerResetSec int; Increments []Increment; ReserveForMinSquad bool}`
    - `Increment{UpTo money.Lakhs /*0 = no limit*/; Step money.Lakhs}`
    - `auction.DefaultRules()`: purse 12000, base 20, squad 18–25, overseas 8, bidMode "owners", timer 15, reset 10, increments `[{100,5},{200,10},{500,20},{0,25}]`, reserve true
  - `auction.ValidateRules(r Rules) error`:
    - purse 100..1_000_000; base ≥ 1 and ≤ purse
    - squadMin 1..50, squadMax ≥ squadMin and ≤ 50; overseasMax 0..squadMax
    - bidMode `owners|auctioneer|both`; timer 5..120; reset 0..timer
    - increments ascending by `UpTo` with exactly one final `UpTo==0`, each step ≥ 1
    - `purse ≥ base × squadMin`
  - `Member{ID, AuctionID bson.ObjectID; UserID *bson.ObjectID; Email string; Role Role; TeamID *bson.ObjectID; JoinedAt time.Time; InvitedBy bson.ObjectID}`; roles `admin|owner|viewer`
  - `auction.GenerateCode(name string, rnd io.Reader) string`:
    - prefix = initials of up to 3 alphanumeric words, uppercased; one-word names use their first 3 letters; non-ASCII-only names fall back to `"AUC"`
    - then `-` and 4 digits
    - examples: `"Weekend Premier League" → "WPL-xxxx"`, `"Gully" → "GUL-xxxx"`
  - Service methods:
    - `(*Service).Create(ctx, userID, CreateInput{Name, ImageURL string; Kind string; ScheduledAt *time.Time; Rules *Rules}) (Auction, error)`: in a transaction, inserts the auction (code retried up to 5× on duplicate) and an admin member
    - `Get(ctx, auctionID) (Auction, error)`
    - `Update(ctx, actorID, auctionID, UpdateInput{Version int64; Name, ImageURL *string; ScheduledAt *time.Time; Rules *Rules}) (Auction, error)`:
      - stale version → `CONFLICT`
      - rules change after `WentLiveAt` (other than the two timer fields) → `RULES_LOCKED`
      - purse change → `TeamPurseSyncer.SyncPurse` in the same transaction
    - `Delete(ctx, actorID, auctionID) error`: only `status == draft`; cascades in a transaction
    - `Join(ctx, userID, code) (Auction, Member, error)`: idempotent; new member role viewer; `kind == local` → `MemberPlayerEnsurer`; records `member.joined` only on first join
    - `ListMine(ctx, userID) ([]MyAuction, error)`: members by `{userId, joinedAt:-1}` then one `$in` on auctions with projection; `MyAuction{Auction summary fields, Role, TeamID}`
    - `OnSignIn(ctx, userID, email)`: sets `userId` on pending invites matching the email
  - `MembersService`:
    - `List(ctx, auctionID) ([]MemberView, error)`: `MemberView` adds `Name, PhotoURL` from users via one `$in`
    - `Invite(ctx, actorID, auctionID, InviteInput{Email string; Role Role; TeamID *string}) (Member, error)`: existing user → userId set; existing member → `ALREADY_EXISTS` 409; role owner requires a teamId of a team in this auction
    - `Update(ctx, actorID, auctionID, memberID, UpdateMemberInput{Role *Role; TeamID *string}) (Member, error)`
    - `Remove(ctx, actorID, auctionID, memberID) error`
    - last-admin guard on demote and remove → `LAST_ADMIN` 422 `"An auction needs at least one admin."`
  - Middleware:
    - `auction.RequireMember(ms MembershipReader) gin.HandlerFunc`: parses `:auctionId`, loads the caller's member (index `{auctionId,userId}`), not a member → 404 `NOT_FOUND` (do not reveal existence), stores it in the context
    - `auction.RequireRole(roles ...Role) gin.HandlerFunc` → 403 `FORBIDDEN`
    - `auction.CurrentMember(c) Member`
  - Routes: `POST /auctions`, `POST /auctions/join`, `GET /me/auctions`; scoped group `/auctions/:auctionId` with `RequireMember`: `GET ""`, `PATCH ""` admin, `DELETE ""` admin, `GET /members`, `POST /members` admin, `PATCH|DELETE /members/:memberId` admin
  - `auction.Scoped(api *gin.RouterGroup) *gin.RouterGroup`: lets later modules mount under the same membership-checked group
  - `auction.Indexes()`: from spec §5.1

- [ ] **Step 1: Write failing tests**

```go
func TestGenerateCode(t *testing.T) // "Weekend Premier League" → ^WPL-\d{4}$; "Gully" → ^GUL-\d{4}$; "🏏🏏" → ^AUC-\d{4}$
func TestValidateRules(t *testing.T) // table: default ok; purse < base*squadMin → fields.purse; increments missing final 0 → fields.increments; bidMode "x" → fields.bidMode
func TestCreateMakesCreatorAdmin(t *testing.T)
func TestJoinIdempotent(t *testing.T)       // Join twice (and 2 concurrent goroutines) → 1 member doc, same Member.ID, activity recorded once
func TestJoinLocalEnsuresPlayerOnce(t *testing.T) // fake ensurer counts calls; repeated join → ensurer called but implementation is idempotent (checked in Task 11); member count 1
func TestJoinBadCode(t *testing.T)          // NOT_FOUND "No auction with that code."
func TestUpdateVersionConflict(t *testing.T) // two updates with same version → second CONFLICT; first's name persisted
func TestUpdateRulesLockedAfterLive(t *testing.T) // set WentLiveAt; change purse → RULES_LOCKED; change bidTimerSec → ok
func TestUpdatePurseSyncsTeams(t *testing.T) // fake syncer receives new purse
func TestDeleteOnlyDraft(t *testing.T)      // status ready → 409 CONFLICT, message "Only draft auctions can be deleted."
func TestLastAdminGuard(t *testing.T)       // sole admin demotes self → LAST_ADMIN; removes self → LAST_ADMIN; after inviting 2nd admin, demote ok
func TestInviteBindsOnSignIn(t *testing.T)  // invite new@x.test as owner; OnSignIn(user,new@x.test) → member.UserID set
func TestNonMemberGets404(t *testing.T)     // handler: GET /auctions/:id as outsider → 404 NOT_FOUND
func TestViewerCannotPatch(t *testing.T)    // 403 FORBIDDEN
func TestListMineNewestFirst(t *testing.T)
```

- [ ] **Step 2: Run** `go test ./internal/modules/auction/...`. Expected: FAIL.
- [ ] **Step 3: Implement.** Concurrent joins rely on the unique `{auctionId,userId}` index: on duplicate key, re-read and return the existing member.
- [ ] **Step 4: Run.** Expected: PASS.
- [ ] **Step 5: Commit** `feat: add auctions, members and role middleware`

---

### Task 10: Teams

**Files:**
- Create: `internal/modules/team/{model,repo,service,handler,routes}.go`
- Test: `internal/modules/team/service_test.go`, `internal/modules/team/handler_test.go`

**Interfaces:**
- Consumes: `auction.Service.Get` (via consumer interface `AuctionReader{ Get(ctx, id) (auction.Auction, error) }`), `auction.Scoped`, `auction.RequireRole`, `activity.Repo`
- Produces:
  - `Team{ID, AuctionID; Name, ShortCode, Color, LogoURL string; Purse Purse{Total, Spent money.Lakhs}; Squad Squad{Count, Overseas, Bat, Bowl, AR, WK int}; Version int64; timestamps}`
  - `(Purse).Left() money.Lakhs`
  - `team.SquadInc(role cricket.Role, overseas bool, sign int) bson.M`: returns the `$inc` doc for `squad.count`, `squad.<field>` and (if overseas) `squad.overseas`; used by Plan 2 sell and Task 11 release
  - Service:
    - `Create(ctx, actorID, auctionID, CreateInput{Name, ShortCode, Color, LogoURL string}) (Team, error)`: `Purse.Total = auction.Rules.Purse`; `ShortCode` 2–3 uppercase letters/digits, derived from initials when empty; `Color` `^#[0-9a-fA-F]{6}$`; duplicate name or short code → `ALREADY_EXISTS` with the field name
    - `List(ctx, auctionID) ([]Team, error)`: sorted by name
    - `Get(ctx, auctionID, teamID) (TeamDetail, error)`: `TeamDetail{Team; Owners []OwnerView; Players []player summary}` — players fetched via a consumer interface `SquadReader{ ListByTeam(ctx, auctionID, teamID) ([]PlayerSummary, error) }` supplied by Task 11
    - `Update(ctx, actorID, auctionID, teamID, UpdateInput{Version int64; Name, ShortCode, Color, LogoURL *string}) (Team, error)`
    - `Delete(ctx, actorID, auctionID, teamID) error`: `squad.count > 0` → `TEAM_HAS_PLAYERS` 409; also clears `teamId` on owner members of that team and demotes them to viewer (transaction)
    - `SyncPurse(ctx, auctionID, purse)`: implements `auction.TeamPurseSyncer`; sets `purse.total` on all teams
    - `DeleteByAuction(ctx, auctionID) error`: implements `auction.Cascader`
  - Routes in the scoped group: `GET /teams`, `GET /teams/:teamId`, `POST /teams` admin, `PATCH /teams/:teamId` admin, `DELETE /teams/:teamId` admin
  - Indexes: `{auctionId,name}` unique, `{auctionId,shortCode}` unique

- [ ] **Step 1: Write failing tests**

```go
func TestCreateUsesAuctionPurse(t *testing.T) // auction purse 12000 → team Purse.Total 12000, Spent 0
func TestShortCodeDerived(t *testing.T)       // "Thunder XI" → "TX"; "Royal Strikers Club" → "RSC"
func TestDuplicateName(t *testing.T)          // ALREADY_EXISTS fields.name
func TestUpdateVersionConflict(t *testing.T)
func TestDeleteWithPlayersBlocked(t *testing.T) // squad.count 1 → TEAM_HAS_PLAYERS
func TestDeleteDemotesOwners(t *testing.T)    // owner member → role viewer, teamId nil
func TestSquadInc(t *testing.T)               // (Keeper, true, +1) → {"squad.count":1,"squad.wk":1,"squad.overseas":1}
```

- [ ] **Step 2: Run** `go test ./internal/modules/team/...`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run.** Expected: PASS.
- [ ] **Step 5: Commit** `feat: add teams with purse and squad counters`

---

### Task 11: Players

**Files:**
- Create: `internal/modules/player/{model,repo,service,handler,routes}.go`
- Test: `internal/modules/player/service_test.go`, `internal/modules/player/handler_test.go`

**Interfaces:**
- Consumes: `auction.AuctionReader`, `team.SquadInc`, `mongox.WithTx`, `activity.Repo`
- Produces:
  - `Player`: fields per spec §5.1 (money fields `money.Lakhs`; `NameLower` stored for prefix search; `Sale *Sale{TeamID, LotID bson.ObjectID; Price money.Lakhs; SoldAt time.Time}`)
  - Status consts `Upcoming="upcoming"`, `OnBlock="onBlock"`, `Sold="sold"`, `Unsold="unsold"`
  - Service:
    - `Create(ctx, actorID, auctionID, Input) (Player, error)`: `Input{Name string; Role string; Country string; Overseas bool; BasePrice *money.Lakhs; Set, RealTeam, BattingStyle, BowlingStyle, CricbuzzName, PhotoURL string; Stats Stats}`; base price defaults to the auction's rules; number = max+1 (retry on duplicate key); increments `auctions.counts.players`
    - `List(ctx, auctionID, Filter{Status, Role, Set string; TeamID *bson.ObjectID; Q string; After int; Limit int}) (items []Player, next string, err error)`:
      - sorted by `number` asc; `After` = last number; `Limit` default 50, max 100
      - `Q` is lowercased and regex-escaped, used as a prefix match `^q` on `nameLower`
      - `next` is the string of the last number when a full page was returned
    - `Get(ctx, auctionID, playerID) (Player, error)`
    - `Update(ctx, actorID, auctionID, playerID, Patch) (Player, error)`: `Patch` has pointer fields plus `Version int64`; sold players cannot change `basePrice`, `role` or `overseas` (`VALIDATION_FAILED` with field)
    - `Delete(ctx, actorID, auctionID, playerID) error`: sold → 409 `CONFLICT` `"Release this player before deleting."`
    - `Release(ctx, actorID, auctionID, playerID) (Player, error)`: transaction — player `sold → upcoming`, unset `sale`; team `$inc purse.spent -price` + `SquadInc(role, overseas, -1)`; auction `counts.sold -1`. Not sold → `CONFLICT`.
    - `ListByTeam(ctx, auctionID, teamID) ([]PlayerSummary, error)`: implements `team.SquadReader`
    - `EnsureForMember(ctx, auctionID, u user.User) error`: implements `auction.MemberPlayerEnsurer`; upsert on `{auctionId,userId}` filling name, role and styles from `u.Profile`; defaults: role batter when empty
    - `DeleteByAuction`
  - Routes in the scoped group: `GET /players`, `GET /players/:playerId`, `POST /players` admin, `PATCH /players/:playerId` admin, `DELETE /players/:playerId` admin, `POST /players/:playerId/release` admin
  - Indexes:
    - `{auctionId,number}` unique
    - `{auctionId,status,number}`
    - `{auctionId,"sale.teamId"}`
    - `{auctionId,userId}` unique, partial on `userId` existing
    - `{auctionId,nameLower}`

- [ ] **Step 1: Write failing tests**

```go
func TestCreateNumbersSequential(t *testing.T)  // 3 creates → numbers 1,2,3; concurrent 5 creates → 5 distinct numbers
func TestCreateDefaultsBasePrice(t *testing.T)  // auction base 20 → player BasePrice 20
func TestListCursorAndFilter(t *testing.T)      // 120 players; Limit 50 → next "50"; After 50 → numbers 51..100; Status filter; Q "kab" matches "Kabir Rao" not "Akab"
func TestListQEscapesRegex(t *testing.T)        // Q "a.*" returns only names starting with literal "a.*"
func TestUpdateVersionConflict(t *testing.T)
func TestUpdateSoldLocksPriceFields(t *testing.T)
func TestDeleteSoldBlocked(t *testing.T)
func TestReleaseRefundsAndDecrements(t *testing.T) // seed sold player price 260 + team spent 260 squad.count 1 → after: player upcoming, no sale; team spent 0, count 0
func TestEnsureForMemberIdempotent(t *testing.T) // twice → 1 player
func TestHandlerListShape(t *testing.T)         // GET /players → {"data":[...],"next":"50"}
```

- [ ] **Step 2: Run** `go test ./internal/modules/player/...`. Expected: FAIL.
- [ ] **Step 3: Implement.** Wire `team.Service` with `player.Service` as its `SquadReader` in `main.go`.
- [ ] **Step 4: Run.** Expected: PASS.
- [ ] **Step 5: Commit** `feat: add players with cursor listing and release`

---

### Task 12: Excel import and template

**Files:**
- Create: `internal/modules/player/import.go`
- Modify: `internal/modules/player/routes.go`, `internal/modules/player/handler.go`
- Test: `internal/modules/player/import_test.go` (fixtures built in-test with excelize)

**Interfaces:**
- Produces:
  - `player.ParseSheet(r io.Reader, defaultBase money.Lakhs) (rows []Input, errs []RowError, err error)`
    - `RowError{Row int /*1-based sheet row*/; Field, Message string}`
    - uses the first sheet; header row is the first non-empty row
    - header match is case-insensitive and ignores spaces and punctuation
    - fully blank rows are skipped
    - more than 1000 data rows → `IMPORT_INVALID` "Max 1000 players per file."
  - Columns (header → field). `*` marks a required column:

    | Header | Field |
    |---|---|
    | `Name*` | name |
    | `Role*` | role (`cricket.ParseRole`) |
    | `Country` | country |
    | `Overseas` | overseas (`Y/Yes/True/1`) |
    | `Base price (lakh)` | basePrice |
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

    Aliases: `Player`/`Player name` for Name; `Base`/`Base price` for Base price.
  - Base price parsing: accepts `"20"`, `"20 L"`, `"₹20L"`, `"1.5 Cr"` (150), `"1.5cr"`; empty → `defaultBase`; ≤ 0 or unparsable → row error.
  - Duplicate name within the file (case-insensitive) → row error on the later row.
  - `(*Service).Import(ctx, actorID, auctionID, r io.Reader, dryRun bool) (ImportResult, error)`, with `ImportResult{Valid, Invalid, Inserted int; Errors []RowError}`
    - names already in the auction → row error `"already exists"`
    - nothing inserted when any error exists, or when `dryRun` is set
    - otherwise `InsertMany` in batches of 500 with sequential numbers
    - increments `counts.players`; records `players.imported` with `{count}`
  - `player.Template() ([]byte, error)`: header row + 2 example rows, column widths set, header bold
  - Routes:
    - `POST /players/import?dryRun=true|false` admin: multipart field `file`, `.xlsx` only (checked by extension and the `PK` zip signature), body limit 2 MiB
    - `GET /players/import/template` admin: `Content-Disposition: attachment; filename="cric-auction-players.xlsx"`, `Cache-Control: public, max-age=86400`

- [ ] **Step 1: Write failing tests**

```go
func TestParseHeaderVariants(t *testing.T)   // headers "player name", "ROLE", "Base Price (Lakh)" recognized
func TestParseSkipsBlankRows(t *testing.T)    // rows: valid, blank, valid → 2 rows, 0 errs
func TestParsePriceFormats(t *testing.T)      // "20"→20, "₹20L"→20, "1.5 Cr"→150, ""→default, "abc"→RowError{Field:"basePrice"}
func TestParseNumbersAsText(t *testing.T)     // Runs cell "1,206" → 1206
func TestParseDuplicateNames(t *testing.T)    // "Kabir Rao" twice → RowError row 3 field name "duplicate in file"
func TestParseRowLimit(t *testing.T)          // 1001 rows → IMPORT_INVALID
func TestImportDryRunWritesNothing(t *testing.T)
func TestImportAllOrNothing(t *testing.T)     // 1 invalid row out of 10 → Inserted 0, Errors len 1
func TestImportRejectsNonXlsx(t *testing.T)   // handler: upload "x.csv" → VALIDATION_FAILED fields.file
func TestTemplateRoundTrips(t *testing.T)     // ParseSheet(Template()) → 2 valid rows
```

- [ ] **Step 2: Run** `go test ./internal/modules/player/... -run 'Parse|Import|Template'`. Expected: FAIL.
- [ ] **Step 3: Implement** with excelize `Rows()` streaming iterator (close it with `defer rows.Close()`).
- [ ] **Step 4: Run.** Expected: PASS.
- [ ] **Step 5: Commit** `feat: add excel player import and template`

---

### Task 13: Workspace hub endpoint

**Files:**
- Create: `internal/modules/workspace/{service,handler,routes}.go`
- Test: `internal/modules/workspace/service_test.go`

**Interfaces:**
- Consumes (consumer-declared): `Auctions{Get}`, `Teams{List}`, `Members{List}`, `Activity{Recent}`
- Produces:
  - `GET /auctions/:auctionId/hub` (member) → `Hub{Auction auction.Auction; Readiness []Check; Teams []TeamPurse; Activity []activity.Entry /*10*/; Counts}`
    - `Check{Key, Label string; Done bool; Detail string; Action string /*route hint for the UI*/}`
    - `TeamPurse{ID, Name, ShortCode, Color string; Total, Spent, Left money.Lakhs; SquadCount int; Owners int}`
  - Readiness keys and rules:

    | Key | Done when |
    |---|---|
    | `players` | `counts.players ≥ teams × squadMin`; detail `"140 players · 44 overseas"` |
    | `teams` | `≥ 2` |
    | `owners` | every team has ≥ 1 owner (only when bidMode ≠ `auctioneer`) |
    | `rules` | always true after create; detail `"Owners bid live · 15s timer"` |
    | `schedule` | `scheduledAt` set |

  - The four reads run concurrently with `errgroup.WithContext` (all goroutines finish before return).

- [ ] **Step 1: Write failing tests**

```go
func TestReadinessOwnersSkippedForAuctioneer(t *testing.T) // bidMode auctioneer → no "owners" check
func TestReadinessPlayers(t *testing.T) // 2 teams, squadMin 18, 30 players → players.Done false
func TestHubTeamsLeft(t *testing.T)     // Total 12000 Spent 4000 → Left 8000
```

- [ ] **Step 2: Run** `go test ./internal/modules/workspace/...`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run.** Expected: PASS.
- [ ] **Step 5: Commit** `feat: add workspace hub endpoint`

---

### Task 14: Authorization matrix, goroutine-leak check, deploy files

**Files:**
- Create: `internal/http/authz_test.go`, `internal/http/main_test.go` (`goleak.VerifyTestMain`), `deploy/render.yaml`, `deploy/KOYEB.md`
- Modify: `README.md` (run, test, env, deploy sections), `.env.example`

**Interfaces:**
- Consumes: the full router from `main.go`. Extract `app.Build(ctx, cfg, log, client) (http.Handler, func(), error)` into `internal/app/app.go` so tests and `main` share the wiring; `main.go` becomes config + signals + `app.Build` + serve.

- [ ] **Step 1: Write the matrix test.** Seed one auction with an admin, an owner (with team), a viewer, and an outsider. Then, for every scoped route from Tasks 9–13, assert the status for each role:
  - outsider → 404
  - viewer → 403 on admin routes, 2xx on reads
  - owner → same as viewer
  - admin → 2xx/201/204
  - no token → 401

  Table rows look like `{method, path, body, admin, owner, viewer, outsider}`.

- [ ] **Step 2: Run** `TEST_MONGODB_URI=... go test -race ./internal/http/...`. Expected: FAIL until `app.Build` exists.
- [ ] **Step 3: Implement** `app.Build`, `render.yaml` and `KOYEB.md`.
  - `render.yaml`: `type: web`, `runtime: docker`, `dockerfilePath: ./deploy/Dockerfile`, `plan: free`, `healthCheckPath: /healthz`, env var keys with `sync: false`.
  - `KOYEB.md`: Dockerfile builder, port 8080, health check `/healthz`, env list, and a note that the free instance sleeps after 1 h idle.
- [ ] **Step 4: Run** the full suite: `go vet ./... && go test -race ./...` with `TEST_MONGODB_URI` set. Expected: all PASS, goleak clean. Then `docker build -f deploy/Dockerfile .` and run the container with `.env`: `curl localhost:8080/healthz` → `{"data":{"status":"ok"}}`; `curl localhost:8080/readyz` → 200.
- [ ] **Step 5: Commit** `test: add route authorization matrix; docs: deploy guides`
