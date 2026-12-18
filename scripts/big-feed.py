#!/usr/bin/env python3
"""An invented calendar feed of about 5 MB for the memory measurement (scripts/measure-memory.sh): 3,000 events, a third of
them repeating (daily, weekly, monthly and yearly rules, some with COUNT or UNTIL, a few moved or skipped occurrences),
spread over the planner's window (3 months back to 13 months ahead), with long invented descriptions. Titles, places and
words are invented; the same seed always makes the same file.
  scripts/big-feed.py > big.ics          (or: scripts/big-feed.py big.ics)
Standard library only."""

import random
import sys
from datetime import datetime, timedelta
from zoneinfo import ZoneInfo

EVENTS = 3000
REPEATING = EVENTS // 3
TARGET_BYTES = 5_000_000
THINGS = ["Fussball", "Klavier", "Schwimmen", "Elternabend", "Zahnarzt", "Pizzaabend", "Basteln", "Turnen", "Besuch bei Oma",
          "Geburtstag", "Ausflug", "Werkstatt", "Chor", "Lesen", "Velotour", "Hausaufgaben", "Training", "Kinderyoga"]
PLACES = ["Turnhalle Ost", "Schulhaus Mitte", "Hallenbad", "Musikschule", "Café Sonne", "Praxis am Platz", "Spielplatz am Bach",
          "Bibliothek", "Gemeindesaal", "Waldhütte"]
WORDS = ("bitte mitbringen Turnschuhe Trinkflasche Znüni Regenjacke Handtuch Notenblatt Wanderschuhe Sonnencreme Mütze Zeichnung "
         "Pause pünktlich Treffpunkt Eingang Garderobe Helm Schlittschuhe Ersatzkleider Buch Spiel Kuchen Tee Kaffee Saft").split()


def fold(line: str) -> str:
    """Lines of at most 75 bytes, continued with a space (RFC 5545)."""
    data, out = line.encode(), []
    while len(data) > 74:
        cut = 74
        while data[cut] & 0xC0 == 0x80:  # not inside a UTF-8 character
            cut -= 1
        out.append(data[:cut].decode())
        data = b" " + data[cut:]
    out.append(data.decode())
    return "\r\n".join(out)


def main() -> None:
    rng = random.Random(20261218)
    zone = ZoneInfo("Europe/Zurich")
    today = datetime.now(zone).date()
    lines = ["BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//invented//big feed//DE", "X-WR-TIMEZONE:Europe/Zurich"]
    per_event = TARGET_BYTES // EVENTS - 330
    for number in range(EVENTS):
        day = today + timedelta(days=rng.randint(-85, 400))
        hour, minute = rng.randint(7, 20), rng.choice([0, 15, 30, 45])
        start = datetime(day.year, day.month, day.day, hour, minute, tzinfo=zone)
        end = start + timedelta(minutes=rng.choice([30, 45, 60, 90, 120]))
        title = f"{rng.choice(THINGS)} {number}"
        text = ""
        while len(text) < per_event:
            text += rng.choice(WORDS) + " "
        event = [
            "BEGIN:VEVENT",
            f"UID:big-{number}@invented.example",
            "DTSTAMP:20261101T000000Z",
            f"DTSTART;TZID=Europe/Zurich:{start:%Y%m%dT%H%M%S}",
            f"DTEND;TZID=Europe/Zurich:{end:%Y%m%dT%H%M%S}",
            f"SUMMARY:{title}",
            f"LOCATION:{rng.choice(PLACES)}",
            f"DESCRIPTION:{text.strip()}",
        ]
        if number < REPEATING:
            freq = rng.choice(["DAILY", "WEEKLY", "WEEKLY", "WEEKLY", "MONTHLY", "YEARLY"])
            rule = f"RRULE:FREQ={freq}"
            how = rng.choice(["count", "until", "forever"])
            if how == "count":
                rule += f";COUNT={rng.randint(3, 40)}"
            elif how == "until":
                rule += f";UNTIL={(day + timedelta(days=rng.randint(30, 300))):%Y%m%d}T215959Z"
            if freq == "WEEKLY" and rng.random() < 0.3:
                rule += ";BYDAY=MO,WE,FR"
            event.append(rule)
            if rng.random() < 0.2:
                skipped = start + timedelta(days=7 if freq != "DAILY" else 1)
                event.append(f"EXDATE;TZID=Europe/Zurich:{skipped:%Y%m%dT%H%M%S}")
        event.append("END:VEVENT")
        lines += event
    lines.append("END:VCALENDAR")
    text = "\r\n".join(fold(line) for line in lines) + "\r\n"
    if len(sys.argv) > 1:
        with open(sys.argv[1], "w", encoding="utf-8", newline="") as file:
            file.write(text)
    else:
        sys.stdout.write(text)
    print(f"{EVENTS} events ({REPEATING} repeating), {len(text.encode()) / 1e6:.1f} MB", file=sys.stderr)


if __name__ == "__main__":
    main()
