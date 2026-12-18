# The planner's backend in Go: design

Date: 2026-12-18 · Size: **medium** (go-migration skill)

## Why

The NAS has 1.75 GB RAM and swaps hard, and the planner's Python backend is one of the processes using memory. The
earlier moves cut memory at rest from 58–100 MB to 9–22 MiB (inventory, hub, brightville). The planner is the fifth app
to move.

**Size.** There are 1.9k lines of Python and 1.8k lines of tests (148 tests). The app has no pictures, PDFs or mails,
but it does have a scheduler (sync every 300 s, nightly backup), outgoing HTTP (Google iCal, iCloud CalDAV) and the
calendar logic. That makes it medium: `migration-reviewer` runs after the logins, calendar and sync tasks, and once on
the whole branch.

## Goals

- A Go backend in `backend-go/` with the same API: every route, the same JSON values, and the same refusals with the
  same status and `detail` code. It uses the same database file and the same frontend. It reads the same environment
  variables (`DATABASE_URL`, `DATA_DIR`, `ENC_KEY_FILE`, `HUB_URL`, `HUB_PUBLIC_URL`, `HUB_APP_KEY`, `ALLOWED_HOSTS`,
  `DEFAULT_LANGUAGE`, `TZ`, `SYNC_DISABLED`) and uses the same data folder.
- Repeating events expand exactly as in Python for every invented test feed, proven value by value (see "Proof of the
  calendar").
- Calendar logins that Python encrypted open in Go, so nobody enters a password or iCal address again.

## Non-goals and anti-goals

- **No way back to Python on the same database** (Andreas, 2026-12-18). If Go has problems, we fix Go. If we ever
  decide Python is the way to go, we restore the backup from before the switch and lose the changes since then. So
  Go does not have to write byte-identical text for Python. It keeps Python's formats anyway where that costs nothing
  (times as `YYYY-MM-DD HH:MM:SS.ffffff`, booleans 0/1).
- **Stored events are dropped** (Andreas: nothing meaningful in them yet). Go never reads the iCalendar text Python
  stored. It fetches everything again at the first sync.
- No custom time zones (Andreas: all times are local, Zurich). See "Time zones".
- No new features and no API cleanups. The backend is frozen from this design until the NAS switch.
- No change to the frontend or its image.
- Python is not deleted in this PR. That happens after the NAS has run Go and Andreas says so.
- Failures even if it compiles: an event shown on a different day or at a different time than Python shows it; a
  calendar login or secret address in a log, an error or an answer; a refusal Python gives that Go lets through;
  touching real data.

## Constraints

- Tests use invented data only. Never the NAS database, `backend/data`, real keys or `.env` files.
- Go runs in Docker only (`scripts/go-dev.sh`, copied from family-hub with `GO_DIR=backend-go`). The Python script
  that makes the reference results also runs in Docker (a `python` image with `backend/requirements.txt`), not in the
  laptop's venv. Check `df -h /home` before image builds and stop under 3 GB.
- No other repo starts the planner's Python: family-hub's browser tests use their own `e2e/fake-planner.mjs`. Only
  this repo's browser tests start it (`e2e/playwright.config.ts`, uvicorn on port 8100) and serve feeds with
  `e2e/serve_ics.py`. Both move in this branch.
- One SQLite connection: no download, CalDAV request or hub call inside a transaction (the Python code already
  downloads first and then replaces a calendar's events in one transaction).

## Approaches

1. **`github.com/emersion/go-ical` to read feeds, `github.com/teambition/rrule-go` (copied into the repo, see below) to expand repeats, and about 150
   lines of our own for the rest (picked).** go-ical is the parser behind go-webdav and is actively kept up. rrule-go
   is a port of python-dateutil's rrule, which `recurring-ical-events` uses, so repeat rules should come out the same
   in edge cases. Our own code replaces `recurring-ical-events` and `x-wr-timezone`. The comparison tests it directly.
2. *`github.com/apognu/gocal`*, one library that reads and expands. Rejected: it has its own simplified repeat engine,
   weaker support for moved occurrences and little upkeep. Every difference from Python would mean patching it.
3. *`github.com/arran4/golang-ical` with rrule-go.* The same as 1 with another parser, and nothing gained.

The rest is the proven stack from the earlier moves: Huma on net/http, sqlc, mattn/go-sqlite3 and slog, with
family-inventory's `backend/` as the blueprint, and the hub client from `github.com/frankandreas/family-hub/go@v0.2.0`.

## Libraries, one by one

| Python | Go |
|---|---|
| fastapi, uvicorn, pydantic | Huma on net/http |
| sqlalchemy, alembic | sqlc, mattn/go-sqlite3, our own migration step (below) |
| icalendar | go-ical (reading), our own writer for the stored series text (go-ical's encoder if it does) |
| recurring-ical-events | our copy of rrule-go (`internal/rrule`) plus our own code: EXDATE, RDATE, RECURRENCE-ID (also `RANGE=THISANDFUTURE` if Python handles it; the proof decides), end from DTEND/DURATION/default, overlap with a range, `STATUS:CANCELLED` |
| x-wr-timezone | our own, about 20 lines: with `X-WR-TIMEZONE` set, a UTC time becomes the same moment in that zone before expanding. So a weekly 08:00Z event stays at 09:00 local after the switch to summer time, as Python has it |
| tzdata, zoneinfo | `time/tzdata` embedded |
| cryptography (AES-256-GCM) | `crypto/aes` + `crypto/cipher` (standard library) |
| httpx | net/http: 20 s timeout, follows redirects, `User-Agent: family-planner` |
| xml.etree (CalDAV) | encoding/xml. The same PROPFIND/REPORT bodies as Python, ported by hand, so the fake-iCloud tests carry over. No go-webdav |
| family-hub-client | `family-hub/go/hub` v0.2.0, and its fake hub for the tests |

**Missing or too weak:** no Go library matches `recurring-ical-events` or `x-wr-timezone`, so that part is our own
code (approach 1). Custom time zones would have been the hardest part, and they are left out (below). Nothing else is
missing. go-ical is kept up (last change 2026-11-12) and its newest version is pinned.

**rrule-go is copied and owned** (Andreas, 2026-12-18). Its last release, v1.8.2, is from January 2023, and its
README calls it unmaintained. The maintained fork `kentonium3/rrule-go` (MIT) lists bugs in it that hit rules we must
match. The fork itself is two months old, has grown to 4,600 lines and changes weekly, so we don't follow it either.
Instead, v1.8.2 goes into `backend-go/internal/rrule` with its MIT notice:

- **Stripped** from about 1,800 to about 1,000 lines. It keeps the engine (`rrule.go`, without BYEASTER, which isn't
  iCalendar), the reading of rule text, and the helpers that are used. It drops `rruleset.go` (our expansion does
  RDATE and EXDATE), rule writing, and Before/After/String. HOURLY and finer, BYHOUR/BYMINUTE/BYSECOND, BYWEEKNO and
  BYYEARDAY stay: they share the engine's core.
- **Four fixes taken by hand from the fork,** credited in the file:
  - UNTIL stops the search in every zone. In the original, a rarely matching zoned rule with UNTIL searched until
    the year 9999.
  - BYDAY with numbered and plain days mixed matches either.
  - An occurrence in the summer-time gap is produced, not dropped.
  - A date-only EXDATE removes the occurrence on that date. This one is in our expansion, since the set is ours.
- **A step budget** inside the iteration. A rule that needs more than a fixed number of steps stops with an error,
  and only its event is skipped, as in Python. Go can't stop a looping goroutine from outside, so this must be in the
  code.
- **The upstream tests** for what we keep are kept, as a second check beside the comparison with Python.

## Time zones

The planner's zone is `TZ` (default Europe/Zurich), as now.

- A time with a standard zone name (`TZID=Europe/Zurich`, `TZID=America/New_York`) is read in that zone and shown in
  the planner's zone, as in Python.
- A UTC time (`…Z`) is shown in the planner's zone, after the `X-WR-TIMEZONE` rule above.
- A time without a zone (floating) counts as the planner's zone, as in Python.
- **Any other zone name** (Windows names like `W. Europe Standard Time`, or a zone a feed defines itself in a
  VTIMEZONE) **counts as the planner's zone.** Python converted these through icalendar's Windows-name table or the
  VTIMEZONE definition. This is a deliberate difference (Andreas: all times are local Zurich time). The existing
  Windows-name test still passes, because it expects Zurich.

## Proof of the calendar

The same invented feeds go through Python and Go, and the results are compared value by value.

- **Feeds:** `backend-go/internal/ics/testdata/feeds/*.ics`, written by hand. Each covers one case:
  - RRULE with EXDATE, a moved occurrence (RECURRENCE-ID) and a cancelled one;
  - all-day events, single and repeating, including over a summer-time switch;
  - events across the switch to and from summer time (March and October), timed and repeating;
  - X-WR-TIMEZONE with UTC times and a weekly rule across the switch;
  - events over midnight and over several days;
  - DURATION instead of DTEND, and neither;
  - COUNT, UNTIL, without an end; RDATE, also before the rule's first date;
  - floating times, UTC times, a Windows zone name (this one is expected to differ from Python and is checked against
    Zurich);
  - broken feeds: an HTML sign-in page, an empty answer, a byte-order mark, one event with a bad date or rule among
    good ones, a missing DTSTART.

  Every case from `tests/test_ics.py` becomes a feed here too.
- **Random rules:** a seeded generator writes about 300 repeat rules (FREQ, INTERVAL, BYDAY with numbers, BYMONTHDAY
  including negative, BYSETPOS, BYWEEKNO, WKST, COUNT/UNTIL, EXDATE) into feeds. This is where rrule-go and dateutil
  could quietly differ.
- **When Go and Python differ** (Andreas, 2026-12-18):
  - Rules calendar apps create must match exactly: DAILY, WEEKLY, MONTHLY and YEARLY with INTERVAL, BYDAY (also with
    a number, like `2TU` or `-1FR`), BYMONTHDAY, BYMONTH, BYSETPOS, COUNT, UNTIL, WKST and EXDATE/RDATE. A difference
    there is fixed in Go, in our copy `internal/rrule` if the difference is there.
  - Rare parts (BYWEEKNO, BYYEARDAY, BYHOUR/BYMINUTE/BYSECOND, HOURLY and finer): a difference is listed under
    "Deliberate differences" with the rule and both results, and Andreas approves each one in the PR. The generator
    keeps these rules, so the proof names every gap instead of hiding it.
- **Reference results:** `scripts/ics-reference.py` runs Python's `ics.parse` and `ics.expand` on every feed, at a fixed
  "now" and for fixed ranges (one month, the 62-day maximum, ranges around each summer-time switch). It writes JSON
  next to the feeds: per series `uid`, `first_start`, `last_end`; per occurrence `uid`, `start`, `end`, `all_day`,
  `title`, `location`, `description`, in Python's text forms. The results are committed. The script runs in Docker
  while Python is still in the repo.
- **Go test:** `TestFeedsMatchPython` runs the same feeds through Go and compares each value with the JSON, listing
  every difference. The feeds expected to differ (zone names) carry their expected Go results in their own JSON,
  marked so.
- **On the API** (my call): `scripts/ics-reference.py` also loads chosen feeds into two calendars of a throwaway
  in-memory database and writes what Python's `occurrences.between` returns, including an event in both calendars.
  A Go test compares `/api/events` with it: the merged entries (key `uid|start`, `calendar_ids`) and their order
  (all-day first, then start, then title). No Python server or fake sources are needed for this.
- **Lenient reading** (my call): go-ical is stricter than icalendar. A small pass in front of it unfolds lines, reads
  property names in any letter case and skips a line it can't read, so one bad line costs at most its event, as in
  Python. The broken-feed cases prove it.

## Encryption

`cryptography` is used only to encrypt the stored calendar logins (the Google secret address, and the iCloud Apple ID
and app password as JSON): AES-256-GCM. A token is `v1:` + base64(12-byte nonce, ciphertext, 16-byte tag), with no
associated data. The key is 32 bytes, base64 in `ENC_KEY_FILE`. Nothing is signed. The hub login is the hub's
business.

Go does the same with the standard library. It opens tokens Python made, and Python can open Go's. A test proves both
directions with an invented key and tokens made once by Python, committed as fixtures. Go refuses to start without a
usable key, with the same hint as Python (missing, not base64, not 32 bytes). A token that doesn't open becomes
`source_key`.

## How (decided)

- **Stack and layout:** as in family-inventory. The image is `ghcr.io/frankandreas/family-planner/backend-go`, with a
  new CI job beside the Python one.
- **Database:** the same schema. Go reads Alembic's `alembic_version`:
  - `0002` (Python's newest): it makes a backup (`planner-before-migration-*.db`), then in one transaction deletes all
    stored events (`series`), clears `sources.content_hash` and `calendars.ctag` so the first sync fetches everything,
    and sets the version to `0003`. Sources, logins, calendars and their settings, people and settings stay.
  - `0003`: opens as is.
  - Anything else: refuses to start.
  - A new database gets the schema as Python creates it at `0002` (checked with `dump-schema.sh`), then the same step.

  WAL and foreign keys on, as now. After the switch, Python refuses this database because it doesn't know `0003`. That
  is intended: the way back is the backup. Python writes a backup (`planner-before-migration-*.db`, a copy of the `0003`
  database, unusable for the way back) at every start it then refuses.
- **Stored series:** Go writes its own VCALENDAR text per UID (the event with its overrides and the time zones it uses),
  as Python does, and expands it when a screen asks. `first_start`/`last_end` are naive UTC as now.
- **Logins:** the hub client, the `hub_session` cookie or `Authorization: Bearer`, the CSRF header
  (`X-Requested-With: planner` on changes with the cookie), `X-Hub-Renew`, the people refresh (once a minute, 10 s
  back-off, one at a time, waiting for a running one when someone is new) and the forced refresh when a person's look
  differs. Also `home_only`: `Cf-Connecting-Ip` gets 403 `outside`, an unknown host 400 `bad_host`, `/health` always
  answers. Their refusal tests are ported.
- **Sync:** per source one sync at a time. A manual sync during the scheduler's sync waits and takes its result. The
  scheduler runs every 300 s (off with `SYNC_DISABLED=1`), makes the nightly backup after 03:00 local (keeps 14), and
  stop lets a running sync finish for up to 30 s. Errors become the codes `source_unreachable`, `source_auth`,
  `source_not_found`, `source_invalid` and `source_key`, logged with the source id and error type only, never a URL,
  password or message.
- **Backups:** `backup <path|->` and `restore <path|->` commands in the binary (brightville `4905f74`: VACUUM INTO +
  quick_check; restore refuses a file that isn't the planner's database or has a newer version), since the Go image has
  no Python for `nas-update.sh`.
- **Memory:** `GOMEMLIMIT=64MiB`. The biggest work is a sync of a large feed (invented, about 5 MB and 3,000 events,
  a third repeating) and a 62-day `/api/events`. Pass marks (my call, from the earlier moves): at most 25 MiB at rest,
  at most 35 MiB 30 s after the large sync, and never above the limit during it. Brightville's `memtrim` is in place
  (the 30 s mark failed without it): it gives memory back a second after a sync and after an `/api/events` answer over 1 MiB.
- **Tests:** each Python test file is ported 1:1 (`test_foo_bar` → `TestFooBar`, same assertions), with fake sources
  in place of `tests/fake_sources.py`.
- **Browser tests:** `e2e/playwright.config.ts` starts the Go backend instead of uvicorn, and `serve_ics.py` becomes a
  small Node script.
- **The switch:**
  - The compose healthcheck becomes a line that works for both images.
  - `GOMEMLIMIT=64MiB`.
  - `nas-update.sh` is adapted from brightville's (`7d6810a`) with its test, because today's version runs Python in
    the container for the backup.
  - README_DOCKER gets a "Trying the Go backend" checklist. `scripts/deploy-nas.sh` exists, so the switch is one step
    on the NAS.

## Tasks

1. Skeleton: module, config and the window (3 months back, 13 ahead), database open and the `0003` step, health,
   `home_only`, encryption and the key check at start, `backup`/`restore` commands, Dockerfile, CI job.
2. Logins: hub client, auth, `/api/me`, `/api/hub`, people refresh. → `migration-reviewer`.
3a. Repeat rules: `internal/rrule` copied from rrule-go v1.8.2, stripped, the four fixes, the step budget, the
   upstream tests.
3b. Calendar: `ics` parse and expand, the feeds, the random rules, `scripts/ics-reference.py` and its results,
   `TestFeedsMatchPython`. → `migration-reviewer` (covering 3a and 3b).
4. Sync: HTTP client, Google, CalDAV, importer, per-source locks, scheduler with the nightly backup. →
   `migration-reviewer`.
5. Screen and settings API: `/api/events`, `/api/calendars`, `/api/config`, sources, calendars, people, settings.
6. Proof against Python (`migration-verifier`): test parity, contract check with data swap (a Python-made invented
   database opened by Go), API types, memory including a large-feed sync and memory again 30 s after it.
7. The switch files above, and the browser tests on Go.

Each task goes to the `go-porter` helper. One `migration-reviewer` run on the whole branch comes before the PR.

## Deliberate differences

The calendar differences below (mixed BYDAY, the summer-time gap, the step budget, numbered weekdays too big,
BYEASTER, `X-WR-TIMEZONE` with a non-standard name) were approved by Andreas on 2026-12-18.

- No way back on the same database: Go moves it to `0003` and drops the stored events; they come back at the first
  sync. Until that sync ends (seconds), the wall shows no events.
- Zone names that aren't standard (Windows names, feed-defined zones) count as the planner's zone.
- Numbered and plain weekdays in one BYDAY (`FREQ=MONTHLY;BYDAY=-5MO,TU`): Go gives the days of either kind, as RFC 5545
  says. dateutil (Python) only keeps days that are both, so it gives no date of either kind (only DTSTART is shown). This is the fix taken from
  the fork (issue #48). Feed `monthly-mixed-byday`; no calendar app writes this.
- An occurrence at a local time that doesn't exist (02:30 on the night to summer time): the moment is the same as
  Python's, 01:30 UTC, but Go says `03:30:00+02:00` where Python says `02:30:00+01:00`. The end is one hour later in
  Go than in Python that day, because Go adds the length to the 03:30 it has, Python to the 02:30 it had. Feed
  `timed-in-summer-gap`.
- The step budget (100,000 periods, and 1,000,000 dates per call) skips a rule for every minute that starts more than 69
  days before the window (HOURLY: 11 years), where Python shows it. It also skips a bounded rule whose UNTIL lies far
  ahead (DAILY with UNTIL more than 273 years on), because the series bounds expand it from DTSTART to its end, and a
  rule that produces more than a million dates in one call. Rules with BYHOUR, BYMINUTE or a day filter jump over the days that don't
  match and don't hit it. Feed `minutely-every-minute`. The 400 random rules, rare parts included, have no difference,
  so `accepted.json` is empty.
- A numbered weekday too big for its period: `BYDAY=-6MO` and `-12FR` give only DTSTART in both (Go skips such a day);
  `BYDAY=10MO` raises IndexError in Python, so its event is skipped, where Go shows DTSTART. Feed `numbered-byday-too-big`.
- BYEASTER (dateutil) isn't iCalendar: Go skips the event ("unknown property"), Python expands it.
- `X-WR-TIMEZONE` with a name that isn't a standard zone counts as the planner's zone; Python raises and the sync of
  that feed fails.
- `go.mod` keeps `github.com/teambition/rrule-go` as an indirect module because go-ical imports it (approved by
  Andreas, 2026-12-18). None of our packages may import it: `TestNoPackageImportsUpstreamRrule` checks this.
- Sync limits (approved by Andreas with PR #59, 2026-12-18): a response body is capped at 32 MiB (more is `source_invalid`, nothing replaced)
  and a request ends after 2 minutes in all, beside httpx-like 20 s per phase (dial, TLS, headers, and 20 s without a byte
  of the body). Python has neither cap nor total, so a source that never stops keeps its lock, and with it every later
  source and the nightly backup, or fills the memory of the container.
- Sync writes (approved by Andreas with PR #59, 2026-12-18): a Google import (calendar, series and content hash) is one transaction where
  Python commits twice; CalDAV's calendar changes (new, renamed, removed) are committed before the events are fetched, as
  Python's pending changes end up committed with the first calendar or the error.
- A sync that is cancelled (shutdown, a caller that hung up) records nothing on the source; Python has no such case.
- `Stop` runs beside the HTTP `Shutdown`, not before it, and after 30 s cancels the running sync (Python can't stop its
  thread). This needs compose's `stop_grace_period` of 40s.
- Start and restore (Task 1): a non-empty database without `alembic_version` is refused at start; `restore` accepts a `0002` and a `0003` database; an unknown `TZ` refuses the start.
- The key and the stored logins (Task 1): a key file with a line break inside counts as not base64; a stored token that is too short, or opens to bytes that are not UTF-8, is `source_key`.
- The hub's colour `""` (hub client v0.2.0) is stored as NULL and sent as `null`; Python keeps `""` (`/api/people`, the `people` table).
- Order of refusals (Task 2): an unreadable JSON body on a route that needs a login: 401 or 403 first, then 422; Python reads the body first and says 422.
- `HEAD` on the read routes (`/api/events`, `/api/calendars`, `/api/config`, `/api/hub`, `/api/me`, `/api/sources`, `/health`) answers 200 as `GET` does without a body; Python answers 405.
- Strict JSON types (Task 5): Go refuses where Pydantic's lax mode coerces (`"visible": 1`, `"true"`, `"person_id": "1"` or `1.0`, `"enabled": "false"`); 422 with Huma's list, where Python reads the value.
- `/api/events` dates are exactly `YYYY-MM-DD`; Pydantic also reads a timestamp, `20261201`, an ISO week, a date with a time, and padded text. Year 0 is refused by both (422); `from=0001-01-01` is Python's 500 (an overflow in its zone conversion), Go's empty list.
- The wording of a 422's list (`msg`, `type`) is Huma's, never the input; the status and that `detail` is a list are the same.
- A source deleted while its sync runs: the route answers 404 `not_found`; Python's answer is a 500.
- Answers of the framework (found by the proof; the frontend never meets them): a path that is no route and a method that is not a route's (404, 405) answer in plain text (`404 page not found`, `Method Not Allowed`) where Python says `{"detail": "Not Found"}`, and a 405's `Allow` lists `HEAD`; `/api/sources/` with a slash is a 404 where Python redirects (307); a malformed `Host` header is refused by Go's own server (400, its own text); a JSON body sent without a content type is read, with `text/plain` or a form it is 415 (Python: 422); a body that is not UTF-8 (Python 400), contains `NaN` (Python 500) or starts with a byte order mark (Python reads it) is a 422 in Go.
- Whole numbers in a path (`/api/sources/2.0`, one beyond 64 bits): Go 422 `invalid integer`; Python reads `2.0` as 2 (then 404) and answers 500 for the big one.
- The step budget (see above) also ends a repeating event asked for far in the future: a weekly event in a week more than about 1,900 years ahead (a daily one: 270), such as `/api/events?from=4000-06-07&to=4000-06-14`, is empty in Go. Python shows it (and needs about 250 MB at year 9000).
- The stored text of an iCloud login is JSON without the spaces Python writes after `:` and `,`; both read either.- The nightly backup (`VACUUM INTO`) runs on the one shared connection, so requests of the wall wait for it for a few seconds
  around 03:00; Python used a connection of its own.
- `restore` keeps the copy of a damaged database with mode 0600; Python's `shutil.copy2` keeps the original mode.

## Left to the builder

The package layout inside `backend-go/`, how the sqlc queries are split, naming, the exact feeds and ranges beyond
those listed. The plan fixes the task briefs.

## Andreas's alone

Approving this design and the plan, merging, making the `backend-go` package public, and everything on the NAS.
