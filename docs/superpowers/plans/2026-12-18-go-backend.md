# The planner's backend in Go: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Go backend in `backend-go/` that replaces the Python one on the NAS: the same API, database file, frontend
and environment variables, much less memory.

**Architecture:** family-inventory's `backend/` is the blueprint: Huma on net/http, sqlc over one SQLite connection,
slog, the hub client from the shared module. The calendar logic is `internal/ics` (go-ical + our own copy of rrule-go in
`internal/rrule` + our own expansion), proven against Python with committed reference results. Sync, scheduler and backups live in the same
process, as in Python.

**Tech Stack:** Go (`go 1.26.10` in go.mod, image `golang:1.27.5-trixie`), Huma v2.41.0, sqlc v1.31.1 (in
`dev.Dockerfile`), mattn/go-sqlite3 v1.14.55, `github.com/frankandreas/family-hub/go` v0.2.0,
`github.com/emersion/go-ical` (newest pseudo-version, 2026-11-12 at writing), `internal/rrule` (copied from
`github.com/teambition/rrule-go` v1.8.2, not a dependency), `log/slog`, standard `testing`.

**Spec:** `docs/superpowers/specs/2026-12-18-go-backend-design.md`

## Global Constraints

- Python (`backend/`, `tests/`) is the reference and is not changed, except `scripts/ics-reference.py` (new) and the
  browser tests in Task 7. Where this plan and Python disagree, Python wins, except the spec's "Deliberate
  differences".
- Test data is invented only. Never read `backend/data`, `data/`, `secrets/` or any `.env`.
- All Go commands run through `scripts/go-dev.sh` (copied from family-hub, `GO_DIR=backend-go`). Python runs only in
  Docker (`python:3.15-slim`, as `backend/Dockerfile`). Check `df -h /home` before building an image; stop under 3 GB.
  Never `docker prune`; never touch containers you didn't start.
- Schema: Alembic's `alembic_version`. `0002` is moved to `0003` (backup first, then series deleted,
  `sources.content_hash` and `calendars.ctag` set to NULL); `0003` opens; anything else is refused at start.
- Stored times: naive UTC as `YYYY-MM-DD HH:MM:SS.ffffff`; booleans 0/1.
- API times: as Python's `isoformat()`. A timed event is `2026-11-05T09:00:00+01:00`, an all-day one `2026-11-05`, and
  `last_success_at`/`synced_at` are `…+00:00`. An end is exclusive, as in iCalendar.
- Errors: `{"detail": "<code>"}` with Python's status and code.
- No URL, password, Apple ID, token or exception message in a log, an error or an answer. Log the source id and the
  error type only.
- One SQLite connection: no HTTP (sources, hub) and no bcrypt or file read inside a transaction.
- A write finishes when the client hangs up (detached context).
- Time zones: standard zone names and UTC are converted to `TZ` (default Europe/Zurich, `time/tzdata` embedded);
  floating times and any other zone name count as `TZ`.
- Rule parity (Andreas, A): DAILY/WEEKLY/MONTHLY/YEARLY, INTERVAL, BYDAY with or without a number, BYMONTHDAY, BYMONTH,
  BYSETPOS, COUNT, UNTIL, WKST, EXDATE, RDATE must match Python. A difference in BYWEEKNO, BYYEARDAY, BYHOUR/BYMINUTE/
  BYSECOND or HOURLY and finer goes to `accepted.json` and the spec's "Deliberate differences", for Andreas to
  approve in the PR.
- Repeat rules come from our own `backend-go/internal/rrule`, copied from teambition/rrule-go v1.8.2 (MIT notice
  kept). `go.mod` has no rrule-go module, neither the original nor a fork. Fixes taken from `kentonium3/rrule-go` are
  copied by hand and credited in a comment.
- Each porter stages by path (`git add <files>`), never `git add -A`/`-a`, and ends its task with one commit. Commit
  messages follow Conventional Commits with the session's trailers.

## Review Focus

1. **A feed with one bad line among hundreds of good events** (a property in lowercase, a broken fold, a date like
   `20261340`): every other event is shown, as in Python. → Task 3b, `TestOneBadLineCostsOnlyItsEvent`.
2. **A weekly event created in Google in winter, viewed in summer** (UTC times, `X-WR-TIMEZONE:Europe/Zurich`): it
   stays at the same local hour. → Task 3b, feed `xwr-weekly-over-dst.ics`.
3. **A parent clicks "Jetzt aktualisieren" while the scheduler is syncing the same source**: one download, both see
   the result, no "database is locked". → Task 4, `TestASyncThatWaitedForAnotherUsesItsResult`.
4. **iCloud or Google is slow** (20 s per request) while the wall asks for events: the wall answers at once. →
   Task 4, `TestEventsAnswerDuringASlowSync`.
5. **The first start of Go on the NAS database**: the wall is empty only until the first sync ends. Sources and
   settings are all there, logins open with the existing key. → Task 1, `TestSetupMovesPythonsDatabaseTo0003`, and
   Task 6 (data swap).

## Files

| Where | What |
|---|---|
| `scripts/go-dev.sh` | from family-hub, `GO_DIR=backend-go` |
| `backend-go/cmd/planner` | `serve` (default), `healthcheck`, `openapi`, `backup <path\|->`, `restore <path\|->` |
| `internal/config` | env, `TZ`, window, themes |
| `internal/db` (+ `q/` from sqlc, `schema.sql`, `queries/*.sql`) | open, setup and `0003`, backup/restore, time type |
| `internal/crypto` | AES-256-GCM, key |
| `internal/nightly` | nightly backups in `data/backups` |
| `internal/apierr`, `internal/pytext` | from family-inventory |
| `internal/auth`, `internal/people` | hub login, CSRF, renew, people refresh |
| `internal/rrule` | our copy of rrule-go v1.8.2: the repeat-rule engine |
| `internal/ics` (+ `testdata/`) | read, write, expand; the proof |
| `internal/sources` (`fetch.go`, `google.go`, `caldav.go`, `importer.go`), `internal/sources/fakeweb` | sync and its fakes |
| `internal/scheduler` | the 300 s loop and the 03:00 backup |
| `internal/occurrences` | the screens' merged events |
| `internal/api`, `internal/apitest` | routes; test world (fake hub, fake web, database) |
| `scripts/ics-reference.py` | Python's reference results |

---

### Task 1: Skeleton, database, encryption, backups

**Files:** `scripts/go-dev.sh`; `backend-go/{go.mod,Dockerfile,dev.Dockerfile,sqlc.yaml}`; `cmd/planner/main.go`;
`internal/{config,db,crypto,nightly,apierr,pytext,api}`; `internal/apitest/apitest.go`;
`.github/workflows/pr-checks.yml` (job `backend-go`: vet + tests in the dev image); `.github/workflows/ci-cd.yml`
(image `backend-go` in the matrix).

**Interfaces (produces):**
- `config.Env(name, def string) string`, `config.TZ() *time.Location` (refuses an unknown `TZ` at start),
  `config.Window(now time.Time) (start, end time.Time)` (3 months back, 13 ahead, day clamped as `_add_months`),
  `config.DataDir() string`, `config.DefaultLanguage() string`, `config.Themes = []string{"aurora","light","pastel"}`,
  `config.DefaultTheme = "aurora"`.
- `db.Open(url string) (*sql.DB, error)` (`sqlite:///<path>`, creates the folder, WAL, foreign keys,
  `SetMaxOpenConns(1)`); `db.Setup(conn *sql.DB, dataDir string) error`; `db.Head = "0003"`;
  `db.Backup(url, dest string, stdout io.Writer) error`; `db.Restore(url, src string, stdin io.Reader) error`;
  `db.UTCTime` (Scan/Value in the stored format, JSON as `+00:00`).
- `crypto.LoadKey() ([]byte, error)`, `crypto.Encrypt(plain string) (string, error)`,
  `crypto.Decrypt(token string) (string, error)`, `crypto.ErrKeyMissing`, `crypto.ErrCannotDecrypt`.
- `nightly.Make(conn *sql.DB, reason string) (string, error)`, `nightly.Prune(keep int) error` (`Keep = 14`),
  `nightly.LastDay() (civil date, ok bool)`. Names `planner-<reason>-YYYYMMDD-HHMMSS-ffffff.db` in the planner's zone.
- `api.New(deps api.Deps) http.Handler` with `/health` and the `home_only` middleware (`Cf-Connecting-Ip` → 403
  `outside`; host not in `ALLOWED_HOSTS` → 400 `bad_host`; `/health` exempt; host compared without port, brackets,
  case).
- `apitest.New(t) *apitest.World` (temp data dir, key file, database, handler; later tasks add the fakes).

- [ ] **Step 1:** Copy `scripts/go-dev.sh` and the blueprint files (`dev.Dockerfile`, Dockerfile, `apierr`, `pytext`,
  `db` open/backup) from family-inventory/brightville, renamed. The schema in `internal/db/schema.sql` is the one
  Python creates at `0002` (`tests/test_migrations.py` checks the tables; the naming convention gives the constraint
  names).
- [ ] **Step 2: Port the tests (failing).** `test_health.py`, `test_outside.py`, `test_crypto.py`,
  `test_migrations.py`, `test_backup.py`, `test_settings_store.py` → `TestFooBar`, same assertions. Add:
  - `TestSetupMovesPythonsDatabaseTo0003`: a `0002` database with an invented source, calendar, series, person and
    settings row → after `Setup` there is a `planner-before-migration-*.db`, `series` is empty, `content_hash` and
    `ctag` are NULL, everything else is unchanged, and `alembic_version` is `0003`.
  - `TestSetupRefusesOtherVersions` (`0001`, `0004`, no version on a non-empty database).
  - `TestFreshDatabaseIsPythonsSchemaAt0003`: the schema dump equals the Python one (fixture
    `testdata/schema-0002.sql`, made once by Python in Docker) apart from the version row.
  - `TestDecryptOpensPythonTokens` and `TestPythonOpensGoTokens`: fixtures `internal/crypto/testdata/` with an
    invented key, three tokens made by Python's `crypto.encrypt`, and a small Python check run once in Docker for Go's
    tokens (its output committed as `go-tokens-opened.txt`).
  - `TestRestoreRefusesAForeignOrNewerDatabase`.
- [ ] **Step 3:** Run `scripts/go-dev.sh go test ./...` and see the new tests fail.
- [ ] **Step 4: Implement.** `serve` refuses to start without a usable key, with Python's hint text (missing, not
  base64, not 32 bytes). Then `Setup`, then listen on `:8000`. On SIGTERM: stop the scheduler (Task 4), then wait for
  `Shutdown` to finish.
- [ ] **Step 5:** `scripts/go-dev.sh go vet ./... && scripts/go-dev.sh go test ./...` pass; `docker build -f
  backend-go/Dockerfile backend-go` builds (check `df -h /home` first).
- [ ] **Step 6:** Commit `feat(backend-go): skeleton, database, encryption and backups`.

### Task 2: Logins → `migration-reviewer`

**Files:** `internal/auth/auth.go`, `internal/people/people.go`, `internal/api/me.go`, `internal/api/hub.go`, tests
beside them; `internal/apitest` gets the fake hub from `family-hub/go/hub/fakehub`.

**Interfaces:**
- Consumes: `db`, `apierr`, `api.New`.
- Produces: `auth.Current(ctx, r *http.Request) (people.Person, error)` (sets `X-Hub-Renew: 1` through Huma's
  response); `auth.RequireParent`; `people.Refresh(ctx, login hub.Login, force bool) (ran bool, err error)`,
  `people.WaitForRunning(timeout time.Duration)`, `people.Person{ID, HubID int; Name, Role string; Color, Language,
  Theme *string; IsActive bool}`.

- [ ] **Step 1: Port `test_hub_login.py`** (24 tests) 1:1, including the forced refresh on a changed look, the outage
  during a look-only refresh, the CSRF refusals (`csrf` with the cookie and without `X-Requested-With: planner` on
  POST/PATCH/DELETE; bearer exempt), `not_logged_in` with `WWW-Authenticate: Bearer`, `no_access`, `parents_only`,
  `hub_unavailable` 503.
- [ ] **Step 2:** Run them and see them fail.
- [ ] **Step 3: Implement** `auth.go` as `auth.py`'s `_resolve`, in the same order of checks. The forced-look memory
  is keyed by person id and `hub.Key(login)`. The people refresh runs once a minute, with a 10 s back-off after a hub
  failure and one refresh at a time (`sync.Cond`). The hub call happens outside any transaction; `_apply` is one
  transaction and retries once on a UNIQUE conflict. An unknown role counts as CHILD; a language other than de/en
  is NULL. `/api/me` sends `theme` or `"aurora"`. `/api/hub` returns `login_url` and `logout_url` (`<public>/logout`).
- [ ] **Step 4:** All tests pass.
- [ ] **Step 5:** Commit `feat(backend-go): hub logins`.
- [ ] **Step 6:** Run `migration-reviewer` on this task (logins, CSRF, hosts). Fix its findings before Task 3.

### Task 3a: Repeat rules (`internal/rrule`)

**Files:** `internal/rrule/{LICENSE,README.md,rrule.go,str.go,util.go}` and the kept upstream tests
(`rrule_test.go`, `str_test.go`).

**Interfaces:**
- Produces: `rrule.ROption` (Freq, Dtstart, Interval, Wkst, Count, Until, Bysetpos, Bymonth, Bymonthday, Byyearday,
  Byweekno, Byweekday, Byhour, Byminute, Bysecond); `rrule.StrToROptionInLocation(text string, loc *time.Location)
  (*rrule.ROption, error)`; `rrule.NewRRule(opt rrule.ROption) (*rrule.RRule, error)`;
  `(*rrule.RRule).Between(after, before time.Time, inc bool) ([]time.Time, error)` and
  `(*rrule.RRule).All() ([]time.Time, error)`; `rrule.ErrTooManySteps`. Unlike upstream, both return an error so the
  step budget can stop them.

- [ ] **Step 1: Copy.** Take `rrule.go`, `str.go`, `util.go` and their tests from the module cache
  (`scripts/go-dev.sh go mod download -json github.com/teambition/rrule-go@v1.8.2`). Add the MIT `LICENSE`, and a
  `README.md` naming the source version and listing every change since then. Package `rrule`.
- [ ] **Step 2: Strip.** Remove BYEASTER, rule writing (`String`, `RRuleString`), `Before`/`After`, `Set` and
  `rruleset.go`, `StrToRRuleSet*` and `StrToDates*`, along with their tests. Keep HOURLY and finer,
  BYHOUR/BYMINUTE/BYSECOND, BYWEEKNO and BYYEARDAY. The kept upstream tests pass: `scripts/go-dev.sh go test
  ./internal/rrule/`.
- [ ] **Step 3: Failing tests for the fixes**, each with its upstream case in a comment:
  - `TestUntilStopsAZonedRuleThatRarelyMatches`: DTSTART `TZID=Europe/Zurich` 2026-11-05 09:00,
    `FREQ=DAILY;BYMONTH=2;BYMONTHDAY=30;UNTIL=20270101T000000Z` gives no dates within 100 ms.
  - `TestMixedNumberedAndPlainWeekdays`: `FREQ=MONTHLY;BYDAY=-5MO,TU` from 2026-11-03 gives every Tuesday of
    2026-12, a month without a fifth-last Monday.
  - `TestOccurrenceInTheSummerTimeGap`: DTSTART Zurich 2027-03-27 02:30, `FREQ=DAILY;COUNT=3` gives three dates,
    the second on 2027-03-28. Its time must equal Python's; the reference script in Task 3b also checks it.
  - `TestStepBudgetStopsANeverMatchingRule`: `FREQ=YEARLY;BYMONTH=2;BYMONTHDAY=30` without an end returns
    `ErrTooManySteps` within 100 ms.
- [ ] **Step 4: Implement the fixes.** Read the matching changes in `kentonium3/rrule-go` (v1.13.0 CHANGELOG: UNTIL
  in every time zone #46, mixed BYDAY #48, nonexistent local time in v1.10.0) and port only those lines. Credit them
  in a comment. Add a step counter in the iterator: a fixed budget of 100,000 period steps per call. The date-only
  EXDATE fix belongs in Task 3b's expansion.
- [ ] **Step 5:** All `internal/rrule` tests pass, and `go.mod` has no rrule-go.
- [ ] **Step 6:** Commit `feat(backend-go): own copy of rrule-go with four fixes`.

### Task 3b: Calendar → `migration-reviewer`

**Files:** `internal/ics/{read.go,write.go,expand.go,zones.go}`, `internal/ics/ics_test.go`,
`internal/ics/feeds_test.go`, `internal/ics/testdata/{feeds,random}/`, `scripts/ics-reference.py`.

**Interfaces:**
- Consumes: `internal/rrule` from Task 3a.
- Produces: `ics.ErrNotACalendar`;
  `ics.Parse(text string, window [2]time.Time, zone *time.Location) ([]ics.Series, error)`;
  `ics.Series{UID, ICS string; FirstStart time.Time /* UTC */; LastEnd *time.Time /* nil: no end */}`;
  `ics.Expand(seriesICS string, start, end time.Time, zone *time.Location) ([]ics.Occurrence, error)`;
  `ics.Occurrence{UID, Title, Location, Description string; Start, End time.Time; AllDay bool}` with
  `StartText()`/`EndText()` in Python's isoformat (date only when `AllDay`).

- [ ] **Step 1: `scripts/ics-reference.py`**, run as `docker run --rm -v "$PWD":/src -w /src python:3.15-slim sh -c
  'pip install -q -r backend/requirements.txt && TZ=Europe/Zurich python -I scripts/ics-reference.py'`. It puts
  `backend/` on `sys.path` and fixes "now" at 2026-11-15 12:00 Zurich, so the window is 2026-08-15 to 2027-12-15.
  - For each `testdata/feeds/*.ics` it writes `<name>.json`: `{"series": [{uid, first_start, last_end}],
    "ranges": [{"from", "to", "occurrences": [{uid, start, end, all_day, title, location, description}]}]}`, or
    `{"error": "not_a_calendar"}`.
  - The ranges are 2026-10-01–2026-11-01, 2027-03-01–2027-04-01, 2027-10-15–2027-12-16 (62 days) and the whole
    window. Times are in Python's text forms.
  - With `--random` it first writes `testdata/random/NNN.ics`: 300 rules from seed 20261218, made of the parts in
    the Global Constraints, each with EXDATE on its second occurrence in half the cases. Then it writes their JSON.
  - It also writes `testdata/api/merged.json`: `occurrences.between` over `two-calendars-a.ics` and
    `two-calendars-b.ics` loaded into two calendars of an in-memory database, for 2026-11-01–2026-12-01.
- [ ] **Step 2: Write the feeds by hand,** one case each, invented titles and UIDs:
  - `weekly-exdate-moved-cancelled`, `cancelled-single`;
  - `allday-single`, `allday-weekly-over-dst`, `allday-multi-day`;
  - `timed-over-dst-march`, `timed-over-dst-october`, `daily-over-both-switches`;
  - `xwr-utc-single`, `xwr-weekly-over-dst`;
  - `over-midnight`, `over-several-days`, `duration-instead-of-dtend`, `no-dtend-no-duration`;
  - `count`, `until-utc`, `until-local`, `unbounded`, `rdate`, `rdate-before-first`, `override-before-first`;
  - `this-and-future`, `floating`, `utc`, `new-york`, `windows-zone`, `custom-vtimezone`;
  - `html-page`, `empty-answer`, `bom`, `empty-vcalendar`, `one-bad-event`, `missing-dtstart`, `lowercase-property`,
    `broken-fold`;
  - `two-calendars-a`, `two-calendars-b` (one shared UID and start);
  - plus one feed per case in `tests/test_ics.py` not covered above.

  Run the script and commit the feeds and JSON before writing Go.
  - For `windows-zone` and `custom-vtimezone`, hand-write `<name>.go.json` with the Zurich reading. The test prefers
    it over the Python file.
  - `testdata/random/accepted.json` starts as `[]`.
- [ ] **Step 3: Write the failing tests.**
  - `ics_test.go` ports `test_ics.py` 1:1.
  - `feeds_test.go` has `TestFeedsMatchPython`, which compares every feed and range value by value and reports each
    difference with feed, range, uid and field.
  - `TestRandomRulesMatchPython` fails on any difference except one listed in `accepted.json`, and refuses an entry
    there that uses only must-match parts.
  - `TestOneBadLineCostsOnlyItsEvent`.
- [ ] **Step 4: Implement.**
  - **Reading:** strip the byte-order mark. Anything not starting with `BEGIN:VCALENDAR` is `ErrNotACalendar`. A
    lenient pass (unfold, upper-case names, drop unreadable lines) comes before `go-ical`. Group VEVENTs by UID, and
    skip a group that fails (warn with the error type).
  - **X-WR-TIMEZONE:** a UTC value becomes the same moment in that zone, in DTSTART, DTEND, RECURRENCE-ID, EXDATE,
    RDATE and UNTIL, as `x_wr_timezone.to_standard` does.
  - **Expanding:** `rrule` gives the RRULE dates in DTSTART's zone. Our code adds RDATE and removes EXDATE; a
    date-only EXDATE removes every occurrence on that date. A rule that fails (`ErrTooManySteps`, a bad rule) skips
    only its series. Overrides replace their RECURRENCE-ID
    (and with `RANGE=THISANDFUTURE` the later ones, if Python does). `STATUS:CANCELLED` is dropped. The end is DTEND,
    else DTSTART+DURATION, else +1 day for a date and +0 for a time. An occurrence is kept when it overlaps
    [start, end) exactly as `recurring_ical_events.between`; the reference JSON settles the zero-length and boundary
    cases.
  - **Parse bounds:** an unbounded rule gives `LastEnd` nil, and `FirstStart` is the earliest DTSTART/RDATE/override.
    It is expanded once over the window to prove it works. Otherwise the bounds come from all occurrences. A series
    outside the window is dropped.
  - **Writing:** one VCALENDAR per UID with PRODID `-//family-planner//series//DE`, VERSION 2.0, the used VTIMEZONEs
    and the components.
- [ ] **Step 5:** All tests pass. Any accepted random difference is listed in `accepted.json` with the rule and both
  results, and copied into the spec's "Deliberate differences".
- [ ] **Step 6:** Commit `feat(backend-go): calendar reading and expansion, proven against Python`.
- [ ] **Step 7:** Run `migration-reviewer` on Tasks 3a and 3b: the copy and its fixes against upstream and the
  fork, the proof's coverage, the parity rule A, and time zones. Fix its findings before Task 4.

### Task 4: Sync and scheduler → `migration-reviewer`

**Files:** `internal/sources/{fetch,google,caldav,importer}.go`, `internal/sources/fakeweb/fakeweb.go`,
`internal/scheduler/scheduler.go`, tests beside them.

**Interfaces:**
- Consumes: `ics.Parse`, `crypto.Decrypt`, `nightly.*`, `config.Window`.
- Produces: `sources.Error{Code string}` (codes `source_unreachable`, `source_auth`, `source_not_found`,
  `source_invalid`, `source_key`); `sources.Transport http.RoundTripper` (tests set it);
  `google.Address(url string) string`, `google.Check(ctx, url) ([]ics.Series, error)`;
  `caldav.Discover(ctx, appleID, password string) (home string, cals []caldav.Remote, err error)`;
  `importer.SyncSource(ctx, conn, sourceID int64, force bool) error`, `importer.SyncAll(ctx, conn) error`;
  `scheduler.Start(conn)`, `scheduler.Stop()` (waits up to 30 s).
  - `fakeweb.Web` ports `tests/fake_sources.py`, with `Set`, `Fail`, `DAV.Calendar`, `DAV.Change` and the recorded
    requests and reports.

- [ ] **Step 1: Port the tests** 1:1: `test_google.py`, `test_caldav.py`, `test_sync.py` and `test_scheduler.py`. In
  the scheduler tests, the clock and the 300 s interval are injectable. Add `TestEventsAnswerDuringASlowSync`: a fake
  source blocks for 2 s and `/api/health`-style reads of the database answer within 200 ms. Task 5 changes it to
  `/api/events`.
- [ ] **Step 2:** Run them and see them fail.
- [ ] **Step 3: Implement** as the Python modules.
  - **HTTP:** a 20 s timeout, redirects followed, `User-Agent: family-planner`. A bad URL is `source_invalid`. 401
    and 403 are `source_auth`, 404 and 410 `source_not_found`, any other ≥400 or a network error
    `source_unreachable`.
  - **Google:** `webcal://` becomes `https://`. The hash is SHA-256 of `"<window start date>\n<text>"`.
  - **CalDAV:** the same PROPFIND and REPORT bodies as `caldav.py`, href joined like `urljoin`. A 200 propstat is
    required. A collection whose components exclude VEVENT is skipped. The marker is `"<ctag>|<window start date>"`.
    An empty listing while calendars are kept is `source_invalid`.
  - **Importer:** download outside any transaction. Then replace a calendar's series in one transaction.
  - **Locks:** one per source. A sync that waited takes the result if the source finished after it began waiting.
  - **Errors:** a deleted source is skipped. An unexpected error is `source_invalid`, logged with its type only.
  - **Scheduler:** the backup runs when local time ≥ 03:00 and that day has none yet, never after a stop. When
    `SYNC_DISABLED=1` it doesn't start.
- [ ] **Step 4:** All tests pass, including `test_error_never_contains_secret`, `test_successful_sync_logs_no_secret`
  and `test_password_never_in_error_or_log` (the logs are captured from slog).
- [ ] **Step 5:** Commit `feat(backend-go): calendar sync and scheduler`.
- [ ] **Step 6:** Run `migration-reviewer` on this task (secrets in logs and errors, transactions, locks, writes). Fix
  its findings before Task 5.

### Task 5: Screen and settings API

**Files:** `internal/occurrences/occurrences.go`, `internal/api/{events,calendars,config,sources,settings,people}.go`,
tests beside them.

**Interfaces:**
- Consumes: everything above.
- Produces: `occurrences.Between(ctx, conn, from, to civil date) ([]occurrences.Entry, error)`; the routes `GET
  /api/events?from&to`, `/api/calendars`, `/api/config`, `/api/hub`, `/api/me`, `/api/sources` (GET, POST),
  `/api/sources/{id}` (PATCH, DELETE), `/api/sources/{id}/sync` (POST), `/api/calendars/{id}` (PATCH),
  `/api/people`, `/api/settings` (PATCH); and `api.go` `openapi` output for the type check.

- [ ] **Step 1: Port the tests** 1:1: `test_events_api.py` and `test_settings_api.py`. Add `TestEventsMergeMatchesPython`
  (against `ics/testdata/api/merged.json`: keys, `calendar_ids` sorted, order). Move
  `TestEventsAnswerDuringASlowSync` to `/api/events`.
- [ ] **Step 2:** Run them and see them fail.
- [ ] **Step 3: Implement** as `public_api.py`, `occurrences.py` and `settings_api.py`.
  - **Events:** `bad_range` when `to <= from`, `range_too_long` over 62 days.
  - **Calendar colour:** the active person's colour, or `#64748b` if they have none, else the calendar's own colour,
    else the family colour.
  - **Colours and themes:** `bad_color` for anything but `#rrggbb` (input trimmed and lower-cased); `unknown_theme`.
    The settings row is made on first use.
  - **Adding a source:** POST checks the source before saving, and a failed check gives 422 with its code. A Google
    source then syncs with force. An iCloud source saves its discovered calendars disabled.
  - **PATCH source:** a new URL also clears `content_hash`. iCloud logins merge with the stored ones (or 422
    `source_key`).
  - **Calendars:** PATCH tells an absent `person_id` from `null` (`unknown_person` for an inactive or unknown one).
    Enabling one syncs its source with force.
  - **Order:** source calendars by `(name, id)`, people by name.
- [ ] **Step 4:** All tests pass.
- [ ] **Step 5:** Commit `feat(backend-go): screen and settings API`.

### Task 6: Proof against Python (`migration-verifier`)

**Files:** `scripts/{test-parity.sh,contract-check.sh,contract_session.py,measure-memory.sh,dump-schema.sh}` from
family-hub `1d411b4`, and `scripts/{compare-api-types.sh,api-types.sh}` from family-inventory `9f96093`, adapted;
`scripts/big-feed.py` (invented feed of about 5 MB: 3,000 events, a third repeating).

- [ ] **Step 1: Test parity.** Every Python test has a Go test of the same name, or a reason in the report.
- [ ] **Step 2: Contract check** with data swap. Python builds an invented database through its API: sources from the
  fake web, calendars mapped to people, colours, themes. Go then opens it (`0002` → `0003`) and must give the same
  answers after a sync, along with the same refusals (status and code) for the cases in the check.
- [ ] **Step 3: API types.** `compare-api-types.sh` finds no difference the frontend would see.
- [ ] **Step 4: Memory.** Measure at rest, during a sync of `big-feed.py`'s feed, 30 s after it, and during a 62-day
  `/api/events`. Pass marks: ≤ 25 MiB at rest, ≤ 35 MiB 30 s after the sync, never over `GOMEMLIMIT=64MiB`. If the
  30 s mark fails, add brightville's `internal/memtrim` (called when a sync round ends, `ENV MALLOC_ARENA_MAX=2`) and
  measure again.
- [ ] **Step 5:** Write every difference into the spec's "Deliberate differences", or fix it. Commit
  `test(backend-go): proof against Python`.

### Task 7: The switch and the browser tests

**Files:** `docker-compose.yml`, `scripts/nas-update.sh`, `scripts/test-nas-update.sh`, `README_DOCKER.md`,
`e2e/playwright.config.ts`, `e2e/serve-ics.mjs` (replaces `serve_ics.py`), `.github/workflows/pr-checks.yml`.

- [ ] **Step 1: Compose.** The healthcheck becomes `[ "CMD-SHELL", "planner healthcheck 2>/dev/null || python3 -c
  'import urllib.request; urllib.request.urlopen(\"http://localhost:8000/health\")' 2>/dev/null || exit 1" ]`.
  Add `GOMEMLIMIT=64MiB`. The image stays `backend` until the NAS trial.
- [ ] **Step 2: `nas-update.sh`.** Adapt brightville's at `7d6810a`, with its test. The backup goes through `planner
  backup -` when Go runs, and through Python's online backup otherwise. Health is `localhost:8000/health`. Keep this
  repo's `.partial` fix (`c3417b9`). Run `scripts/test-nas-update.sh` and see it pass.
- [ ] **Step 3: Browser tests.** `playwright.config.ts` starts the Go backend from its image (`PLANNER_IMAGE`, built
  in CI; `--network host`, port 8100, an invented key in the temp folder) instead of uvicorn. `serve-ics.mjs`
  serves the feed folder as `serve_ics.py` did. CI builds the image before the browser tests. Run `cd e2e && npm
  test` and see it pass.
- [ ] **Step 4: README_DOCKER.md.** Add "Trying the Go backend": the one-step switch with `deploy-nas.sh` (merge,
  image published, package public, edit `compose.yaml` once, run `deploy-nas.sh`). Add the checklist: wall and
  settings at home, a manual sync of each source, `docker stats` memory, next morning's `logs/update.log` and nightly
  backup. Add the way back: the old image line plus a restore of `planner-before-migration-*.db`.
- [ ] **Step 5:** Commit `feat: switch files for the Go backend`.

### Finish

- [ ] Run `migration-reviewer` on the whole branch against the spec and Python. Fix its findings.
- [ ] Push, and update PR #55: title `feat: the planner's backend in Go`. The body lists the deliberate differences
  and the NAS steps. The rest is Andreas's: merging, making `backend-go` public, the NAS, and later deleting Python.
