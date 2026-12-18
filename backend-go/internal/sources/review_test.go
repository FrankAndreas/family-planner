package sources

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/sources/fakeweb"
)

// limits sets the limits of a request for one test.
func limits(t *testing.T, idle, total time.Duration) {
	t.Helper()
	was1, was2 := ReadIdleTimeout, RequestDeadline
	ReadIdleTimeout, RequestDeadline = idle, total
	t.Cleanup(func() { ReadIdleTimeout, RequestDeadline = was1, was2 })
}

func (e *env) lastError(id int64) string { return e.source(id).LastError.String }

// A body that trickles on without end is stopped by the total deadline, though every piece arrives in time.
func TestATricklingBodyEndsAtTheRequestDeadline(t *testing.T) {
	e := newEnv(t)
	limits(t, 200*time.Millisecond, 400*time.Millisecond)
	e.web.Trickle(googleURL, []byte("x"), 1, 30*time.Millisecond, true)
	id := e.addGoogle(googleURL, "Mama")
	began := time.Now()
	e.sync(id)
	if got := e.lastError(id); got != "source_unreachable" {
		t.Errorf("last_error = %q", got)
	}
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("took %v", took)
	}
}

// A body that stops coming is stopped by the idle limit, long before the total.
func TestABodyThatStopsComingEndsAtTheIdleLimit(t *testing.T) {
	e := newEnv(t)
	limits(t, 100*time.Millisecond, time.Minute)
	e.web.Trickle(googleURL, []byte(one), 50, 2*time.Second, false)
	id := e.addGoogle(googleURL, "Mama")
	began := time.Now()
	e.sync(id)
	if got := e.lastError(id); got != "source_unreachable" || time.Since(began) > time.Second {
		t.Errorf("last_error = %q after %v", got, time.Since(began))
	}
}

// Slow but steady, and within the total: it is read to the end.
func TestASlowButSteadyBigBodyWithinTheDeadlineSucceeds(t *testing.T) {
	e := newEnv(t)
	limits(t, 200*time.Millisecond, 5*time.Second)
	e.web.Trickle(googleURL, []byte(one), 40, 20*time.Millisecond, false) // 18 pieces, 360 ms in all: more than the idle limit
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	if got := e.lastError(id); got != "" || !slices.Equal(e.seriesUIDs(id), []string{"one@test"}) {
		t.Errorf("last_error = %q, series %v", got, e.seriesUIDs(id))
	}
	// the same body with a total shorter than its time
	limits(t, 200*time.Millisecond, 150*time.Millisecond)
	e.sync(id, true)
	if got := e.lastError(id); got != "source_unreachable" {
		t.Errorf("last_error = %q", got)
	}
}

func TestABodyOverTheCapIsSourceInvalidAndNothingIsReplaced(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, fussball)
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	// a calendar that is over the cap only by its trailing blanks: it would be taken if the cap weren't there
	big := []byte(one + strings.Repeat(" ", 33<<20))
	e.web.Respond(googleURL, http.StatusOK, "text/calendar", big) // its length is known
	e.sync(id)
	if got := e.lastError(id); got != "source_invalid" || !slices.Equal(e.seriesUIDs(id), []string{"fussball@test"}) {
		t.Errorf("known length: last_error = %q, series %v", got, e.seriesUIDs(id))
	}
	e.exec("UPDATE sources SET last_error = NULL, last_error_at = NULL")
	// unknown length and without end: stopped at the cap
	e.web.Trickle(googleURL, []byte(one+strings.Repeat(" ", 1<<20)), 1<<20, 0, true)
	e.sync(id, true)
	if got := e.lastError(id); got != "source_invalid" || !slices.Equal(e.seriesUIDs(id), []string{"fussball@test"}) {
		t.Errorf("unknown length: last_error = %q, series %v", got, e.seriesUIDs(id))
	}
	// a body just at the cap is read
	e.web.Respond(googleURL, http.StatusOK, "text/calendar", big[:32<<20])
	e.sync(id, true)
	if got := e.lastError(id); got != "" {
		t.Errorf("at the cap: %q", got)
	}
}

// redirected sends a PROPFIND with a body and credentials to start and returns the requests the web saw.
func (e *env) redirected(method, start string) []fakeweb.Request {
	e.t.Helper()
	req, err := request(context.Background(), method, start, []byte("<body/>"), CodeInvalid)
	if err != nil {
		e.t.Fatal(err)
	}
	req.SetBasicAuth("a", "b")
	req.Header.Set("Depth", "1")
	req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	if _, _, err := do(context.Background(), req); err != nil {
		e.t.Fatal(err)
	}
	return e.web.Requests()
}

func TestRedirectsKeepMethodAndBodyLikeHttpx(t *testing.T) {
	for _, code := range []int{301, 302, 307, 308} {
		e := newEnv(t)
		e.web.Redirect("https://dav.example/a", code, "/b")
		e.web.Set("https://dav.example/b", "ok")
		got := e.redirected("PROPFIND", "https://dav.example/a")
		if len(got) != 2 || got[1].Method != "PROPFIND" || got[1].URL != "https://dav.example/b" || got[1].Body != "<body/>" ||
			got[1].Header.Get("Depth") != "1" || got[1].Header.Get("Authorization") == "" || got[1].Header.Get("Content-Type") == "" {
			t.Errorf("%d: %+v", code, got)
		}
	}
}

func TestRedirects303And302OfAPostBecomeGet(t *testing.T) {
	for _, c := range []struct {
		code           int
		method, become string
	}{{303, "PROPFIND", "GET"}, {303, "POST", "GET"}, {302, "POST", "GET"}, {301, "POST", "GET"}} {
		e := newEnv(t)
		e.web.Redirect("https://dav.example/a", c.code, "https://dav.example/b")
		e.web.Set("https://dav.example/b", "ok")
		got := e.redirected(c.method, "https://dav.example/a")
		if len(got) != 2 || got[1].Method != c.become || got[1].Body != "" || got[1].Header.Get("Content-Type") != "" {
			t.Errorf("%d %s: %+v", c.code, c.method, got)
		}
	}
}

func TestRedirectToAnotherHostDropsTheCredentials(t *testing.T) {
	e := newEnv(t)
	e.web.Redirect("https://dav.example/a", 307, "https://other.example/b")
	e.web.Set("https://other.example/b", "ok")
	got := e.redirected("PROPFIND", "https://dav.example/a")
	if len(got) != 2 || got[0].Header.Get("Authorization") == "" || got[1].Header.Get("Authorization") != "" || got[1].Body != "<body/>" {
		t.Errorf("%+v", got)
	}
}

func TestMoreThan20RedirectsIsSourceUnreachable(t *testing.T) {
	e := newEnv(t)
	e.web.Redirect(googleURL, 302, googleURL)
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	if got := e.lastError(id); got != "source_unreachable" {
		t.Errorf("last_error = %q", got)
	}
	if got := len(e.web.Requests()); got != 21 {
		t.Errorf("%d requests, want the first and 20 hops", got)
	}
}

func TestACalDAVAddressThatDoesntParseIsSourceUnreachable(t *testing.T) {
	e := newEnv(t)
	e.web.DAV.Calendar("home", "Familie", nil)
	id := e.addICloud(password)
	e.exec("UPDATE sources SET base_url = 'https://exa mple.com/cals/' WHERE id = ?", id)
	e.sync(id)
	if got := e.lastError(id); got != "source_unreachable" {
		t.Errorf("last_error = %q", got)
	}
}

// The expected results are from Python 3.15's urljoin (run in Docker).
func TestURLJoinIsPythons(t *testing.T) {
	const base, principal = "https://caldav.icloud.com/", "https://caldav.icloud.com/123/principal/"
	for _, c := range []struct{ base, ref, want string }{
		{base, "//host.example/x", "https://host.example/x"},
		{base, "/a//b/./c", "https://caldav.icloud.com/a//b/c"},
		{base, "/a//b", "https://caldav.icloud.com/a//b"},
		{base, "/a/../b", "https://caldav.icloud.com/b"},
		{principal, "calendars/", "https://caldav.icloud.com/123/principal/calendars/"},
		{principal, "../x/", "https://caldav.icloud.com/123/x/"},
		{principal, "/x/y/../z/", "https://caldav.icloud.com/x/z/"},
		{principal, "x?q=1", "https://caldav.icloud.com/123/principal/x?q=1"},
		{principal, "?q=1", "https://caldav.icloud.com/123/principal/?q=1"},
		{principal, "#f", "https://caldav.icloud.com/123/principal/#f"},
		{base, "/a/./b//", "https://caldav.icloud.com/a/b//"},
		{base, "/a/b/..", "https://caldav.icloud.com/a/"},
		{base, "/a/b/.", "https://caldav.icloud.com/a/b/"},
		{principal, "http://other.example/p", "http://other.example/p"},
		{principal, "HTTPS://Other.Example/p", "https://Other.Example/p"},
		{base, "/a%20b/c d/", "https://caldav.icloud.com/a%20b/c d/"},
		{principal, "mailto:x@y", "mailto:x@y"},
		{base, "/../a", "https://caldav.icloud.com/a"},
		{base, "/a/b/../../../c", "https://caldav.icloud.com/c"},
		{base, "", base},
	} {
		if got := urljoin(c.base, c.ref); got != c.want {
			t.Errorf("urljoin(%q, %q) = %q, want %q", c.base, c.ref, got, c.want)
		}
	}
}

// Python's findtext takes the first <d:href> of a response.
func TestTheFirstHrefOfAResponseCounts(t *testing.T) {
	e := newEnv(t)
	e.web.Respond("https://dav.example/x", 207, "application/xml", []byte(`<?xml version="1.0"?>
<d:multistatus xmlns:d="DAV:"><d:response><d:href>/first/</d:href><d:href>/second/</d:href>
<d:propstat><d:prop><d:displayname>N</d:displayname></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`))
	items, err := (&davClient{"a", "b"}).request(context.Background(), "PROPFIND", "https://dav.example/x", "<x/>", "0")
	if err != nil || len(items) != 1 || items[0].Href != "https://dav.example/first/" {
		t.Errorf("items = %+v, %v", items, err)
	}
}

func TestCharsetNamesAsPythonsCodecs(t *testing.T) {
	e := newEnv(t)
	feed := vcal(veventSummary("umlaut@test", "Zahnärzte", "DTSTART;TZID=Europe/Zurich:20261105T090000"))
	latin1 := []byte(strings.NewReplacer("ä", "\xe4").Replace(feed))
	for _, name := range []string{"latin-1", "latin_1", "L1", "iso8859-1", "ISO-8859-1", "iso_8859_1", "cp819", "latin1"} {
		if got := decodeText(latin1, "text/calendar; charset="+name); !strings.Contains(got, "Zahnärzte") {
			t.Errorf("%s: %q", name, got)
		}
	}
	for _, name := range []string{"utf8", "UTF-8", "utf_8", "u8"} {
		if got := decodeText(latin1, "text/calendar; charset="+name); !strings.Contains(got, "Zahn\uFFFDrzte") {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := decodeText([]byte("a\x93b\xe4"), "text/plain; charset=cp1252"); got != "a\u201cb\u00e4" {
		t.Errorf("cp1252: %q", got)
	}
	if got := decodeText([]byte("a\xe4b"), "text/plain; charset=us-ascii"); got != "a\uFFFDb" {
		t.Errorf("ascii: %q", got)
	}
	// a label that means "replacement" in browsers is unknown here: the text is UTF-8, not one U+FFFD
	if got := decodeText([]byte(feed), "text/calendar; charset=iso-2022-kr"); got != feed {
		t.Errorf("iso-2022-kr: %q", got)
	}
	_ = e
}

func TestACredentialWithoutAppleIDOrPasswordIsSourceInvalid(t *testing.T) {
	for _, secret := range []string{`{"password": "geheim-1234"}`, `{"apple_id": "familie@example.com"}`, `[]`} {
		e := newEnv(t)
		logged := captureLog(t)
		e.web.DAV.Calendar("home", "Familie", nil)
		id := e.addSource("icloud_caldav", "iCloud", secret)
		e.sync(id)
		if got := e.lastError(id); got != "source_invalid" || strings.Contains(logged.String(), "geheim-1234") {
			t.Errorf("%s: last_error = %q, log %s", secret, got, logged)
		}
		if got := len(e.web.Requests()); got != 0 {
			t.Errorf("%s: %d requests", secret, got)
		}
	}
}

// A ctag of blanks is a ctag (Python keeps ""): the marker is "|<date>" and the calendar isn't read on every sync.
func TestABlankCtagIsAnEmptyCtag(t *testing.T) {
	e := newEnv(t)
	href := e.web.DAV.Calendar("home", "Familie", map[string]string{home + "home/a.ics": fussball})
	e.web.DAV.SetCTag(href, "  ")
	id := e.addICloud(password)
	e.sync(id)
	e.enableAll(id)
	e.sync(id)
	e.sync(id)
	if got := len(e.web.DAV.Reports()); got != 1 {
		t.Errorf("%d reports, want 1", got)
	}
	if got := e.calendars(id)[0].Ctag.String; got != "|2026-09-18" {
		t.Errorf("ctag = %q", got)
	}
	_ = errors.New
}
