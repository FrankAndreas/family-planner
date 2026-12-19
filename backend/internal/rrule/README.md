# internal/rrule

Our own copy of [teambition/rrule-go](https://github.com/teambition/rrule-go) **v1.8.2** (MIT, see `LICENSE`).
Upstream is unmaintained (last release January 2023), so the code is copied and owned here, cut down to what the
calendar needs. We do not follow the fork `kentonium3/rrule-go` (MIT); two of its fixes were ported by hand into this package (a third, the date-only EXDATE, is in `internal/ics`; the gap fix needed no code).

## Changes since v1.8.2

Removed:
- `rruleset.go` and its tests (`Set`, RDATE/EXDATE handling): `internal/ics` does RDATE and EXDATE itself.
- BYEASTER (not iCalendar): `ROption.Byeaster`, the easter mask, its parsing and tests.
- Writing rules as text: `String`, `RRuleString`, `Frequency.String`, `Weekday.String`.
- `Before`, `After` and the helpers behind them; `StrToRRuleSet*`, `StrToDates*`; `example_test.go`.

Kept: the engine for every frequency down to SECONDLY, BYHOUR/BYMINUTE/BYSECOND, BYWEEKNO, BYYEARDAY, BYSETPOS,
the reading of rule text (`StrToROption`, `StrToROptionInLocation`, `StrToRRule`, `StrToDtStart`) and the upstream
tests for all of that.

Changed:
- `All` and `Between` return `([]time.Time, error)`; `Next` returns `(time.Time, bool, error)`.
- **Step budget** (ours): an iterator may walk `MaxSteps` = 100,000 periods (years, months, weeks, days, hours ...).
  Past that it returns `ErrTooManySteps`. Upstream had no limit.
- **UNTIL stops the search in every zone**: from `kentonium3/rrule-go` v1.13.0, issue #46. In v1.8.2 a rule that
  rarely or never matched searched until year 9999. In a smaller form: the period start, read as UTC, is compared
  with UNTIL with a 48-hour margin (`pastUntil` in `rrule.go`).
- **BYDAY with numbered and plain days mixed matches either**: from `kentonium3/rrule-go` v1.13.0, issue #48,
  PR #49 (the filter in `generate`).
- **Numbered BYDAY beyond the period** (ours, review fix): `BYDAY=-6MO`, `10MO` and the like index outside the weekday
  mask in `rebuild` and panicked. Such a day is skipped now, which is Python's answer for `-6MO` (only DTSTART).
- **Unreachable BYHOUR/BYMINUTE/BYSECOND** (ours, from dateutil's `__construct_byset`): with FREQ=HOURLY/MINUTELY/
  SECONDLY and an INTERVAL that can never reach the value (`HOURLY;INTERVAL=24;BYHOUR=5` from 09:00) `NewRRule` returns
  an error, as dateutil raises. The inner hour/minute/second searches are bounded too (24, 1,440, 86,400 turns).
- **No UNTIL goes to MAXYEAR** (9999), as dateutil, not 290 years from DTSTART (a yearly rule from year 1604 still reaches today).
- **Date cap**: an iterator stops with `ErrTooManySteps` after `MaxDates` = 1,000,000 dates.
- **BYDAY number 0** (`+0MO`) is refused when reading the rule text, as Python skips such a rule.
- **A date in the summer-time gap**: `kentonium3/rrule-go` v1.10.0 produces an instance for it (issue #14). Nothing
  was ported: Go's `time.Date` already gives what Python's dateutil with zoneinfo gives (the offset from before the
  gap), see `TestOccurrenceInTheSummerTimeGap`. The fork's later change, a count of distinct instants for BYSETPOS
  and duplicates, was not taken.

The date-only EXDATE fix of the fork is in `internal/ics`, since EXDATE is handled there.
