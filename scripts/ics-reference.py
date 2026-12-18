"""Python's answers for the Go backend's calendar tests (backend-go/internal/ics/testdata).

Runs Python's `app.ics` (icalendar, recurring-ical-events, x-wr-timezone) over every feed and writes what it finds as
JSON next to the feed, so the Go code can be compared with it value by value. Run it in Docker, as backend/Dockerfile (it runs as root there, so give the files back to yourself):

    docker run --rm -e OWNER="$(id -u):$(id -g)" -v "$PWD":/src -w /src python:3.15-slim sh -c \
      'pip install -q -r backend/requirements.txt && TZ=Europe/Zurich python -I scripts/ics-reference.py [--random];
       chown -R "$OWNER" backend-go/internal/ics/testdata'

"now" is fixed at 2026-11-15 12:00 Zurich, so the window is 2026-08-15 to 2027-12-15. The feeds are invented.
  testdata/feeds/NAME.ics    -> NAME.json   {"series": [...], "ranges": [...]} or {"error": "not_a_calendar"}
  testdata/random/NNN.ics    -> NNN.json    (with --random: the feeds are written first, from seed 20261218)
  testdata/api/merged.json   what occurrences.between returns for two calendars (two-calendars-a and -b)
A feed with a NAME.go.json is one where Go is expected to differ from Python on purpose (the test reads that file)."""

import json
import logging
import os
import random
import sys
from datetime import datetime, timedelta
from pathlib import Path
from zoneinfo import ZoneInfo

sys.dont_write_bytecode = True  # as root in Docker, no root-owned __pycache__ in the repository
ROOT = Path(__file__).resolve().parents[1]
DATA = ROOT / "backend-go" / "internal" / "ics" / "testdata"
os.environ["DATABASE_URL"] = "sqlite://"  # never a real database: app.database wants one at import
sys.path.insert(0, str(ROOT / "backend"))

from app import config, ics  # noqa: E402

logging.disable(logging.CRITICAL)

ZURICH = ZoneInfo("Europe/Zurich")
NOW = datetime(2026, 11, 15, 12, 0, tzinfo=ZURICH)
WINDOW = config.window(NOW)
# Feeds whose occurrences would fill megabytes (a rule for every minute): only their series are written
SERIES_ONLY = {"minutely-every-minute"}
RANGES = [
    ("2026-10-01", "2026-11-01"),
    ("2026-11-01", "2026-12-01"),
    ("2027-03-01", "2027-04-01"),
    ("2027-10-15", "2027-12-16"),
]


def midnight(day: str) -> datetime:
    return datetime.fromisoformat(day).replace(tzinfo=ZURICH)


def occurrence_json(o: ics.Occurrence) -> dict:
    return {
        "uid": o.uid,
        "start": o.start.isoformat(),
        "end": o.end.isoformat(),
        "all_day": o.all_day,
        "title": o.title,
        "location": o.location,
        "description": o.description,
    }


def expand_all(series: list, start: datetime, end: datetime) -> list[dict]:
    """What occurrences.between does for every series of one calendar: one that can't be expanded is skipped."""
    found = []
    for item in series:
        try:
            found += [occurrence_json(o) for o in ics.expand(item.ics, start, end)]
        except Exception:  # noqa: BLE001
            continue
    return sorted(found, key=lambda o: (o["uid"], o["start"], o["end"], o["title"]))


def reference(text: str, with_ranges: bool = True, series_only: bool = False) -> dict:
    try:
        series = ics.parse(text, WINDOW)
    except ics.NotACalendar:
        return {"error": "not_a_calendar"}
    result = {
        "series": [
            {
                "uid": s.uid,
                "first_start": s.first_start.isoformat(),
                "last_end": s.last_end.isoformat() if s.last_end else None,
            }
            for s in series
        ],
        "ranges": [],
    }
    spans = [(midnight(a), midnight(b)) for a, b in RANGES] + [WINDOW]
    for begin, finish in [] if series_only else spans if with_ranges else spans[-1:]:
        result["ranges"].append(
            {"from": begin.isoformat(), "to": finish.isoformat(), "occurrences": expand_all(series, begin, finish)}
        )
    return result


def write(path: Path, data, compact: bool = False) -> None:
    if compact:
        text = json.dumps(data, ensure_ascii=False, separators=(",", ":"))
    else:
        text = json.dumps(data, ensure_ascii=False, indent=1)
    path.write_text(text + "\n", encoding="utf-8")


def feeds() -> int:
    folder = DATA / "feeds"
    count = 0
    for path in sorted(folder.glob("*.ics")):
        text = path.read_bytes().decode("utf-8", errors="replace")  # a Latin-1 feed: invalid bytes become U+FFFD
        write(path.with_suffix(".json"), reference(text, series_only=path.stem in SERIES_ONLY))
        count += 1
    return count


def merged() -> None:
    """occurrences.between over two calendars in a throwaway in-memory database, for 2026-11-01 to 2026-12-01."""
    from datetime import date

    from sqlalchemy import create_engine
    from sqlalchemy.orm import Session
    from sqlalchemy.pool import StaticPool

    from app import models, occurrences

    engine = create_engine("sqlite://", poolclass=StaticPool, connect_args={"check_same_thread": False})
    models.Base.metadata.create_all(engine)
    with Session(engine) as db:
        for index, name in enumerate(("two-calendars-a", "two-calendars-b"), start=1):
            source = models.Source(kind="google_ical", name=name, credential="x")
            db.add(source)
            db.flush()
            calendar = models.Calendar(source_id=source.id, remote_id="ics", name=name)
            db.add(calendar)
            db.flush()
            assert calendar.id == index
            text = (DATA / "feeds" / f"{name}.ics").read_text(encoding="utf-8")
            for item in ics.parse(text, WINDOW):
                db.add(
                    models.Series(
                        calendar_id=calendar.id, uid=item.uid, ics=item.ics, first_start=item.first_start,
                        last_end=item.last_end,
                    )
                )
        db.commit()
        found = occurrences.between(db, date(2026, 11, 1), date(2026, 12, 1))
    (DATA / "api").mkdir(parents=True, exist_ok=True)
    write(DATA / "api" / "merged.json", {"from": "2026-11-01", "to": "2026-12-01", "events": found})


# --- random rules ---------------------------------------------------------------------------------------------------

DAYS = ["MO", "TU", "WE", "TH", "FR", "SA", "SU"]


def random_rule(rng: random.Random) -> tuple[list[str], str]:
    """(DTSTART lines, RRULE value). Mostly the parts calendar apps write; now and then the rare ones."""
    kind = rng.choices(["zurich", "allday", "floating", "utc", "newyork"], [60, 15, 8, 9, 8])[0]
    day = datetime(2026, 5, 1) + timedelta(days=rng.randrange(0, 365))
    hour, minute = rng.choice([7, 8, 9, 14, 18, 20]), rng.choice([0, 0, 15, 30])
    stamp = f"{day:%Y%m%d}T{hour:02d}{minute:02d}00"
    end = f"{day:%Y%m%d}T{hour + 1:02d}{minute:02d}00"
    if kind == "allday":
        start = [f"DTSTART;VALUE=DATE:{day:%Y%m%d}", f"DTEND;VALUE=DATE:{day + timedelta(days=1):%Y%m%d}"]
    elif kind == "floating":
        start = [f"DTSTART:{stamp}", f"DTEND:{end}"]
    elif kind == "utc":
        start = [f"DTSTART:{stamp}Z", f"DTEND:{end}Z"]
    elif kind == "newyork":
        start = [f"DTSTART;TZID=America/New_York:{stamp}", f"DTEND;TZID=America/New_York:{end}"]
    else:
        start = [f"DTSTART;TZID=Europe/Zurich:{stamp}", f"DTEND;TZID=Europe/Zurich:{end}"]
    rare = rng.random() < 0.2
    extra = rng.choice(["BYWEEKNO", "BYYEARDAY", "BYHOUR", "BYMINUTE", "BYSECOND"]) if rare else None
    freq = rng.choices(["DAILY", "WEEKLY", "MONTHLY", "YEARLY"], [20, 30, 30, 20])[0]
    if extra in ("BYWEEKNO", "BYYEARDAY"):
        freq = "YEARLY"  # only a yearly rule has them
    elif extra and rng.random() < 0.3:
        freq = rng.choice(["HOURLY", "MINUTELY"])  # always with COUNT, below
    parts = [f"FREQ={freq}"]
    if rng.random() < 0.35:
        parts.append(f"INTERVAL={rng.randint(2, 3)}")
    if freq == "WEEKLY" and rng.random() < 0.7 or freq == "DAILY" and rng.random() < 0.2:
        parts.append("BYDAY=" + ",".join(rng.sample(DAYS, rng.randint(1, 3))))
    elif freq in ("MONTHLY", "YEARLY") and not extra and rng.random() < 0.5:
        n = rng.choice(["1", "2", "3", "4", "5", "-1", "-2", "-5", "", ""])
        pick = rng.sample(DAYS, rng.randint(1, 3))
        numbered = rng.random() < 0.7
        parts.append("BYDAY=" + ",".join((n if numbered else "") + d for d in pick))
        if freq == "MONTHLY" and rng.random() < 0.35:
            parts.append(f"BYSETPOS={rng.choice([1, 2, 3, -1, -2])}")
    elif freq in ("MONTHLY", "YEARLY") and not extra and rng.random() < 0.5:
        parts.append("BYMONTHDAY=" + ",".join(str(d) for d in rng.sample([1, 5, 15, 28, 29, 30, 31, -1, -2], rng.randint(1, 2))))
    if freq == "YEARLY" and rng.random() < 0.6:
        parts.append("BYMONTH=" + ",".join(str(m) for m in sorted(rng.sample(range(1, 13), rng.randint(1, 2)))))
    if freq in ("DAILY", "WEEKLY", "MONTHLY") and rng.random() < 0.1:
        parts.append("BYMONTH=" + ",".join(str(m) for m in sorted(rng.sample(range(1, 13), rng.randint(2, 6)))))
    if freq == "WEEKLY" and rng.random() < 0.5:
        parts.append("WKST=" + rng.choice(DAYS))
    if extra == "BYWEEKNO":
        parts.append("BYWEEKNO=" + ",".join(str(n) for n in sorted(rng.sample(range(1, 53), 2))))
    elif extra == "BYYEARDAY":
        parts.append("BYYEARDAY=" + ",".join(str(n) for n in rng.sample([1, 100, 200, 300, -1, -10], 2)))
    elif extra == "BYHOUR":
        parts.append("BYHOUR=" + ",".join(str(h) for h in sorted(rng.sample(range(6, 22), 2))))
    elif extra == "BYMINUTE":
        parts.append("BYMINUTE=" + ",".join(str(m) for m in sorted(rng.sample([0, 15, 30, 45], 2))))
    elif extra == "BYSECOND":
        parts.append("BYSECOND=" + ",".join(str(s) for s in sorted(rng.sample([0, 10, 30], 2))))
    ending = rng.choice(["count", "until_utc", "until_date", "until_local", "none", "none"])
    if freq in ("HOURLY", "MINUTELY"):
        ending = "count"
    if ending == "count":
        most = {"DAILY": 120, "WEEKLY": 60, "MONTHLY": 24, "YEARLY": 8}.get(freq, 40)
        parts.append(f"COUNT={rng.randint(2, most)}")
    elif ending != "none":
        until = day + timedelta(days=rng.randint(30, 600))
        if ending == "until_utc":
            parts.append(f"UNTIL={until:%Y%m%d}T{hour:02d}{minute:02d}00Z")
        elif ending == "until_date":
            parts.append(f"UNTIL={until:%Y%m%d}")
        else:
            parts.append(f"UNTIL={until:%Y%m%dT}{hour:02d}{minute:02d}00")
    return start, ";".join(parts)


def feed_text(start: list, rule: str, exdate: str | None = None) -> str:
    lines = ["BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//test//planner//DE", "BEGIN:VEVENT", "UID:random@planner-test",
             "DTSTAMP:20261101T000000Z", "SUMMARY:Zufall", *start, f"RRULE:{rule}"]
    if exdate:
        lines.append(exdate)
    lines += ["END:VEVENT", "END:VCALENDAR"]
    return "\r\n".join(lines) + "\r\n"


def exdate_line(start: list, when) -> str:
    """An EXDATE for one occurrence (a datetime or date from Python's answer), written as the DTSTART is."""
    first = start[0]
    if "VALUE=DATE" in first:
        return f"EXDATE;VALUE=DATE:{when:%Y%m%d}"
    if first.endswith("Z"):
        return f"EXDATE:{when.astimezone(ZoneInfo('UTC')):%Y%m%dT%H%M%S}Z"
    if "TZID=America/New_York" in first:
        return f"EXDATE;TZID=America/New_York:{when.astimezone(ZoneInfo('America/New_York')):%Y%m%dT%H%M%S}"
    if "TZID=Europe/Zurich" in first:
        return f"EXDATE;TZID=Europe/Zurich:{when:%Y%m%dT%H%M%S}"
    return f"EXDATE:{when:%Y%m%dT%H%M%S}"


def second_occurrence(text: str):
    """The start of the second occurrence in the window, as Python expands it; None if there is none."""
    try:
        series = ics.parse(text, WINDOW)
        found = sorted((o for s in series for o in ics.expand(s.ics, *WINDOW)), key=lambda o: str(o.start))
    except Exception:  # noqa: BLE001
        return None
    return found[1].start if len(found) > 1 else None


def random_feeds(count: int = 400) -> int:
    rng = random.Random(20261218)
    folder = DATA / "random"
    folder.mkdir(parents=True, exist_ok=True)
    for old in folder.glob("*.ics"):
        old.unlink()
    for number in range(1, count + 1):
        start, rule = random_rule(rng)
        text = feed_text(start, rule)
        exdate = None
        if rng.random() < 0.5 and (when := second_occurrence(text)) is not None:
            exdate = exdate_line(start, when)
        (folder / f"{number:03d}.ics").write_text(feed_text(start, rule, exdate), encoding="utf-8", newline="")
    return count


def randoms() -> int:
    folder = DATA / "random"
    count = 0
    for path in sorted(folder.glob("*.ics")):
        write(path.with_suffix(".json"), reference(path.read_text(encoding="utf-8"), with_ranges=False), compact=True)
        count += 1
    return count


def main() -> None:
    made = feeds()
    merged()
    print(f"{made} feeds")
    if "--random" in sys.argv:
        random_feeds()
        print(f"{randoms()} random rules")


if __name__ == "__main__":
    main()
