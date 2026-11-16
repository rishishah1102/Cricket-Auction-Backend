# Cricbuzz fixtures

Used by the season smoke scripts through `CRICBUZZ_FIXTURE_DIR` (development only).
The server reads these files instead of calling RapidAPI.

**Never re-record; edit by hand.** The real API budget for the whole season plan
was 3 requests, all spent on 2026-11-16 with `scripts/smoke/cbrecord/main.go`.

## Recorded (real, 2026-11-16)

| File | Source |
|---|---|
| `recent.json` | `GET /matches/recent` (key/token/appIndex fields stripped, pretty-printed) |
| `scorecard-164401.json` (M1) | Syed Mushtaq Ali Trophy Elite, Hyderabad v Mumbai, Mumbai won by 7 wkts. Has one run out. |
| `scorecard-164681.json` (M2) | Syed Mushtaq Ali Trophy Elite, Delhi v Punjab, Delhi won by 109 runs. Has one run out and a bowler duck (Arjun Rajput). |

Neither scorecard contains a stumping.

## Hand-edited

| File | Change |
|---|---|
| `scorecard-164401.v2.json` | A correction of M1: Suryakumar Yadav 60 -> 70 runs, and Angkrish Raghuvanshi's catch moves from Bhavesh Seth to Tanmay Agarwal. |
| `scorecard-164401.inprogress.json` | M1 with `ismatchcomplete` false, a new status, and the second innings truncated (4 batters, 3 bowlers). |
| `players.json` | About 30 auction players taken from M1 and M2. Order matters: the first 14 form squad T1, the next 14 squad T2, the last 2 stay unsold. |

## Matching traps in `players.json`

- (a) "Surya Yadav" (MUM) vs scorecard "Suryakumar Yadav": same last name and team, matched by last name.
- (b) "Priyank Arya" and "Pranav Arya" (both DEL) vs scorecard "Priyansh Arya": ambiguous.
- (c) Scorecard player "Ved Reddy" (HYD) is not in the file: unmatched. Many other scorecard players are absent too.
- (d) "Shiv Dube" has `cricbuzzName` "Shivam Dube": exact match through `cricbuzzName`.
- (e) "Arjun Rajput" is a pure `bowler` who made a duck (0 off 2, caught).

Squad T1 has 5 overseas players (more than the XI limit of 4); squad T2 has 2.

## Marker files

A script may drop `recent.429`, `recent.500`, `scorecard-<id>.429` or `scorecard-<id>.500` into a copy of
this directory. The client then behaves as if the upstream returned that status.
`synthetic.json` is added by Task 2.
