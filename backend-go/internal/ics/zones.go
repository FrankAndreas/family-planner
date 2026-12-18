package ics

import (
	"strings"
	"sync"
	"sync/atomic"
	"time"
	_ "time/tzdata" // the standard zone names, also where the system has none
)

// Time zones (spec "Time zones"): a TZID that names a standard zone is read in that zone; any other name (a Windows
// name, a zone the feed defines in its own VTIMEZONE) counts as the planner's zone. Python converted those through
// icalendar's tables, which is a deliberate difference.

// zoneCache keeps the zones feeds name, at most zoneCacheMax of them (a feed can send any string as TZID).
var (
	zoneCache sync.Map // name -> *time.Location, or nil for "not a standard name"
	zoneCount atomic.Int32
)

const (
	zoneCacheMax     = 64
	zoneNameMaxCache = 100
)

// zoneNamed returns the standard zone of that name, or nil.
func zoneNamed(name string) *time.Location {
	if v, ok := zoneCache.Load(name); ok {
		loc, _ := v.(*time.Location)
		return loc
	}
	var loc *time.Location
	// "" and "Local" would give the machine's zone; "UTC" is fine
	if name != "" && !strings.EqualFold(name, "local") {
		if l, err := time.LoadLocation(name); err == nil {
			loc = l
		}
	}
	if len(name) <= zoneNameMaxCache && zoneCount.Load() < zoneCacheMax {
		if _, loaded := zoneCache.LoadOrStore(name, loc); !loaded {
			zoneCount.Add(1)
		}
	}
	return loc
}

// zoneOr returns the standard zone of that name, else the planner's zone.
func zoneOr(name string, planner *time.Location) *time.Location {
	if loc := zoneNamed(name); loc != nil {
		return loc
	}
	return planner
}

// isUTCName reports a TZID that x_wr_timezone treats as UTC: one whose tzname() is "UTC" (not GMT).
func isUTCName(name string) bool {
	switch name {
	case "UTC", "Etc/UTC", "Etc/UCT", "Etc/Universal", "Etc/Zulu", "UCT", "Universal", "Zulu":
		return true
	}
	return false
}

// wall is the clock reading of t in its own zone as a zone-less moment (Python's naive datetime).
func wall(t time.Time) time.Time {
	y, mo, d := t.Date()
	h, mi, s := t.Clock()
	return time.Date(y, mo, d, h, mi, s, t.Nanosecond(), time.UTC)
}

// atWall is the moment whose clock reading in loc is that of w (a zone-less moment).
func atWall(w time.Time, loc *time.Location) time.Time {
	y, mo, d := w.Date()
	h, mi, s := w.Clock()
	return firstOccurrence(time.Date(y, mo, d, h, mi, s, w.Nanosecond(), loc))
}

// firstOccurrence is t, or the earlier moment with the same clock reading when the clocks went back and that reading
// happened twice. time.Date may pick either; RFC 5545 and Python's zoneinfo (fold=0) take the first, 02:30 on the night
// to winter time is 02:30+02:00.
func firstOccurrence(t time.Time) time.Time {
	_, now := t.Zone()
	_, before := t.Add(-24 * time.Hour).Zone()
	if before == now {
		return t
	}
	y, mo, d := t.Date()
	h, mi, s := t.Clock()
	earlier := time.Date(y, mo, d, h, mi, s, t.Nanosecond(), time.UTC).Add(-time.Duration(before) * time.Second).In(t.Location())
	ey, em, ed := earlier.Date()
	eh, emi, es := earlier.Clock()
	if earlier.Before(t) && ey == y && em == mo && ed == d && eh == h && emi == mi && es == s {
		return earlier
	}
	return t
}

// addWall adds a duration to the clock reading in t's own zone, as Python does for an aware datetime plus a
// timedelta (so a one-hour event that starts before the switch to summer time ends one clock hour later).
func addWall(t time.Time, d time.Duration) time.Time {
	return atWall(wall(t).Add(d), t.Location())
}

// subWall is Python's a - b for two aware datetimes: the difference of the clock readings when both have the same
// zone, else of the moments.
func subWall(a, b time.Time) time.Duration {
	if a.Location() == b.Location() || a.Location().String() == b.Location().String() {
		return wall(a).Sub(wall(b))
	}
	return a.Sub(b)
}
