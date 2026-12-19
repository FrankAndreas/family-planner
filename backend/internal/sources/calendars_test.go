package sources

import "strings"

// Invented iCalendar texts for the tests (tests/calendars.py; the repository is public: no real calendars).

const zurichTZ = `BEGIN:VTIMEZONE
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
END:VTIMEZONE`

func vcal(events ...string) string {
	lines := append([]string{"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//test//planner//DE", zurichTZ}, events...)
	lines = append(lines, "END:VCALENDAR")
	return strings.ReplaceAll(strings.Join(lines, "\n"), "\n", "\r\n") + "\r\n"
}

func vevent(uid string, lines ...string) string { return veventSummary(uid, "Termin", lines...) }

func veventSummary(uid, summary string, lines ...string) string {
	all := append([]string{"BEGIN:VEVENT", "UID:" + uid, "DTSTAMP:20261101T000000Z", "SUMMARY:" + summary}, lines...)
	return strings.Join(append(all, "END:VEVENT"), "\n")
}

var fussball = vcal(
	veventSummary("fussball@test", "Fussball", "DTSTART;TZID=Europe/Zurich:20261001T160000",
		"DTEND;TZID=Europe/Zurich:20261001T173000", "RRULE:FREQ=WEEKLY;BYDAY=TH",
		"EXDATE;TZID=Europe/Zurich:20261112T160000"),
	veventSummary("fussball@test", "Fussball (später)", "RECURRENCE-ID;TZID=Europe/Zurich:20261119T160000",
		"DTSTART;TZID=Europe/Zurich:20261119T173000", "DTEND;TZID=Europe/Zurich:20261119T190000"),
)
