package ics

import (
	"sort"
	"strings"
	"time"

	"github.com/emersion/go-ical"
)

// convertXWR is x_wr_timezone.to_standard for one event: with X-WR-TIMEZONE set, a time in UTC becomes the same moment
// in that zone and a time without a zone is read in it, in DTSTART, DTEND, RECURRENCE-ID, EXDATE and RDATE (not in
// UNTIL, as in Python). So a weekly event made in Google in winter, with UTC times, stays at its local hour in summer.
func convertXWR(c *ical.Component, zone *time.Location) {
	for _, name := range []string{ical.PropDateTimeStart, ical.PropDateTimeEnd, ical.PropRecurrenceDates, ical.PropRecurrenceID, ical.PropExceptionDates} {
		props := c.Props[name]
		for i := range props {
			p := &props[i]
			if strings.EqualFold(p.Params.Get("VALUE"), "DATE") || strings.EqualFold(p.Params.Get("VALUE"), "PERIOD") {
				continue
			}
			tokens := strings.Split(p.Value, ",")
			changed := false
			for j, token := range tokens {
				token = strings.TrimSpace(token)
				const layout = "20060102T150405"
				switch {
				case len(token) == 16 && (token[15] == 'Z' || token[15] == 'z'):
					if t, err := time.ParseInLocation(layout, token[:15], time.UTC); err == nil {
						tokens[j], changed = t.In(zone).Format(layout), true
					}
				case len(token) == 15 && isUTCName(p.Params.Get("TZID")):
					if t, err := time.ParseInLocation(layout, token, time.UTC); err == nil {
						tokens[j], changed = t.In(zone).Format(layout), true
					}
				case len(token) == 15 && p.Params.Get("TZID") == "":
					changed = true
				}
			}
			if changed {
				p.Value = strings.Join(tokens, ",")
				p.Params.Set("TZID", zone.String())
			}
		}
	}
}

// writeSeries is the series' text: one VCALENDAR with the time zones its components name, and the components.
func writeSeries(comps []*ical.Component, timezones map[string]*ical.Component) string {
	used := map[string]bool{}
	for _, c := range comps {
		for _, name := range []string{ical.PropDateTimeStart, ical.PropDateTimeEnd, ical.PropRecurrenceID, ical.PropExceptionDates, ical.PropRecurrenceDates} {
			for _, p := range c.Props[name] {
				if tzid := p.Params.Get("TZID"); tzid != "" {
					used[tzid] = true
				}
			}
		}
	}
	var b strings.Builder
	line := func(name string, params ical.Params, value string) {
		writeLine(&b, name, params, value)
	}
	line("BEGIN", nil, "VCALENDAR")
	line("PRODID", nil, prodID)
	line("VERSION", nil, "2.0")
	tzids := make([]string, 0, len(used))
	for tzid := range used {
		if _, ok := timezones[tzid]; ok {
			tzids = append(tzids, tzid)
		}
	}
	sort.Strings(tzids)
	for _, tzid := range tzids {
		writeComponent(&b, timezones[tzid])
	}
	for _, c := range comps {
		writeComponent(&b, c)
	}
	line("END", nil, "VCALENDAR")
	return b.String()
}

func writeComponent(b *strings.Builder, c *ical.Component) {
	writeLine(b, "BEGIN", nil, c.Name)
	names := make([]string, 0, len(c.Props))
	for name := range c.Props {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, p := range c.Props[name] {
			writeLine(b, p.Name, p.Params, p.Value)
		}
	}
	for _, child := range c.Children {
		writeComponent(b, child)
	}
	writeLine(b, "END", nil, c.Name)
}

// writeLine writes a content line, folded at 75 octets (never inside a character).
func writeLine(b *strings.Builder, name string, params ical.Params, value string) {
	var l strings.Builder
	l.WriteString(name)
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		l.WriteString(";" + k + "=")
		for i, v := range params[k] {
			if i > 0 {
				l.WriteByte(',')
			}
			if strings.ContainsAny(v, ";:,") {
				v = `"` + v + `"`
			}
			l.WriteString(v)
		}
	}
	l.WriteString(":" + value)
	text := l.String()
	limit := 75
	for len(text) > limit {
		cut := limit
		for cut > 0 && !isRuneStart(text[cut]) {
			cut--
		}
		b.WriteString(text[:cut] + crlf + " ")
		text = text[cut:]
		limit = 74
	}
	b.WriteString(text + crlf)
}

func isRuneStart(c byte) bool { return c&0xC0 != 0x80 }
