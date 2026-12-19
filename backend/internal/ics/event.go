package ics

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-ical"
)

// value is one DTSTART, DTEND, RECURRENCE-ID, EXDATE or RDATE value.
//
// A date is the midnight of that day in UTC (a zone-less calendar day). A time is the moment in the zone it was
// written in (floating times and unknown zone names are the planner's zone), so the clock reading in its own zone is
// the one the feed wrote.
type value struct {
	t        time.Time
	date     bool
	floating bool // written without a zone (and no X-WR-TIMEZONE gave it one)
}

type rdate struct {
	start value
	// a PERIOD gives the end or a duration; the occurrence then has that length
	end    *value
	dur    time.Duration
	hasDur bool
}

// vevent is one VEVENT as the expansion needs it.
type vevent struct {
	comp          *ical.Component
	planner       *time.Location
	uid           string
	start         value
	endValue      *value
	duration      *time.Duration
	rrules        []string
	exdates       []value
	rdates        []rdate
	recurrenceID  *value
	thisAndFuture bool
	sequence      int
	status        string
	summary       string
	location      string
	description   string
}

func isDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

// parseToken reads one date or date-time. params are those of the property it belongs to.
func parseToken(token string, params ical.Params, planner *time.Location) (value, error) {
	token = strings.TrimSpace(token)
	if strings.EqualFold(params.Get("VALUE"), "DATE") || (len(token) == 8 && isDigits(token)) {
		t, err := time.Parse("20060102", token)
		if err != nil {
			return value{}, fmt.Errorf("bad date")
		}
		return value{t: t, date: true}, nil
	}
	const layout = "20060102T150405"
	tzid := params.Get("TZID")
	// a TZID wins over a trailing Z, as in icalendar
	if n := len(token); n == 16 && (token[15] == 'Z' || token[15] == 'z') && tzid == "" {
		t, err := time.ParseInLocation(layout, token[:15], time.UTC)
		if err != nil {
			return value{}, fmt.Errorf("bad date-time")
		}
		return value{t: t}, nil
	}
	loc := planner
	if tzid != "" {
		if isUTCName(tzid) {
			loc = time.UTC
		} else {
			loc = zoneOr(tzid, planner)
		}
	}
	if len(token) == 16 && (token[15] == 'Z' || token[15] == 'z') {
		token = token[:15]
	}
	t, err := time.ParseInLocation(layout, token, loc)
	if err != nil || len(token) != 15 {
		return value{}, fmt.Errorf("bad date-time")
	}
	return value{t: firstOccurrence(t), floating: tzid == ""}, nil
}

func parseProp(p *ical.Prop, planner *time.Location) (value, error) {
	return parseToken(p.Value, p.Params, planner)
}

// parseDuration reads PT45M, P3D, P1W, -PT5M ...
func parseDuration(s string) (time.Duration, error) {
	p := ical.Prop{Name: "DURATION", Params: ical.Params{}, Value: s}
	return p.Duration()
}

func newEvent(c *ical.Component, planner *time.Location) (*vevent, error) {
	e := &vevent{comp: c, planner: planner, sequence: -1}
	text := func(name string) string {
		if p := c.Props.Get(name); p != nil {
			return unescapeText(p.Value)
		}
		return ""
	}
	e.uid = text(ical.PropUID)
	e.status = strings.ToUpper(text(ical.PropStatus))
	e.summary, e.location, e.description = text(ical.PropSummary), text(ical.PropLocation), text(ical.PropDescription)
	if p := c.Props.Get(ical.PropSequence); p != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(p.Value)); err == nil {
			e.sequence = n
		}
	}
	var err error
	if e.start, err = parseProp(c.Props.Get(ical.PropDateTimeStart), planner); err != nil {
		return nil, err
	}
	if p := c.Props.Get(ical.PropDateTimeEnd); p != nil {
		v, err := parseProp(p, planner)
		if err != nil {
			return nil, err
		}
		e.endValue = &v
	}
	if p := c.Props.Get(ical.PropDuration); p != nil && e.endValue == nil {
		d, err := parseDuration(p.Value)
		if err != nil {
			return nil, err
		}
		e.duration = &d
	}
	if p := c.Props.Get(ical.PropRecurrenceID); p != nil {
		v, err := parseProp(p, planner)
		if err != nil {
			return nil, err
		}
		e.recurrenceID = &v
		e.thisAndFuture = strings.EqualFold(p.Params.Get("RANGE"), "THISANDFUTURE")
	}
	seen := map[string]bool{}
	for _, p := range c.Props[ical.PropRecurrenceRule] {
		rule := strings.ToUpper(strings.TrimSpace(p.Value))
		if !seen[rule] {
			seen[rule] = true
			e.rrules = append(e.rrules, rule)
		}
	}
	for _, p := range c.Props[ical.PropExceptionDates] {
		p := p
		for _, token := range strings.Split(p.Value, ",") {
			v, err := parseToken(token, p.Params, planner)
			if err != nil {
				return nil, err
			}
			e.exdates = append(e.exdates, v)
		}
	}
	for _, p := range c.Props[ical.PropRecurrenceDates] {
		p := p
		for _, token := range strings.Split(p.Value, ",") {
			r, err := parseRDate(token, &p, planner)
			if err != nil {
				return nil, err
			}
			e.rdates = append(e.rdates, r)
		}
	}
	return e, nil
}

func parseRDate(token string, p *ical.Prop, planner *time.Location) (rdate, error) {
	first, second, period := strings.Cut(token, "/")
	start, err := parseToken(first, p.Params, planner)
	if err != nil {
		return rdate{}, err
	}
	r := rdate{start: start}
	if !period {
		return r, nil
	}
	second = strings.TrimSpace(second)
	if strings.HasPrefix(second, "P") || strings.HasPrefix(second, "p") || strings.HasPrefix(second, "-") || strings.HasPrefix(second, "+") {
		d, err := parseDuration(second)
		if err != nil {
			return rdate{}, err
		}
		r.dur, r.hasDur = d, true
		return r, nil
	}
	end, err := parseToken(second, p.Params, planner)
	if err != nil {
		return rdate{}, err
	}
	r.end = &end
	return r, nil
}

// moment is a value as a moment: a date is its midnight in the planner's zone.
func (e *vevent) moment(v value) time.Time {
	if v.date {
		y, m, d := v.t.Date()
		return time.Date(y, m, d, 0, 0, 0, 0, e.planner)
	}
	return v.t
}

// utcOf is Python's _utc: a start or end as UTC for the range columns.
func (e *vevent) utcOf(v value) time.Time {
	return e.moment(v).UTC()
}

// starts are every start the event names: its DTSTART and every RDATE (a period counts by its start).
func (e *vevent) starts() []value {
	out := []value{e.start}
	for _, r := range e.rdates {
		out = append(out, r.start)
	}
	return out
}

// unbounded: a repeat rule without COUNT and UNTIL.
func (e *vevent) unbounded() bool {
	for _, rule := range e.rrules {
		hasEnd := false
		for _, part := range strings.Split(rule, ";") {
			if strings.HasPrefix(part, "COUNT=") || strings.HasPrefix(part, "UNTIL=") {
				hasEnd = true
			}
		}
		if !hasEnd {
			return true
		}
	}
	return false
}

// rawEnd is DTEND, else DTSTART + DURATION, else one day for a date and no length for a time (RFC 5545 3.6.1).
func (e *vevent) rawEnd() value {
	if e.endValue != nil {
		return *e.endValue
	}
	if e.duration != nil {
		d := *e.duration
		if e.start.date && d%(24*time.Hour) == 0 {
			return value{t: e.start.t.Add(d), date: true}
		}
		start := e.start
		if start.date {
			start = value{t: atWall(start.t, e.planner)}
		}
		return value{t: addWall(start.t, d), floating: start.floating}
	}
	if e.start.date {
		return value{t: e.start.t.AddDate(0, 0, 1), date: true}
	}
	return e.start
}

// span is (start, end) of the event as Python's adapter has it: the two swapped when the end is before the start.
func (e *vevent) span() (start, end value) {
	start, end = e.start, e.rawEnd()
	if e.moment(start).After(e.moment(end)) {
		start, end = end, start
	}
	return start, end
}

// length is the event's end minus its start (clock readings when both are in one zone).
func (e *vevent) length() time.Duration {
	start, end := e.span()
	if start.date && end.date {
		return end.t.Sub(start.t)
	}
	return subWall(e.moment(end), e.moment(start))
}

// ids are the two forms Python identifies a moment by: the UTC reading and the clock reading, both without a zone.
type ids struct{ utc, wall time.Time }

func idsOf(v value, planner *time.Location) ids {
	if v.date {
		return ids{v.t, v.t}
	}
	return ids{wall(v.t.UTC()), wall(v.t)}
}

func idsOfTime(t time.Time) ids { return ids{wall(t.UTC()), wall(t)} }
