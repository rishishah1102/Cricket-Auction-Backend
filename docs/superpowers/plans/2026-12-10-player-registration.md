# Player Registration Link Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Local auctions get an admin-built registration form and an expiring public link; each submission becomes a player immediately, identified by a unique email.

**Architecture:**
- The form and link live embedded on the auction document (`registration`). The auction package owns their types, validation and admin endpoints.
- Players gain `email`, `answers` and `source`. Answers are validated against the auction's form by the player service.
- A small `registration` module serves the public GET/POST by token. In one transaction it claims a slot on the auction (a conditional `$inc` of `registration.link.count`) and inserts the player through the player service's existing `insertNext`.
- FE:
  - A Registration panel in Settings: form builder plus link card.
  - A public lazy route `/r/:token`.
  - Form-driven fields in PlayerSheet for local auctions.

**Tech Stack:** Go/Gin/MongoDB driver v2, zap; React 19 + TanStack Query, plain CSS.

**Spec:** `docs/superpowers/specs/2026-12-10-player-registration-design.md`

## Global Constraints

- No test files. Verify with the smoke script `scripts/smoke/registration.sh` (bash + curl, using `scripts/smoke/lib.sh`), against DB `auction-refactor` only.
- No rate limiting. The cap (default 200, range 1..1000) is the only abuse guard.
- Never log answer values or emails.
- Commits have no trailers.
- FE: `npm run lint`, `npm run build` and `npm run size` must pass. `/r/:token` is its own lazy chunk that imports nothing from `features/workspace`, `features/live` or `features/players`.
- Copy for a duplicate email: "This email is already registered for this auction."
- Question limits:
  - At most 30 questions.
  - Label 1–120 characters; help text ≤200.
  - Choice and multi questions need 2–20 options, each 1–60 characters and unique.
  - Text answers ≤500 characters; long text ≤2000.
- Registration is open only when all of these hold:
  - kind is `local`
  - status is `draft` or `ready`
  - the link is enabled
  - now < expiresAt
  - count < cap
- Builder's-call change from the spec: the "type can't change once answered" check counts players with `answers.<qid>` when a question's type changes, instead of keeping an `answered` flag. It is rare and indexed by auctionId, so no write is needed on every player save.

## Review Focus

1. A replayed POST, or two parallel POSTs with the same email, must give exactly one player. Rely on the unique index plus the transaction; the duplicate key maps to the email field error, not a 500. → Task 3 smoke: two parallel curls.
2. At the cap boundary, parallel submits must not overshoot the cap. → Task 3 smoke: cap=1, two parallel posts, one 201 and one 410 `full`.
3. An old token after rotate, an expired link, a disabled link, and a live auction each return 410 with the distinct reason. The GET reports the same status. → Task 3 smoke.
4. Non-admin player JSON never contains `email`. → Task 2 smoke: GET as owner.
5. An IPL auction rejects form and link endpoints (422), and the IPL player create still requires a role. → Task 1/2 smoke.

---

### Task 1: Backend — form and link on the auction (admin)

**Files:**
- Create: `internal/modules/auction/registration.go` (types, defaults, validation, service methods)
- Modify: `internal/modules/auction/model.go` (add `Registration *Registration \`bson:"registration,omitempty" json:"-"\`` to `Auction`)
- Modify: `internal/modules/auction/repo.go` (index), `handler.go` and `routes.go` (endpoints)
- Create: `scripts/smoke/registration.sh` (grows in Tasks 2–3)

**Interfaces (produces):**
- Types:
  - `type Question struct { ID, Label, Type string; Required bool; Options []string; Help string }`. JSON keys are lower camel.
  - Type consts: `QName="name"`, `QEmail="email"`, `QRole="role"`, `QPhoto="photo"`, `QText="text"`, `QLong="longtext"`, `QNumber="number"`, `QChoice="choice"`, `QMulti="multi"`, `QDate="date"`, `QPhone="phone"`.
  - `type Form struct { Questions []Question; Version int64 }`.
  - `type Link struct { Token string; Enabled bool; ExpiresAt *time.Time; Cap, Count int }`.
  - `type Registration struct { Form Form; Link *Link }`.
- `func DefaultForm() Form` returns name, email, role and photo with fixed ids `name`, `email`, `role`, `photo`.
- `func (a Auction) RegForm() Form` returns `a.Registration.Form`, or `DefaultForm()` when it is nil.
- `func ValidateForm(next, cur Form) (Form, error)`:
  - Assigns ids to new questions: 8 hex chars via `crypto/rand`.
  - Forces name first and email second, both required.
  - Allows at most one role question and at most one photo question.
  - Enforces the limits above.
  - Returns field errors keyed `questions.<i>.<field>`.
- `func (s *Service) SaveForm(ctx, actorID, auctionID bson.ObjectID, f Form, version int64) (Form, error)`:
  - 422 `NOT_LOCAL` unless the kind is local.
  - 409 when `version` is not the current form version.
  - Rejects a type change on a question that has answers, using `s.answerCounter.HasAnswers(ctx, auctionID, qid)`.
  - `answerCounter` is a small interface on `Deps`, wired late in `app.go` like `latePlayers`.
- `func (s *Service) SetLink(ctx, actorID, auctionID, enabled bool, expiresAt *time.Time, cap int) (LinkView, error)`:
  - Creates a token on first enable.
  - `expiresAt` is required while enabled and must be in the future when enabling.
  - `cap` must be 1..1000; 0 means 200.
- `func (s *Service) RotateLink(ctx, actorID, auctionID) (LinkView, error)`: new token, other fields kept.
- `type LinkView struct { Token string; Enabled bool; ExpiresAt *time.Time; Cap, Count int; Status string }`. Status is one of `none|open|off|expired|full|started`.
- `func LinkStatus(a Auction, now time.Time) string` is shared with Task 3.
- Index: unique on `registration.link.token`, partial where it is `$gt ""`.
- Routes (admin, scoped):
  - `GET /registration` returns `{form, link}`.
  - `PUT /registration/form` with `{questions, version}`.
  - `PUT /registration/link` with `{enabled, expiresAt, cap}`.
  - `POST /registration/link/rotate`.
- Activity events: `registration.updated` on form/link changes; no values logged.

- [ ] **Step 1:** Write `scripts/smoke/registration.sh`, which signs in an admin via `lib.sh` helpers.
  - Create a local auction and an IPL auction.
  - `GET /registration` on local → 200 with 4 questions, `[0].id=="name"`, `[1].id=="email"`.
  - `PUT form` adding `{label:"Batting hand",type:"choice",options:["Left","Right"]}` → 200 with an id assigned.
  - `PUT form` without email → 422.
  - `PUT form` on the IPL auction → 422.
  - `PUT link {enabled:true,expiresAt:+1h}` → `status:"open"` with a 32+ char token.
  - Rotate → a different token.
- [ ] **Step 2:** Run `bash scripts/smoke/registration.sh` → fails (404 on `/registration`).
- [ ] **Step 3:** Implement the above.
- [ ] **Step 4:** Run `go build ./... && go vet ./...`, then the smoke → passes.
- [ ] **Step 5:** Commit `feat(auction): registration form and link for local auctions`.

### Task 2: Backend — players carry email, answers and source

**Files:**
- Modify: `internal/modules/player/model.go`, `service.go`, `handler.go`, `repo.go` (index)
- Create: `internal/modules/player/answers.go`

**Interfaces:**
- Consumes: `auction.Question`, `Auction.RegForm()`, and `Service.auctions.Get`.
- Produces:
  - `Player` gains `Email string \`bson:"email,omitempty" json:"email,omitempty"\``, `Answers map[string]any \`bson:"answers,omitempty" json:"answers,omitempty"\`` and `Source string \`bson:"source,omitempty" json:"source,omitempty"\``.
  - `Input` and `Patch` gain `Email *string`/`string` and `Answers map[string]any`. On a patch, a nil value inside the map clears that key.
  - `func CheckAnswers(form auction.Form, in map[string]any, partial bool) (map[string]any, map[string]string)` normalises the values:
    - numbers become float64
    - `multi` becomes `[]string`
    - dates must match `2006-01-02`
    - emails are lower-cased and checked with `net/mail`
    - text is trimmed and length-checked
    - choice values must be options
    - unknown ids are rejected
    - with `partial=false`, required questions are enforced; built-in ids are skipped because their values travel in the name/role/photo/email fields
  - Errors are keyed `answers.<qid>`.
  - `func (s *Service) InsertRegistered(ctx context.Context, p *Player) error` is to be called inside the caller's transaction. It runs `insertNext` and records activity `player.registered`.
  - `func (s *Service) HasAnswers(ctx, auctionID bson.ObjectID, qid string) (bool, error)` satisfies Task 1's interface.
- Rules:
  - For a local auction, role is optional (empty is allowed) and email is required on create.
  - For IPL, both stay as today and email/answers are ignored.
  - Unique partial index `(auctionId, email)` where `email $gt ""`. A duplicate key maps to the field error `email: This email is already registered for this auction.`
  - The handler strips `Email` from every player in GET list and GET one when `auction.CurrentMember(c).Role != RoleAdmin`. This covers the squad endpoints too: grep `json:"email"` usages before finishing.

- [ ] **Step 1:** Extend the smoke.
  - Admin creates a local player with `email` and `answers{<batting id>:"Left"}` → 201, `source` absent/`admin`.
  - Same email again → 422 `fields.email`.
  - Local create without role → 201.
  - IPL create without role → 422.
  - Bad choice value → 422 `answers.<id>`.
  - Invite an owner (log mail), sign them in, GET players → no `email` key.
- [ ] **Step 2:** Run the smoke → fails.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Build, vet and smoke → passes.
- [ ] **Step 5:** Commit `feat(player): email identity and form answers for local players`.

### Task 3: Backend — public registration endpoints

**Files:**
- Create: `internal/modules/registration/{service.go,handler.go,routes.go}`
- Modify: `internal/app/app.go` (wire the module, mounted outside auth)

**Interfaces:**
- Consumes: `auction.LinkStatus`, `auction.Auction.RegForm`, `player.CheckAnswers` and `player.Service.InsertRegistered`.
- Endpoints:
  - `GET /api/v1/register/:token` returns `{auctionName, imageUrl, form:{questions}, status, expiresAt}`.
    - An unknown token returns `status:"invalid"` with 404. The token is matched only against the `^[A-Za-z0-9_-]{20,64}$` format before any lookup.
  - `POST /api/v1/register/:token` with `{answers}`:
    - 201 `{name}` on success.
    - 410 `{code:"REGISTRATION_CLOSED", details:{reason}}`, where reason is one of `expired|off|full|started|invalid`.
    - 422 field errors.
- The transaction in `service.Register`:
  1. Load the auction by token and check its answers outside the transaction.
  2. Inside the transaction, `UpdateOne({"registration.link.token":t, enabled:true, expiresAt:{$gt:now}, status:{$in:[draft,ready]}, kind:"local", $expr:{$lt:["$registration.link.count","$registration.link.cap"]}}, {$inc:{"registration.link.count":1}})`. If it matches nothing, re-read the auction and return 410 with `LinkStatus`.
  3. Then call `InsertRegistered` with `Source:"registration"`.
  4. A duplicate email aborts the whole transaction, so the count is not consumed.

- [ ] **Step 1:** Extend the smoke.
  - The GET on the link shows `status:"open"` and returns no `id`/`counts` keys (`jq 'paths'` check).
  - Valid POST → 201, and the player appears in the admin list with `source:"registration"`.
  - The same email again → 422.
  - Two parallel identical new-email posts → exactly one 201.
  - Set cap to the current count + 1, then two parallel posts with distinct emails → one 201 and one 410 `full`.
  - Rotate, then the old token → 410 `invalid`.
  - Disable → `off`. Set `expiresAt` in the past via the dbtool → `expired`.
  - Go live (2 teams + players) → `started`.
- [ ] **Step 2:** Run the smoke → fails.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Build, vet and smoke → passes, and the existing `scripts/smoke/player.sh` and `auction.sh` still pass.
- [ ] **Step 5:** Commit `feat(registration): public sign-up endpoints with expiry and cap`.

### Task 4: Frontend — Registration panel in Settings (local, admin)

**Files:**
- Create: `src/features/registration/RegistrationPanel.jsx`, `FormBuilder.jsx`, `LinkCard.jsx`, `registration-model.js`, `registration.css`
- Modify: `src/features/workspace/Settings.jsx`, which renders a lazy `<RegistrationPanel>` below the form when `snap.kind === 'local'` and the viewer is an admin

**Interfaces:**
- `registration-model.js` exports:
  - `QTYPES`: label, value and icon for every addable type: text, long text, number, single choice, multiple choice, date, phone, photo and role.
  - `newQuestion(type)`.
  - `formErrors(questions)`, which applies the client-side limits above.
  - `registerUrl(token) = ${location.origin}/r/${token}`.
- Query key: `['auction', id, 'registration']`.

Behaviour:
- Name and Email are pinned with a lock icon; their labels can be edited.
- Each question card lets the admin edit the label, help text and required flag, and the options for choice and multi questions. Cards move with up/down and can be deleted.
  - The delete confirm reads: "Answers already given stay saved but hidden."
- Save sends the whole list plus `version`. On a CONFLICT the panel reloads and shows a toast.
- The link card covers the states listed in the spec.
- The status pill shows Open / Off / Expired / Full / Closed (auction started).
- Copy uses `navigator.clipboard`, with a toast.
- WhatsApp opens `https://wa.me/?text=${encodeURIComponent('Register for <name>: <url>')}`.
- "Make a new link" asks for confirmation first.

- [ ] **Step 1:** Implement.
- [ ] **Step 2:** `npm run lint && npm run build && npm run size` → passes.
- [ ] **Step 3:** Use headless Chrome against a local backend: build a form, create a link and copy it, with screenshots at 390px and desktop width.
- [ ] **Step 4:** Commit `feat: registration form builder and link card for local auctions`.

### Task 5: Frontend — public page `/r/:token`

**Files:**
- Create: `src/features/registration/PublicRegister.jsx`, `QuestionInput.jsx` (shared with Task 6, depending only on `components/ui` and `lib`)
- Modify: `src/app/router.jsx`, which adds `{ path: '/r/:token', element: <PublicRegister /> }` outside `RequireSession`

Behaviour:
- Calls the API with `auth:false`.
- Shows the stadium styling (Sky and Ball), the auction name and image, then one input per question.
  - Photo uses `ImageField` with `capture` on phones.
  - Date uses `type=date`.
  - Multi uses chips.
- Submit maps 422 `answers.<id>`/`email` errors onto the questions.
- A 410 shows the closed screen for that reason.
- Success shows "You're registered for <auction>". `sessionStorage['reg:'+token]=1` brings the thank-you screen back on reload.
- Closed copy:
  - expired: "Registration closed on <date>."
  - off / invalid: "This link is no longer active."
  - full: "Registration is full."
  - started: "The auction has already started."

- [ ] **Step 1:** Implement.
- [ ] **Step 2:** lint, build and size → passes. Check that `/r/` lands in its own chunk (`dist/assets` name) that doesn't import the workspace code.
- [ ] **Step 3:** Use headless Chrome at 390px: fill the form, submit, and see the thank-you screen. A second submit with the same email shows the error under Email. Check the expired-link screen.
- [ ] **Step 4:** Commit `feat: public player registration page`.

### Task 6: Frontend — player drawer and list for local auctions

**Files:**
- Modify: `src/features/players/PlayerSheet.jsx`, `players-model.js`, `PlayerList.jsx`

Behaviour:
- For local auctions the drawer shows:
  - Name, Email (admin only), Role (optional; the chips can clear it), Base price and Photo.
  - Then the form's custom questions via `QuestionInput`, filled from `player.answers`.
  - Country, Set and Overseas are hidden.
  - A "Registered via link" pill when `source==='registration'`.
- The body sends `email` and `answers`, and only the keys that changed on edit.
- The list header reads "N players · M registered" for local auctions. M is counted from the loaded page: `source==='registration'`.
- IPL behaviour is unchanged.

- [ ] **Step 1:** Implement.
- [ ] **Step 2:** lint, build and size → passes.
- [ ] **Step 3:** Use headless Chrome: open the registered player and see the answers; edit one answer and save; the IPL drawer is unchanged.
- [ ] **Step 4:** Commit `feat: form answers and email in the local player drawer`.
