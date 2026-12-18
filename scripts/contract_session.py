"""The contract check's API session for the planner (scripts/contract-check.sh starts both backends, then runs this, a mode
at a time, in a container of the Python backend's image). The same requests go to the Python backend (the reference) and
the Go backend, one after the other, and every answer is compared by value:

  tls       makes the check's certificate authority and the certificate of the stand-in servers (before the backends start)
  session   fresh data on both: every route, every refusal, the edge (hosts, the tunnel header, 404/405, key casing), the
            hub's people and logins, sources of both kinds from stand-in servers (Google addresses over http and webcal,
            iCloud's CalDAV over https), calendars mapped to people, colours, themes, hidden calendars; at the end every
            row of both databases (with each column's storage class; the stored events by uid and times)
  swapped   Go opens the database Python wrote (a copy of its folder: 0002 -> 0003, backup made, stored events dropped,
            sources and credentials kept, the same key). Before its first sync only what the design says differs; after
            one sync every read route is compared again with Python, which goes on with its own folder; then more changes
            and the databases once more
  hubdown   the hub stops answering, answers oddly and comes back
  coverage  every route of the Python app and every refusal the code can give was met by both backends (all modes' records)

Compared: the status, every header but IGNORED_HEADERS, and the body (JSON by its values, 0 is not False and 1 not 1.0).
A 422 with a list as its detail only by its status and that the detail is a list (the wording is Pydantic's or Huma's);
a 422 with a code is compared fully. Times are compared within a few seconds (the backends run one after the other). In
the databases: every value with its storage class; times within a minute; the credentials by what they open to.

The answers that differ on purpose are in ALLOWED (by step label), each with the reason; one that does not occur any
more fails the check, so the list stays true. Invented data only; nothing reads backend/data.
Exit status: 0 all equal, 3 differences, 1 a crash.
"""

import argparse
import base64
import datetime as dt
import http.client
import http.server
import json
import re
import socket
import sqlite3
import ssl
import sys
import threading
import time
import urllib.parse
from pathlib import Path
from zoneinfo import ZoneInfo

DIFFERENT = 3
HOST = "kalender.local.example.org"
CSRF = {"X-Requested-With": "planner"}
IGNORED_HEADERS = {"date", "server", "content-length", "connection", "keep-alive", "transfer-encoding"}
ZURICH = ZoneInfo("Europe/Zurich")
TODAY = dt.datetime.now(ZURICH).date()
APPLE_ID, APPLE_PASSWORD = "familie@example.com", "abcd-efgh-ijkl-mnop"
HUB_PORT, FEED_PORT, TLS_PORT = 8081, 8082, 443

# What differs on purpose (the spec's deliberate differences, or a harmless one the report proposes for it): step label
# prefix -> reason. Checked both ways: a difference needs a line here, a line here needs a difference.
# Single values that differ on purpose, wherever they show (a regular expression on the difference's text): name -> (pattern, reason)
PATTERNS: dict[str, tuple[str, str]] = {
    "hub colour empty": (
        r"\.color: str '' / NoneType None|row \d+ color: storage text b'' / null None",
        "listed (brief, hub client v0.2.0): a colour the hub sends as \"\" is kept as \"\" by Python and as NULL (null in the answers) by Go",
    ),
}
ALLOWED: dict[str, str] = {
    "edge/host": "listed (task 1): a missing or malformed Host header is refused by Go's own server, 400 with its own text",
    "edge/nan": "new: NaN in a body: Python 500 (or 422), Go 422",
    "edge/utf8 bom": "new: a body with a UTF-8 byte order mark: Python reads it, Go 422",
    "edge/invalid utf8": "new: a body that is not UTF-8: Python 400 'There was an error parsing the body', Go 422",
    "order/": "listed (task 2 and this proof): an unreadable JSON body on a protected route: Go 401/403 before 422, Python 422 first",
    "strict/": "listed (task 1, task 5): Pydantic's lax mode reads 1, 'true', '5', 2.0 as bool or int, Go's schema refuses them",
    "head/": "listed (this proof): HEAD on a read route: Go 200 (net/http answers it from the GET route), Python 405",
    "edge/404": "new: a path that is no route, and a method that is not a route's: Go's mux answers in plain text ('404 page not found', 'Method Not Allowed') where Python answers {\"detail\": \"Not Found\"}; Allow of a 405 lists HEAD too",
    "edge/405": "new: as edge/404",
    "edge/health post": "new: as edge/404",
    "edge/options": "new: as edge/404 (neither has CORS)",
    "edge/trailing slash": "new: Python redirects /api/sources/ to /api/sources with 307, Go says 404 (the frontend never sends the slash)",
    "edge/no content type": "new: a JSON body sent without a content type: Python 422, Go reads it",
    "edge/text plain body": "new: a body sent as text/plain or a form: Python 422 (a list), Go 415",
    "edge/form body": "new: as edge/text plain body",
    "~sources/2.0": "new: a source number written 2.0: Python reads 2, Go 422 'invalid integer'",
    "~99999999999999999999": "new: an id beyond 64 bits: Python 500, Go 422",
    "events/year 1": "new: from=0001-01-01: Python 500 (an overflow in its time zone conversion), Go 200 with no events",
    "~events in 4000": "new: a weekly event asked for in a week 2,000 years ahead (4000-06-07): the step budget (100,000 periods) skips its rule, Go shows nothing, Python shows it (it needs ~250 MB at the year 9000)",
    "events/year 9999": "new: as events in 4000, at year 9999",
    "events/date form": "listed (task 5): /api/events dates are exactly YYYY-MM-DD in Go; Pydantic also reads a timestamp, 20261201 and an ISO week",
    "swap/events before the first sync": "listed (design): after the move to 0003 the wall shows no events until the first sync ends",
}

# Every refusal (status, code) the Python code can give, from main.py, auth.py and the routes (the coverage mode checks)
REFUSALS = [
    (403, "outside"),
    (400, "bad_host"),
    (401, "not_logged_in"),
    (403, "csrf"),
    (403, "no_access"),
    (403, "parents_only"),
    (503, "hub_unavailable"),
    (422, "bad_range"),
    (422, "range_too_long"),
    (404, "not_found"),
    (422, "bad_color"),
    (422, "unknown_theme"),
    (422, "unknown_person"),
    (422, "source_unreachable"),
    (422, "source_auth"),
    (422, "source_not_found"),
    (422, "source_invalid"),
    (422, None),  # a body or parameter that does not fit (a list of problems)
]


# --- the stand-in servers -----------------------------------------------------------------------------------------


def make_certificates(state: Path) -> None:
    """A certificate authority of this check alone and one certificate for the names of the stand-in servers."""
    from cryptography import x509
    from cryptography.hazmat.primitives import hashes, serialization
    from cryptography.hazmat.primitives.asymmetric import ec
    from cryptography.x509.oid import NameOID

    now = dt.datetime.now(dt.UTC)
    ca_key = ec.generate_private_key(ec.SECP256R1())
    ca_name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, "planner contract check CA")])
    ca = (
        x509.CertificateBuilder()
        .subject_name(ca_name)
        .issuer_name(ca_name)
        .public_key(ca_key.public_key())
        .serial_number(x509.random_serial_number())
        .not_valid_before(now - dt.timedelta(days=1))
        .not_valid_after(now + dt.timedelta(days=2))
        .add_extension(x509.BasicConstraints(ca=True, path_length=None), critical=True)
        .add_extension(x509.SubjectKeyIdentifier.from_public_key(ca_key.public_key()), critical=False)
        .add_extension(
            x509.KeyUsage(True, False, False, False, False, True, True, False, False), critical=True
        )
        .sign(ca_key, hashes.SHA256())
    )
    names = ["caldav.icloud.com", "p42-caldav.icloud.com", "calendar.example.org", "feeds.example.org"]
    key = ec.generate_private_key(ec.SECP256R1())
    cert = (
        x509.CertificateBuilder()
        .subject_name(x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, names[0])]))
        .issuer_name(ca_name)
        .public_key(key.public_key())
        .serial_number(x509.random_serial_number())
        .not_valid_before(now - dt.timedelta(days=1))
        .not_valid_after(now + dt.timedelta(days=2))
        .add_extension(x509.SubjectAlternativeName([x509.DNSName(n) for n in names]), critical=False)
        .add_extension(x509.AuthorityKeyIdentifier.from_issuer_public_key(ca_key.public_key()), critical=False)
        .add_extension(x509.SubjectKeyIdentifier.from_public_key(key.public_key()), critical=False)
        .sign(ca_key, hashes.SHA256())
    )
    (state / "ca.pem").write_bytes(ca.public_bytes(serialization.Encoding.PEM))
    (state / "server.pem").write_bytes(
        cert.public_bytes(serialization.Encoding.PEM)
        + key.private_bytes(
            serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption()
        )
    )


class Hub:
    """A stand-in for the family hub (the two calls the apps make): /api/session and /api/apps/<key>/people. A person's
    token is tok-<name>."""

    def __init__(self):
        self.people = {}
        self.access = set()
        self.renewing = set()
        self.down = False
        self.broken = False  # answers 200 with something that is no session
        self.requests = []
        self.next_id = 1

    def add(self, name, role, access=True, color=None, language="de", theme="aurora"):
        self.people[name] = {
            "id": self.next_id, "name": name, "role": role, "color": color, "language": language, "theme": theme,
        }
        self.next_id += 1
        if access:
            self.access.add(name)

    def caller(self, headers):
        scheme, _, sent = headers.get("Authorization", "").partition(" ")
        sent = sent if scheme.lower() == "bearer" else None
        return next((n for n in self.people if sent == f"tok-{n}"), None)

    def answer(self, path, headers):
        url = urllib.parse.urlsplit(path)
        who = self.caller(headers)
        if self.broken:
            return 200, "not a session"
        if url.path == "/api/session":
            if who is None:
                return 200, {"valid": False, "person": None}
            app = urllib.parse.parse_qs(url.query).get("app", [None])[0]
            answer = {"valid": True, "person": self.people[who], "renew": who in self.renewing}
            if app is not None:
                answer["access"] = app == "planner" and who in self.access
            return 200, answer
        if url.path == "/api/apps/planner/people":
            if who is None:
                return 401, None
            if who not in self.access:
                return 403, None
            return 200, [self.people[n] for n in sorted(self.access, key=lambda n: n.strip().casefold())]
        return 404, None


class Dav:
    """iCloud's CalDAV as far as the planner uses it: discovery on caldav.icloud.com leads to the shard host p42."""

    def __init__(self):
        self.calendars = {}  # path -> {"name", "ctag", "component", "events": {event path: ics text}}
        self.reports = 0
        self.password = APPLE_PASSWORD
        self.empty = False  # lists no calendar at all

    def calendar(self, slug, name, events, component="VEVENT"):
        path = f"/123456/calendars/{slug}/"
        self.calendars[path] = {"name": name, "ctag": "1", "component": component, "events": events}
        return path

    def change(self, path, events):
        self.calendars[path]["events"] = events
        self.calendars[path]["ctag"] = str(int(self.calendars[path]["ctag"]) + 1)

    @staticmethod
    def multistatus(*responses):
        body = (
            '<?xml version="1.0"?><d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" '
            'xmlns:cs="http://calendarserver.org/ns/">' + "".join(responses) + "</d:multistatus>"
        )
        return 207, body.encode(), "application/xml"

    @staticmethod
    def response(href, props):
        return (
            f"<d:response><d:href>{href}</d:href><d:propstat><d:prop>{props}</d:prop>"
            "<d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>"
        )

    def answer(self, method, host, path, headers, body):
        expected = "Basic " + base64.b64encode(f"{APPLE_ID}:{self.password}".encode()).decode()
        if headers.get("Authorization") != expected:
            return 401, b"", "text/plain"
        home = "/123456/calendars/"
        if method == "PROPFIND" and host == "caldav.icloud.com" and path == "/":
            return self.multistatus(
                self.response(
                    "/", "<d:current-user-principal><d:href>/123456/principal/</d:href></d:current-user-principal>"
                )
            )
        if method == "PROPFIND" and host == "caldav.icloud.com" and path == "/123456/principal/":
            return self.multistatus(
                self.response(
                    "/123456/principal/",
                    f"<c:calendar-home-set><d:href>https://p42-caldav.icloud.com{home}</d:href></c:calendar-home-set>",
                )
            )
        if method == "PROPFIND" and host == "p42-caldav.icloud.com" and path == home and headers.get("Depth") == "1":
            items = [self.response(home, "<d:resourcetype><d:collection/></d:resourcetype>")]
            for href, cal in ({} if self.empty else self.calendars).items():
                items.append(
                    self.response(
                        href,
                        f"<d:displayname>{cal['name']}</d:displayname>"
                        "<d:resourcetype><d:collection/><c:calendar/></d:resourcetype>"
                        f"<cs:getctag>{cal['ctag']}</cs:getctag>"
                        f'<c:supported-calendar-component-set><c:comp name="{cal["component"]}"/>'
                        "</c:supported-calendar-component-set>",
                    )
                )
            return self.multistatus(*items)
        if method == "REPORT" and host == "p42-caldav.icloud.com" and path in self.calendars:
            self.reports += 1
            items = []
            for href, text in self.calendars[path]["events"].items():
                escaped = text.replace("&", "&amp;").replace("<", "&lt;")
                items.append(
                    self.response(
                        href, f'<d:getetag>"e-{len(text)}"</d:getetag><c:calendar-data>{escaped}</c:calendar-data>'
                    )
                )
            return self.multistatus(*items)
        return 404, b"", "text/plain"


def hang_up(handler):
    """End the connection at once, without an answer (the handler's own files would keep it open until the client gave up)."""
    handler.close_connection = True
    try:
        handler.connection.shutdown(socket.SHUT_RDWR)
    except OSError:
        pass


class Fakes:
    """The hub, the feeds (http and https) and iCloud, in this process; everything that was asked is noted."""

    def __init__(self, ip, state):
        self.hub, self.dav = Hub(), Dav()
        self.feeds = {}  # path -> (status, body bytes, content type)
        self.requests = []
        outer = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *args):
                pass

            def handle_any(self):
                length = int(self.headers.get("Content-Length") or 0)
                body = self.rfile.read(length) if length else b""
                host = (self.headers.get("Host") or "").split(":")[0].lower()
                outer.requests.append((host, self.command, self.path))
                if self.server.kind == "hub":
                    if outer.hub.down:
                        hang_up(self)
                        return
                    status, data = outer.hub.answer(self.path, dict(self.headers))
                    payload = data if isinstance(data, str) else json.dumps(data)
                    content, ctype = payload.encode(), "application/json"
                    extra = {}
                elif host.endswith("caldav.icloud.com"):
                    status, content, ctype = outer.dav.answer(self.command, host, self.path, dict(self.headers), body)
                    extra = {}
                else:
                    route = outer.feeds.get(self.path.split("?")[0])
                    if route == "close":
                        hang_up(self)
                        return
                    status, content, ctype, extra = route if route else (404, b"not found", "text/plain", {})
                self.send_response(status)
                for name, value in extra.items():
                    self.send_header(name, value)
                self.send_header("Content-Type", ctype)
                self.send_header("Content-Length", str(len(content)))
                self.end_headers()
                self.wfile.write(content)

            do_GET = do_PROPFIND = do_REPORT = do_POST = handle_any

        def serve(port, kind, tls=False):
            server = http.server.ThreadingHTTPServer((ip, port), Handler)
            server.kind = kind
            server.daemon_threads = True
            if tls:
                context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
                context.load_cert_chain(state / "server.pem")
                server.socket = context.wrap_socket(server.socket, server_side=True)
            threading.Thread(target=server.serve_forever, daemon=True).start()
            return server

        self.servers = [serve(HUB_PORT, "hub"), serve(FEED_PORT, "feed"), serve(TLS_PORT, "feed", tls=True)]

    def close(self):
        for server in self.servers:
            server.shutdown()
            server.server_close()

    def feed(self, path, text, status=200, ctype="text/calendar; charset=utf-8", headers=None):
        self.feeds[path] = (status, text.encode(), ctype, headers or {})


# --- the invented calendars -----------------------------------------------------------------------------------------

ZURICH_TZ = """BEGIN:VTIMEZONE
TZID:Europe/Zurich
BEGIN:DAYLIGHT
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
TZNAME:CEST
DTSTART:19700329T020000
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU
END:DAYLIGHT
BEGIN:STANDARD
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
TZNAME:CET
DTSTART:19701025T030000
RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU
END:STANDARD
END:VTIMEZONE"""


def vcal(*events, extra=(), timezones=ZURICH_TZ):
    body = "\n".join(
        ["BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//contract//planner//DE", *extra, timezones, *events, "END:VCALENDAR"]
    )
    return body.replace("\n", "\r\n") + "\r\n"


def vevent(uid, *lines, summary="Termin"):
    return "\n".join(
        ["BEGIN:VEVENT", f"UID:{uid}", "DTSTAMP:20261101T000000Z", f"SUMMARY:{summary}", *lines, "END:VEVENT"]
    )


def day(offset):
    return TODAY + dt.timedelta(days=offset)


def d8(offset):
    return day(offset).strftime("%Y%m%d")


def last_sunday(year, month):
    last = dt.date(year + (month == 12), month % 12 + 1, 1) - dt.timedelta(days=1)
    return last - dt.timedelta(days=(last.weekday() + 1) % 7)


def next_switch(month):
    for year in (TODAY.year, TODAY.year + 1):
        found = last_sunday(year, month)
        if found > TODAY + dt.timedelta(days=10):
            return found
    raise AssertionError


def family_feed(variant=0):
    """The family's Google calendar: a repeating event with a skipped, a moved and a cancelled occurrence, all-day events
    (one repeating), zones, escapes, a duration, the summer-time switches. variant 1 adds an event and moves one."""
    spring, autumn = next_switch(3), next_switch(10)
    tz = "TZID=Europe/Zurich"
    events = [
        vevent(
            "fussball@contract", f"DTSTART;{tz}:{d8(-35)}T160000", f"DTEND;{tz}:{d8(-35)}T173000", "RRULE:FREQ=WEEKLY",
            f"EXDATE;{tz}:{d8(-14)}T160000", summary="Fussball",
        ),
        vevent(
            "fussball@contract", f"RECURRENCE-ID;{tz}:{d8(7)}T160000", f"DTSTART;{tz}:{d8(7)}T173000",
            f"DTEND;{tz}:{d8(7)}T190000", summary="Fussball (später)",
        ),
        vevent(
            "fussball@contract", f"RECURRENCE-ID;{tz}:{d8(14)}T160000", f"DTSTART;{tz}:{d8(14)}T160000",
            "STATUS:CANCELLED", summary="Fussball fällt aus",
        ),
        vevent("lager@contract", f"DTSTART;VALUE=DATE:{d8(2)}", f"DTEND;VALUE=DATE:{d8(5)}", summary="Herbstlager"),
        vevent("feiertag@contract", f"DTSTART;VALUE=DATE:{d8(1)}", summary="Ein Tag ohne Ende"),
        vevent(
            "geburtstag@contract", f"DTSTART;VALUE=DATE:{(day(-200)).strftime('%Y%m%d')}", "RRULE:FREQ=YEARLY",
            summary="Geburtstag Oma",
        ),
        vevent("utc@contract", f"DTSTART:{d8(3)}T073000Z", f"DTEND:{d8(3)}T083000Z", summary="Zahnarzt (UTC)"),
        vevent("floating@contract", f"DTSTART:{d8(4)}T120000", f"DTEND:{d8(4)}T130000", summary="Mittagessen"),
        vevent(
            "mitternacht@contract", f"DTSTART;{tz}:{d8(5)}T220000", f"DTEND;{tz}:{d8(6)}T013000",
            summary="Kino über Mitternacht",
        ),
        vevent(
            "dauer@contract", f"DTSTART;{tz}:{d8(8)}T090000", "DURATION:PT1H30M", "LOCATION:Praxis Dr. Müller, Bern",
            summary="Elternabend; mit Strichpunkt, Komma",
        ),
        vevent(
            "monat@contract", f"DTSTART;{tz}:{d8(-60)}T190000", f"DTEND;{tz}:{d8(-60)}T200000",
            "RRULE:FREQ=MONTHLY;BYDAY=2TU;COUNT=14", summary="Elternrat",
        ),
        vevent(
            "umlaut@contract", f"DTSTART;{tz}:{d8(9)}T080000", f"DTEND;{tz}:{d8(9)}T090000",
            "DESCRIPTION:Zeile eins\\nZeile zwei: Käse\\, Brot\\; und mehr " + "x" * 120,
            "LOCATION:Café Zürich", summary="Ärztin Müller",
        ),
        vevent(
            "frueher@contract", f"DTSTART;{tz}:{d8(-300)}T100000", f"DTEND;{tz}:{d8(-300)}T110000",
            summary="Zu lange her",
        ),
        vevent(
            "spaeter@contract", f"DTSTART;{tz}:{d8(600)}T100000", f"DTEND;{tz}:{d8(600)}T110000",
            summary="Zu weit voraus",
        ),
        vevent("abgesagt@contract", f"DTSTART;{tz}:{d8(10)}T100000", "STATUS:CANCELLED", summary="Abgesagt"),
        vevent(
            "nacht@contract", f"DTSTART;{tz}:{(spring - dt.timedelta(days=1)).strftime('%Y%m%d')}T220000",
            f"DTEND;{tz}:{spring.strftime('%Y%m%d')}T040000", summary="Nacht der Zeitumstellung",
        ),
        vevent(
            "woche-sommer@contract", f"DTSTART;{tz}:{(spring - dt.timedelta(days=14)).strftime('%Y%m%d')}T100000",
            f"DTEND;{tz}:{(spring - dt.timedelta(days=14)).strftime('%Y%m%d')}T110000", "RRULE:FREQ=WEEKLY;COUNT=6",
            summary="Wöchentlich über die Zeitumstellung",
        ),
        vevent(
            "herbst@contract", f"DTSTART;{tz}:{autumn.strftime('%Y%m%d')}T020000",
            f"DTEND;{tz}:{autumn.strftime('%Y%m%d')}T033000", summary="Die doppelte Stunde",
        ),
        vevent(
            "bis@contract", f"DTSTART;{tz}:{d8(0)}T180000", f"DTEND;{tz}:{d8(0)}T190000",
            f"RRULE:FREQ=DAILY;UNTIL={d8(6)}T170000Z", "EXDATE;" + tz + f":{d8(2)}T180000", summary="Bis Samstag",
        ),
        vevent(
            "gemeinsam@contract", f"DTSTART;{tz}:{d8(11)}T150000", f"DTEND;{tz}:{d8(11)}T160000",
            summary="Für beide Kalender",
        ),
    ]
    if variant:
        events.append(
            vevent("neu@contract", f"DTSTART;{tz}:{d8(12)}T100000", f"DTEND;{tz}:{d8(12)}T110000", summary="Neu dazu")
        )
        events[3] = vevent(
            "lager@contract", f"DTSTART;VALUE=DATE:{d8(2)}", f"DTEND;VALUE=DATE:{d8(7)}", summary="Herbstlager verlängert"
        )
    return vcal(*events)


def kids_feed():
    tz = "TZID=Europe/Zurich"
    return vcal(
        vevent(
            "gemeinsam@contract", f"DTSTART;{tz}:{d8(11)}T150000", f"DTEND;{tz}:{d8(11)}T160000",
            summary="Für beide Kalender",
        ),
        vevent("schule@contract", f"DTSTART;{tz}:{d8(1)}T080000", f"DTEND;{tz}:{d8(1)}T120000", "RRULE:FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR",
               summary="Schule"),
        vevent("zeugnis@contract", f"DTSTART;VALUE=DATE:{d8(20)}", summary="Zeugnis"),
    )


def utc_weekly_feed():
    """Google's way: times in UTC, the zone only as X-WR-TIMEZONE; weekly, over a summer-time switch."""
    start = next_switch(3) - dt.timedelta(days=17)
    return vcal(
        vevent(
            "yoga@contract", f"DTSTART:{start.strftime('%Y%m%d')}T080000Z", f"DTEND:{start.strftime('%Y%m%d')}T090000Z",
            "RRULE:FREQ=WEEKLY;COUNT=10", summary="Yoga",
        ),
        extra=["X-WR-TIMEZONE:Europe/Zurich", "X-WR-CALNAME:Sport"],
        timezones="",
    ).replace("\r\n\r\n", "\r\n")


def broken_feed():
    """One bad line among good events: every other event is shown."""
    tz = "TZID=Europe/Zurich"
    good = lambda n, o: vevent(  # noqa: E731
        f"gut{n}@contract", f"DTSTART;{tz}:{d8(o)}T100000", f"DTEND;{tz}:{d8(o)}T110000", summary=f"Gut {n}"
    )
    return vcal(
        good(1, 1),
        vevent("kaputt1@contract", "DTSTART:20261340T100000", summary="Kaputtes Datum"),
        good(2, 2),
        vevent("kaputt2@contract", f"dtstart;{tz}:{d8(3)}T100000", f"dtend;{tz}:{d8(3)}T110000", summary="Kleinbuchstaben"),
        vevent("kaputt3@contract", summary="Ohne Beginn"),
        good(3, 4),
        vevent("kaputt4@contract", f"DTSTART;{tz}:{d8(5)}T100000", "RRULE:FREQ=WEEKLY;BYDAY=XX", summary="Falsche Regel"),
        good(4, 5),
    )


def icloud_events(offset=0):
    tz = "TZID=Europe/Zurich"
    return {
        "/123456/calendars/familie/a.ics": vcal(
            vevent("ic-a@contract", f"DTSTART;{tz}:{d8(1 + offset)}T170000", f"DTEND;{tz}:{d8(1 + offset)}T180000", summary="Klavier")
        ),
        "/123456/calendars/familie/b.ics": vcal(
            vevent(
                "ic-b@contract", f"DTSTART;{tz}:{d8(2)}T090000", f"DTEND;{tz}:{d8(2)}T100000", "RRULE:FREQ=WEEKLY;COUNT=5",
                summary="Schwimmen",
            ),
            vevent("ic-b@contract", f"RECURRENCE-ID;{tz}:{d8(9)}T090000", f"DTSTART;{tz}:{d8(9)}T093000",
                   f"DTEND;{tz}:{d8(9)}T103000", summary="Schwimmen (später)"),
        ),
    }


# --- the targets ----------------------------------------------------------------------------------------------------


class Answer:
    def __init__(self, status, headers, body):
        self.status, self.headers, self.body = status, headers, body
        self._json = None

    @property
    def json(self):
        if self._json is None:
            self._json = json.loads(self.body)
        return self._json

    def code(self):
        try:
            detail = self.json.get("detail")
        except (ValueError, AttributeError):
            return None
        return detail if isinstance(detail, str) else None


class Target:
    def __init__(self, name, spec):
        # host:port:datadir
        self.name = name
        self.host, port, self.data = spec.split(":", 2)
        self.port = int(port)
        self.coverage = set()
        self.routes = set()

    @property
    def db(self):
        return Path(self.data) / "planner.db"

    def send(self, method, path, headers, body):
        connection = http.client.HTTPConnection(self.host, self.port, timeout=120)
        try:
            connection.putrequest(method, path, skip_host=True, skip_accept_encoding=True)
            for name, value in headers.items():
                connection.putheader(name, value)
            if body is not None:
                connection.putheader("Content-Length", str(len(body)))
            connection.endheaders(body)
            response = connection.getresponse()
            data = response.read()
            heads = {}
            for name, value in response.getheaders():
                name = name.lower()
                heads[name] = f"{heads[name]} | {value}" if name in heads else value
            return Answer(response.status, heads, data)
        finally:
            connection.close()


# --- comparing ------------------------------------------------------------------------------------------------------

TIME_KEYS = {"last_success_at", "synced_at", "last_error_at"}


def parse_time(text):
    try:
        return dt.datetime.fromisoformat(text)
    except (TypeError, ValueError):
        return None


def differences(a, b, path="$"):
    """What differs between two JSON values, by value and type (True is not 1, 1 is not 1.0)."""
    if type(a) is not type(b):
        return [f"{path}: {type(a).__name__} {a!r:.80} / {type(b).__name__} {b!r:.80}"]
    if isinstance(a, dict):
        found = []
        for key in sorted(set(a) | set(b)):
            if key not in a or key not in b:
                found.append(f"{path}.{key}: only in {'python' if key in a else 'go'}")
            else:
                found += differences(a[key], b[key], f"{path}.{key}")
        return found
    if isinstance(a, list):
        if len(a) != len(b):
            return [f"{path}: {len(a)} items / {len(b)} items: {a[:2]!r:.300} / {b[:2]!r:.300}"]
        return [d for i, (x, y) in enumerate(zip(a, b)) for d in differences(x, y, f"{path}[{i}]")]
    key = path.rsplit(".", 1)[-1].split("[")[0]
    if key in TIME_KEYS and isinstance(a, str):
        x, y = parse_time(a), parse_time(b)
        if x and y and abs((x - y).total_seconds()) <= 10 and a[-6:] == b[-6:]:
            return []
    return [] if a == b else [f"{path}: {a!r:.80} / {b!r:.80}"]


def matches(key, label):
    return key[1:] in label if key.startswith("~") else label.startswith(key)


class Run:
    """All the comparisons of one mode."""

    def __init__(self, targets, state, mode, fakes=None):
        self.targets, self.state, self.mode, self.fakes = targets, state, mode, fakes
        self.steps = 0
        self.seen_labels = set()
        self.failed = []  # (label, [what])
        self.listed = {}  # label prefix -> [what]
        self.last = None
        self.all = None
        self.method = None
        self.templates = []
        self.typed = {t.name: [] for t in targets}
        self.read_routes()

    def read_routes(self):
        """The route table, as the Python app describes it itself (/openapi.json)."""
        answer = self.targets[0].send("GET", "/openapi.json", {"Host": HOST}, None)
        paths = answer.json["paths"]
        self.templates = []
        (self.state / "routes.json").write_text(json.dumps(paths))
        (self.state / "openapi-python.json").write_bytes(answer.body)
        if len(self.targets) > 1:
            (self.state / "openapi-go.json").write_bytes(self.targets[1].send("GET", "/openapi.json", {"Host": HOST}, None).body)
        for template, operations in paths.items():
            regex = re.compile("^" + re.sub(r"\{[^}]+\}", "[^/]+", template) + "$")
            for method in operations:
                self.templates.append((regex, template, method.upper()))

    def route_of(self, method, path):
        path = path.split("?")[0]
        for regex, template, known in self.templates:
            if regex.match(path) and method == known:
                return f"{method} {template}"
        return None

    def call(self, label, method, path, who=None, body=None, *, raw=None, headers=None, csrf=True, host=HOST,
             cookie=None, bearer=None, typed=None):
        """The same request to every target; compares. Returns the first target's answer. who: a hub person's name (the
        cookie), bearer: a hub person's name (the Authorization header)."""
        head = {"Host": host} if host else {}
        if csrf and method not in ("GET", "HEAD", "OPTIONS"):
            head.update(CSRF)
        if who is not None:
            head["Cookie"] = f"hub_session=tok-{who}"
        if bearer is not None:
            head["Authorization"] = f"Bearer tok-{bearer}"
        if cookie is not None:
            head["Cookie"] = cookie
        data = raw
        if body is not None:
            data = json.dumps(body).encode()
            head["Content-Type"] = "application/json"
        head.update(headers or {})
        answers = [t.send(method, path, head, data) for t in self.targets]
        self.all = answers
        self.steps += 1
        self.seen_labels.add(label)
        python = answers[0]
        for target, answer in zip(self.targets, answers):
            route = self.route_of(method, path)
            if route and (answer.status < 400 or answer.code() is not None):
                target.routes.add(route)
            if answer.status >= 400:
                target.coverage.add((answer.status, answer.code()))
        if typed:  # the frontend's type for this answer: written down for scripts/compare-api-types.sh
            for target, answer in zip(self.targets, answers):
                if answer.status < 400:
                    self.typed[target.name].append({"route": f"{method} {path}", "type": typed, "status": answer.status, "body": answer.json})
        problems = []
        self.method = method
        for other in answers[1:]:
            problems += self.compare(python, other)
        if problems:
            self.record(label, problems)
        self.last = python
        with (self.state / f"steps-{self.mode}.tsv").open("a") as file:
            file.write(
                "\t".join([label, method, path[:70], *(f"{a.status} {a.code() or ''}".strip() for a in answers)]) + "\n"
            )
        return python

    def compare(self, a, b):
        found = []
        if a.status != b.status:
            return [f"status {a.status} / {b.status}: {a.body[:160]!r} / {b.body[:160]!r}"]
        for name in sorted((set(a.headers) | set(b.headers)) - IGNORED_HEADERS):
            x, y = a.headers.get(name), b.headers.get(name)
            if x != y:
                found.append(f"header {name}: {x!r} / {y!r}")
        if self.method == "HEAD":
            return found
        ctype = a.headers.get("content-type", "")
        if ctype.startswith("application/json") and b.headers.get("content-type", "").startswith("application/json"):
            try:
                x, y = a.json, b.json
            except ValueError as problem:
                return found + [f"body is no JSON: {problem}"]
            if a.status == 422 and isinstance(x, dict) and isinstance(x.get("detail"), list):
                if not (isinstance(y, dict) and isinstance(y.get("detail"), list)):
                    found.append(f"422 detail: list / {str(y)[:120]}")
            else:
                found += differences(x, y)
            for answer, name in ((a, "python"), (b, "go")):
                if "content-length" in answer.headers and int(answer.headers["content-length"]) != len(answer.body):
                    found.append(
                        f"{name} content-length {answer.headers['content-length']} for {len(answer.body)} bytes"
                    )
        elif a.body != b.body:
            found.append(f"body {a.body[:120]!r} / {b.body[:120]!r}")
        return found

    def record(self, label, problems):
        for name, (pattern, _) in PATTERNS.items():
            known = [p for p in problems if re.search(pattern, p)]
            if known:
                self.listed.setdefault("@" + name, []).extend(known)
                problems = [p for p in problems if p not in known]
        if not problems:
            return
        allowed = next((k for k in ALLOWED if matches(k, label)), None)
        if allowed:
            self.listed.setdefault(allowed, []).extend(problems)
        else:
            self.failed.append((label, problems))
            print(f"DIFFERENT  {label}")
            for problem in problems:
                print(f"           {problem}")

    def need(self, what, ok):
        if not ok:
            raise SystemExit(f"the session is not what it was meant to be: {what}")

    def rows(self, key, skip_tables=()):
        """Every row of both databases, with the storage class of each value, compared."""
        dumps = [dump(t.db, key) for t in self.targets]
        for table in sorted((set(dumps[0]) | set(dumps[1])) - set(skip_tables)):
            a, b = dumps[0].get(table), dumps[1].get(table)
            if a is None or b is None:
                self.record(f"db {table}", [f"table only in {'python' if b is None else 'go'}"])
                continue
            problems = compare_rows(table, a, b)
            if problems:
                self.record(f"db {table}", problems)
        print(
            f"  databases: {sum(len(v) for v in dumps[0].values())} / {sum(len(v) for v in dumps[1].values())} rows in {len(dumps[0])} tables"
        )
        return dumps


def read_key(path):
    return base64.b64decode(Path(path).read_text().strip())


def opened(token, key):
    from cryptography.hazmat.primitives.ciphers.aead import AESGCM

    raw = base64.b64decode(token.removeprefix("v1:"), validate=True)
    return AESGCM(key).decrypt(raw[:12], raw[12:], None).decode()


# Columns that hold what a person would not compare byte by byte, and why
IGNORED_COLUMNS = {
    ("series", "ics"): "each backend's own iCalendar text for the stored event (the times and the uid are compared)",
}
TIME_COLUMNS = {"last_success_at", "last_error_at"}


def dump(path, key):
    connection = sqlite3.connect(f"file:{path}?mode=ro", uri=True)
    connection.text_factory = bytes
    try:
        out = {}
        names = [
            r[0].decode()
            for r in connection.execute(
                "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\' ORDER BY name"
            )
        ]
        for name in names:
            if name == "alembic_version":
                continue
            columns = [r[1].decode() for r in connection.execute(f"PRAGMA table_info({name})")]
            select = ", ".join(f'"{c}", typeof("{c}")' for c in columns)
            rows = []
            order = "calendar_id, uid" if name == "series" else "rowid"
            for row in connection.execute(f"SELECT {select} FROM {name} ORDER BY {order}"):
                values = {}
                for i, c in enumerate(columns):
                    if (name, c) == ("series", "id"):
                        continue
                    value, kind = row[2 * i], row[2 * i + 1].decode()
                    if kind == "blob":
                        value = value.hex()
                    if (name, c) in IGNORED_COLUMNS:
                        value = b"" if kind == "text" else value
                    if name == "sources" and c == "credential":
                        value = opened(value.decode(), key)
                        try:  # an iCloud login is JSON: Python writes it with spaces after ':' and ',', Go without
                            value = json.dumps(json.loads(value), sort_keys=True)
                        except ValueError:
                            pass
                        value = value.encode()
                    values[c] = (value, kind)
                rows.append(values)
            out[name] = rows
        out["_version"] = [{"version": (connection.execute("SELECT version_num FROM alembic_version").fetchone()[0], "text")}]
        return out
    finally:
        connection.close()


def compare_rows(table, a, b):
    if table == "_version":
        return []  # 0002 against 0003, on purpose: checked in the swapped mode
    if len(a) != len(b):
        return [f"{len(a)} rows / {len(b)} rows"]
    found = []
    for i, (x, y) in enumerate(zip(a, b)):
        for column in x:
            (vx, tx), (vy, ty) = x[column], y[column]
            if tx != ty:
                found.append(f"row {i} {column}: storage {tx} {vx!r:.60} / {ty} {vy!r:.60}")
                continue
            if vx == vy:
                continue
            if column in TIME_COLUMNS:
                p, q = parse_time(vx.decode()), parse_time(vy.decode())
                if p and q and abs((p - q).total_seconds()) <= 60:
                    continue
            found.append(f"row {i} {column}: {vx!r:.60} / {vy!r:.60}")
    return found[:20]


# --- the session ----------------------------------------------------------------------------------------------------

PAPA, MAMA, MIA, BEN, NORA = "Papa", "Mama", "Mia", "Ben", "Nora"
FEEDS = f"http://feeds.example.org:{FEED_PORT}"


def nap(seconds):
    print(f"  waiting {seconds} s (the hub's answers and the people are kept for a minute)")
    time.sleep(seconds)


def fill_hub(hub):
    hub.add(PAPA, "PARENT", color="#3366cc", language="de", theme="aurora")
    hub.add(MAMA, "PARENT", color="#ff8800", language="en", theme="light")
    hub.add(MIA, "CHILD", color="#ff66aa", language="de", theme="pastel")
    hub.add(BEN, "CHILD", language="fr", theme="")
    hub.add(NORA, "PARENT", access=False)
    hub.renewing.add(BEN)


def serve_feeds(f):
    f.feed("/family.ics", family_feed())
    f.feed("/kids.ics", kids_feed())
    f.feed("/sport.ics", utc_weekly_feed())
    f.feed("/broken.ics", broken_feed())
    f.feed("/bom.ics", "\ufeff" + kids_feed())
    f.feed("/html", "<html><body>Please sign in</body></html>", ctype="text/html")
    f.feed("/empty.ics", "")
    f.feed("/plain.txt", "just some words", ctype="text/plain")
    f.feed("/denied", "no", 401, "text/plain")
    f.feed("/forbidden", "no", 403, "text/plain")
    f.feed("/gone", "gone", 410, "text/plain")
    f.feed("/boom", "boom", 500, "text/plain")
    f.feed("/teapot", "teapot", 418, "text/plain")
    f.feed("/hangup", "", status=0) if False else None
    f.feeds["/hangup"] = "close"
    f.feed("/moved", "", 302, "text/plain", {"Location": "/family.ics"})
    f.feed("/moved-away", "", 301, "text/plain", {"Location": "/gone"})
    dav = f.dav
    dav.calendar("familie", "Familie iCloud", icloud_events())
    dav.calendar("schule", "Schule", {})
    dav.calendar("erinnerungen", "Erinnerungen", {}, component="VTODO")
    dav.calendar("namenlos", "", {})


def edge(r):
    r.call("edge/health", "GET", "/health")
    r.call("edge/health post", "POST", "/health")
    r.call("edge/404", "GET", "/nope")
    r.call("edge/404 api", "GET", "/api/nope", PAPA)
    r.call("edge/405 delete events", "DELETE", "/api/events")
    r.call("edge/405 put sources", "PUT", "/api/sources", PAPA, {})
    r.call("edge/405 post me", "POST", "/api/me", PAPA, {})
    r.call("edge/trailing slash", "GET", "/api/calendars/")
    r.call("edge/trailing slash sources", "GET", "/api/sources/", PAPA)
    r.call("edge/options", "OPTIONS", "/api/calendars")
    r.call("edge/tunnel header", "GET", "/health", headers={"Cf-Connecting-Ip": "203.0.113.7"})
    r.call("edge/tunnel header empty", "GET", "/health", headers={"Cf-Connecting-Ip": ""})
    r.call("edge/tunnel header on a read", "GET", "/api/events?from=2026-12-01&to=2026-12-02", headers={"Cf-Connecting-Ip": "203.0.113.7"})
    r.call("edge/tunnel header on a login", "GET", "/api/me", PAPA, headers={"Cf-Connecting-Ip": "203.0.113.7"})
    r.call("edge/tunnel before host", "GET", "/api/config", host="evil.example.org", headers={"Cf-Connecting-Ip": "203.0.113.7"})
    r.call("edge/tunnel on a change", "PATCH", "/api/settings", PAPA, {"family_color": "#112233"}, headers={"Cf-Connecting-Ip": "203.0.113.7"})
    for host in (
        "evil.example.org", "kalender.local.example.org:8090", "KALENDER.LOCAL.EXAMPLE.ORG", "localhost", "localhost:8000",
        "127.0.0.1", "backend", "backend:8000", "a b", "kalender.local.example.org.", "evil.example.org:80", "[::1]",
        "[::1]:8000", "kalender.local.example.org:", "kalender.local.example.org:abc", "*.example.org",
    ):
        r.call(f"edge/host {host!r}", "GET", "/api/config", host=host)
        r.call(f"edge/host health {host!r}", "GET", "/health", host=host)
    r.call("edge/host missing", "GET", "/api/config", host=None)
    r.call("edge/host twice", "GET", "/api/config", headers={"X-Dummy": "1"}, host="evil.example.org, " + HOST)
    r.call("edge/host config bad", "GET", "/api/config", host="evil.example.org")
    r.call("edge/host events bad", "GET", "/api/events?from=2026-12-01&to=2026-12-02", host="evil.example.org")
    r.call("edge/host me bad", "GET", "/api/me", PAPA, host="evil.example.org")
    r.call("edge/host change bad", "PATCH", "/api/settings", PAPA, {"family_color": "#112233"}, host="evil.example.org")
    r.call("edge/host unknown route bad", "GET", "/nope", host="evil.example.org")
    for body, label in (
        (b"{", "bad json"), (b"[]", "json array"), (b"null", "json null"), (b"", "empty body"), (b'"x"', "json string"),
        (b'{"family_color":"#112233"}', "ok body"),
    ):
        r.call(f"edge/{label}", "PATCH", "/api/settings", PAPA, raw=body, headers={"Content-Type": "application/json"})
    r.call("edge/no content type", "PATCH", "/api/settings", PAPA, raw=b'{"family_color":"#112233"}')
    r.call("edge/text plain body", "PATCH", "/api/settings", PAPA, raw=b'{"family_color":"#112233"}', headers={"Content-Type": "text/plain"})
    r.call("edge/form body", "PATCH", "/api/settings", PAPA, raw=b"family_color=%23112233", headers={"Content-Type": "application/x-www-form-urlencoded"})
    r.call("edge/json charset", "PATCH", "/api/settings", PAPA, raw=b'{"family_color":"#112233"}', headers={"Content-Type": "application/json; charset=utf-8"})
    r.call("edge/duplicate key", "PATCH", "/api/settings", PAPA, raw=b'{"family_color":"#aaaaaa","family_color":"#112233"}', headers={"Content-Type": "application/json"})
    r.call("edge/nan", "PATCH", "/api/settings", PAPA, raw=b'{"family_color":NaN}', headers={"Content-Type": "application/json"})
    r.call("edge/utf8 bom", "PATCH", "/api/settings", PAPA, raw=b'\xef\xbb\xbf{"family_color":"#112233"}', headers={"Content-Type": "application/json"})
    r.call("edge/invalid utf8", "PATCH", "/api/settings", PAPA, raw=b'{"family_color":"\xff"}', headers={"Content-Type": "application/json"})
    r.call("edge/surrogate", "PATCH", "/api/settings", PAPA, raw=b'{"family_color":"\\ud800"}', headers={"Content-Type": "application/json"})
    r.call("edge/unknown keys", "PATCH", "/api/settings", PAPA, {"family_color": "#112233", "more": 1, "FAMILY_COLOR": "x"})
    r.call("edge/key case", "PATCH", "/api/settings", PAPA, {"Family_Color": "#445566"})
    r.call("edge/null fields", "PATCH", "/api/settings", PAPA, {"family_color": None, "wall_theme": None})
    r.call("edge/empty object", "PATCH", "/api/settings", PAPA, {})
    for path in (
        "/api/sources/abc", "/api/sources/2.0", "/api/sources/-1", "/api/sources/99999999999999999999", "/api/sources/%20",
        "/api/sources/%32", "/api/sources/+2", "/api/sources/02", "/api/sources/0", "/api/sources/1e2",
    ):
        r.call(f"edge/path {path}", "PATCH", path, PAPA, {})
        r.call(f"edge/path delete {path}", "DELETE", path, PAPA)
        r.call(f"edge/path sync {path}", "POST", path + "/sync", PAPA)
    for path in ("/api/calendars/abc", "/api/calendars/0", "/api/calendars/99999999999999999999", "/api/calendars/1.5"):
        r.call(f"edge/path {path}", "PATCH", path, PAPA, {})
    r.call("edge/query unknown param", "GET", "/api/calendars?foo=1")
    r.call("edge/query events twice", "GET", "/api/events?from=2026-12-01&from=2026-12-03&to=2026-12-05")


def head(r):
    for path in ("/health", "/api/config", "/api/calendars", "/api/hub", "/api/events?from=2026-12-01&to=2026-12-02"):
        r.call(f"head/{path}", "HEAD", path)
    r.call("head/me", "HEAD", "/api/me", PAPA)
    r.call("head/sources", "HEAD", "/api/sources", PAPA)


def login(r):
    r.call("login/me without", "GET", "/api/me")
    r.call("login/me papa", "GET", "/api/me", PAPA)
    r.call("login/me mama", "GET", "/api/me", MAMA)
    r.call("login/me mia", "GET", "/api/me", MIA)
    r.call("login/me ben renews", "GET", "/api/me", BEN)
    r.call("login/me no access", "GET", "/api/me", NORA)
    r.call("login/me bearer", "GET", "/api/me", bearer=PAPA)
    r.call("login/me bearer lower case", "GET", "/api/me", headers={"Authorization": "bearer tok-Papa"})
    r.call("login/me bearer empty", "GET", "/api/me", headers={"Authorization": "Bearer "})
    r.call("login/me bearer no space", "GET", "/api/me", headers={"Authorization": "Bearertok-Papa"})
    r.call("login/me basic", "GET", "/api/me", headers={"Authorization": "Basic dG9rLVBhcGE="})
    r.call("login/me bad token", "GET", "/api/me", cookie="hub_session=nonsense")
    r.call("login/me bad bearer", "GET", "/api/me", headers={"Authorization": "Bearer nonsense"})
    r.call("login/me cookie and bearer", "GET", "/api/me", cookie="hub_session=nonsense", headers={"Authorization": "Bearer tok-Papa"})
    r.call("login/me bearer and good cookie", "GET", "/api/me", who=MIA, headers={"Authorization": "Bearer tok-Papa"})
    r.call("login/me other cookie", "GET", "/api/me", cookie="session=tok-Papa")
    r.call("login/me empty cookie", "GET", "/api/me", cookie="hub_session=")
    r.call("login/me two cookies", "GET", "/api/me", cookie="hub_session=tok-Papa; hub_session=tok-Mia")
    r.call("login/me cookie among others", "GET", "/api/me", cookie="a=b; hub_session=tok-Mama; c=d")
    r.call("login/me quoted cookie", "GET", "/api/me", cookie='hub_session="tok-Papa"')
    r.call("login/me no csrf header on a read", "GET", "/api/me", PAPA, csrf=False)
    r.call("login/me tunnel", "GET", "/api/me", PAPA, headers={"Cf-Connecting-Ip": "203.0.113.7"})
    r.call("login/me with an access token header", "GET", "/api/me", headers={"Cf-Access-Jwt-Assertion": "cf-Papa"})
    r.call("login/sources without", "GET", "/api/sources")
    r.call("login/sources bad token", "GET", "/api/sources", cookie="hub_session=nonsense")
    r.call("login/sources no access", "GET", "/api/sources", NORA)
    r.call("login/people without", "GET", "/api/people")
    r.call("login/settings without", "PATCH", "/api/settings", body={"family_color": "#112233"})
    r.call("login/settings cookie without csrf", "PATCH", "/api/settings", PAPA, {"family_color": "#112233"}, csrf=False)
    r.call("login/settings wrong csrf", "PATCH", "/api/settings", PAPA, {"family_color": "#112233"}, csrf=False, headers={"X-Requested-With": "other"})
    r.call("login/settings csrf lower case", "PATCH", "/api/settings", PAPA, {"family_color": "#112233"}, csrf=False, headers={"X-Requested-With": "Planner"})
    r.call("login/settings bearer needs no csrf", "PATCH", "/api/settings", body={"family_color": "#112233"}, bearer=PAPA, csrf=False)
    r.call("login/settings bearer lower case", "PATCH", "/api/settings", body={"family_color": "#112233"}, csrf=False, headers={"Authorization": "bearer tok-Papa"})
    r.call("login/delete without csrf", "DELETE", "/api/sources/1", PAPA, csrf=False)
    r.call("login/sync without csrf", "POST", "/api/sources/1/sync", PAPA, csrf=False)
    r.call("login/calendar without csrf", "PATCH", "/api/calendars/1", PAPA, {}, csrf=False)
    r.call("login/add without csrf", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "x", "url": "x"}, csrf=False)
    r.call("login/csrf before parents", "PATCH", "/api/settings", MIA, {}, csrf=False)
    r.call("login/csrf before login is checked", "PATCH", "/api/settings", None, {}, csrf=False, cookie="hub_session=nonsense")
    r.call("login/no login before csrf", "PATCH", "/api/settings", None, {}, csrf=False)
    r.call("login/no access before csrf", "PATCH", "/api/settings", NORA, {}, csrf=False)
    parents = [
        ("GET", "/api/sources", None), ("POST", "/api/sources", {"kind": "google_ical", "name": "x", "url": "x"}),
        ("PATCH", "/api/sources/1", {}), ("DELETE", "/api/sources/1", None), ("POST", "/api/sources/1/sync", None),
        ("PATCH", "/api/calendars/1", {}), ("GET", "/api/people", None), ("PATCH", "/api/settings", {}),
    ]
    for who in (MIA, BEN):
        for method, path, body in parents:
            r.call(f"login/child {who} {method} {path}", method, path, who, body)
    for method, path, body in parents:
        r.call(f"login/no login {method} {path}", method, path, None, body)
        r.call(f"login/child before unknown id {method} {path}", method, path.replace("/1", "/9999"), MIA, body)
    r.call("login/hub people after the logins", "GET", "/api/people", PAPA)
    r.call("login/hub links", "GET", "/api/hub")
    r.call("login/hub links without login", "GET", "/api/hub", host=HOST)


def order(r):
    """An unreadable body on a route that needs a login: which refusal comes first."""
    bad = {"Content-Type": "application/json"}
    r.call("order/no login, bad json", "PATCH", "/api/settings", raw=b"{", headers=bad)
    r.call("order/child, bad json", "PATCH", "/api/settings", MIA, raw=b"{", headers=bad)
    r.call("order/parent, bad json", "PATCH", "/api/settings", PAPA, raw=b"{", headers=bad)
    r.call("order/no login, bad type", "POST", "/api/sources", raw=b'{"kind": 5}', headers=bad)
    r.call("order/child, bad type", "POST", "/api/sources", MIA, raw=b'{"kind": 5}', headers=bad)
    r.call("order/child, bad id", "PATCH", "/api/calendars/abc", MIA, {})
    r.call("order/no login, bad id", "PATCH", "/api/calendars/abc", None, {})
    r.call("order/child, bad query", "GET", "/api/sources?x=1", MIA)


def reads(r, tag, big=True):
    """Every read route, the range of the wall in pieces, and the screens' edge cases."""
    r.call(f"{tag}/config", "GET", "/api/config", typed="PublicConfig")
    r.call(f"{tag}/calendars", "GET", "/api/calendars", typed="ApiCalendar[]")
    r.call(f"{tag}/hub", "GET", "/api/hub", typed="HubLinks")
    r.call(f"{tag}/sources", "GET", "/api/sources", PAPA, typed="Source[]")
    r.call(f"{tag}/people", "GET", "/api/people", PAPA, typed="Person[]")
    r.call(f"{tag}/people as mama", "GET", "/api/people", MAMA, typed="Person[]")
    r.call(f"{tag}/me", "GET", "/api/me", PAPA, typed="Person & { role: string }")
    r.call(f"{tag}/me mia", "GET", "/api/me", MIA, typed="Person & { role: string }")
    events(r, tag, big)


def events(r, tag, big=True):
    start = TODAY - dt.timedelta(days=100)
    chunks = 14 if big else 3
    for i in range(chunks):
        a = start + dt.timedelta(days=i * 37)
        r.call(f"{tag}/events chunk {i}", "GET", f"/api/events?from={a}&to={a + dt.timedelta(days=37)}", typed="ApiOccurrence[]")
    r.call(f"{tag}/events 62 days", "GET", f"/api/events?from={TODAY - dt.timedelta(days=10)}&to={TODAY + dt.timedelta(days=52)}")
    r.call(f"{tag}/events 63 days", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=63)}")
    r.call(f"{tag}/events today", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=1)}")
    r.call(f"{tag}/events week", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=7)}")
    if big:
        for i in range(0, 21):
            a = TODAY + dt.timedelta(days=i)
            r.call(f"{tag}/events day {i}", "GET", f"/api/events?from={a}&to={a + dt.timedelta(days=1)}")
        spring, autumn = next_switch(3), next_switch(10)
        for switch in (spring, autumn):
            a = switch - dt.timedelta(days=3)
            r.call(f"{tag}/events around {switch}", "GET", f"/api/events?from={a}&to={a + dt.timedelta(days=7)}")
            r.call(f"{tag}/events the switch day {switch}", "GET", f"/api/events?from={switch}&to={switch + dt.timedelta(days=1)}")
        r.call(f"{tag}/events a month a year ahead", "GET", f"/api/events?from={TODAY + dt.timedelta(days=330)}&to={TODAY + dt.timedelta(days=360)}")
        r.call(f"{tag}/events far back", "GET", f"/api/events?from={TODAY - dt.timedelta(days=400)}&to={TODAY - dt.timedelta(days=380)}")
        r.call(f"{tag}/events far ahead", "GET", f"/api/events?from={TODAY + dt.timedelta(days=700)}&to={TODAY + dt.timedelta(days=720)}")
        for year in (2030, 2040, 2100, 2500, 3500, 4000):
            r.call(f"{tag}/events in {year}", "GET", f"/api/events?from={year}-06-07&to={year}-06-14")


def bad_ranges(r):
    t = TODAY
    for label, query in (
        ("missing both", ""), ("missing to", f"?from={t}"), ("missing from", f"?to={t}"), ("equal", f"?from={t}&to={t}"),
        ("reversed", f"?from={t}&to={t - dt.timedelta(days=1)}"), ("63 days", f"?from={t}&to={t + dt.timedelta(days=63)}"),
        ("64 days", f"?from={t}&to={t + dt.timedelta(days=64)}"), ("62 days", f"?from={t}&to={t + dt.timedelta(days=62)}"),
        ("a year", f"?from={t}&to={t + dt.timedelta(days=366)}"), ("not a date", "?from=abc&to=def"),
        ("not a day", "?from=2026-02-29&to=2026-03-02"), ("month 13", "?from=2026-13-01&to=2026-13-02"),
        ("day 0", "?from=2026-12-00&to=2026-12-02"), ("empty", "?from=&to="), ("year 0", "?from=0000-01-01&to=0000-01-02"),
        ("year 1", "?from=0001-01-01&to=0001-01-02"), ("year 9999", "?from=9999-12-30&to=9999-12-31"),
        ("year 10000", "?from=10000-01-01&to=10000-01-02"), ("leap day", "?from=2028-02-28&to=2028-03-01"),
        ("one digit", "?from=2026-1-5&to=2026-1-6"), ("slashes", "?from=2026/12/01&to=2026/12/02"),
        ("unknown param only", "?start=2026-12-01&end=2026-12-02"), ("to before range", f"?from=1900-01-01&to=1900-01-05"),
        ("negative year", "?from=-001-01-01&to=-001-01-02"), ("sql", "?from=2026-12-01';--&to=2026-12-02"),
    ):
        r.call(f"events/{label}", "GET", "/api/events" + query)
    for label, query in (
        ("compact", "?from=20261201&to=20261202"), ("timestamp", "?from=1796083200&to=1796169600"),
        ("with a time", "?from=2026-12-01T00:00:00&to=2026-12-02T00:00:00"), ("with a zone", "?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z"),
        ("padded", "?from=%202026-12-01&to=2026-12-02%20"), ("iso week", "?from=2026-W49-1&to=2026-W49-2"),
        ("plus sign", "?from=%2B2026-12-01&to=2026-12-02"), ("arabic digits", "?from=%D9%A2%D9%A0%D9%A2%D9%A6-12-01&to=2026-12-02"),
        ("fullwidth digits", "?from=%EF%BC%92%EF%BC%90%EF%BC%92%EF%BC%96-12-01&to=2026-12-02"), ("float timestamp", "?from=1796083200.5&to=1796169600"),
    ):
        r.call(f"events/date form {label}", "GET", "/api/events" + query)


def settings(r):
    r.call("settings/read defaults", "GET", "/api/config")
    r.call("settings/colour upper case", "PATCH", "/api/settings", PAPA, {"family_color": "#AABBCC"}, typed="{ family_color: string; wall_theme: string }")
    r.call("settings/colour padded", "PATCH", "/api/settings", PAPA, {"family_color": "  #DDEEFF \n"})
    r.call("settings/config after", "GET", "/api/config")
    for value in ("red", "#abc", "#12345g", "#1234567", "1234567", "", " ", "#ABCDEF ", "＃aabbcc", "#aabbcc\u00a0", 5, True, [], {}, None):
        r.call(f"settings/colour {value!r}", "PATCH", "/api/settings", PAPA, {"family_color": value})
    for value in ("light", "pastel", "aurora", "dark", "Light", "", " light", "neon", "light ", 5, True, None):
        r.call(f"settings/theme {value!r}", "PATCH", "/api/settings", PAPA, {"wall_theme": value})
        r.call(f"settings/config theme {value!r}", "GET", "/api/config")
    r.call("settings/both", "PATCH", "/api/settings", PAPA, {"family_color": "#102030", "wall_theme": "pastel"})
    r.call("settings/colour ok theme bad", "PATCH", "/api/settings", PAPA, {"family_color": "#405060", "wall_theme": "neon"})
    r.call("settings/config after a half refusal", "GET", "/api/config")
    r.call("settings/theme ok colour bad", "PATCH", "/api/settings", PAPA, {"family_color": "red", "wall_theme": "light"})
    r.call("settings/config after the other half", "GET", "/api/config")
    r.call("settings/as mama", "PATCH", "/api/settings", MAMA, {"wall_theme": "aurora"})
    r.call("settings/final", "PATCH", "/api/settings", PAPA, {"family_color": "#7c3aed", "wall_theme": "aurora"})


def add_failures(r):
    bad = [
        ("auth", "/denied"), ("forbidden", "/forbidden"), ("missing", "/missing"), ("gone", "/gone"), ("boom", "/boom"),
        ("teapot", "/teapot"), ("html", "/html"), ("empty", "/empty.ics"), ("plain", "/plain.txt"), ("hangup", "/hangup"),
        ("moved to a feed", "/moved"), ("moved to a missing one", "/moved-away"),
    ]
    for label, path in bad:
        r.call(f"add/google {label}", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "Fehler", "url": FEEDS + path})
    for label, url in (
        ("refused", "http://feeds.example.org:1/x.ics"), ("unknown host", "http://nowhere.example.org/x.ics"),
        ("not a url", "not a url"), ("no scheme", "feeds.example.org/family.ics"), ("ftp", "ftp://feeds.example.org/x"),
        ("file", "file:///etc/passwd"), ("webcal bad host", "webcal://nowhere.example.org/x"), ("brackets", "http://[::1/x"),
        ("webcal only", "webcal://"), ("tls wrong host", "https://caldav.icloud.com/family.ics"), ("space inside", "http://feeds.example.org:8082/fa mily.ics"),
        ("bad port", "http://feeds.example.org:99999/x"), ("credentials", f"http://user:pw@feeds.example.org:{FEED_PORT}/family.ics"),
    ):
        r.call(f"add/google {label}", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "Fehler", "url": url})
    r.call("add/nothing was saved", "GET", "/api/sources", PAPA)
    r.call("add/icloud wrong password", "POST", "/api/sources", PAPA, {"kind": "icloud_caldav", "name": "iCloud", "apple_id": APPLE_ID, "password": "wrong"})
    r.call("add/icloud wrong id", "POST", "/api/sources", PAPA, {"kind": "icloud_caldav", "name": "iCloud", "apple_id": "someone@example.com", "password": APPLE_PASSWORD})
    r.call("add/nothing was saved by icloud", "GET", "/api/sources", PAPA)
    for label, body in (
        ("no kind", {"name": "x", "url": "http://a/b"}), ("other kind", {"kind": "outlook", "name": "x", "url": "http://a/b"}),
        ("kind null", {"kind": None, "name": "x", "url": "http://a/b"}), ("empty name", {"kind": "google_ical", "name": "", "url": "http://a/b"}),
        ("name 101", {"kind": "google_ical", "name": "n" * 101, "url": "http://a/b"}), ("no url", {"kind": "google_ical", "name": "x"}),
        ("empty url", {"kind": "google_ical", "name": "x", "url": ""}), ("url 2001", {"kind": "google_ical", "name": "x", "url": "u" * 2001}),
        ("icloud no password", {"kind": "icloud_caldav", "name": "x", "apple_id": "a@b.c"}),
        ("icloud short id", {"kind": "icloud_caldav", "name": "x", "apple_id": "ab", "password": "p"}),
        ("icloud empty password", {"kind": "icloud_caldav", "name": "x", "apple_id": "a@b.c", "password": ""}),
        ("icloud long password", {"kind": "icloud_caldav", "name": "x", "apple_id": "a@b.c", "password": "p" * 201}),
        ("icloud long id", {"kind": "icloud_caldav", "name": "x", "apple_id": "a" * 201, "password": "p"}),
        ("google with icloud fields", {"kind": "google_ical", "name": "x", "apple_id": "a@b.c", "password": "p"}),
        ("a list", [1]), ("a string", "x"), ("name a number", {"kind": "google_ical", "name": 5, "url": "http://a/b"}),
        ("name null", {"kind": "google_ical", "name": None, "url": "http://a/b"}), ("kind upper case", {"kind": "GOOGLE_ICAL", "name": "x", "url": "http://a/b"}),
    ):
        r.call(f"add/refused {label}", "POST", "/api/sources", PAPA, body)
    r.call("add/nothing was saved by a refusal", "GET", "/api/sources", PAPA)
    r.call("add/the key is checked before the address", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "x", "url": "nowhere"})


def sources(r, f):
    """Sources of both kinds from the stand-in servers."""
    r.call("source/google family", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "Familie", "url": FEEDS + "/family.ics"}, typed="Source")
    r.need("a first source", r.last.status == 201)
    r.call("source/google kids over webcal", "POST", "/api/sources", MAMA, {"kind": "google_ical", "name": "Kinder", "url": "  WEBCAL://calendar.example.org/kids.ics  "})
    r.call("source/google sport, UTC and X-WR-TIMEZONE", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "Sport", "url": FEEDS + "/sport.ics"})
    r.call("source/google broken feed", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "Kaputt", "url": FEEDS + "/broken.ics"})
    r.call("source/google with a byte order mark", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "Mit BOM", "url": FEEDS + "/bom.ics"})
    r.call("source/google moved", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "Umgeleitet", "url": FEEDS + "/moved"})
    r.call("source/google name 100", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "ä" * 100, "url": FEEDS + "/kids.ics"})
    r.call("source/google same address again", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "Familie", "url": FEEDS + "/family.ics"})
    r.call("source/icloud", "POST", "/api/sources", PAPA, {"kind": "icloud_caldav", "name": "iCloud", "apple_id": f"  {APPLE_ID} ", "password": APPLE_PASSWORD}, typed="Source")
    r.need("an iCloud source", r.last.status == 201)
    r.call("source/list", "GET", "/api/sources", PAPA)
    r.call("source/calendars of nothing enabled", "GET", "/api/calendars")


def calendars(r):
    """Sources are 1..8 in the order above; read their calendars and map them."""
    listed = r.call("cal/list", "GET", "/api/sources", PAPA).json
    by_name = {s["name"]: s for s in listed}
    familie = by_name["Familie"]["calendars"][0]["id"]
    ic = by_name["iCloud"]
    ic_calendars = {c["name"]: c["id"] for c in ic["calendars"]}
    people = {p["name"]: p["id"] for p in r.call("cal/people", "GET", "/api/people", PAPA).json}
    r.need("four people", len(people) == 4)
    r.call("cal/public list", "GET", "/api/calendars")
    r.call("cal/events at first", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=62)}")
    # colours and people
    r.call("cal/map to papa", "PATCH", f"/api/calendars/{familie}", PAPA, {"person_id": people[PAPA]}, typed="SourceCalendar")
    r.call("cal/colour of its own", "PATCH", f"/api/calendars/{familie}", PAPA, {"color": "#ABCDEF"})
    r.call("cal/public after map and colour", "GET", "/api/calendars")
    r.call("cal/colour back to none", "PATCH", f"/api/calendars/{familie}", PAPA, {"color": ""})
    r.call("cal/colour null", "PATCH", f"/api/calendars/{familie}", PAPA, {"color": None})
    r.call("cal/person back to family", "PATCH", f"/api/calendars/{familie}", PAPA, {"person_id": None})
    r.call("cal/colour of its own, then a person", "PATCH", f"/api/calendars/{familie}", PAPA, {"color": "#112233", "person_id": people[MIA]})
    r.call("cal/public with both", "GET", "/api/calendars")
    r.call("cal/map to ben, who has no colour", "PATCH", f"/api/calendars/{familie}", PAPA, {"person_id": people[BEN]})
    r.call("cal/public with no colour at all", "GET", "/api/calendars")
    r.call("cal/map to mama", "PATCH", f"/api/calendars/{familie}", PAPA, {"person_id": people[MAMA], "color": None})
    for label, body in (
        ("unknown person", {"person_id": 999}), ("zero", {"person_id": 0}), ("negative", {"person_id": -1}),
        ("bad colour", {"color": "red"}), ("colour 3 digits", {"color": "#abc"}), ("colour number", {"color": 5}),
        ("enabled null", {"enabled": None}), ("visible null", {"visible": None}),
        ("empty", {}), ("unknown key", {"zzz": 1}), ("person a string", {"person_id": "x"}), ("person a list", {"person_id": [1]}),
        ("bad colour and unknown person", {"person_id": 999, "color": "red"}), ("good person bad colour", {"person_id": people[PAPA], "color": "red"}),
    ):
        r.call(f"cal/patch {label}", "PATCH", f"/api/calendars/{familie}", PAPA, body)
    r.call("cal/state after the refusals", "GET", "/api/sources", PAPA)
    r.call("cal/unknown calendar", "PATCH", "/api/calendars/999", PAPA, {})
    r.call("cal/hide", "PATCH", f"/api/calendars/{familie}", PAPA, {"visible": False})
    r.call("cal/public with a hidden one", "GET", "/api/calendars")
    r.call("cal/events of a hidden one", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=30)}")
    r.call("cal/show", "PATCH", f"/api/calendars/{familie}", PAPA, {"visible": True})
    r.call("cal/disable", "PATCH", f"/api/calendars/{familie}", PAPA, {"enabled": False})
    r.call("cal/public with a disabled one", "GET", "/api/calendars")
    r.call("cal/events of a disabled one", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=30)}")
    r.call("cal/disable again", "PATCH", f"/api/calendars/{familie}", PAPA, {"enabled": False})
    r.call("cal/enable (syncs the source)", "PATCH", f"/api/calendars/{familie}", PAPA, {"enabled": True})
    r.call("cal/enable again", "PATCH", f"/api/calendars/{familie}", PAPA, {"enabled": True})
    # iCloud
    r.call("cal/icloud enable familie", "PATCH", f"/api/calendars/{ic_calendars['Familie iCloud']}", PAPA, {"enabled": True, "person_id": people[MIA]})
    r.call("cal/icloud events", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=62)}")
    r.call("cal/icloud enable schule and map it", "PATCH", f"/api/calendars/{ic_calendars['Schule']}", PAPA, {"enabled": True, "person_id": people[BEN], "color": "#00AA00"})
    r.call("cal/icloud nameless", "PATCH", f"/api/calendars/{ic_calendars['namenlos'] if 'namenlos' in ic_calendars else list(ic_calendars.values())[-1]}", PAPA, {"visible": False})
    r.call("cal/public", "GET", "/api/calendars")
    return {"familie": familie, "icloud": ic_calendars, "people": people, "sources": by_name}


def syncs(r, f, ids):
    by = ids["sources"]
    fam, kids, sport, kaputt, bom, moved, ic = (by[n]["id"] for n in ("Familie", "Kinder", "Sport", "Kaputt", "Mit BOM", "Umgeleitet", "iCloud"))
    ic_c = ids["icloud"]
    r.call("sync/familie unchanged", "POST", f"/api/sources/{fam}/sync", PAPA)
    for source in (kids, sport, kaputt, bom, moved, ic):
        r.call(f"sync/{source}", "POST", f"/api/sources/{source}/sync", MAMA)
    r.call("sync/unknown source", "POST", "/api/sources/999/sync", PAPA)
    reads(r, "synced")
    # the feed fails: the old events stay, the error shows
    for status, label in ((500, "500"), (401, "401"), (403, "403"), (404, "404"), (410, "410"), (418, "418")):
        f.feed("/family.ics", "gone wrong", status, "text/plain")
        r.call(f"sync/familie answers {label}", "POST", f"/api/sources/{fam}/sync", PAPA)
        r.call(f"sync/calendars after {label}", "GET", "/api/calendars")
    f.feed("/family.ics", "<html>sign in</html>", 200, "text/html")
    r.call("sync/familie answers a web page", "POST", f"/api/sources/{fam}/sync", PAPA)
    f.feeds["/family.ics"] = "close"
    r.call("sync/familie hangs up", "POST", f"/api/sources/{fam}/sync", PAPA)
    r.call("sync/events kept after errors", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=62)}")
    r.call("sync/sources with errors", "GET", "/api/sources", PAPA)
    r.call("sync/config with errors", "GET", "/api/config")
    f.feed("/family.ics", family_feed(1))
    r.call("sync/familie changed", "POST", f"/api/sources/{fam}/sync", PAPA, typed="Source")
    reads(r, "changed", big=False)
    r.call("sync/familie changed, again", "POST", f"/api/sources/{fam}/sync", PAPA)
    # iCloud: new events (ctag), a calendar added and one gone, a password changed, an empty account
    path = "/123456/calendars/familie/"
    f.dav.change(path, icloud_events(offset=1))
    r.call("sync/icloud changed", "POST", f"/api/sources/{ic}/sync", PAPA)
    r.call("sync/icloud events", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=62)}")
    f.dav.calendar("neu", "Neu im Konto", {})
    del f.dav.calendars["/123456/calendars/schule/"]
    r.call("sync/icloud a calendar new, one gone", "POST", f"/api/sources/{ic}/sync", PAPA)
    r.call("sync/icloud sources", "GET", "/api/sources", PAPA)
    r.call("sync/icloud public calendars", "GET", "/api/calendars")
    f.dav.empty = True
    r.call("sync/icloud lists nothing", "POST", f"/api/sources/{ic}/sync", PAPA)
    r.call("sync/icloud nothing, sources", "GET", "/api/sources", PAPA)
    f.dav.empty = False
    f.dav.password = "new-password-1234"
    r.call("sync/icloud password changed at apple", "POST", f"/api/sources/{ic}/sync", PAPA)
    r.call("sync/icloud old password refused", "PATCH", f"/api/sources/{ic}", PAPA, {"password": "wrong"})
    r.call("sync/icloud new password", "PATCH", f"/api/sources/{ic}", PAPA, {"password": "new-password-1234"})
    r.call("sync/icloud apple id changed", "PATCH", f"/api/sources/{ic}", PAPA, {"apple_id": "someone@example.com"})
    r.call("sync/icloud apple id back and password", "PATCH", f"/api/sources/{ic}", PAPA, {"apple_id": APPLE_ID, "password": "new-password-1234"})
    r.call("sync/icloud sources after", "GET", "/api/sources", PAPA)
    r.call("sync/icloud disabled calendar in a calendar that was enabled", "PATCH", f"/api/calendars/{ic_c['Familie iCloud']}", PAPA, {"enabled": False})
    r.call("sync/icloud sync with it disabled", "POST", f"/api/sources/{ic}/sync", PAPA)
    r.call("sync/icloud enable it again", "PATCH", f"/api/calendars/{ic_c['Familie iCloud']}", PAPA, {"enabled": True})
    return {"fam": fam, "kids": kids, "sport": sport, "kaputt": kaputt, "bom": bom, "moved": moved, "ic": ic}


def patches(r, f, s):
    fam, kids, ic = s["fam"], s["kids"], s["ic"]
    r.call("patch/empty", "PATCH", f"/api/sources/{fam}", PAPA, {})
    r.call("patch/name", "PATCH", f"/api/sources/{fam}", PAPA, {"name": "Familie neu"}, typed="Source")
    r.call("patch/calendars follow the name", "GET", "/api/calendars")
    r.call("patch/name of an icloud source", "PATCH", f"/api/sources/{ic}", PAPA, {"name": "Apple"})
    r.call("patch/icloud calendars keep their names", "GET", "/api/sources", PAPA)
    for label, body in (
        ("empty name", {"name": ""}), ("name 101", {"name": "n" * 101}), ("name null", {"name": None}), ("name number", {"name": 5}),
        ("url empty", {"url": ""}), ("url 2001", {"url": "u" * 2001}), ("apple id short", {"apple_id": "ab"}),
        ("password empty", {"password": ""}), ("url null", {"url": None}), ("unknown key", {"zzz": 1}),
    ):
        r.call(f"patch/refused {label}", "PATCH", f"/api/sources/{fam}", PAPA, body)
    r.call("patch/url bad address", "PATCH", f"/api/sources/{fam}", PAPA, {"url": FEEDS + "/denied"})
    r.call("patch/url not a calendar", "PATCH", f"/api/sources/{fam}", PAPA, {"url": FEEDS + "/html"})
    r.call("patch/url missing", "PATCH", f"/api/sources/{fam}", PAPA, {"url": FEEDS + "/missing"})
    r.call("patch/url unreachable", "PATCH", f"/api/sources/{fam}", PAPA, {"url": "http://feeds.example.org:1/x"})
    r.call("patch/source is as before", "GET", "/api/sources", PAPA)
    r.call("patch/url other feed", "PATCH", f"/api/sources/{kids}", PAPA, {"url": FEEDS + "/kids.ics", "name": "Kinder neu"})
    r.call("patch/url to webcal", "PATCH", f"/api/sources/{kids}", PAPA, {"url": "webcal://calendar.example.org/kids.ics"})
    r.call("patch/url on an icloud source is ignored", "PATCH", f"/api/sources/{ic}", PAPA, {"url": FEEDS + "/kids.ics"})
    r.call("patch/apple fields on a google source are ignored", "PATCH", f"/api/sources/{kids}", PAPA, {"apple_id": "abc@d.e", "password": "x"})
    r.call("patch/unknown source", "PATCH", "/api/sources/999", PAPA, {})
    r.call("patch/unknown source bad body", "PATCH", "/api/sources/999", PAPA, {"name": ""})
    r.call("patch/events", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=62)}")
    # delete
    r.call("delete/kids", "DELETE", f"/api/sources/{kids}", PAPA)
    r.call("delete/kids again", "DELETE", f"/api/sources/{kids}", PAPA)
    r.call("delete/sync of a deleted source", "POST", f"/api/sources/{kids}/sync", PAPA)
    r.call("delete/patch of a deleted source", "PATCH", f"/api/sources/{kids}", PAPA, {})
    r.call("delete/sources", "GET", "/api/sources", PAPA)
    r.call("delete/calendars", "GET", "/api/calendars")
    r.call("delete/events (the shared event is Familie's now)", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=62)}")
    r.call("delete/calendar of a deleted source", "PATCH", "/api/calendars/3", PAPA, {})
    r.call("delete/new source takes a free id", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "Kinder wieder", "url": FEEDS + "/kids.ics"})
    r.call("delete/sources at the end", "GET", "/api/sources", PAPA)


def change_hub(hub):
    hub.add("Zoe", "CHILD", language="en", theme="light")
    # A colour the hub sends as "": Python keeps "", Go keeps nothing (hub client v0.2.0)
    hub.add("Lea", "CHILD", color="", language="en")
    hub.access.discard(MIA)
    hub.people[BEN]["name"] = "Benjamin"
    hub.people[MAMA]["role"] = "CHILD"
    hub.people[PAPA]["theme"] = "pastel"
    hub.people[PAPA]["color"] = "#101010"


def hub_changes(r, f, ids):
    """The hub changes: what the planner shows follows after a minute, or at once for the person concerned."""
    hub = f.hub
    people = ids["people"]
    change_hub(hub)
    r.call("hub/before the minute: people", "GET", "/api/people", PAPA)
    r.call("hub/before the minute: mia", "GET", "/api/me", MIA)
    nap(62)
    # mama's own login says she is a child now: the people kept are older than that
    r.call("hub/mama's request after her role changed", "GET", "/api/people", MAMA)
    r.call("hub/mama as a child", "GET", "/api/me", MAMA)
    r.call("hub/mia lost access", "GET", "/api/me", MIA)
    r.call("hub/papa's look changed", "GET", "/api/me", PAPA)
    r.call("hub/papa again", "GET", "/api/me", PAPA)
    r.call("hub/people after the changes", "GET", "/api/people", PAPA)
    r.call("hub/zoe is new", "GET", "/api/me", "Zoe")
    zoe = next(p["id"] for p in r.call("hub/people with zoe", "GET", "/api/people", PAPA).json if p["name"] == "Zoe")
    r.call("hub/calendars of a person who left", "GET", "/api/calendars")
    r.call("hub/sources", "GET", "/api/sources", PAPA)
    r.call("hub/map to a person who left", "PATCH", f"/api/calendars/{ids['familie']}", PAPA, {"person_id": people[MIA]})
    r.call("hub/map to zoe", "PATCH", f"/api/calendars/{ids['familie']}", PAPA, {"person_id": zoe})
    r.call("hub/calendars with zoe", "GET", "/api/calendars")
    r.call("hub/mama can't change settings now", "PATCH", "/api/settings", MAMA, {"wall_theme": "light"})
    r.call("hub/mia's login is no login for the settings", "GET", "/api/sources", MIA)


def strict(r):
    """What Pydantic coerces and Go refuses: written down (the ALLOWED line 'strict/'), not failures."""
    for label, body in (
        ("visible 'no'", {"visible": "no"}), ("visible 1", {"visible": 1}), ("visible 'true'", {"visible": "true"}), ("visible 'yes'", {"visible": "yes"}),
        ("visible 0", {"visible": 0}), ("enabled 'false'", {"enabled": "false"}), ("person '1'", {"person_id": "1"}),
        ("person 1.0", {"person_id": 1.0}), ("person true", {"person_id": True}), ("person 1.5", {"person_id": 1.5}),
        ("person 1e0", {"person_id": 1e0}),
    ):
        r.call(f"strict/calendar {label}", "PATCH", "/api/calendars/1", PAPA, body)
    r.call("strict/name 5", "PATCH", "/api/sources/1", PAPA, {"name": 5})
    r.call("strict/url true", "PATCH", "/api/sources/1", PAPA, {"url": True})
    r.call("strict/settings colour 5", "PATCH", "/api/settings", PAPA, {"family_color": 5})
    r.call("strict/settings theme 5", "PATCH", "/api/settings", PAPA, {"wall_theme": 5})


def session_mode(run, fakes):
    fill_hub(fakes.hub)
    serve_feeds(fakes)
    edge(run)
    head(run)
    run.call("empty/config", "GET", "/api/config")
    run.call("empty/calendars", "GET", "/api/calendars")
    run.call("empty/events", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=7)}")
    login(run)
    order(run)
    settings(run)
    add_failures(run)
    sources(run, fakes)
    ids = calendars(run)
    ids2 = syncs(run, fakes, ids)
    bad_ranges(run)
    patches(run, fakes, ids2)
    reads(run, "before the hub changes")
    hub_changes(run, fakes, ids)
    reads(run, "after the hub changes", big=False)
    return ids, ids2


# --- the other modes ----------------------------------------------------------------------------------------------


def end_state(f):
    """The stand-in servers as the session left them (for the mode that goes on with the session's data)."""
    fill_hub(f.hub)
    change_hub(f.hub)
    serve_feeds(f)
    f.feed("/family.ics", family_feed(1))
    f.dav.change("/123456/calendars/familie/", icloud_events(offset=1))
    f.dav.calendar("neu", "Neu im Konto", {})
    del f.dav.calendars["/123456/calendars/schule/"]
    f.dav.password = "new-password-1234"


def swapped_mode(run, fakes, backup_dir):
    end_state(fakes)
    # Go has just opened Python's database: what the design says it did
    go = run.targets[1]
    connection = sqlite3.connect(f"file:{go.db}?mode=ro", uri=True)
    version = connection.execute("SELECT version_num FROM alembic_version").fetchone()[0]
    series = connection.execute("SELECT count(*) FROM series").fetchone()[0]
    hashes = connection.execute("SELECT count(*) FROM sources WHERE content_hash IS NOT NULL").fetchone()[0]
    ctags = connection.execute("SELECT count(*) FROM calendars WHERE ctag IS NOT NULL").fetchone()[0]
    sources = connection.execute("SELECT count(*) FROM sources").fetchone()[0]
    connection.close()
    backups = sorted(Path(backup_dir).glob("planner-before-migration-*.db"))
    print(f"  Go's copy: version {version}, {series} stored events, {hashes} content hashes, {ctags} ctags, {sources} sources, backups {[b.name for b in backups]}")
    run.need("Go moved the database to 0003", version == "0003")
    run.need("the stored events are gone", series == 0)
    run.need("the content hashes and ctags are cleared", hashes == 0 and ctags == 0)
    run.need("the sources are kept", sources >= 5)
    run.need("a backup was made before the move", len(backups) == 1)
    py = sqlite3.connect(f"file:{run.targets[0].db}?mode=ro", uri=True)
    run.need("Python's own copy is still at 0002", py.execute("SELECT version_num FROM alembic_version").fetchone()[0] == "0002")
    run.need("Python still has its stored events", py.execute("SELECT count(*) FROM series").fetchone()[0] > 0)
    py.close()
    for target in run.targets:
        target.coverage.clear()
    # Python answered the reads from its stored events; Go has none until its first sync
    run.call("swap/config before the first sync", "GET", "/api/config")
    run.call("swap/calendars before the first sync", "GET", "/api/calendars")
    run.call("swap/sources before the first sync", "GET", "/api/sources", PAPA)
    run.call("swap/people", "GET", "/api/people", PAPA)
    run.call("swap/me", "GET", "/api/me", PAPA)
    run.call("swap/me mama (a child now)", "GET", "/api/me", MAMA)
    run.call("swap/me zoe", "GET", "/api/me", "Zoe")
    run.call("swap/me mia (no access)", "GET", "/api/me", MIA)
    run.call("swap/events before the first sync", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=62)}")
    listed = run.call("swap/the sources", "GET", "/api/sources", PAPA).json
    for source in listed:
        run.call(f"swap/sync of source {source['id']} ({source['name']})", "POST", f"/api/sources/{source['id']}/sync", PAPA)
    reads(run, "swap/after the first sync")
    bad_ranges(run)
    # the credentials Python encrypted open in Go: the syncs above would have said source_key otherwise
    run.need("no source says source_key", all(s["last_error"] != "source_key" for s in run.call("swap/errors", "GET", "/api/sources", PAPA).json))
    # more changes, each on the database the other one made
    people = {p["name"]: p["id"] for p in run.call("swap/people again", "GET", "/api/people", PAPA).json}
    calendars_ = [c for s in run.last.json for c in []]
    sources_ = run.call("swap/sources again", "GET", "/api/sources", PAPA).json
    first = sources_[0]
    run.call("swap/rename", "PATCH", f"/api/sources/{first['id']}", PAPA, {"name": "Umbenannt"})
    for source in sources_:
        for calendar in source["calendars"]:
            run.call(f"swap/map calendar {calendar['id']}", "PATCH", f"/api/calendars/{calendar['id']}", PAPA,
                     {"person_id": people.get("Zoe"), "color": "#0A0B0C"})
            break
    run.call("swap/add a source", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "Nach dem Wechsel", "url": FEEDS + "/sport.ics"})
    run.call("swap/refusals still the same", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "x", "url": FEEDS + "/denied"})
    run.call("swap/settings", "PATCH", "/api/settings", PAPA, {"family_color": "#778899", "wall_theme": "light"})
    run.call("swap/delete a source", "DELETE", f"/api/sources/{sources_[-1]['id']}", PAPA)
    reads(run, "swap/after the changes", big=False)
    login(run)
    run.rows(KEY)
    del calendars_


def hubdown_mode(run, fakes):
    fill_hub(fakes.hub)
    serve_feeds(fakes)
    run.call("down/papa logs in", "GET", "/api/me", PAPA)
    run.call("down/mia logs in", "GET", "/api/me", MIA)
    run.call("down/a source", "POST", "/api/sources", PAPA, {"kind": "google_ical", "name": "Familie", "url": FEEDS + "/family.ics"})
    nap(62)
    fakes.hub.down = True
    run.call("down/a known login, parent", "GET", "/api/sources", PAPA)
    run.call("down/a known login, parent: change", "PATCH", "/api/settings", PAPA, {"wall_theme": "light"})
    run.call("down/a known login, child", "GET", "/api/me", MIA)
    run.call("down/a login not seen before", "GET", "/api/me", MAMA)
    run.call("down/a made-up login", "GET", "/api/me", cookie="hub_session=nonsense")
    run.call("down/no login", "GET", "/api/me")
    run.call("down/the wall", "GET", "/api/calendars")
    run.call("down/events", "GET", f"/api/events?from={TODAY}&to={TODAY + dt.timedelta(days=7)}")
    run.call("down/health", "GET", "/health")
    run.call("down/a known login, a second time", "GET", "/api/me", PAPA)
    fakes.hub.down = False
    fakes.hub.broken = True
    run.call("down/a hub that answers nonsense, a new login", "GET", "/api/me", MAMA)
    run.call("down/a hub that answers nonsense, a known login", "GET", "/api/me", PAPA)
    fakes.hub.broken = False
    run.call("down/the hub is back, a new login", "GET", "/api/me", MAMA)
    run.call("down/the hub is back, people", "GET", "/api/people", PAPA)
    nap(62)
    fakes.hub.access.discard(MIA)
    fakes.hub.down = True
    run.call("down/a login that lost access while the hub was away", "GET", "/api/me", MIA)
    fakes.hub.down = False
    run.call("down/and back: it is refused now", "GET", "/api/me", MIA)
    run.rows(KEY)


def finish(run, mode):
    ok = True
    if run.failed:
        ok = False
    # a line for a difference that did not happen (in the modes where its steps ran)
    stale = [k for k in ALLOWED if any(matches(k, label) for label in run.seen_labels) and k not in run.listed]
    print(f"\n{mode}: {run.steps} requests compared, {len(run.failed)} differences, "
          f"{sum(len(v) for v in run.listed.values())} listed ones in {len(run.listed)} groups")
    for key, problems in sorted(run.listed.items()):
        reason = PATTERNS[key[1:]][1] if key.startswith("@") else ALLOWED[key]
        print(f"  listed {key!r}: {reason}")
        for problem in problems[:3]:
            print(f"      {problem}")
    for key in stale:
        print(f"STALE      {key!r}: allowed, but both backends answered alike: {ALLOWED[key]}")
        ok = False
    for name, items in run.typed.items():
        (run.state / f"types-{mode}-{name}.json").write_text(json.dumps(items))
    record = {
        t.name: {"routes": sorted(t.routes), "refusals": sorted(map(list, t.coverage), key=str)} for t in run.targets
    }
    (run.state / f"coverage-{mode}.json").write_text(json.dumps(record))
    return ok


def coverage_mode(state):
    routes, refusals = {}, {}
    for path in sorted(state.glob("coverage-*.json")):
        for name, found in json.loads(path.read_text()).items():
            routes.setdefault(name, set()).update(found["routes"])
            refusals.setdefault(name, set()).update(tuple(x) for x in found["refusals"])
    run = Run.__new__(Run)
    paths = json.loads((state / "routes.json").read_text())
    run.templates = [(None, template, method.upper()) for template, operations in paths.items() for method in operations]
    skip = {"/openapi.json", "/docs", "/redoc", "/docs/oauth2-redirect"}
    wanted = sorted({f"{m} {t}" for _, t, m in run.templates if t not in skip})
    ok = True
    for name in ("python", "go"):
        met = routes.get(name, set())
        missing = [w for w in wanted if w not in met]
        print(f"{name}: {len(wanted) - len(missing)} of {len(wanted)} routes met" + (f"; NOT MET: {missing}" if missing else ""))
        ok &= not missing
        seen = refusals.get(name, set())
        lost = [r for r in REFUSALS if r not in seen]
        print(f"{name}: {len(REFUSALS) - len(lost)} of {len(REFUSALS)} refusals (status, code) met" + (f"; NOT MET: {lost}" if lost else ""))
        ok &= not lost
        extra = sorted((r for r in seen if r not in REFUSALS), key=str)
        if extra:
            print(f"{name}: refusals met that the list does not name: {extra}")
    return ok


def one_request(args):
    """One request to one backend (the memory measurement's); prints the status, the seconds and the size of the answer."""
    host, port = args.target.split(":")
    target = Target("target", f"{host}:{port}:/nowhere")
    head = {"Host": HOST, **CSRF}
    if args.who:
        head["Cookie"] = f"hub_session=tok-{args.who}"
    data = args.body.encode() if args.body else None
    if data:
        head["Content-Type"] = "application/json"
    began = time.monotonic()
    answer = target.send(args.method, args.path, head, data)
    print(f"{answer.status} {time.monotonic() - began:.1f}s {len(answer.body)} bytes")
    return 0 if answer.status < 400 else 1


def serve_for_memory(args, state):
    """The hub (Papa, a parent) and one big feed, until stopped."""
    fakes = Fakes(args.ip, state)
    fakes.hub.add(PAPA, "PARENT", color="#3366cc")
    fakes.feed("/big.ics", Path(args.feed_file).read_text())
    print("serving", flush=True)
    while True:
        time.sleep(3600)


KEY = None


def main():
    global KEY
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=["tls", "session", "swapped", "hubdown", "coverage", "serve", "request"])
    parser.add_argument("--feed-file", help="serve: a feed to serve as /big.ics")
    parser.add_argument("--target", help="request: ip:port of a backend")
    parser.add_argument("--path", help="request: the path")
    parser.add_argument("--method", default="GET", help="request: the method")
    parser.add_argument("--who", help="request: a hub person's name (the login)")
    parser.add_argument("--body", help="request: a JSON body")
    parser.add_argument("--state", required=True)
    parser.add_argument("--python", help="ip:port:datadir")
    parser.add_argument("--go", help="ip:port:datadir")
    parser.add_argument("--ip", help="the address the stand-in servers listen on")
    parser.add_argument("--key", help="the encryption key file the backends use")
    parser.add_argument("--go-backups", help="the folder the Go backend makes its backups in")
    args = parser.parse_args()
    state = Path(args.state)
    if args.mode == "tls":
        make_certificates(state)
        return 0
    if args.key:
        KEY = read_key(args.key)
    if args.mode == "coverage":
        return 0 if coverage_mode(state) else DIFFERENT
    if args.mode == "request":
        return one_request(args)
    if args.mode == "serve":
        return serve_for_memory(args, state)
    targets = [Target("python", args.python), Target("go", args.go)]
    (state / f"steps-{args.mode}.tsv").write_text("")
    fakes = Fakes(args.ip, state)
    try:
        run = Run(targets, state, args.mode, fakes)
        if args.mode == "session":
            session_mode(run, fakes)
            run.rows(KEY)
            strict(run)  # last: Python takes the values Go refuses, so what the backends hold differs after it
        elif args.mode == "swapped":
            swapped_mode(run, fakes, args.go_backups)
        elif args.mode == "hubdown":
            hubdown_mode(run, fakes)
        ok = finish(run, args.mode)
        print(f"  the stand-in servers were asked {len(fakes.requests)} times")
    finally:
        fakes.close()
    return 0 if ok else DIFFERENT


if __name__ == "__main__":
    sys.exit(main())
