package ics

import (
	"errors"
	"sort"
	"strings"
	"testing"
	"time"
)

// Ported 1:1 from tests/test_ics.py (and tests/calendars.py): the same feeds, values and names.

var zh = mustZone("Europe/Zurich")

func mustZone(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

var (
	testWindow = [2]time.Time{time.Date(2026, 8, 5, 0, 0, 0, 0, zh), time.Date(2027, 12, 5, 0, 0, 0, 0, zh)}
	nov        = [2]time.Time{time.Date(2026, 11, 1, 0, 0, 0, 0, zh), time.Date(2026, 12, 1, 0, 0, 0, 0, zh)}
)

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

func vcalWith(timezones string, events ...string) string {
	parts := append([]string{"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//test//planner//DE", timezones}, events...)
	parts = append(parts, "END:VCALENDAR")
	return strings.ReplaceAll(strings.Join(parts, "\n"), "\n", "\r\n") + "\r\n"
}

func vcal(events ...string) string { return vcalWith(zurichTZ, events...) }

func evt(uid string, lines ...string) string { return evtSummary(uid, "Termin", lines...) }

func evtSummary(uid, summary string, lines ...string) string {
	parts := append([]string{"BEGIN:VEVENT", "UID:" + uid, "DTSTAMP:20261101T000000Z", "SUMMARY:" + summary}, lines...)
	return strings.Join(append(parts, "END:VEVENT"), "\n")
}

var fussball = vcal(
	evtSummary("fussball@test", "Fussball", "DTSTART;TZID=Europe/Zurich:20261001T160000", "DTEND;TZID=Europe/Zurich:20261001T173000",
		"RRULE:FREQ=WEEKLY;BYDAY=TH", "EXDATE;TZID=Europe/Zurich:20261112T160000"),
	evtSummary("fussball@test", "Fussball (später)", "RECURRENCE-ID;TZID=Europe/Zurich:20261119T160000",
		"DTSTART;TZID=Europe/Zurich:20261119T173000", "DTEND;TZID=Europe/Zurich:20261119T190000"),
)

func parseOK(t *testing.T, text string) []Series {
	t.Helper()
	series, err := Parse(text, testWindow, zh)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return series
}

// occurrences is the test's helper of the same name: every series of the text expanded over the range, sorted by start.
func occurrences(t *testing.T, text string, between ...[2]time.Time) []Occurrence {
	t.Helper()
	span := nov
	if len(between) > 0 {
		span = between[0]
	}
	var found []Occurrence
	for _, s := range parseOK(t, text) {
		got, err := Expand(s.ICS, span[0], span[1], zh)
		if err != nil {
			t.Fatalf("Expand %s: %v", s.UID, err)
		}
		found = append(found, got...)
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].StartText() < found[j].StartText() })
	return found
}

func at(y int, m time.Month, d, h, min int) time.Time { return time.Date(y, m, d, h, min, 0, 0, zh) }

func TestWeeklyWithExdateAndMovedOccurrence(t *testing.T) {
	got := occurrences(t, fussball)
	want := []time.Time{at(2026, 11, 5, 16, 0), at(2026, 11, 19, 17, 30), at(2026, 11, 26, 16, 0)}
	if len(got) != len(want) {
		t.Fatalf("get %d occurrences, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if !got[i].Start.Equal(want[i]) {
			t.Errorf("start %d: get %v, want %v", i, got[i].Start, want[i])
		}
	}
	if got[1].Title != "Fussball (später)" {
		t.Errorf("title: get %q", got[1].Title)
	}
}

func TestMasterAndOverrideAreOneSeries(t *testing.T) {
	series := parseOK(t, fussball)
	if len(series) != 1 || series[0].UID != "fussball@test" {
		t.Errorf("get %v, want one series fussball@test", series)
	}
}

func TestCancelledOverrideDisappears(t *testing.T) {
	text := vcal(
		evt("yoga@test", "DTSTART;TZID=Europe/Zurich:20261104T090000", "DTEND;TZID=Europe/Zurich:20261104T100000",
			"RRULE:FREQ=WEEKLY;COUNT=3"),
		evt("yoga@test", "RECURRENCE-ID;TZID=Europe/Zurich:20261111T090000",
			"DTSTART;TZID=Europe/Zurich:20261111T090000", "DTEND;TZID=Europe/Zurich:20261111T100000",
			"STATUS:CANCELLED"),
	)
	var days []int
	for _, o := range occurrences(t, text) {
		days = append(days, o.Start.Day())
	}
	if len(days) != 2 || days[0] != 4 || days[1] != 18 {
		t.Errorf("get %v, want [4 18]", days)
	}
}

func TestCancelledSingleEventDisappears(t *testing.T) {
	text := vcal(evt("x@test", "DTSTART;TZID=Europe/Zurich:20261104T090000", "STATUS:CANCELLED"))
	if got := occurrences(t, text); len(got) != 0 {
		t.Errorf("get %v, want none", got)
	}
}

func TestAllDayOverDstChange(t *testing.T) {
	text := vcal(evt("ferien@test", "DTSTART;VALUE=DATE:20261024", "DTEND;VALUE=DATE:20261026"))
	got := occurrences(t, text, [2]time.Time{at(2026, 10, 19, 0, 0), at(2026, 11, 2, 0, 0)})
	if len(got) != 1 {
		t.Fatalf("get %v, want one", got)
	}
	o := got[0]
	if o.StartText() != "2026-10-24" || o.EndText() != "2026-10-26" || !o.AllDay {
		t.Errorf("get %s %s %v, want 2026-10-24 2026-10-26 true", o.StartText(), o.EndText(), o.AllDay)
	}
}

func TestMissingDtendAndDuration(t *testing.T) {
	text := vcal(
		evt("dur@test", "DTSTART;TZID=Europe/Zurich:20261105T080000", "DURATION:PT45M"),
		evt("day@test", "DTSTART;VALUE=DATE:20261106"),
		evt("point@test", "DTSTART;TZID=Europe/Zurich:20261107T100000"),
	)
	byUID := map[string]Occurrence{}
	for _, o := range occurrences(t, text) {
		byUID[o.UID] = o
	}
	if d := byUID["dur@test"].End.Sub(byUID["dur@test"].Start); d != 45*time.Minute {
		t.Errorf("duration: get %v, want 45m", d)
	}
	if got := byUID["day@test"].EndText(); got != "2026-11-07" {
		t.Errorf("day end: get %s, want 2026-11-07", got)
	}
	if p := byUID["point@test"]; !p.End.Equal(p.Start) {
		t.Errorf("point: end %v differs from start %v", p.End, p.Start)
	}
}

func TestUtcTimesShownInZurich(t *testing.T) {
	got := occurrences(t, vcal(evt("utc@test", "DTSTART:20261105T070000Z", "DTEND:20261105T080000Z")))
	if len(got) != 1 || !got[0].Start.Equal(at(2026, 11, 5, 8, 0)) || got[0].Start.Location().String() != "Europe/Zurich" {
		t.Errorf("get %v, want 08:00 in Europe/Zurich", got)
	}
}

func TestFloatingTimeIsZurich(t *testing.T) {
	got := occurrences(t, vcal(evt("float@test", "DTSTART:20261105T090000", "DTEND:20261105T100000")))
	if len(got) != 1 || !got[0].Start.Equal(at(2026, 11, 5, 9, 0)) {
		t.Errorf("get %v, want 09:00 Zurich", got)
	}
}

func TestWindowsTzidName(t *testing.T) {
	text := vcalWith("", evt("win@test", "DTSTART;TZID=W. Europe Standard Time:20261105T090000",
		"DTEND;TZID=W. Europe Standard Time:20261105T100000"))
	got := occurrences(t, text)
	if len(got) != 1 || !got[0].Start.Equal(at(2026, 11, 5, 9, 0)) {
		t.Errorf("get %v, want 09:00 Zurich", got)
	}
}

func TestUnboundedRruleLastEndNone(t *testing.T) {
	series := parseOK(t, fussball)
	if len(series) != 1 {
		t.Fatalf("get %d series, want 1", len(series))
	}
	if series[0].LastEnd != nil {
		t.Errorf("last end: get %v, want nil", series[0].LastEnd)
	}
	if want := time.Date(2026, 10, 1, 14, 0, 0, 0, time.UTC); !series[0].FirstStart.Equal(want) { // UTC
		t.Errorf("first start: get %v, want %v", series[0].FirstStart, want)
	}
}

func TestCountRruleHasLastEnd(t *testing.T) {
	text := vcal(evt("c@test", "DTSTART;TZID=Europe/Zurich:20261104T090000",
		"DTEND;TZID=Europe/Zurich:20261104T100000", "RRULE:FREQ=WEEKLY;COUNT=3"))
	series := parseOK(t, text)
	want := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC) // 10:00 Zurich in UTC
	if len(series) != 1 || series[0].LastEnd == nil || !series[0].LastEnd.Equal(want) {
		t.Errorf("get %+v, want last end %v", series, want)
	}
}

func TestSeriesOutsideWindowDropped(t *testing.T) {
	text := vcal(
		evt("old@test", "DTSTART;TZID=Europe/Zurich:20250105T090000", "DTEND;TZID=Europe/Zurich:20250105T100000"),
		evt("far@test", "DTSTART;TZID=Europe/Zurich:20290105T090000", "DTEND;TZID=Europe/Zurich:20290105T100000"),
		evt("old-weekly@test", "DTSTART;TZID=Europe/Zurich:20200105T090000",
			"RRULE:FREQ=WEEKLY;UNTIL=20210101T000000Z"),
		evt("birthday@test", "DTSTART;VALUE=DATE:20100314", "RRULE:FREQ=YEARLY"),
		evt("now@test", "DTSTART;TZID=Europe/Zurich:20261105T090000"),
	)
	var uids []string
	for _, s := range parseOK(t, text) {
		uids = append(uids, s.UID)
	}
	sort.Strings(uids)
	if strings.Join(uids, ",") != "birthday@test,now@test" {
		t.Errorf("get %v, want [birthday@test now@test]", uids)
	}
}

func TestSeriesTextKeepsOnlyUsedTimezones(t *testing.T) {
	series := parseOK(t, fussball)
	if len(series) != 1 {
		t.Fatalf("get %d series, want 1", len(series))
	}
	if !strings.Contains(series[0].ICS, "TZID:Europe/Zurich") || strings.Count(series[0].ICS, "BEGIN:VEVENT") != 2 {
		t.Errorf("series text:\n%s", series[0].ICS)
	}
}

func TestTextFields(t *testing.T) {
	text := vcal(evtSummary("t@test", "Elternabend", "DTSTART;TZID=Europe/Zurich:20261105T190000", "LOCATION:Schulhaus",
		`DESCRIPTION:Zimmer 3\, 1. Stock`))
	got := occurrences(t, text)
	if len(got) != 1 || got[0].Title != "Elternabend" || got[0].Location != "Schulhaus" || got[0].Description != "Zimmer 3, 1. Stock" {
		t.Errorf("get %+v", got)
	}
}

func TestNotACalendarRaises(t *testing.T) {
	for _, body := range []string{"<html><body>Sign in</body></html>", "", "   \n"} {
		if _, err := Parse(body, testWindow, zh); !errors.Is(err, ErrNotACalendar) {
			t.Errorf("Parse(%q): get %v, want ErrNotACalendar", body, err)
		}
	}
}

func TestEmptyVcalendarGivesEmptyList(t *testing.T) {
	if got := parseOK(t, vcal()); len(got) != 0 {
		t.Errorf("get %v, want none", got)
	}
}

func TestOneBrokenEventSkippedOthersImported(t *testing.T) {
	text := vcal(
		evt("bad-start@test", "DTSTART:2026111"),
		evt("bad-rule@test", "DTSTART;TZID=Europe/Zurich:20261105T090000", "RRULE:FREQ=FOO;COUNT=3"),
		evt("bad-open-rule@test", "DTSTART;TZID=Europe/Zurich:20261105T090000", "RRULE:FREQ=FOO"),
		evtSummary("good@test", "Gut", "DTSTART;TZID=Europe/Zurich:20261105T090000"),
	)
	var uids []string
	for _, s := range parseOK(t, text) {
		uids = append(uids, s.UID)
	}
	if strings.Join(uids, ",") != "good@test" {
		t.Errorf("get %v, want [good@test]", uids)
	}
}

func TestUtf8BomIsRead(t *testing.T) {
	text := "\ufeff" + vcal(evt("bom@test", "DTSTART;TZID=Europe/Zurich:20261110T090000",
		"DTEND;TZID=Europe/Zurich:20261110T100000"))
	series := parseOK(t, text)
	if len(series) != 1 || series[0].UID != "bom@test" {
		t.Errorf("get %v, want bom@test", series)
	}
}

var weeklyFrom10Nov = []string{"DTSTART;TZID=Europe/Zurich:20261110T180000", "DTEND;TZID=Europe/Zurich:20261110T190000",
	"RRULE:FREQ=WEEKLY"}

func TestUnboundedSeriesWithOverrideBeforeFirstStart(t *testing.T) {
	text := vcal(
		evtSummary("chor@test", "Chor", weeklyFrom10Nov...),
		evtSummary("chor@test", "Chor (vorgezogen)", "RECURRENCE-ID;TZID=Europe/Zurich:20261110T180000",
			"DTSTART;TZID=Europe/Zurich:20261108T180000", "DTEND;TZID=Europe/Zurich:20261108T190000"),
	)
	series := parseOK(t, text)
	if len(series) != 1 || !series[0].FirstStart.Equal(time.Date(2026, 11, 8, 17, 0, 0, 0, time.UTC)) {
		t.Fatalf("get %+v, want first start 2026-11-08 17:00 UTC", series)
	}
	// what occurrences.between does for the stored series: pick by the range columns, then expand
	begin, finish := at(2026, 11, 8, 0, 0), at(2026, 11, 9, 0, 0)
	var starts []string
	for _, s := range series {
		if s.FirstStart.Before(finish) && (s.LastEnd == nil || !s.LastEnd.Before(begin)) {
			got, err := Expand(s.ICS, begin, finish, zh)
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range got {
				starts = append(starts, o.StartText())
			}
		}
	}
	if strings.Join(starts, ",") != "2026-11-08T18:00:00+01:00" {
		t.Errorf("get %v, want [2026-11-08T18:00:00+01:00]", starts)
	}
}

func TestUnboundedSeriesWithRdateBeforeFirstStart(t *testing.T) {
	text := vcal(evt("chor@test", append(append([]string{}, weeklyFrom10Nov...), "RDATE;TZID=Europe/Zurich:20261105T180000")...))
	series := parseOK(t, text)
	if len(series) != 1 || !series[0].FirstStart.Equal(time.Date(2026, 11, 5, 17, 0, 0, 0, time.UTC)) {
		t.Errorf("get %+v, want first start 2026-11-05 17:00 UTC", series)
	}
}

// --- review fixes (Tasks 3a/3b) -----------------------------------------------------------------------------------------

func TestAPanicWhileReadingOneSeriesBecomesAnError(t *testing.T) {
	f := func() (err error) {
		defer recoverToError(&err)
		var list []int
		_ = list[3]
		return nil
	}
	if err := f(); err == nil {
		t.Error("want an error, not a panic")
	}
}

func TestInvalidUtf8KeepsTheLine(t *testing.T) {
	text := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:l@test\r\nSUMMARY:K\xe4se\r\nDTSTART;TZID=Europe/Zurich:20261105T090000\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	got := occurrences(t, text)
	if len(got) != 1 || got[0].Title != "K\ufffdse" {
		t.Errorf("get %+v, want the title K\\ufffdse", got)
	}
}

func TestZoneCacheIsBounded(t *testing.T) {
	for i := 0; i < 500; i++ {
		zoneNamed("Nowhere/Zone" + strings.Repeat("x", i))
	}
	zoneNamed(strings.Repeat("y", 1000))
	if n := zoneCount.Load(); n > zoneCacheMax {
		t.Errorf("get %d cached names, want at most %d", n, zoneCacheMax)
	}
}

func TestUtcNamesAreTheOnesWhoseTznameIsUtc(t *testing.T) {
	for _, name := range []string{"UTC", "Etc/UTC", "Etc/UCT", "Etc/Universal", "Etc/Zulu", "UCT", "Universal", "Zulu"} {
		if !isUTCName(name) {
			t.Errorf("%s should be UTC", name)
		}
	}
	for _, name := range []string{"GMT", "Etc/GMT", "Europe/London", ""} { // tzname() of these is not "UTC"
		if isUTCName(name) {
			t.Errorf("%s should not be UTC", name)
		}
	}
}

// A clock reading that happens twice (the night the clocks go back) is the first of the two, as in RFC 5545 and Python's
// zoneinfo (fold=0): found by the contract check, where Go took the second.
func TestAClockReadingThatHappensTwiceIsTheFirst(t *testing.T) {
	span := [2]time.Time{at(2027, 10, 30, 0, 0), at(2027, 11, 2, 0, 0)}
	text := vcal(
		evt("doppelt@test", "DTSTART;TZID=Europe/Zurich:20271031T020000", "DTEND;TZID=Europe/Zurich:20271031T033000"),
		evt("woechentlich@test", "DTSTART;TZID=Europe/Zurich:20271024T020000", "DTEND;TZID=Europe/Zurich:20271024T030000",
			"RRULE:FREQ=WEEKLY;COUNT=2", "EXDATE;TZID=Europe/Zurich:20271024T020000"),
	)
	got := occurrences(t, text, span)
	if len(got) != 2 {
		t.Fatalf("got %v, want two", got)
	}
	for _, o := range got {
		if o.StartText() != "2027-10-31T02:00:00+02:00" || !o.Start.UTC().Equal(time.Date(2027, 10, 31, 0, 0, 0, 0, time.UTC)) {
			t.Errorf("%s starts %s (%s UTC), want 2027-10-31T02:00:00+02:00", o.UID, o.StartText(), o.Start.UTC())
		}
	}
}
