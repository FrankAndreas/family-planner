package sources

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/sources/fakeweb"
)

const (
	appleID  = "familie@example.com"
	password = "abcd-efgh-ijkl-mnop"
	home     = fakeweb.Home
)

var oneEvent = one

func (e *env) addICloud(pw string) int64 {
	return e.addSource("icloud_caldav", "iCloud", icloudSecret(pw))
}

func (e *env) enableAll(id int64) { e.exec("UPDATE calendars SET enabled = 1 WHERE source_id = ?", id) }

func TestDiscoverFollowsShardAndListsEventCalendars(t *testing.T) {
	e := newEnv(t)
	e.web.DAV.Calendar("home", "Familie", nil)
	e.web.DAV.Calendar("work", "Arbeit", nil)
	e.web.DAV.Calendar("reminders", "Erinnerungen", nil, "VTODO")
	base, calendars, err := Discover(context.Background(), appleID, password)
	if err != nil {
		t.Fatal(err)
	}
	if base != home {
		t.Errorf("base = %q", base)
	}
	var names []string
	for _, c := range calendars {
		names = append(names, c.Name)
		if !strings.HasPrefix(c.Href, "https://p42-caldav.icloud.com/") || c.CTag == nil || *c.CTag != "1" {
			t.Errorf("calendar = %+v", c)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"Arbeit", "Familie"}) {
		t.Errorf("names = %v", names)
	}
}

func TestFirstSyncAddsCalendarsDisabledAndImportsNothing(t *testing.T) {
	e := newEnv(t)
	e.web.DAV.Calendar("home", "Familie", map[string]string{home + "home/a.ics": fussball})
	id := e.addICloud(password)
	e.sync(id)
	src := e.source(id)
	if src.BaseUrl.String != home || src.LastError.Valid {
		t.Errorf("source = %+v", src)
	}
	cals := e.calendars(id)
	if len(cals) != 1 || cals[0].Name != "Familie" || cals[0].Enabled || len(e.series(cals[0].ID)) != 0 {
		t.Errorf("calendars = %+v", cals)
	}
	if !cals[0].Visible {
		t.Error("a new calendar is visible")
	}
	if got := e.web.DAV.Reports(); len(got) != 0 {
		t.Errorf("reports = %v", got)
	}
}

func TestEnabledCalendarImportedWithHrefAndEtag(t *testing.T) {
	e := newEnv(t)
	href := e.web.DAV.Calendar("home", "Familie", map[string]string{home + "home/a.ics": fussball})
	id := e.addICloud(password)
	e.sync(id)
	e.enableAll(id)
	e.sync(id)
	rows := e.series(e.calendars(id)[0].ID)
	if len(rows) != 1 {
		t.Fatalf("series = %+v", rows)
	}
	want := seriesRow{UID: "fussball@test", Href: home + "home/a.ics", ETag: fmt.Sprintf(`"e-%d"`, len([]rune(fussball)))}
	if rows[0].UID != want.UID || rows[0].Href != want.Href || rows[0].ETag != want.ETag {
		t.Errorf("series = %+v, want %+v", rows[0], want)
	}
	if got := e.web.DAV.Reports(); !slices.Equal(got, []string{href}) {
		t.Errorf("reports = %v", got)
	}
}

func TestUnchangedCtagSkipsReport(t *testing.T) {
	e := newEnv(t)
	e.web.DAV.Calendar("home", "Familie", map[string]string{home + "home/a.ics": fussball})
	id := e.addICloud(password)
	e.sync(id)
	e.enableAll(id)
	e.sync(id)
	e.sync(id)
	if got := len(e.web.DAV.Reports()); got != 1 {
		t.Errorf("%d reports, want 1", got)
	}
}

func TestChangedCtagReplacesEvents(t *testing.T) {
	e := newEnv(t)
	href := e.web.DAV.Calendar("home", "Familie", map[string]string{home + "home/a.ics": fussball})
	id := e.addICloud(password)
	e.sync(id)
	e.enableAll(id)
	e.sync(id)
	e.web.DAV.Change(href, map[string]string{home + "home/b.ics": oneEvent})
	e.sync(id)
	if got := e.seriesUIDs(id); !slices.Equal(got, []string{"one@test"}) {
		t.Errorf("series = %v", got)
	}
}

func TestNewRemoteCalendarAddedDisabledRemovedOneDeleted(t *testing.T) {
	e := newEnv(t)
	old := e.web.DAV.Calendar("home", "Familie", nil)
	id := e.addICloud(password)
	e.sync(id)
	e.web.DAV.Remove(old)
	e.web.DAV.Calendar("school", "Schule", nil)
	e.sync(id)
	cals := e.calendars(id)
	if len(cals) != 1 || cals[0].Name != "Schule" || cals[0].Enabled {
		t.Errorf("calendars = %+v", cals)
	}
}

func TestStatus401SourceAuthWithNormalPassword(t *testing.T) {
	e := newEnv(t)
	id := e.addICloud("mein-apple-passwort")
	e.sync(id)
	if got := e.source(id).LastError.String; got != "source_auth" {
		t.Errorf("last_error = %q", got)
	}
}

func TestUnreachable(t *testing.T) {
	e := newEnv(t)
	e.web.DAV.Unreachable(true)
	id := e.addICloud(password)
	e.sync(id)
	if got := e.source(id).LastError.String; got != "source_unreachable" {
		t.Errorf("last_error = %q", got)
	}
}

func TestPasswordNeverInErrorOrLog(t *testing.T) {
	e := newEnv(t)
	logged := captureLog(t)
	id := e.addICloud("geheim-1234")
	e.sync(id)
	e.web.DAV.Unreachable(true) // the error of a connection has the address in it, not the password: both are checked
	e.sync(id)
	if strings.Contains(logged.String(), "geheim-1234") || strings.Contains(e.source(id).LastError.String, "geheim-1234") {
		t.Errorf("password in the log or the error: %s", logged)
	}
	if strings.Contains(logged.String(), appleID) {
		t.Errorf("Apple ID in the log: %s", logged)
	}
	if !strings.Contains(logged.String(), "source_auth") {
		t.Errorf("the failure wasn't logged: %s", logged)
	}
}

func TestUnchangedCalendarIsReadAgainWhenTheWindowMovesOn(t *testing.T) {
	e := newEnv(t)
	e.web.DAV.Calendar("home", "Familie", map[string]string{home + "home/a.ics": fussball})
	id := e.addICloud(password)
	e.sync(id)
	e.enableAll(id)
	e.sync(id)
	Now = func() time.Time { return fixedNow.Add(24 * time.Hour) }
	e.sync(id)
	if got := len(e.web.DAV.Reports()); got != 2 {
		t.Errorf("%d reports, want 2", got)
	}
}

func TestEmptyListingKeepsCalendarsAndTheirSettings(t *testing.T) {
	e := newEnv(t)
	href := e.web.DAV.Calendar("home", "Familie", map[string]string{home + "home/a.ics": fussball})
	id := e.addICloud(password)
	e.sync(id)
	e.enableAll(id)
	e.exec("UPDATE calendars SET color = '#112233' WHERE source_id = ?", id)
	e.sync(id)
	e.web.DAV.Remove(href)
	e.sync(id)
	src := e.source(id)
	cals := e.calendars(id)
	if src.LastError.String != "source_invalid" || len(cals) != 1 || cals[0].Name != "Familie" ||
		cals[0].Color.String != "#112233" || len(e.series(cals[0].ID)) != 1 {
		t.Errorf("source %+v, calendars %+v", src, cals)
	}
}

// The requests are the ones Python sends: the same bodies, Depth headers, authorisation and the shard host.
func TestCalDAVRequestsAreThoseOfPython(t *testing.T) {
	e := newEnv(t)
	e.web.DAV.Calendar("home", "Familie", map[string]string{home + "home/a.ics": fussball})
	id := e.addICloud(password)
	e.sync(id)
	e.enableAll(id)
	e.sync(id, true)
	const open = `<?xml version="1.0"?><d:propfind xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:cs="http://calendarserver.org/ns/">`
	from, to := config.Window(fixedNow)
	report := `<?xml version="1.0"?><c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">` +
		`<d:prop><d:getetag/><c:calendar-data/></d:prop>` +
		`<c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT">` +
		`<c:time-range start="` + from.UTC().Format("20060102T150405Z") + `" end="` + to.UTC().Format("20060102T150405Z") + `"/>` +
		`</c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`
	want := []struct{ method, url, depth, body string }{
		{"PROPFIND", "https://caldav.icloud.com/", "0", open + `<d:prop><d:current-user-principal/></d:prop></d:propfind>`},
		{"PROPFIND", fakeweb.Principal, "0", open + `<d:prop><c:calendar-home-set/></d:prop></d:propfind>`},
		{"PROPFIND", home, "1", open + `<d:prop><d:displayname/><d:resourcetype/><cs:getctag/><c:supported-calendar-component-set/></d:prop></d:propfind>`},
		{"PROPFIND", home, "1", open + `<d:prop><d:displayname/><d:resourcetype/><cs:getctag/><c:supported-calendar-component-set/></d:prop></d:propfind>`},
		{"REPORT", home + "home/", "1", report},
	}
	got := e.web.Requests()
	if len(got) != len(want) {
		t.Fatalf("%d requests, want %d: %v", len(got), len(want), got)
	}
	for i, w := range want {
		r := got[i]
		if r.Method != w.method || r.URL != w.url || r.Header.Get("Depth") != w.depth || r.Body != w.body {
			t.Errorf("request %d: %s %s Depth %s\n%s\nwant %s %s Depth %s\n%s", i, r.Method, r.URL, r.Header.Get("Depth"), r.Body, w.method, w.url, w.depth, w.body)
		}
		user, pass, ok := basicAuth(r.Header.Get("Authorization"))
		if !ok || user != appleID || pass != password || r.Header.Get("User-Agent") != "family-planner" ||
			r.Header.Get("Content-Type") != "application/xml; charset=utf-8" {
			t.Errorf("request %d: headers %v", i, r.Header)
		}
	}
}
