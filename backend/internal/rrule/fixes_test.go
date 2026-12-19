package rrule

import (
	"errors"
	"testing"
	"time"
)

func zurich(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// Upstream case: kentonium3/rrule-go issue #46 (v1.13.0, "UNTIL ends iteration in every time zone").
func TestUntilStopsAZonedRuleThatRarelyMatches(t *testing.T) {
	opt, err := StrToROptionInLocation("DTSTART;TZID=Europe/Zurich:20261105T090000\nRRULE:FREQ=DAILY;BYMONTH=2;BYMONTHDAY=30;UNTIL=20270101T000000Z", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRRule(*opt)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	got, err := r.All()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("get %v, want no dates", got)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("took %v, want under 1s", elapsed)
	}
}

// Upstream case: kentonium3/rrule-go issue #48, PR #49 (v1.13.0, mixed numbered and plain BYDAY).
func TestMixedNumberedAndPlainWeekdays(t *testing.T) {
	opt, err := StrToROption("DTSTART:20261103T090000Z\nRRULE:FREQ=MONTHLY;BYDAY=-5MO,TU;UNTIL=20261231T000000Z")
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRRule(*opt)
	if err != nil {
		t.Fatal(err)
	}
	// 2026-12 has no fifth-last Monday, so every Tuesday of it must still come.
	got, err := r.Between(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), true)
	if err != nil {
		t.Fatal(err)
	}
	var want []time.Time
	for _, d := range []int{1, 8, 15, 22, 29} {
		want = append(want, time.Date(2026, 12, d, 9, 0, 0, 0, time.UTC))
	}
	if !timesEqual(got, want) {
		t.Errorf("get %v, want %v", got, want)
	}
}

// Same as Python (dateutil with zoneinfo, and recurring_ical_events 3.10.3 on top of it): a date in the
// spring-forward gap keeps its wall time and takes the offset from before the gap, so 02:30 on 2027-03-28
// is 02:30+01:00, which is 03:30 in summer time. The case is the fork's v1.10.0 "A recurrence at a
// nonexistent local time now produces an instance" (kentonium3/rrule-go issue #14).
func TestOccurrenceInTheSummerTimeGap(t *testing.T) {
	loc := zurich(t)
	r, err := NewRRule(ROption{Freq: DAILY, Count: 3, Dtstart: time.Date(2027, 3, 27, 2, 30, 0, 0, loc)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.All()
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Time{
		time.Date(2027, 3, 27, 1, 30, 0, 0, time.UTC),
		time.Date(2027, 3, 28, 1, 30, 0, 0, time.UTC),
		time.Date(2027, 3, 29, 0, 30, 0, 0, time.UTC),
	}
	if len(got) != 3 {
		t.Fatalf("get %v, want three dates", got)
	}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Errorf("date %d: get %v, want %v", i, got[i].UTC(), want[i])
		}
	}
}

// Not in upstream: a rule that never matches and has no end returns ErrTooManySteps.
func TestStepBudgetStopsANeverMatchingRule(t *testing.T) {
	r, err := NewRRule(ROption{Freq: DAILY, Bymonth: []int{2}, Bymonthday: []int{30},
		Dtstart: time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = r.All()
	if !errors.Is(err, ErrTooManySteps) {
		t.Errorf("get %v, want ErrTooManySteps", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("took %v, want under 1s", elapsed)
	}
}

// The yearly form of the same rule walks to MAXYEAR (about 8,000 periods, inside the budget) and gives nothing.
func TestYearlyNeverMatchingRuleEndsEmpty(t *testing.T) {
	opt, err := StrToROption("DTSTART:20261105T090000Z\nRRULE:FREQ=YEARLY;BYMONTH=2;BYMONTHDAY=30")
	if err != nil {
		t.Fatal(err)
	}
	r, _ := NewRRule(*opt)
	got, err := r.All()
	if err != nil || len(got) != 0 {
		t.Errorf("get %v, %v, want no dates and no error", got, err)
	}
}

// Review fix B1: a numbered BYDAY that doesn't fit in the period (-6MO, 10MO) made rebuild index outside its mask and
// panic. Now there is no such day (Python: -6MO shows only DTSTART).
func TestNumberedWeekdayBeyondThePeriodGivesNoDate(t *testing.T) {
	for _, rule := range []string{
		"FREQ=MONTHLY;BYDAY=-6MO", "FREQ=MONTHLY;BYDAY=10MO", "FREQ=MONTHLY;BYDAY=-12FR",
		"FREQ=YEARLY;BYMONTH=11;BYDAY=-49TU",
	} {
		opt, err := StrToROption("DTSTART:20261105T090000Z\nRRULE:" + rule)
		if err != nil {
			t.Fatalf("%s: %v", rule, err)
		}
		opt.Until = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
		r, err := NewRRule(*opt)
		if err != nil {
			t.Fatalf("%s: %v", rule, err)
		}
		got, err := r.All()
		if err != nil || len(got) != 0 {
			t.Errorf("%s: get %v, %v, want no dates", rule, got, err)
		}
	}
}

// Review fix B2: dateutil refuses a rule whose BYHOUR/BYMINUTE/BYSECOND can't be reached with that INTERVAL; the inner
// search loop spun for ever on them.
func TestUnreachableByHourMinuteSecondIsRefused(t *testing.T) {
	for _, rule := range []string{
		"DTSTART:20261105T090000Z\nRRULE:FREQ=HOURLY;INTERVAL=24;BYHOUR=5",
		"DTSTART:20261105T090000Z\nRRULE:FREQ=HOURLY;INTERVAL=24;BYHOUR=5;COUNT=3",
		"DTSTART:20261105T090000Z\nRRULE:FREQ=MINUTELY;INTERVAL=60;BYMINUTE=5;COUNT=3",
		"DTSTART:20261105T090000Z\nRRULE:FREQ=SECONDLY;INTERVAL=60;BYSECOND=5;COUNT=3",
		"DTSTART:20261105T080000Z\nRRULE:FREQ=HOURLY;INTERVAL=2;BYHOUR=9",
	} {
		start := time.Now()
		opt, err := StrToROption(rule)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NewRRule(*opt); err == nil {
			t.Errorf("%q: want an error (byxxx generates an empty set)", rule)
		}
		if time.Since(start) > time.Second {
			t.Errorf("%q: took %v", rule, time.Since(start))
		}
	}
	// reachable values stay
	opt, _ := StrToROption("DTSTART:20261105T080000Z\nRRULE:FREQ=HOURLY;INTERVAL=2;BYHOUR=9,10;COUNT=2")
	r, err := NewRRule(*opt)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := r.All(); len(got) != 2 || got[0].Hour() != 10 {
		t.Errorf("get %v, want two dates at 10:00 and 12:00-ish", got)
	}
}

// Review fix S1: without UNTIL a yearly rule goes on to MAXYEAR (dateutil), not 292 years from DTSTART
// (Apple writes birthdays without a year as year 1604).
func TestYearlyRuleFromYear1604StillReachesToday(t *testing.T) {
	opt, _ := StrToROption("DTSTART:16040315T000000Z\nRRULE:FREQ=YEARLY")
	r, err := NewRRule(*opt)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Between(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 12, 31, 0, 0, 0, 0, time.UTC), true)
	if err != nil || len(got) != 1 || got[0].Year() != 2027 || got[0].Month() != time.March || got[0].Day() != 15 {
		t.Errorf("get %v, %v, want 2027-03-15", got, err)
	}
}

// Review fix S2: the dates of one call are capped, so a dense rule can't fill the memory.
func TestDenseRuleStopsAtTheDateCap(t *testing.T) {
	minutes := make([]int, 0, 12)
	for m := 0; m < 60; m += 5 {
		minutes = append(minutes, m)
	}
	hours := make([]int, 24)
	for h := range hours {
		hours[h] = h
	}
	r, err := NewRRule(ROption{Freq: DAILY, Count: 2000000000, Byhour: hours, Byminute: minutes,
		Dtstart: time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := r.All(); !errors.Is(err, ErrTooManySteps) {
		t.Errorf("get %v, want ErrTooManySteps", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
}

// Review fix M3: BYDAY=+0MO is no weekday.
func TestZeroNumberedWeekdayIsRefused(t *testing.T) {
	if _, err := StrToROption("DTSTART:20261105T090000Z\nRRULE:FREQ=MONTHLY;BYDAY=+0MO"); err == nil {
		t.Error("want an error")
	}
}
