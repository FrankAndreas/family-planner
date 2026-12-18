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
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Errorf("took %v, want under 100ms", elapsed)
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
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Errorf("took %v, want under 100ms", elapsed)
	}
}

// The yearly form of the same rule walks only about 290 years, ends at its default horizon and gives nothing.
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
