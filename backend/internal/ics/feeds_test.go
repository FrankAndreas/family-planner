package ics

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-planner/backend/internal/config"
)

// The proof of the calendar: the same invented feeds go through Python (scripts/ics-reference.py, deleted with the
// Python backend, at 62b05cd; results committed next to the feeds) and through Go, and every value is compared.

type refSeries struct {
	UID        string  `json:"uid"`
	FirstStart string  `json:"first_start"`
	LastEnd    *string `json:"last_end"`
}

type refOccurrence struct {
	UID         string `json:"uid"`
	Start       string `json:"start"`
	End         string `json:"end"`
	AllDay      bool   `json:"all_day"`
	Title       string `json:"title"`
	Location    string `json:"location"`
	Description string `json:"description"`
}

type refRange struct {
	From        string          `json:"from"`
	To          string          `json:"to"`
	Occurrences []refOccurrence `json:"occurrences"`
}

type reference struct {
	Error  string      `json:"error"`
	Series []refSeries `json:"series"`
	Ranges []refRange  `json:"ranges"`
}

// referenceWindow is the window at the script's fixed "now", 2026-11-15 12:00 in Zurich.
func referenceWindow() [2]time.Time {
	start, end := config.Window(time.Date(2026, 11, 15, 12, 0, 0, 0, zh))
	return [2]time.Time{start, end}
}

func loadReference(t *testing.T, path string) reference {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var ref reference
	if err := json.Unmarshal(raw, &ref); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return ref
}

func naiveUTC(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05") }

func (o refOccurrence) key() string {
	return strings.Join([]string{o.UID, o.Start, o.End, o.Title}, "\x00")
}

// goReference is what Go says for a feed, in the reference's form. Like occurrences.between, a series that can't be
// expanded is left out.
func goReference(text string, ranges []refRange) (reference, error) {
	window := referenceWindow()
	series, err := Parse(text, window, zh)
	if errors.Is(err, ErrNotACalendar) {
		return reference{Error: "not_a_calendar"}, nil
	}
	if err != nil {
		return reference{}, err
	}
	var out reference
	for _, s := range series {
		item := refSeries{UID: s.UID, FirstStart: naiveUTC(s.FirstStart)}
		if s.LastEnd != nil {
			last := naiveUTC(*s.LastEnd)
			item.LastEnd = &last
		}
		out.Series = append(out.Series, item)
	}
	for _, r := range ranges {
		from, err := time.Parse(time.RFC3339, r.From)
		if err != nil {
			return reference{}, err
		}
		to, err := time.Parse(time.RFC3339, r.To)
		if err != nil {
			return reference{}, err
		}
		found := refRange{From: r.From, To: r.To, Occurrences: []refOccurrence{}}
		for _, s := range series {
			got, err := Expand(s.ICS, from.In(zh), to.In(zh), zh)
			if err != nil {
				continue
			}
			for _, o := range got {
				found.Occurrences = append(found.Occurrences, refOccurrence{
					UID: o.UID, Start: o.StartText(), End: o.EndText(), AllDay: o.AllDay,
					Title: o.Title, Location: o.Location, Description: o.Description,
				})
			}
		}
		sort.SliceStable(found.Occurrences, func(i, j int) bool {
			a, b := found.Occurrences[i], found.Occurrences[j]
			return a.UID+"\x00"+a.Start+"\x00"+a.End+"\x00"+a.Title < b.UID+"\x00"+b.Start+"\x00"+b.End+"\x00"+b.Title
		})
		out.Ranges = append(out.Ranges, found)
	}
	return out, nil
}

// compare lists every difference between Python's (or the expected) answer and Go's, naming feed, range, uid and field.
func compare(feed string, want, got reference) []string {
	var diffs []string
	diff := func(where, uid, field string, python, ours any) {
		diffs = append(diffs, fmt.Sprintf("%s %s uid=%s %s: python=%v go=%v", feed, where, uid, field, python, ours))
	}
	if want.Error != got.Error {
		diff("parse", "-", "error", want.Error, got.Error)
		return diffs
	}
	wantSeries, gotSeries := map[string]refSeries{}, map[string]refSeries{}
	for _, s := range want.Series {
		wantSeries[s.UID] = s
	}
	for _, s := range got.Series {
		gotSeries[s.UID] = s
	}
	for _, s := range want.Series {
		g, ok := gotSeries[s.UID]
		if !ok {
			diff("series", s.UID, "present", true, false)
			continue
		}
		if s.FirstStart != g.FirstStart {
			diff("series", s.UID, "first_start", s.FirstStart, g.FirstStart)
		}
		if fmt.Sprint(deref(s.LastEnd)) != fmt.Sprint(deref(g.LastEnd)) {
			diff("series", s.UID, "last_end", deref(s.LastEnd), deref(g.LastEnd))
		}
	}
	for _, s := range got.Series {
		if _, ok := wantSeries[s.UID]; !ok {
			diff("series", s.UID, "present", false, true)
		}
	}
	for i, r := range want.Ranges {
		where := fmt.Sprintf("range %s..%s", r.From[:10], r.To[:10])
		if i >= len(got.Ranges) {
			diff(where, "-", "range", "present", "missing")
			continue
		}
		wantOcc, gotOcc := map[string][]refOccurrence{}, map[string][]refOccurrence{}
		for _, o := range r.Occurrences {
			wantOcc[o.key()] = append(wantOcc[o.key()], o)
		}
		for _, o := range got.Ranges[i].Occurrences {
			gotOcc[o.key()] = append(gotOcc[o.key()], o)
		}
		for _, o := range r.Occurrences {
			g := gotOcc[o.key()]
			if len(g) == 0 {
				// the same uid and start with other values are field differences, not a missing occurrence
				if near := nearest(o, got.Ranges[i].Occurrences); near != nil {
					fieldDiffs(diff, where, o, *near)
					continue
				}
				diff(where, o.UID, "occurrence", o.Start+" "+o.Title, "missing")
				continue
			}
			fieldDiffs(diff, where, o, g[0])
			gotOcc[o.key()] = g[1:]
		}
		for _, o := range got.Ranges[i].Occurrences {
			if len(wantOcc[o.key()]) == 0 && nearest(o, r.Occurrences) == nil {
				diff(where, o.UID, "occurrence", "missing", o.Start+" "+o.Title)
			}
		}
		if len(r.Occurrences) != len(got.Ranges[i].Occurrences) {
			diff(where, "-", "count", len(r.Occurrences), len(got.Ranges[i].Occurrences))
		}
	}
	return diffs
}

func deref(s *string) string {
	if s == nil {
		return "none"
	}
	return *s
}

func nearest(o refOccurrence, in []refOccurrence) *refOccurrence {
	for i := range in {
		if in[i].UID == o.UID && in[i].Start == o.Start {
			return &in[i]
		}
	}
	return nil
}

func fieldDiffs(diff func(where, uid, field string, python, ours any), where string, want, got refOccurrence) {
	if want.End != got.End {
		diff(where, want.UID, "end of "+want.Start, want.End, got.End)
	}
	if want.AllDay != got.AllDay {
		diff(where, want.UID, "all_day of "+want.Start, want.AllDay, got.AllDay)
	}
	if want.Title != got.Title {
		diff(where, want.UID, "title of "+want.Start, want.Title, got.Title)
	}
	if want.Location != got.Location {
		diff(where, want.UID, "location of "+want.Start, want.Location, got.Location)
	}
	if want.Description != got.Description {
		diff(where, want.UID, "description of "+want.Start, want.Description, got.Description)
	}
}

func TestFeedsMatchPython(t *testing.T) {
	paths, err := filepath.Glob("testdata/feeds/*.ics")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no feeds: %v", err)
	}
	var ranges, occurrences int
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".ics")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		// a feed where Go differs from Python on purpose has its own expected answer
		refPath := strings.TrimSuffix(path, ".ics") + ".json"
		if _, err := os.Stat(strings.TrimSuffix(path, ".ics") + ".go.json"); err == nil {
			refPath = strings.TrimSuffix(path, ".ics") + ".go.json"
		}
		want := loadReference(t, refPath)
		got, err := goReference(string(raw), want.Ranges)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if os.Getenv("WRITE_GO_JSON") == name { // writes the expected answer of a feed where Go differs on purpose, to be read by eye
			out, _ := json.MarshalIndent(got, "", " ")
			if err := os.WriteFile(strings.TrimSuffix(path, ".ics")+".go.json", append(out, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, d := range compare(name, want, got) {
			t.Error(d)
		}
		ranges += len(want.Ranges)
		for _, r := range want.Ranges {
			occurrences += len(r.Occurrences)
		}
	}
	t.Logf("%d feeds, %d ranges, %d occurrences compared", len(paths), ranges, occurrences)
}

// --- random rules -----------------------------------------------------------------------------------------------------

// accepted is a difference from Python in a rare part of the rule that Andreas approves (spec "Deliberate
// differences"). The test refuses one that has only must-match parts.
type accepted struct {
	File   string   `json:"file"`
	Rule   string   `json:"rule"`
	Python []string `json:"python"`
	Go     []string `json:"go"`
	Why    string   `json:"why"`
}

var mustMatch = map[string]bool{"INTERVAL": true, "BYDAY": true, "BYMONTHDAY": true, "BYMONTH": true, "BYSETPOS": true,
	"COUNT": true, "UNTIL": true, "WKST": true}

var ruleLine = regexp.MustCompile(`(?m)^RRULE:(\S+)\r?$`)

// onlyMustMatchParts: DAILY, WEEKLY, MONTHLY or YEARLY with parts calendar apps write (the parts of rule parity A).
func onlyMustMatchParts(rule string) bool {
	for _, part := range strings.Split(rule, ";") {
		key, value, _ := strings.Cut(part, "=")
		if key == "FREQ" {
			if value != "DAILY" && value != "WEEKLY" && value != "MONTHLY" && value != "YEARLY" {
				return false
			}
		} else if !mustMatch[key] {
			return false
		}
	}
	return true
}

func startsOf(r refRange) []string {
	var out []string
	for _, o := range r.Occurrences {
		out = append(out, o.Start)
	}
	return out
}

func TestRandomRulesMatchPython(t *testing.T) {
	paths, _ := filepath.Glob("testdata/random/*.ics")
	if len(paths) == 0 {
		t.Fatal("no random feeds")
	}
	var list []accepted
	if raw, err := os.ReadFile("testdata/random/accepted.json"); err != nil {
		t.Fatal(err)
	} else if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	byFile := map[string]accepted{}
	for _, a := range list {
		if onlyMustMatchParts(a.Rule) {
			t.Errorf("accepted.json: %s (%s) has only must-match parts; a difference there is fixed, not accepted", a.File, a.Rule)
		}
		byFile[a.File] = a
	}
	update := os.Getenv("ACCEPT_RARE_RANDOM_DIFFERENCES") != ""
	var newList []accepted
	var withOccurrences, total int
	used := map[string]bool{}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".ics")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		rule := ruleLine.FindStringSubmatch(string(raw))[1]
		want := loadReference(t, strings.TrimSuffix(path, ".ics")+".json")
		withOccurrences, total = withOccurrences+min(1, len(want.Ranges[0].Occurrences)), total+len(want.Ranges[0].Occurrences)
		got, err := goReference(string(raw), want.Ranges)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		diffs := compare(name, want, got)
		if len(diffs) == 0 {
			continue
		}
		if a, ok := byFile[name]; ok {
			used[name] = true
			if fmt.Sprint(a.Python) != fmt.Sprint(startsOf(want.Ranges[0])) || fmt.Sprint(a.Go) != fmt.Sprint(startsOf(got.Ranges[0])) {
				t.Errorf("%s: differs from Python, and not as accepted.json says:\n%s", name, strings.Join(diffs, "\n"))
			}
			continue
		}
		if update && !onlyMustMatchParts(rule) {
			newList = append(newList, accepted{File: name, Rule: rule, Python: startsOf(want.Ranges[0]), Go: startsOf(got.Ranges[0]),
				Why: strings.Join(diffs[:min(len(diffs), 3)], "; ")})
			continue
		}
		t.Errorf("%s (RRULE:%s) differs from Python:\n%s", name, rule, strings.Join(diffs[:min(len(diffs), 12)], "\n"))
	}
	for _, a := range list {
		if !used[a.File] {
			t.Errorf("accepted.json: %s no longer differs from Python; remove it", a.File)
		}
	}
	if update {
		raw, _ := json.MarshalIndent(append(list, newList...), "", " ")
		if err := os.WriteFile("testdata/random/accepted.json", append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d random rules compared (%d with occurrences in the window, %d occurrences), %d accepted differences", len(paths), withOccurrences, total, len(list))
}

// --- one bad line ----------------------------------------------------------------------------------------------------

// A feed with one bad line among hundreds of good events: a property in lowercase, a broken fold, a date like
// 20261340. Every other event is shown, as in Python (review focus 1).
func TestOneBadLineCostsOnlyItsEvent(t *testing.T) {
	const n = 300
	var events []string
	for i := 0; i < n; i++ {
		day := 5 + i%20
		start := fmt.Sprintf("DTSTART;TZID=Europe/Zurich:202611%02dT%02d0000", day, 8+i%10)
		end := fmt.Sprintf("DTEND;TZID=Europe/Zurich:202611%02dT%02d0000", day, 9+i%10)
		uid := fmt.Sprintf("e%03d@test", i)
		switch i {
		case 7: // names in lowercase
			events = append(events, strings.Join([]string{"BEGIN:VEVENT", "uid:" + uid, "dtstamp:20261101T000000Z",
				"summary:Klein " + uid, strings.ToLower(start[:7]) + start[7:], end, "END:VEVENT"}, "\n"))
		case 8: // a broken fold: a continuation line without its leading space
			events = append(events, evtSummary(uid, "Faltung "+uid, start, end, "DESCRIPTION:Erste Zeile",
				"und eine Zeile ohne Doppelpunkt davor", "LOCATION:Turnhalle"))
		case 9: // a date that doesn't exist
			events = append(events, evtSummary(uid, "Tag 40 "+uid, "DTSTART:20261340T090000", "DTEND:20261340T100000"))
		default:
			events = append(events, evtSummary(uid, "Termin "+uid, start, end))
		}
	}
	got, err := Parse(vcal(events...), testWindow, zh)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]Series{}
	for _, s := range got {
		have[s.UID] = s
	}
	if len(got) != n-1 {
		t.Errorf("get %d series, want %d", len(got), n-1)
	}
	for i := 0; i < n; i++ {
		uid := fmt.Sprintf("e%03d@test", i)
		s, ok := have[uid]
		if i == 9 {
			if ok {
				t.Errorf("%s has an impossible date and must be skipped", uid)
			}
			continue
		}
		if !ok {
			t.Errorf("%s is missing", uid)
			continue
		}
		found, err := Expand(s.ICS, nov[0], nov[1], zh)
		if err != nil || len(found) != 1 {
			t.Errorf("%s: get %v, %v, want one occurrence", uid, found, err)
			continue
		}
		wantStart := at(2026, 11, 5+i%20, 8+i%10, 0)
		if !found[0].Start.Equal(wantStart) {
			t.Errorf("%s: start %v, want %v", uid, found[0].Start, wantStart)
		}
	}
	if s, ok := have["e008@test"]; ok {
		if found, _ := Expand(s.ICS, nov[0], nov[1], zh); len(found) == 1 && found[0].Location != "Turnhalle" {
			t.Errorf("the line after the broken fold is lost: location %q", found[0].Location)
		}
	}
}

// A .go.json replaces Python's answer, so it may differ from the .json only where the design says (review fix M4):
// these series, and for the gap feed only the day of the switch.
var allowedGoDifferences = map[string]struct {
	uid    string
	prefix string // when set, only occurrences starting with it (in either answer) may differ
}{
	"custom-vtimezone":       {uid: "eigene-zone@planner-test"},
	"monthly-mixed-byday":    {uid: "mix@planner-test"},
	"timed-in-summer-gap":    {uid: "luecke@planner-test", prefix: "2027-03-28"},
	"minutely-every-minute":  {uid: "jede-minute@planner-test"},
	"numbered-byday-too-big": {uid: "montag-10@planner-test"},
}

func TestGoJSONDiffersFromPythonOnlyWhereTheDesignSays(t *testing.T) {
	paths, _ := filepath.Glob("testdata/feeds/*.go.json")
	if len(paths) != len(allowedGoDifferences) {
		t.Errorf("%d .go.json files, %d listed here", len(paths), len(allowedGoDifferences))
	}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".go.json")
		allow, ok := allowedGoDifferences[name]
		if !ok {
			t.Errorf("%s: not listed", name)
			continue
		}
		python := loadReference(t, strings.TrimSuffix(path, ".go.json")+".json")
		goRef := loadReference(t, path)
		strip := func(r reference) (series []refSeries, ranges [][]refOccurrence) {
			for _, s := range r.Series {
				if s.UID != allow.uid {
					series = append(series, s)
				}
			}
			for _, rg := range r.Ranges {
				var keep []refOccurrence
				for _, o := range rg.Occurrences {
					if o.UID == allow.uid && (allow.prefix == "" || strings.HasPrefix(o.Start, allow.prefix)) {
						continue
					}
					keep = append(keep, o)
				}
				ranges = append(ranges, keep)
			}
			return series, ranges
		}
		ps, pr := strip(python)
		gs, gr := strip(goRef)
		if fmt.Sprint(ps) != fmt.Sprint(gs) || fmt.Sprint(pr) != fmt.Sprint(gr) {
			t.Errorf("%s: the .go.json differs from Python's answer outside %s", name, allow.uid)
		}
		if len(python.Ranges) != len(goRef.Ranges) && name != "minutely-every-minute" {
			t.Errorf("%s: ranges differ", name)
		}
	}
}
