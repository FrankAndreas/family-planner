package api_test

// What the screens read (tests/test_events_api.py), and the merge against Python's own result.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-planner/backend/internal/apitest"
	"github.com/frankandreas/family-planner/backend/internal/memtrim"
)

const weekQuery = "/api/events?from=2026-11-16&to=2026-11-23"

var invite = apitest.VCal(apitest.VEventTitled("elternabend@test", "Elternabend",
	"DTSTART;TZID=Europe/Zurich:20261119T190000", "DTEND;TZID=Europe/Zurich:20261119T210000"))

type event struct {
	Key         string  `json:"key"`
	UID         string  `json:"uid"`
	Title       string  `json:"title"`
	Start       string  `json:"start"`
	End         string  `json:"end"`
	AllDay      bool    `json:"all_day"`
	Location    string  `json:"location"`
	Description string  `json:"description"`
	CalendarIDs []int64 `json:"calendar_ids"`
}

func events(t *testing.T, w *apitest.World, query string) []event {
	t.Helper()
	r := w.Get(query)
	if r.Status != 200 {
		t.Fatalf("%s: %d %s", query, r.Status, r.Body)
	}
	var found []event
	r.Decode(&found)
	return found
}

func titles(found []event) []string {
	out := []string{}
	for _, e := range found {
		out = append(out, e.Title)
	}
	return out
}

func TestWeekRangeReturnsExpandedOccurrences(t *testing.T) {
	w := apitest.New(t)
	calendar := w.AddCalendar(apitest.Fussball, apitest.Calendar{})
	found := events(t, w, weekQuery)
	if len(found) != 1 {
		t.Fatalf("events = %+v", found)
	}
	e := found[0]
	if e.Title != "Fussball (später)" {
		t.Errorf("title = %q", e.Title)
	}
	if e.Start != "2026-11-19T17:30:00+01:00" || e.End != "2026-11-19T19:00:00+01:00" {
		t.Errorf("start, end = %q, %q", e.Start, e.End)
	}
	if e.AllDay || !slices.Equal(e.CalendarIDs, []int64{calendar}) {
		t.Errorf("all_day %v, calendar_ids %v", e.AllDay, e.CalendarIDs)
	}
	if e.Key != "fussball@test|2026-11-19T17:30:00+01:00" {
		t.Errorf("key = %q", e.Key)
	}
}

func TestNeedsNoLogin(t *testing.T) {
	w := apitest.New(t)
	w.AddCalendar(apitest.Fussball, apitest.Calendar{})
	wantStatus(t, w.Get(weekQuery), 200)
	wantStatus(t, w.Get("/api/calendars"), 200)
}

func TestSortedByStart(t *testing.T) {
	w := apitest.New(t)
	w.AddCalendar(apitest.Fussball, apitest.Calendar{})
	w.AddCalendar(invite, apitest.Calendar{Name: "Papa"})
	got := titles(events(t, w, "/api/events?from=2026-11-01&to=2026-12-01"))
	want := []string{"Fussball", "Fussball (später)", "Elternabend", "Fussball"}
	if !slices.Equal(got, want) {
		t.Fatalf("titles = %v, want %v", got, want)
	}
}

func TestHiddenAndDisabledCalendarsLeftOut(t *testing.T) {
	w := apitest.New(t)
	w.AddCalendar(apitest.Fussball, apitest.Calendar{Hidden: true})
	w.AddCalendar(invite, apitest.Calendar{Name: "Papa", Enabled: apitest.Disabled()})
	if found := events(t, w, weekQuery); len(found) != 0 {
		t.Fatalf("events = %+v", found)
	}
	// An empty list, not null
	if got := strings.TrimSpace(string(w.Get(weekQuery).Body)); got != "[]" {
		t.Fatalf("body = %s", got)
	}
}

func TestSharedInviteOnceWithBothCalendars(t *testing.T) {
	w := apitest.New(t)
	mama := w.AddCalendar(invite, apitest.Calendar{})
	papa := w.AddCalendar(invite, apitest.Calendar{Name: "Papa"})
	found := events(t, w, weekQuery)
	if len(found) != 1 || !slices.Equal(found[0].CalendarIDs, []int64{min(mama, papa), max(mama, papa)}) {
		t.Fatalf("events = %+v", found)
	}
}

func TestAllDayIsDateString(t *testing.T) {
	w := apitest.New(t)
	w.AddCalendar(apitest.VCal(apitest.VEvent("f@test", "DTSTART;VALUE=DATE:20261120", "DTEND;VALUE=DATE:20261122")),
		apitest.Calendar{})
	found := events(t, w, weekQuery)
	if len(found) != 1 || found[0].Start != "2026-11-20" || found[0].End != "2026-11-22" || !found[0].AllDay {
		t.Fatalf("events = %+v", found)
	}
}

func TestEventStartedBeforeRangeStillShown(t *testing.T) {
	w := apitest.New(t)
	w.AddCalendar(apitest.VCal(apitest.VEvent("lager@test", "DTSTART;VALUE=DATE:20261110", "DTEND;VALUE=DATE:20261118")),
		apitest.Calendar{})
	if found := events(t, w, weekQuery); len(found) != 1 {
		t.Fatalf("events = %+v", found)
	}
}

func TestRangeOver62Days422(t *testing.T) {
	w := apitest.New(t)
	wantError(t, w.Get("/api/events?from=2026-11-01&to=2027-01-03"), 422, "range_too_long")
	// 62 days exactly is fine
	wantStatus(t, w.Get("/api/events?from=2026-11-01&to=2027-01-02"), 200)
}

func TestRangeBackwards422(t *testing.T) {
	w := apitest.New(t)
	wantError(t, w.Get("/api/events?from=2026-11-10&to=2026-11-01"), 422, "bad_range")
	wantError(t, w.Get("/api/events?from=2026-11-10&to=2026-11-10"), 422, "bad_range")
}

// FastAPI answers a missing or unreadable date with 422 and a list
func TestEventsWithoutDatesOrWithBadOnesAre422WithAList(t *testing.T) {
	w := apitest.New(t)
	for _, query := range []string{"/api/events", "/api/events?from=2026-11-01", "/api/events?from=x&to=2026-11-02",
		"/api/events?from=2026-11-01&to=2026-13-02"} {
		r := w.Get(query)
		if _, isList := r.Detail().([]any); r.Status != 422 || !isList {
			t.Errorf("%s: %d %s", query, r.Status, r.Body)
		}
	}
}

// Python's date parser has no year 0 (year 1 is Python's own 500, which Go doesn't copy); found by the contract check
func TestEventsRefuseYearZeroWithAList(t *testing.T) {
	w := apitest.New(t)
	for _, query := range []string{"/api/events?from=0000-01-01&to=0000-01-02", "/api/events?from=2026-11-01&to=0000-01-02"} {
		r := w.Get(query)
		if _, isList := r.Detail().([]any); r.Status != 422 || !isList {
			t.Errorf("%s: %d %s", query, r.Status, r.Body)
		}
	}
}

type calendarOut struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Color  string `json:"color"`
	Person *struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"person"`
	Visible       bool    `json:"visible"`
	OK            bool    `json:"ok"`
	LastSuccessAt *string `json:"last_success_at"`
}

func calendars(t *testing.T, w *apitest.World) []calendarOut {
	t.Helper()
	r := w.Get("/api/calendars")
	wantStatus(t, r, 200)
	var found []calendarOut
	r.Decode(&found)
	return found
}

func TestCalendarColorPrecedence(t *testing.T) {
	w := apitest.New(t)
	lea := w.AddPerson("Lea", apitest.Person{Color: "#16a34a"})
	own := w.AddCalendar(invite, apitest.Calendar{Name: "Eigene", Person: lea, Color: "#000000"})
	persons := w.AddCalendar(invite, apitest.Calendar{Name: "Lea", Person: lea})
	family := w.AddCalendar(invite, apitest.Calendar{Name: "Familie"})
	colors := map[int64]string{}
	for _, c := range calendars(t, w) {
		colors[c.ID] = c.Color
	}
	// Lea's calendar with its own colour still shows Lea's
	want := map[int64]string{own: "#16a34a", persons: "#16a34a", family: "#7c3aed"}
	if !reflect.DeepEqual(colors, want) {
		t.Fatalf("colors = %v, want %v", colors, want)
	}
}

func TestACalendarGivenBackToTheFamilyGetsItsOwnColourAgain(t *testing.T) {
	w := apitest.New(t)
	calendar := w.AddCalendar(invite, apitest.Calendar{Name: "Eigene", Color: "#000000"})
	found := calendars(t, w)
	if len(found) != 1 || found[0].ID != calendar || found[0].Color != "#000000" {
		t.Fatalf("calendars = %+v", found)
	}
}

func TestAPersonWithoutAColourShowsTheDefault(t *testing.T) {
	w := apitest.New(t)
	lea := w.AddPerson("Lea", apitest.Person{})
	calendar := w.AddCalendar(invite, apitest.Calendar{Name: "Lea", Person: lea, Color: "#000000"})
	found := calendars(t, w)
	if len(found) != 1 || found[0].ID != calendar || found[0].Color != "#64748b" {
		t.Fatalf("calendars = %+v", found)
	}
}

func TestInactivePersonCountsAsFamily(t *testing.T) {
	w := apitest.New(t)
	gone := w.AddPerson("Gone", apitest.Person{Color: "#16a34a", Gone: true})
	calendar := w.AddCalendar(invite, apitest.Calendar{Person: gone})
	found := calendars(t, w)
	if len(found) != 1 || found[0].ID != calendar || found[0].Person != nil || found[0].Color != "#7c3aed" {
		t.Fatalf("calendars = %+v", found)
	}
}

func TestCalendarsHideErrorDetails(t *testing.T) {
	w := apitest.New(t)
	calendar := w.AddCalendar(invite, apitest.Calendar{})
	if _, err := w.DB.Exec("UPDATE sources SET last_error = 'source_auth'"); err != nil {
		t.Fatal(err)
	}
	r := w.Get("/api/calendars")
	var items []map[string]any
	r.Decode(&items)
	if len(items) != 1 || items[0]["ok"] != false || items[0]["id"] != float64(calendar) {
		t.Fatalf("items = %v", items)
	}
	keys := []string{}
	for k := range items[0] {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"color", "id", "last_success_at", "name", "ok", "person", "visible"}; !slices.Equal(keys, want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
}

func TestConfig(t *testing.T) {
	w := apitest.New(t)
	w.AddCalendar(invite, apitest.Calendar{})
	body := w.Get("/api/config").JSON()
	if body["language"] != "de" || body["family_color"] != "#7c3aed" || body["synced_at"] == nil || body["synced_at"] == "" {
		t.Fatalf("config = %v", body)
	}
	if body["wall_theme"] != "aurora" {
		t.Fatalf("config = %v", body)
	}
}

func TestConfigWithoutAnySyncHasNoSyncedAt(t *testing.T) {
	w := apitest.New(t)
	r := w.Get("/api/config")
	if got := string(r.Body); !strings.Contains(got, `"synced_at":null`) {
		t.Fatalf("config = %s", got)
	}
}

func TestHubLinks(t *testing.T) {
	w := apitest.New(t)
	body := w.Get("/api/hub").JSON()
	login, _ := body["login_url"].(string)
	logout, _ := body["logout_url"].(string)
	if login == "" || !strings.HasSuffix(logout, "/logout") {
		t.Fatalf("hub = %v", body)
	}
}

func TestABadStoredSeriesDoesNotBreakTheWall(t *testing.T) {
	w := apitest.New(t)
	calendar := w.AddCalendar(invite, apitest.Calendar{})
	broken := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:bad@test\r\n" +
		"DTSTART:20261101T090000Z\r\nRRULE:FREQ=FOO\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	if _, err := w.DB.Exec(`INSERT INTO series (calendar_id, uid, ics, first_start) VALUES (?, 'bad@test', ?, '2026-11-01 09:00:00.000000')`,
		calendar, broken); err != nil {
		t.Fatal(err)
	}
	if got := titles(events(t, w, weekQuery)); !slices.Equal(got, []string{"Elternabend"}) {
		t.Fatalf("titles = %v", got)
	}
}

func TestCalendarsAndConfigTimesCarryUtc(t *testing.T) {
	w := apitest.New(t)
	w.AddCalendar(apitest.Fussball, apitest.Calendar{})
	found := calendars(t, w)
	if len(found) != 1 || found[0].LastSuccessAt == nil || !strings.HasSuffix(*found[0].LastSuccessAt, "+00:00") {
		t.Fatalf("calendars = %+v", found)
	}
	if got, _ := w.Get("/api/config").JSON()["synced_at"].(string); !strings.HasSuffix(got, "+00:00") {
		t.Fatalf("synced_at = %q", got)
	}
}

// Beyond the Python tests

// While a source is slow the database stays free: the wall answers at once (Review Focus 4). Python: threads; here one
// connection, held by nothing during a download.
func TestEventsAnswerDuringASlowSync(t *testing.T) {
	w := apitest.New(t)
	w.AddCalendar(apitest.Fussball, apitest.Calendar{})
	w.Web.Set(googleURL, apitest.Fussball)
	r := w.Do("POST", "/api/sources", map[string]any{"kind": "google_ical", "name": "Papa", "url": googleURL}, apitest.Login(admin))
	wantStatus(t, r, 201)
	id := int64(r.JSON()["id"].(float64))
	asked, release := make(chan struct{}), make(chan struct{})
	w.Web.Before = func(*http.Request) { close(asked); <-release }
	done := make(chan *apitest.Response, 1)
	go func() {
		done <- w.Do("POST", fmt.Sprintf("/api/sources/%d/sync", id), nil, apitest.Login(admin))
	}()
	<-asked
	began := time.Now()
	for _, path := range []string{weekQuery, "/api/calendars", "/api/config"} {
		wantStatus(t, w.Get(path), 200)
	}
	if took := time.Since(began); took > 200*time.Millisecond {
		t.Errorf("the reads took %v during a slow source", took)
	}
	time.Sleep(2 * time.Second) // the source stays slow for 2 s in all
	close(release)
	wantStatus(t, <-done, 200)
}

// Python's occurrences.between over the two calendars of testdata/feeds (scripts/ics-reference.py at 62b05cd): the same entries
// under the same keys, with the calendars sorted, in the same order, every field.
func TestEventsMergeMatchesPython(t *testing.T) {
	var reference struct {
		From, To string
		Events   []event
	}
	raw, err := os.ReadFile(filepath.Join("..", "ics", "testdata", "api", "merged.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &reference); err != nil {
		t.Fatal(err)
	}
	w := apitest.New(t)
	ids := map[string]int64{}
	for _, name := range []string{"two-calendars-a", "two-calendars-b"} {
		text, err := os.ReadFile(filepath.Join("..", "ics", "testdata", "feeds", name+".ics"))
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = w.AddCalendar(string(text), apitest.Calendar{Name: name})
	}
	// The reference's calendars are 1 and 2, in that order
	if ids["two-calendars-a"] != 1 || ids["two-calendars-b"] != 2 {
		t.Fatalf("calendar ids = %v", ids)
	}
	got := events(t, w, "/api/events?from="+reference.From+"&to="+reference.To)
	if !reflect.DeepEqual(got, reference.Events) {
		have, _ := json.MarshalIndent(got, "", " ")
		want, _ := json.MarshalIndent(reference.Events, "", " ")
		t.Fatalf("events differ from Python's:\n%s\nwant\n%s", have, want)
	}
}

// A big answer (a 62-day range of a busy feed) leaves the heap larger than the process needs: the memory is given back
// soon after it, as after a large sync. A small one doesn't ask for it.
func TestABigEventsAnswerAsksForTheMemoryBack(t *testing.T) {
	w := apitest.New(t)
	var busy []string
	for i := range 150 {
		busy = append(busy, apitest.VEventTitled(fmt.Sprintf("busy%d@test", i), strings.Repeat("Training ", 12),
			"DTSTART;TZID=Europe/Zurich:20261101T160000", "DTEND;TZID=Europe/Zurich:20261101T173000", "RRULE:FREQ=DAILY"))
	}
	w.AddCalendar(apitest.VCal(busy...), apitest.Calendar{})
	before := memtrim.Asked()
	if r := w.Get(weekQuery); r.Status != 200 || len(r.Body) > 1<<20 {
		t.Fatalf("week: %d, %d bytes", r.Status, len(r.Body))
	}
	if memtrim.Asked() != before {
		t.Error("a small answer asked for the memory back")
	}
	r := w.Get("/api/events?from=2026-11-01&to=2027-01-01")
	if r.Status != 200 || len(r.Body) <= 1<<20 {
		t.Fatalf("62 days: %d, %d bytes: the test's feed is too small", r.Status, len(r.Body))
	}
	if memtrim.Asked() != before+1 {
		t.Errorf("asked %d times after a big answer, want once", memtrim.Asked()-before)
	}
}
