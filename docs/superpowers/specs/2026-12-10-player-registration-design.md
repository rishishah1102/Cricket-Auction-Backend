# Player registration link for local auctions — design

Date: 2026-12-10. Repos: Cricket-Auction-Backend (Go/Gin/MongoDB) and
Cric-Auction-Frontend (Vite + React 19, plain JS), both on branch `refactor`.

## Intent

Local (non-IPL) auctions are club or friends' auctions. Today the admin types
every player in by hand. Instead, the admin builds a sign-up form, like a
Google Form, and shares one link, typically in a WhatsApp group. Anyone with
the link fills it in. Each submission becomes a player in that auction right
away, with no review step. The link has an expiry. After that time nobody can
register.

The IPL-style fixed player fields belong to IPL auctions only: country,
overseas, real team, Cricbuzz name, batting/bowling style and set. In a local
auction a player is described by the admin's own questions.

## Goals

- An admin of a local auction builds a registration form from typed questions:
  short text, long text, number, single choice, multiple choice, date, phone,
  email and photo.
- The admin can turn on a public link with an expiry date and time, change the
  expiry, switch the link off, or replace it with a new link. A new link kills
  the old one.
- Anyone with a live link opens a public page with no sign-in, fills in the
  form and submits. A player is created at once.
- Players created this way show their answers in the player drawer. Admins who
  add or edit a player by hand use the same questions, so every player in a
  local auction has the same shape.
- Name and email are always on the form, required and not removable. Email is the player's unique identity in the auction.

## Non-goals

- Registration for IPL auctions. IPL keeps its fixed fields and admin-only
  entry.
- An approval queue, or edits by the registrant after submitting.
- Accounts for registrants. A registrant is not a user or a member.
- Payments, CAPTCHA and rate limiting. The project has a standing no-rate-limit
  rule, and the cap below is the only abuse guard.
- Email or WhatsApp notifications.

## Anti-goals (failure even if it works)

- A stranger with the link can see or change anything other than the form:
  other players, the auction, members or answers.
- A link keeps working after its expiry, after it was switched off, or after it
  was replaced.
- Registering during or after the live auction slips players into the room
  mid-auction.
- Editing the form silently destroys answers people already gave.

## Constraints

- No test files. Verify with functional smoke scripts (bash + curl, as in
  `scripts/smoke`), against DB `auction-refactor` only.
- zap logging with masking. Never log answer values. Phone and email answers
  are personal data.
- Must run on the Koyeb/Render free tiers, so keep the work per request small.
- No commit trailers.
- FE size budgets enforced by `npm run size`. The public form page must be its
  own small route chunk and must not pull in the workspace or live code.
- Photo upload reuses the existing unsigned Cloudinary upload
  (`src/lib/cloudinary.js`). The backend validates photo URLs with the existing
  media validator.

## Approaches considered

- **A. One form per auction; answers stored on each player. Chosen.** One home
  for player data, and registrations really are players at once. Cost: editing
  the form after answers exist needs rules (below).
- B. A separate registrations list promoted into players by an admin. Rejected:
  the user wants entries to go in directly.
- C. A fixed set of extra player columns instead of a form builder. Rejected:
  not the Google Form experience the user asked for.

## Decided design

### Data

On the auction, only meaningful when `kind == "local"`:

```
registration: {
  form: {
    questions: [{ id, label, type, required, options?: [string], help? }]
    // types: name | email | role | photo | text | longtext | number | choice | multi | date | phone
  },
  link: {
    token,        // random, URL-safe, at least 128 bits; empty when there has never been a link
    enabled,      // the admin's on/off switch
    expiresAt,    // required while enabled
    cap,          // default 200, admin-editable, 1..1000
    count,        // successful registrations through the link
  } | null
}
```

- **Built-in question types:**
  - `name`: exactly one, always first, required, not removable. Maps to
    `player.name`.
  - `email`: exactly one, always second, required, not removable. Maps to
    `player.email` (stored lower-cased). It is the player's unique identity
    within the auction.
  - `role`: at most one, optional. Choices Batter / Bowler / All-rounder /
    Keeper. Maps to `player.role`.
  - `photo`: at most one. Maps to `player.photoUrl`.
- **Custom question types** store their value in `player.answers[questionId]`:
  - `text`, `longtext`, `phone`, `date` (YYYY-MM-DD): string.
  - `number`: number.
  - `choice`: string, one of the options.
  - `multi`: an array of strings, each one of the options.
- **Limits:**
  - At most 30 questions.
  - Label 1–120 characters; help text up to 200.
  - `choice` and `multi` need 2–20 options, each 1–60 characters, unique.
  - Text answers up to 500 characters (`longtext` up to 2000).
- **Question ids** are short random strings the server assigns on first save
  and keeps across edits.

On the player, for local auctions:

- `answers: { [questionId]: value }`.
- `source: "admin" | "registration"`.
- `role` may be empty in local auctions. IPL players still require it.
- Squad role counts skip players with no role.
- Base price is the auction default. It is never asked of registrants, and the
  admin can change it in the drawer as today.

### Editing the form after answers exist

- Removing a question hides its answers from the UI but keeps them stored.
  Re-adding is not supported, since a new question gets a new id.
- A question's type can't change once any player has an answer for it. The
  server checks for that and rejects the change with a field error.
- Labels, help text, required, and adding options can change at any time.
  Removing an option others picked is allowed; old answers keep the text and
  show as-is.
- A newly required question only applies to new submissions and new admin
  saves. Existing players are not invalidated.

### Link rules

The public endpoints accept a submission only when all of these hold:

- The auction is `local`.
- Its status is `draft` or `ready`. Once live, paused or completed,
  registration is closed.
- The link is enabled.
- `now < expiresAt`.
- `count < cap`.

The checks and the player creation happen in one transaction with the player
insert, so the cap can't be overshot. The transaction also does the usual
`counts.players` bump and auction touch, and creates the next player number.

Each failure gives a distinct, friendly reason on the public page: closed,
expired, full, or the auction has started. None of them reveal anything else.

- Switching the link off or replacing it takes effect on the next request. An
  old token answers as "This link is no longer active."
- Only admins can manage the link and form. Admin endpoints live under the
  existing `/auctions/:id` scope with the admin role check.

### Public endpoints (no auth)

- `GET /api/v1/register/:token` returns only `{ auctionName, imageUrl, form,
  status: open|expired|closed|full|started, expiresAt }`. No ids, counts or
  members.
- `POST /api/v1/register/:token` with `{ answers: { [questionId]: value } }`
  (name, role and photo are sent as their question ids too). It returns
  `{ ok: true, name }` or 422 field errors keyed by question id, or 410 with
  the reason when the link isn't open.
- Normal body size limits apply. Unknown question ids are rejected. Values are
  validated by type. Photo URLs pass the media validator.
- Activity log: `player.registered` with the player's name. It is visible in
  the hub feed and never logs other answers.

### Admin endpoints

- `GET/PUT /auctions/:id/registration/form`: the whole form, versioned like the
  auction (409 on a stale version). Local auctions only; 404/422 otherwise.
- `PUT /auctions/:id/registration/link` with `{ enabled, expiresAt, cap }`.
- `POST /auctions/:id/registration/link/rotate` sets a new token and keeps the
  other settings.
- The link view returns `{ url-ready token, enabled, expiresAt, cap, count,
  status }`.
- The player create and update endpoints accept `answers` for local auctions
  and validate them against the current form, including the required rules.

### Frontend

- **Settings, local auctions only: a "Registration" section with two parts.**
  - **Form builder.** A list of questions. Name is pinned at the top. The admin
    can add a question by type and edit its label, help, required and options.
    Questions are reordered with up/down buttons (no drag library, for size).
    Deleting a question needs a confirm that says answers are kept hidden.
    There's a live preview toggle.
  - **Link card.**
    - Before the first link: an "Expires on" date/time and a cap, then
      "Create link".
    - After: the full URL with a copy button, a WhatsApp share link
      (`https://wa.me/?text=…`), the status pill (Open / Expired / Off /
      Full / Closed: auction started), count and cap, an on/off switch, and
      editing of the expiry and cap.
    - "Make a new link", with a confirm that the old link will stop working.
- **Public page `/r/:token`.**
  - Outside the signed-in shell, as its own lazy route chunk.
  - It shows the stadium styling, the auction name and image, then the form.
  - On submit it shows a thank-you screen: "You're registered for <auction>".
  - The closed states show a clear message and no form.
  - Mobile-first: one question per row, large inputs, and the photo picker
    uses the camera on phones.
  - Remembers a submit in this tab and doesn't offer "submit again" (a soft
    guard only).
- **Player drawer, local auctions.**
  - It shows name, role (if the form has one), photo and base price, then the
    form's custom questions with this player's answers as editable inputs of
    the right type.
  - Answers to removed questions are not shown.
  - The IPL-only fields stay hidden, which is already done for real team and
    Cricbuzz name.
  - A small "Registered via link" tag when `source == "registration"`.
- **Player list, local auctions.** It shows a "Registered" badge count in the
  header, e.g. "42 players · 38 registered".
- **Hub readiness for local auctions** gains an optional "Registration link"
  step, which does not count toward the to-do total.

## Identity: email (decided by the user)

- Every local-auction player has an email, unique within the auction. A unique
  partial index covers `(auctionId, email)` where the email is non-empty.
- **Public registration:** a duplicate email is rejected with a 422 on the
  email question: "This email is already registered for this auction." This
  also stops double submits.
- **Admin add/edit:** email is required for new local players and must be
  unique (same error). Players created before this feature may have no email
  until an admin adds one.
- **Privacy:** the email is shown only to admins, in the drawer and list.
  Owners and viewers never receive it: the server omits it from the player JSON
  for non-admins. It is never logged.
- The email is not verified and does not create an account (non-goal
  unchanged).

## Settled after review

- Lot order is unchanged: `live/order.go` reads the upcoming queue when each
  lot opens (nothing is frozen at `ready`). Players registered during `draft`
  or `ready` are in the pool; registration closes at go-live. Local players
  with no set form one group in a stable hashed order, as today.
- Existing local auctions get a default form of name, role and photo the
  first time the form is read. `answers` is optional, and players without
  answers are valid. Role becomes optional for local auctions only, and an
  admin may clear it. Nothing is migrated. (Builder's call.)
- Type-change check: each question carries `answered: true`, set the first
  time any player saves a non-empty answer for it. The form PUT checks the
  flag, with no scan of players. Removed questions keep their stored answers
  and their ids are never reused. (Builder's call.)
- Admin player edits merge `answers` per key (null clears one) and reject
  unknown or removed ids. Required checks apply to the questions the edit
  touches and to new players. The version check is on the player only.
  (Builder's call.)
- Token: an embedded `registration.link.token` with a unique partial index on
  non-empty tokens. (Builder's call.)
- Cap and insert run in one `mongox.WithTx`, as everywhere else; Atlas is a
  replica set.

## Left to the builder

- Token generation, and the exact Mongo layout (embedded on the auction as
  above, or a sibling collection), as long as the public GET is one indexed
  read by token.
- Whether the date question uses the native date input (expected: yes).
- The exact copy, within the tone of the existing app.
- How the public page shows a slow Cloudinary upload (progress or a spinner).
