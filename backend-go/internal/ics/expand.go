package ics

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/emersion/go-ical"

	"github.com/frankandreas/family-planner/backend-go/internal/rrule"
)

// Occurrence is one showing of an event in a range.
type Occurrence struct {
	UID, Title, Location, Description string
	// Start and End are in the planner's zone. For an all-day event they are the midnights of its first day and of the
	// day after its last (the end is exclusive, as in iCalendar), and AllDay is set.
	Start, End time.Time
	AllDay     bool
}

// StartText is Start as Python's isoformat: a date only for an all-day event.
func (o Occurrence) StartText() string { return isoformat(o.Start, o.AllDay) }

// EndText is End as Python's isoformat.
func (o Occurrence) EndText() string { return isoformat(o.End, o.AllDay) }

func isoformat(t time.Time, date bool) string {
	if date {
		return t.Format("2006-01-02")
	}
	text := t.Format("2006-01-02T15:04:05")
	if t.Nanosecond() != 0 {
		text += fmt.Sprintf(".%06d", t.Nanosecond()/1000)
	}
	return text + t.Format("-07:00")
}

// Expand reads a stored series and returns its occurrences that overlap [start, end), cancelled ones left out. zone is
// the planner's zone. A series that can't be expanded (a bad rule, a rule past the step budget) is an error.
func Expand(seriesICS string, start, end time.Time, zone *time.Location) (out []Occurrence, err error) {
	defer recoverToError(&err)
	_, blocks, err := readCalendar(seriesICS)
	if err != nil {
		return nil, err
	}
	var events []*vevent
	for _, b := range blocks {
		if b.Name != ical.CompEvent {
			continue
		}
		ev, err := newEvent(b, zone)
		if err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	if len(events) == 0 {
		return nil, nil
	}
	s, err := newSeries(events, zone)
	if err != nil {
		return nil, err
	}
	found, err := s.between(start, end)
	if err != nil {
		return nil, err
	}
	// out is the named result
	for _, o := range found {
		if o.comp.status == "CANCELLED" {
			continue
		}
		out = append(out, Occurrence{
			UID:         o.comp.uid,
			Title:       o.comp.summary,
			Location:    o.comp.location,
			Description: o.comp.description,
			Start:       o.local(o.start, zone),
			End:         o.local(o.end, zone),
			AllDay:      o.date,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Start.Equal(out[j].Start) {
			return out[i].Start.Before(out[j].Start)
		}
		return out[i].UID < out[j].UID
	})
	return out, nil
}

// occ is one occurrence of a series before it is shown.
type occ struct {
	start, end time.Time // a date is the midnight of that day in UTC
	date       bool
	comp       *vevent // the component whose text it shows
}

// local is Python's _local: a date stays a day (as the midnight in the zone), a time is shown in the planner's zone.
func (o occ) local(t time.Time, zone *time.Location) time.Time {
	if o.date {
		y, m, d := t.Date()
		return time.Date(y, m, d, 0, 0, 0, 0, zone)
	}
	return t.In(zone)
}

func (o occ) utcOf(t time.Time, planner *time.Location) time.Time {
	if o.date {
		y, m, d := t.Date()
		return time.Date(y, m, d, 0, 0, 0, 0, planner).UTC()
	}
	return t.UTC()
}
func (o occ) startUTC(p *time.Location) time.Time { return o.utcOf(o.start, p) }
func (o occ) endUTC(p *time.Location) time.Time   { return o.utcOf(o.end, p) }

// series is the events of one UID, ready to expand (recurring_ical_events' Series).
type series struct {
	planner *time.Location
	core    *vevent // the master; nil when only moved occurrences are known
	start   value   // its start: the earlier of DTSTART and its end
	// moved occurrences by both forms of their RECURRENCE-ID; mods lists each once
	byID map[time.Time]*vevent
	mods []*vevent
	// RECURRENCE-IDs (UTC reading) of the ones with RANGE=THISANDFUTURE, oldest first
	future []time.Time

	// from the core
	loc          *time.Location // where the rule runs: UTC for dates, else the start's zone
	allDay       bool           // every date is a date: the rule runs on zone-less days
	naive        bool           // the core's times are floating
	rules        []rule
	rdates       []rdate
	exDates      map[[3]int]bool
	exIDs        map[time.Time]bool
	replaceEnd   map[time.Time]time.Duration
	includeStart bool
}

type rule struct {
	r        *rrule.RRule
	until    time.Time
	hasUntil bool
}

func withHighestSequence(a, b *vevent) *vevent {
	if a == nil {
		return b
	}
	if b.sequence > a.sequence {
		return b
	}
	return a
}

func newSeries(events []*vevent, planner *time.Location) (*series, error) {
	if len(events) == 0 {
		return nil, fmt.Errorf("no components given to calculate a series")
	}
	s := &series{planner: planner, byID: map[time.Time]*vevent{}}
	for _, ev := range events {
		if ev.recurrenceID == nil {
			s.core = withHighestSequence(s.core, ev)
			continue
		}
		rid := idsOf(*ev.recurrenceID, planner)
		for _, key := range []time.Time{rid.utc, rid.wall} {
			s.byID[key] = withHighestSequence(s.byID[key], ev)
		}
		if ev.thisAndFuture {
			s.future = append(s.future, rid.utc)
		}
	}
	seen := map[*vevent]bool{}
	for _, ev := range s.byID {
		if !seen[ev] {
			seen[ev] = true
			s.mods = append(s.mods, ev)
		}
	}
	sort.Slice(s.future, func(i, j int) bool { return s.future[i].Before(s.future[j]) })
	if s.core != nil {
		if err := s.setupCore(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

var negativeCount = regexp.MustCompile(`COUNT=-\d+;?`)

func (s *series) setupCore() error {
	c := s.core
	s.exDates = map[[3]int]bool{}
	s.exIDs = map[time.Time]bool{}
	s.replaceEnd = map[time.Time]time.Duration{}

	start, end := c.span()
	s.start = start
	allDates := start.date && end.date
	for _, x := range c.exdates {
		allDates = allDates && x.date
	}
	for _, r := range c.rdates {
		allDates = allDates && r.start.date
	}
	s.allDay = allDates
	s.naive = !allDates && start.floating
	s.loc = start.t.Location()
	if s.allDay {
		s.loc = time.UTC
	}

	for _, x := range c.exdates {
		y, m, d := x.t.Date()
		if x.date {
			s.exDates[[3]int{y, int(m), d}] = true
		}
		id := idsOf(x, s.planner)
		s.exIDs[id.utc], s.exIDs[id.wall] = true, true
	}
	for _, r := range c.rdates {
		r := r
		start := s.place(r.start)
		s.rdates = append(s.rdates, rdate{start: value{t: start, date: r.start.date, floating: r.start.floating}, end: r.end, dur: r.dur, hasDur: r.hasDur})
		if r.end != nil || r.hasDur {
			length := r.dur
			if r.end != nil {
				length = subWall(c.moment(*r.end), c.moment(r.start))
			}
			id := idsOf(r.start, s.planner)
			s.replaceEnd[id.utc], s.replaceEnd[id.wall] = length, length
		}
	}

	var last time.Time
	hasLast := false
	for _, text := range c.rrules {
		rl, err := s.makeRule(text)
		if err != nil {
			return err
		}
		s.rules = append(s.rules, rl)
		if rl.hasUntil && (!hasLast || rl.until.After(last)) {
			last, hasLast = rl.until, true
		}
	}
	s.includeStart = !hasLast || !s.startTime().After(last)
	return nil
}

// place gives a value its place in the series: a date becomes the zone-less midnight, a time stays.
func (s *series) place(v value) time.Time {
	if v.date && !s.allDay {
		return atWall(v.t, s.planner)
	}
	return v.t
}

func (s *series) startTime() time.Time { return s.place(s.start) }

// makeRule is Python's create_rule_with_start: the rule from DTSTART, with UNTIL read as dateutil and the fallback in
// recurring-ical-events read it.
func (s *series) makeRule(text string) (rule, error) {
	text = negativeCount.ReplaceAllString(strings.ToUpper(text), "")
	var until string
	var kept []string
	for _, part := range strings.Split(text, ";") {
		switch {
		case part == "":
		case strings.HasPrefix(part, "UNTIL="):
			if until != "" {
				return rule{}, fmt.Errorf("there should be only one UNTIL")
			}
			until = strings.TrimPrefix(part, "UNTIL=")
		default:
			kept = append(kept, part)
		}
	}
	opt, err := rrule.StrToROptionInLocation(strings.Join(kept, ";"), s.loc)
	if err != nil {
		return rule{}, err
	}
	opt.Dtstart = s.startTime()
	rl := rule{}
	if until != "" {
		if rl.until, err = s.untilTime(until); err != nil {
			return rule{}, err
		}
		rl.hasUntil = true
		opt.Until = rl.until
	}
	// INTERVAL=0: dateutil gives nothing but DTSTART (the rule has no dates)
	zeroInterval := false
	for _, part := range kept {
		if part == "INTERVAL=0" {
			zeroInterval = true
		}
	}
	if zeroInterval {
		return rl, nil
	}
	if rl.r, err = rrule.NewRRule(*opt); err != nil {
		return rule{}, err
	}
	return rl, nil
}

// untilTime reads UNTIL the way Python ends up reading it. A zoned series takes a date or a local time as UTC (dateutil
// refuses them, and the fallback in recurring-ical-events adds "Z"); a zone-less one takes a UTC time as it is written.
func (s *series) untilTime(u string) (time.Time, error) {
	const dateTime = "20060102T150405"
	utc := strings.HasSuffix(u, "Z")
	body := strings.TrimSuffix(u, "Z")
	parse := func(loc *time.Location) (time.Time, error) {
		switch len(body) {
		case 8:
			return time.ParseInLocation("20060102", body, loc)
		case 15:
			return time.ParseInLocation(dateTime, body, loc)
		}
		return time.Time{}, fmt.Errorf("UNTIL parameter has a bad format")
	}
	switch {
	case s.allDay:
		if utc {
			body = body[:min(len(body), 8)]
		}
		return parse(time.UTC)
	case s.naive:
		return parse(s.planner)
	default:
		if utc {
			return parse(time.UTC)
		}
		if len(body) != 8 && len(body) != 15 {
			return time.Time{}, fmt.Errorf("UNTIL parameter has a bad format")
		}
		return parse(time.UTC)
	}
}

// --- the occurrences ------------------------------------------------------------------------------------------------

// between returns the occurrences that overlap [start, end).
func (s *series) between(start, end time.Time) ([]occ, error) {
	if start.After(end) {
		return nil, fmt.Errorf("the time span must start before it ends")
	}
	return s.collect(&[2]time.Time{start, end})
}

// all returns every occurrence.
func (s *series) all() ([]occ, error) { return s.collect(nil) }

// extension is how far the rule's dates are searched beyond the span (Python's extend_query_span_by).
func (s *series) extension() (sub, add time.Duration) {
	extend := func(e *vevent) (time.Duration, time.Duration) {
		sub, add := e.length(), time.Duration(0)
		if e.recurrenceID != nil {
			start, end, rid := e.moment(e.start), e.moment(e.rawEnd()), e.moment(*e.recurrenceID)
			if start.Before(rid) {
				add = subWall(rid, start)
			}
			if start.After(rid) {
				sub = subWall(end, rid)
			}
		}
		return sub, add
	}
	sub, add = extend(s.core)
	for _, key := range s.future {
		a, b := extend(s.byID[key])
		sub, add = max(sub, a), max(add, b)
	}
	return sub, add
}

// component is the one whose text and length an occurrence of the rule at that UTC reading has: the core, or the latest
// THISANDFUTURE component before it.
func (s *series) component(utc time.Time) *vevent {
	comp := s.core
	for _, key := range s.future {
		if key.Before(utc) {
			comp = s.byID[key]
		} else {
			break
		}
	}
	return comp
}

func (s *series) moved(c *vevent) time.Duration {
	if !c.thisAndFuture {
		return 0
	}
	return subWall(c.moment(c.start), c.moment(*c.recurrenceID))
}

func (s *series) lookupMod(id ids) *vevent {
	if m := s.byID[id.wall]; m != nil {
		return m
	}
	return s.byID[id.utc]
}

func (s *series) excluded(t time.Time, id ids) bool {
	y, m, d := wall(t).Date()
	return s.exDates[[3]int{y, int(m), d}] || s.exIDs[id.utc] || s.exIDs[id.wall]
}

func (s *series) collect(span *[2]time.Time) ([]occ, error) {
	var out []occ
	returned := map[*vevent]bool{}
	if s.core != nil {
		var lo, hi *time.Time
		if span != nil {
			sub, add := s.extension()
			l, h := addWall(span[0], -sub), addWall(span[1], add)
			if s.allDay {
				l, h = wall(l), wall(h)
			}
			lo, hi = &l, &h
		}
		starts, err := s.starts(lo, hi)
		if err != nil {
			return nil, err
		}
		for _, start := range starts {
			id := idsOfTime(start)
			if s.excluded(start, id) {
				continue
			}
			var o occ
			if mod := s.lookupMod(id); mod == nil {
				comp := s.component(id.utc)
				begin := addWall(start, s.moved(comp))
				length, ok := s.replaceEnd[id.wall]
				if !ok {
					length, ok = s.replaceEnd[id.utc]
				}
				if !ok {
					length = comp.length()
				}
				o = occ{start: begin, end: addWall(begin, length), date: s.allDay, comp: comp}
			} else {
				if returned[mod] {
					continue
				}
				returned[mod] = true
				o = s.ofEvent(mod)
			}
			if span == nil || s.overlaps(o, span[0], span[1]) {
				out = append(out, o)
			}
		}
	}
	for _, mod := range s.mods {
		rid := idsOf(*mod.recurrenceID, s.planner)
		if returned[mod] || s.exIDs[rid.utc] || s.exIDs[rid.wall] {
			continue
		}
		o := s.ofEvent(mod)
		if span == nil || s.overlaps(o, span[0], span[1]) {
			returned[mod] = true
			out = append(out, o)
		}
	}
	return out, nil
}

func (s *series) ofEvent(e *vevent) occ {
	start, end := e.span()
	return occ{start: start.t, end: end.t, date: start.date, comp: e}
}

// starts are the dates of the rules, the RDATEs and DTSTART, once each, between lo and hi (both ends included).
func (s *series) starts(lo, hi *time.Time) ([]time.Time, error) {
	var found []time.Time
	within := func(t time.Time) bool {
		return lo == nil || (!t.Before(*lo) && !t.After(*hi))
	}
	if s.includeStart && within(s.startTime()) {
		found = append(found, s.startTime())
	}
	for _, r := range s.rdates {
		if t := r.start.t; within(t) {
			found = append(found, t)
		}
	}
	for _, rl := range s.rules {
		if rl.r == nil {
			continue
		}
		var dates []time.Time
		var err error
		if lo == nil {
			dates, err = rl.r.All()
		} else {
			dates, err = rl.r.Between(*lo, *hi, true)
		}
		if err != nil {
			return nil, err
		}
		for _, t := range dates {
			if !rl.hasUntil || !t.After(rl.until) {
				found = append(found, t)
			}
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].Before(found[j]) })
	out := found[:0]
	for i, t := range found {
		if i == 0 || !t.Equal(found[i-1]) {
			out = append(out, t)
		}
	}
	return out, nil
}

// overlaps is recurring_ical_events' time_span_contains_event: starts are inclusive, ends exclusive, and an event
// without length counts where it starts.
func (s *series) overlaps(o occ, spanStart, spanStop time.Time) bool {
	at := func(t time.Time) time.Time {
		if o.date {
			y, m, d := t.Date()
			return time.Date(y, m, d, 0, 0, 0, 0, s.planner)
		}
		return t
	}
	start, end := at(o.start), at(o.end)
	switch {
	case start.Equal(end) && spanStart.Equal(spanStop):
		return start.Equal(spanStart)
	case start.Equal(end):
		return !spanStart.After(start) && start.Before(spanStop)
	case spanStart.Equal(spanStop):
		return !start.After(spanStart) && spanStart.Before(end)
	}
	return start.Before(spanStop) && spanStart.Before(end)
}
