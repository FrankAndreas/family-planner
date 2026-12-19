// Package ics reads iCalendar feeds into the series the planner keeps, and expands a series into the occurrences of
// a range. It does what app/ics.py does with icalendar, recurring-ical-events and x-wr-timezone, and is proven against
// them by committed reference results (testdata/, made by scripts/ics-reference.py
// at 62b05cd, before the Python backend was deleted).
//
// A series is one UID: the event with its repeat rules and its moved or cancelled occurrences (RECURRENCE-ID), kept
// as one small VCALENDAR with the time zones it uses.
package ics

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-ical"
)

// ErrNotACalendar: the text isn't an iCalendar (an HTML sign-in page, an empty answer).
var ErrNotACalendar = errors.New("ics: not a calendar")

// Series is one UID as the planner keeps it.
type Series struct {
	UID string
	ICS string
	// UTC. LastEnd is nil for rules that repeat without an end.
	FirstStart time.Time
	LastEnd    *time.Time
}

const (
	prodID = "-//family-planner//series//DE"
	crlf   = "\r\n"
)

// Parse reads the series of a VCALENDAR that touch the window; ErrNotACalendar when the text isn't one. One event that
// can't be read (a bad date, a bad rule) costs only its own series, as in Python. zone is the planner's zone, which
// floating times and unknown zone names count as.
func Parse(text string, window [2]time.Time, zone *time.Location) ([]Series, error) {
	text = strings.TrimPrefix(text, "\ufeff")  // some servers start the feed with a UTF-8 byte-order mark
	text = strings.ToValidUTF8(text, "\uFFFD") // a Latin-1 feed keeps its lines (Python gets decoded text)
	if !strings.HasPrefix(strings.ToUpper(strings.TrimLeft(text, " \t\r\n\f\v")), "BEGIN:VCALENDAR") {
		return nil, ErrNotACalendar
	}
	top, blocks, err := readCalendar(text)
	if err != nil {
		return nil, err
	}
	xwr := xWrZone(top, zone)

	timezones := map[string]*ical.Component{}
	type group struct {
		uid    string
		events []*ical.Component
	}
	var groups []*group
	byUID := map[string]*group{}
	for _, block := range blocks {
		switch block.Name {
		case ical.CompTimezone:
			if p := block.Props.Get(ical.PropTimezoneID); p != nil {
				timezones[unescapeText(p.Value)] = block
			}
		case ical.CompEvent:
			uidProp, startProp := block.Props.Get(ical.PropUID), block.Props.Get(ical.PropDateTimeStart)
			if uidProp == nil || startProp == nil {
				continue
			}
			uid := unescapeText(uidProp.Value)
			g := byUID[uid]
			if g == nil {
				g = &group{uid: uid}
				byUID[uid] = g
				groups = append(groups, g)
			}
			g.events = append(g.events, block)
		}
	}

	var found []Series
	for _, g := range groups {
		item, err := buildSeries(g.uid, g.events, timezones, xwr, window, zone)
		if err != nil {
			// one broken event (a bad date, a bad rule) must not hold up the whole calendar
			slog.Warn("Skipped an event that can't be read", "error_type", fmt.Sprintf("%T", err))
			continue
		}
		if item != nil {
			found = append(found, *item)
		}
	}
	return found, nil
}

// recoverToError turns a panic while reading or expanding one series into an error (only that series is skipped).
func recoverToError(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("panic: %v", r)
	}
}

// xWrZone is the zone of X-WRTIMEZONE, which Google feeds carry for times written without a zone; nil without it. A
// name that is no standard zone counts as the planner's zone.
func xWrZone(top *ical.Component, planner *time.Location) *time.Location {
	p := top.Props.Get("X-WR-TIMEZONE")
	if p == nil {
		return nil
	}
	return zoneOr(strings.TrimSpace(unescapeText(p.Value)), planner)
}

func buildSeries(uid string, comps []*ical.Component, timezones map[string]*ical.Component, xwr *time.Location,
	window [2]time.Time, planner *time.Location) (item *Series, err error) {
	defer recoverToError(&err)
	events := make([]*vevent, 0, len(comps))
	for _, c := range comps {
		if xwr != nil {
			convertXWR(c, xwr)
		}
		ev, err := newEvent(c, planner)
		if err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	s, err := newSeries(events, planner)
	if err != nil {
		return nil, err
	}

	// the first non-override component: the master as Python reads it
	master := events[0]
	for _, ev := range events {
		if ev.recurrenceID == nil {
			master = ev
			break
		}
	}
	var first time.Time
	var last *time.Time
	if master.unbounded() {
		// An occurrence can be moved, or added (RDATE), before the rule's first date
		first = events[0].utcOf(events[0].start)
		for _, ev := range events {
			for _, v := range ev.starts() {
				if u := ev.utcOf(v); u.Before(first) {
					first = u
				}
			}
		}
		// Expanding it once proves the rule can be expanded later, when a screen asks
		if _, err := s.between(window[0], window[1]); err != nil {
			return nil, err
		}
	} else {
		all, err := s.all()
		if err != nil {
			return nil, err
		}
		if len(all) == 0 {
			return nil, nil
		}
		first, last = all[0].startUTC(planner), nil
		end := all[0].endUTC(planner)
		for _, o := range all {
			if u := o.startUTC(planner); u.Before(first) {
				first = u
			}
			if u := o.endUTC(planner); u.After(end) {
				end = u
			}
		}
		last = &end
	}
	if !first.Before(window[1]) || (last != nil && last.Before(window[0])) {
		return nil, nil
	}
	return &Series{UID: uid, ICS: writeSeries(comps, timezones), FirstStart: first, LastEnd: last}, nil
}

// --- reading the text -----------------------------------------------------------------------------------------------

// readCalendar reads the lines of a VCALENDAR leniently: lines are unfolded, a line that isn't a content line is
// dropped, and each component directly under the calendar is read by itself, so one that can't be read costs only
// itself. It returns the calendar's own properties and its components.
func readCalendar(text string) (*ical.Component, []*ical.Component, error) {
	top := &ical.Component{Name: ical.CompCalendar, Props: ical.Props{}}
	var blocks []*ical.Component
	var current []string
	depth, closed := 0, false
	for _, line := range cleanLines(text) {
		name := lineName(line)
		switch {
		case depth == 0:
			if name == "BEGIN" && strings.EqualFold(strings.TrimSpace(lineValue(line)), "VCALENDAR") {
				depth = 1
			}
		case name == "BEGIN":
			current = append(current, line)
			depth++
		case name == "END":
			depth--
			if depth == 0 {
				closed = true
			} else if depth == 1 {
				current = append(current, line)
				if block := decodeBlock(current); block != nil {
					blocks = append(blocks, block)
				}
				current = nil
			} else {
				current = append(current, line)
			}
		case depth == 1:
			if p := decodeProp(line); p != nil {
				top.Props[p.Name] = append(top.Props[p.Name], *p)
			}
		default:
			current = append(current, line)
		}
		if closed {
			break
		}
	}
	if !closed {
		return nil, nil, ErrNotACalendar
	}
	return top, blocks, nil
}

// cleanLines unfolds the text into content lines and drops the ones that can't be read.
func cleanLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	var lines []string
	for _, raw := range strings.Split(text, "\n") {
		if raw == "" {
			continue
		}
		if (raw[0] == ' ' || raw[0] == '\t') && len(lines) > 0 {
			lines[len(lines)-1] += raw[1:]
			continue
		}
		lines = append(lines, raw)
	}
	kept := lines[:0]
	for _, l := range lines {
		if validLine(l) {
			kept = append(kept, l)
		}
	}
	return kept
}

// validLine reports a content line go-ical can read: NAME, params (NAME=value,value, quoted or not), a colon.
func validLine(l string) bool {
	if !utf8.ValidString(l) {
		return false
	}
	i := strings.IndexAny(l, ";:")
	if i <= 0 {
		return false
	}
	for _, c := range l[:i] {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return false
		}
	}
	s := l[i:]
	for len(s) > 0 && s[0] == ';' {
		s = s[1:]
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			return false
		}
		s = s[eq+1:]
		for {
			if len(s) > 0 && s[0] == '"' {
				end := strings.IndexByte(s[1:], '"')
				if end < 0 {
					return false
				}
				s = s[end+2:]
				if len(s) > 0 && !strings.ContainsRune(";,:", rune(s[0])) {
					return false
				}
			} else {
				j := strings.IndexAny(s, ";,:\"")
				if j < 0 || s[j] == '"' {
					return false
				}
				s = s[j:]
			}
			if s == "" {
				return false
			}
			if s[0] == ',' {
				s = s[1:]
				continue
			}
			break
		}
	}
	return len(s) > 0 && s[0] == ':'
}

func lineName(l string) string {
	i := strings.IndexAny(l, ";:")
	return strings.ToUpper(l[:i])
}

func lineValue(l string) string {
	// the value starts after the first colon outside quotes; for BEGIN and END lines there are no params
	return l[strings.IndexByte(l, ':')+1:]
}

func decodeBlock(lines []string) (block *ical.Component) {
	defer func() {
		if recover() != nil {
			block = nil
		}
	}()
	text := "BEGIN:VCALENDAR" + crlf + strings.Join(lines, crlf) + crlf + "END:VCALENDAR" + crlf
	cal, err := ical.NewDecoder(strings.NewReader(text)).Decode()
	if err != nil || len(cal.Children) != 1 {
		slog.Warn("Skipped a component that can't be read")
		return nil
	}
	return cal.Children[0]
}

func decodeProp(line string) (prop *ical.Prop) {
	defer func() {
		if recover() != nil {
			prop = nil
		}
	}()
	cal, err := ical.NewDecoder(strings.NewReader("BEGIN:VCALENDAR" + crlf + line + crlf + "END:VCALENDAR" + crlf)).Decode()
	if err != nil {
		return nil
	}
	for _, props := range cal.Props {
		if len(props) > 0 {
			p := props[0]
			return &p
		}
	}
	return nil
}

// unescapeText reads an iCalendar text value (\\ \, \; \: \n).
func unescapeText(v string) string {
	if !strings.Contains(v, `\`) {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' && i+1 < len(v) {
			switch c := v[i+1]; c {
			case '\\', ',', ';', ':':
				b.WriteByte(c)
				i++
				continue
			case 'n', 'N':
				b.WriteByte('\n')
				i++
				continue
			}
		}
		b.WriteByte(v[i])
	}
	return b.String()
}
