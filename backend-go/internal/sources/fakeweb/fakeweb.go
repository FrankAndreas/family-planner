// Package fakeweb is the fake calendar web for the tests (tests/fake_sources.py): an http.RoundTripper that answers by
// URL, plus iCloud's CalDAV as far as the planner uses it. No test reaches the network. Set it as sources.Transport.
package fakeweb

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Request is a request the web has seen.
type Request struct {
	Method string
	URL    string
	Header http.Header
	Body   string
}

type route struct {
	status      int
	contentType string
	body        []byte
	fail        bool
	location    string
	trickle     *trickle
}

// trickle is a body that arrives in pieces, with a pause before each, for as long as the request lives.
type trickle struct {
	body  []byte
	chunk int
	every time.Duration
	// forever repeats the body without end
	forever bool
}

// Web answers requests by URL. Requests, Before and DAV may be read and set by the test; the web is safe to use from the
// goroutines of a sync.
type Web struct {
	mu       sync.Mutex
	routes   map[string]route
	requests []Request
	// Before, when set, runs for every request before it is answered (a test makes a source slow here, or breaks it).
	Before func(*http.Request)
	// DAV is iCloud (every host ending in caldav.icloud.com).
	DAV *DAV
}

// New is a web with no pages and an empty iCloud.
func New() *Web {
	w := &Web{routes: map[string]route{}}
	w.DAV = NewDAV("familie@example.com", "abcd-efgh-ijkl-mnop")
	return w
}

// Set makes url answer 200 with body (text/plain; charset=utf-8, as httpx's text= does).
func (w *Web) Set(url, body string) { w.SetStatus(url, http.StatusOK, body) }

// SetStatus makes url answer with status and body.
func (w *Web) SetStatus(url string, status int, body string) {
	w.Respond(url, status, "text/plain; charset=utf-8", []byte(body))
}

// Respond makes url answer with status, Content-Type (none when empty) and the bytes of body, which need not be UTF-8.
func (w *Web) Respond(url string, status int, contentType string, body []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.routes[url] = route{status: status, contentType: contentType, body: body}
}

// Redirect makes url answer with a redirect (301, 302, 303, 307 or 308) to location.
func (w *Web) Redirect(url string, status int, location string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.routes[url] = route{status: status, location: location}
}

// Trickle makes url answer 200 with a body that comes chunk bytes at a time, every pause, and of unknown length; it
// ends with the request (a canceled context). forever repeats the body without end.
func (w *Web) Trickle(url string, body []byte, chunk int, every time.Duration, forever bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.routes[url] = route{status: http.StatusOK, trickle: &trickle{body, chunk, every, forever}}
}

// Fail makes a request to url fail as a connection that can't be made. The error carries the URL, as httpx's did:
// exactly what must never reach a log or the database.
func (w *Web) Fail(url string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.routes[url] = route{fail: true}
}

// Requests are the requests so far, oldest first.
func (w *Web) Requests() []Request {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]Request(nil), w.requests...)
}

// RoundTrip implements http.RoundTripper.
func (w *Web) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		req.Body.Close()
	}
	w.mu.Lock()
	w.requests = append(w.requests, Request{req.Method, req.URL.String(), req.Header.Clone(), string(body)})
	before := w.Before
	w.mu.Unlock()
	if before != nil {
		before(req)
	}
	if strings.HasSuffix(req.URL.Hostname(), "caldav.icloud.com") {
		return w.DAV.roundTrip(req, string(body))
	}
	w.mu.Lock()
	r, ok := w.routes[req.URL.String()]
	w.mu.Unlock()
	if !ok {
		return respond(req, http.StatusNotFound, "text/plain; charset=utf-8", []byte("not found")), nil
	}
	if r.fail {
		return nil, fmt.Errorf("dial tcp: cannot connect to %s", req.URL)
	}
	resp := respond(req, r.status, r.contentType, r.body)
	if r.location != "" {
		resp.Header.Set("Location", r.location)
	}
	if t := r.trickle; t != nil {
		resp.Header.Del("Content-Length")
		resp.ContentLength = -1
		resp.Body = &trickleBody{ctx: req.Context(), t: t}
	}
	return resp, nil
}

type trickleBody struct {
	ctx context.Context
	t   *trickle
	pos int
}

func (b *trickleBody) Read(p []byte) (int, error) {
	if b.pos >= len(b.t.body) && !b.t.forever {
		return 0, io.EOF
	}
	if b.t.every > 0 {
		select {
		case <-time.After(b.t.every):
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		}
	} else if b.ctx.Err() != nil {
		return 0, b.ctx.Err()
	}
	n := 0
	for n < len(p) && n < b.t.chunk {
		if b.pos >= len(b.t.body) {
			if !b.t.forever {
				break
			}
			b.pos = 0
		}
		c := copy(p[n:min(len(p), n+b.t.chunk-n)], b.t.body[b.pos:])
		n += c
		b.pos += c
	}
	return n, nil
}

func (b *trickleBody) Close() error { return nil }

func respond(req *http.Request, status int, contentType string, body []byte) *http.Response {
	h := http.Header{}
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	return &http.Response{
		Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), StatusCode: status,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: h, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: req,
	}
}

// What the CalDAV fake answers with
const (
	Principal = "https://caldav.icloud.com/123456/principal/"
	// Home is the calendar home on the shard host p42.
	Home  = "https://p42-caldav.icloud.com/123456/calendars/"
	shard = "https://p42-caldav.icloud.com"
)

// Calendar is one calendar of the fake iCloud.
type Calendar struct {
	Name      string
	CTag      string
	Component string
	// Events: event href -> iCalendar text
	Events map[string]string
}

// DAV is iCloud's CalDAV as far as the planner uses it: discovery on caldav.icloud.com leads to the shard host p42.
type DAV struct {
	AppleID, Password string
	mu                sync.Mutex
	calendars         map[string]*Calendar
	order             []string
	reports           []string
	unreachable       bool
}

// NewDAV is an empty iCloud for the account.
func NewDAV(appleID, password string) *DAV {
	return &DAV{AppleID: appleID, Password: password, calendars: map[string]*Calendar{}}
}

// Calendar adds a calendar (slug is its last path part) and returns its href. component "" is VEVENT.
func (d *DAV) Calendar(slug, name string, events map[string]string, component ...string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	href := Home + slug + "/"
	comp := "VEVENT"
	if len(component) > 0 {
		comp = component[0]
	}
	if _, ok := d.calendars[href]; !ok {
		d.order = append(d.order, href)
	}
	if events == nil {
		events = map[string]string{}
	}
	d.calendars[href] = &Calendar{Name: name, CTag: "1", Component: comp, Events: events}
	return href
}

// Change replaces the events of a calendar and raises its ctag.
func (d *DAV) Change(href string, events map[string]string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calendars[href].Events = events
	n, _ := strconv.Atoi(d.calendars[href].CTag)
	d.calendars[href].CTag = strconv.Itoa(n + 1)
}

// SetCTag sets the ctag of a calendar to any text.
func (d *DAV) SetCTag(href, ctag string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calendars[href].CTag = ctag
}

// Remove takes a calendar away.
func (d *DAV) Remove(href string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.calendars, href)
	for i, h := range d.order {
		if h == href {
			d.order = append(d.order[:i], d.order[i+1:]...)
			break
		}
	}
}

// Unreachable makes every request to iCloud fail as a connection that can't be made (the error carries the URL).
func (d *DAV) Unreachable(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.unreachable = on
}

// Reports are the calendars (their hrefs) that were asked for events, in order.
func (d *DAV) Reports() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.reports...)
}

func multistatus(responses ...string) string {
	return `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" ` +
		`xmlns:cs="http://calendarserver.org/ns/">` + strings.Join(responses, "") + `</d:multistatus>`
}

func xmlResponse(href, props string) string {
	return "<d:response><d:href>" + href + "</d:href><d:propstat><d:prop>" + props + "</d:prop>" +
		"<d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>"
}

func (d *DAV) reply(req *http.Request, status int, body string) *http.Response {
	return respond(req, status, "application/xml", []byte(body))
}

func escape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (d *DAV) roundTrip(req *http.Request, body string) (*http.Response, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.unreachable {
		return nil, fmt.Errorf("dial tcp: cannot connect to %s", req.URL)
	}
	user, pass, ok := req.BasicAuth()
	if !ok || user != d.AppleID || pass != d.Password {
		return respond(req, http.StatusUnauthorized, "", nil), nil
	}
	url, method := req.URL.String(), req.Method
	switch {
	case method == "PROPFIND" && url == "https://caldav.icloud.com/":
		// A relative href, as iCloud answers
		return d.reply(req, 207, multistatus(xmlResponse("/",
			"<d:current-user-principal><d:href>/123456/principal/</d:href></d:current-user-principal>"))), nil
	case method == "PROPFIND" && url == Principal:
		return d.reply(req, 207, multistatus(xmlResponse("/123456/principal/",
			"<c:calendar-home-set><d:href>"+Home+"</d:href></c:calendar-home-set>"))), nil
	case method == "PROPFIND" && url == Home && req.Header.Get("Depth") == "1":
		items := []string{xmlResponse("/123456/calendars/", "<d:resourcetype><d:collection/></d:resourcetype>")}
		for _, href := range d.order {
			cal := d.calendars[href]
			items = append(items, xmlResponse(strings.TrimPrefix(href, shard),
				"<d:displayname>"+escape(cal.Name)+"</d:displayname>"+
					"<d:resourcetype><d:collection/><c:calendar/></d:resourcetype>"+
					"<cs:getctag>"+cal.CTag+"</cs:getctag>"+
					`<c:supported-calendar-component-set><c:comp name="`+cal.Component+`"/>`+
					"</c:supported-calendar-component-set>"))
		}
		return d.reply(req, 207, multistatus(items...)), nil
	case method == "REPORT" && d.calendars[url] != nil:
		if !strings.Contains(body, "time-range") {
			// Python asserts this in the fake: a query without a time range is a bug of the planner
			return d.reply(req, http.StatusBadRequest, errors.New("REPORT without time-range").Error()), nil
		}
		d.reports = append(d.reports, url)
		var items []string
		events := d.calendars[url].Events
		for _, href := range sortedKeys(events) {
			text := events[href]
			escaped := strings.ReplaceAll(strings.ReplaceAll(text, "&", "&amp;"), "<", "&lt;")
			items = append(items, xmlResponse(strings.TrimPrefix(href, shard),
				fmt.Sprintf(`<d:getetag>"e-%d"</d:getetag><c:calendar-data>%s</c:calendar-data>`,
					utf8.RuneCountInString(text), escaped)))
		}
		return d.reply(req, 207, multistatus(items...)), nil
	}
	return respond(req, http.StatusNotFound, "", nil), nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// Python keeps insertion order; a test with several events names them so that their order is by name
	sort.Strings(keys)
	return keys
}
