package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/ics"
	"github.com/frankandreas/family-planner/backend-go/internal/pytext"
)

// iCloud calendars through CalDAV, read-only (app/caldav.py).
//
// Discovery starts at caldav.icloud.com and follows the account's principal to its calendar home on a shard host
// (pXX-caldav.icloud.com), which is kept on the source. Each sync lists the home once (names, ctags, new and removed
// calendars) and fetches the events of an enabled calendar only when its ctag changed. The app-specific password never
// reaches a log or an error.

const (
	start  = "https://caldav.icloud.com/"
	nsDAV  = "DAV:"
	nsCal  = "urn:ietf:params:xml:ns:caldav"
	nsCS   = "http://calendarserver.org/ns/"
	prefix = `xmlns:d="DAV:" xmlns:c="` + nsCal + `" xmlns:cs="` + nsCS + `"`
)

// RemoteCalendar is a calendar the account lists.
type RemoteCalendar struct {
	Href, Name string
	// CTag is nil when the server has none (then the calendar is read on every sync).
	CTag *string
}

type hrefElement struct {
	Href string `xml:"DAV: href"`
}

type prop struct {
	Principal    *hrefElement `xml:"DAV: current-user-principal"`
	Home         *hrefElement `xml:"urn:ietf:params:xml:ns:caldav calendar-home-set"`
	DisplayName  string       `xml:"DAV: displayname"`
	ResourceType *struct {
		Calendar []struct{} `xml:"urn:ietf:params:xml:ns:caldav calendar"`
	} `xml:"DAV: resourcetype"`
	CTag       *string `xml:"http://calendarserver.org/ns/ getctag"`
	Components []struct {
		Name string `xml:"name,attr"`
	} `xml:"urn:ietf:params:xml:ns:caldav supported-calendar-component-set>comp"`
	ETag         string `xml:"DAV: getetag"`
	CalendarData string `xml:"urn:ietf:params:xml:ns:caldav calendar-data"`
}

type multistatus struct {
	Responses []struct {
		Href      string `xml:"DAV: href"`
		Propstats []struct {
			Status string `xml:"DAV: status"`
			Prop   *prop  `xml:"DAV: prop"`
		} `xml:"DAV: propstat"`
	} `xml:"DAV: response"`
}

type davItem struct {
	Href string
	Prop prop
}

func propfindBody(props string) string {
	return `<?xml version="1.0"?><d:propfind ` + prefix + `><d:prop>` + props + `</d:prop></d:propfind>`
}

// urljoin is Python's urljoin for the hrefs a server sends: an address, a path from the root, or a path from the
// base. The string is kept as sent (not re-encoded): it is the calendar's remote_id and stays the same as Python's.
func urljoin(base, ref string) string {
	if ref == "" {
		return base
	}
	b, err := url.Parse(base)
	r, err2 := url.Parse(ref)
	if err != nil || err2 != nil {
		return ref
	}
	switch {
	case r.Scheme != "" || r.Host != "":
		return ref
	case strings.HasPrefix(ref, "/"):
		return b.Scheme + "://" + b.Host + cleanDots(ref)
	}
	return b.ResolveReference(r).String()
}

// cleanDots takes "." and ".." out of the path of a reference that starts with "/" (the query stays).
func cleanDots(ref string) string {
	p, q, hasQuery := strings.Cut(ref, "?")
	if strings.Contains(p, "/.") {
		trailing := strings.HasSuffix(p, "/")
		p = path.Clean(p)
		if trailing && p != "/" {
			p += "/"
		}
	}
	if hasQuery {
		return p + "?" + q
	}
	return p
}

// request is a WebDAV request; its <response>s with a 200 status, as (absolute href, prop).
func (c *davClient) request(ctx context.Context, method, rawURL, body, depth string) ([]davItem, error) {
	req, err := request(ctx, method, rawURL, []byte(body))
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.appleID, c.password)
	req.Header.Set("Depth", depth)
	req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	raw, _, err := do(ctx, req)
	if err != nil {
		return nil, err
	}
	var doc multistatus
	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.CharsetReader = func(label string, input io.Reader) (io.Reader, error) {
		enc := lookupCharset(label)
		if enc == nil {
			return nil, io.ErrUnexpectedEOF
		}
		return enc.NewDecoder().Reader(input), nil
	}
	if err := dec.Decode(&doc); err != nil {
		return nil, fail(CodeInvalid)
	}
	var found []davItem
	for _, item := range doc.Responses {
		href := pytext.Strip(item.Href)
		for _, ps := range item.Propstats {
			if strings.Contains(ps.Status+" ", " 200 ") && ps.Prop != nil {
				found = append(found, davItem{urljoin(rawURL, href), *ps.Prop})
			}
		}
	}
	return found, nil
}

type davClient struct{ appleID, password string }

func firstHref(items []davItem, pick func(prop) *hrefElement) string {
	for _, item := range items {
		if e := pick(item.Prop); e != nil && pytext.Strip(e.Href) != "" {
			return pytext.Strip(e.Href)
		}
	}
	return ""
}

func (c *davClient) home(ctx context.Context) (string, error) {
	items, err := c.request(ctx, "PROPFIND", start, propfindBody("<d:current-user-principal/>"), "0")
	if err != nil {
		return "", err
	}
	principal := firstHref(items, func(p prop) *hrefElement { return p.Principal })
	if principal == "" {
		return "", fail(CodeInvalid)
	}
	principal = urljoin(start, principal)
	items, err = c.request(ctx, "PROPFIND", principal, propfindBody("<c:calendar-home-set/>"), "0")
	if err != nil {
		return "", err
	}
	home := firstHref(items, func(p prop) *hrefElement { return p.Home })
	if home == "" {
		return "", fail(CodeInvalid)
	}
	return urljoin(principal, home), nil
}

func (c *davClient) calendars(ctx context.Context, home string) ([]RemoteCalendar, error) {
	props := "<d:displayname/><d:resourcetype/><cs:getctag/><c:supported-calendar-component-set/>"
	items, err := c.request(ctx, "PROPFIND", home, propfindBody(props), "1")
	if err != nil {
		return nil, err
	}
	var found []RemoteCalendar
	for _, item := range items {
		p := item.Prop
		if p.ResourceType == nil || len(p.ResourceType.Calendar) == 0 {
			continue
		}
		if len(p.Components) > 0 {
			vevent := false
			for _, comp := range p.Components {
				vevent = vevent || comp.Name == "VEVENT"
			}
			if !vevent {
				continue
			}
		}
		name := pytext.Strip(p.DisplayName)
		if name == "" {
			href := strings.TrimRight(item.Href, "/")
			name = href[strings.LastIndex(href, "/")+1:]
		}
		var ctag *string
		if p.CTag != nil && pytext.Strip(*p.CTag) != "" {
			tag := pytext.Strip(*p.CTag)
			ctag = &tag
		}
		found = append(found, RemoteCalendar{Href: item.Href, Name: name, CTag: ctag})
	}
	return found, nil
}

// Discover is the account's calendar home (on its shard host) and its event calendars; tried before a source is saved.
func Discover(ctx context.Context, appleID, password string) (home string, calendars []RemoteCalendar, err error) {
	c := &davClient{appleID, password}
	if home, err = c.home(ctx); err != nil {
		return "", nil, err
	}
	if calendars, err = c.calendars(ctx, home); err != nil {
		return "", nil, err
	}
	return home, calendars, nil
}

// events fetches a calendar's events in the window: its series, and where each lives.
func (c *davClient) events(ctx context.Context, href string, now time.Time) ([]ics.Series, map[string]eventRef, error) {
	from, to := config.Window(now)
	body := `<?xml version="1.0"?><c:calendar-query xmlns:d="DAV:" xmlns:c="` + nsCal + `">` +
		`<d:prop><d:getetag/><c:calendar-data/></d:prop>` +
		`<c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT">` +
		`<c:time-range start="` + from.UTC().Format("20060102T150405Z") + `" end="` + to.UTC().Format("20060102T150405Z") + `"/>` +
		`</c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`
	items, err := c.request(ctx, "REPORT", href, body, "1")
	if err != nil {
		return nil, nil, err
	}
	var series []ics.Series
	index := map[string]int{}
	refs := map[string]eventRef{}
	for _, item := range items {
		text := item.Prop.CalendarData
		if pytext.Strip(text) == "" {
			continue
		}
		parsed, err := parseWindow(text, now)
		if err != nil {
			return nil, nil, err
		}
		for _, s := range parsed {
			if i, ok := index[s.UID]; ok {
				series[i] = s // a UID twice: the later one, in the place of the first (Python's dict)
			} else {
				index[s.UID] = len(series)
				series = append(series, s)
			}
			refs[s.UID] = eventRef{Href: item.Href, ETag: pytext.Strip(item.Prop.ETag)}
		}
	}
	return series, refs, nil
}

func syncCalDAV(ctx context.Context, conn dbConn, src q.Source, force bool) error {
	plain, err := credential(src)
	if err != nil {
		return err
	}
	var secret struct {
		AppleID  string `json:"apple_id"`
		Password string `json:"password"`
	}
	if err := json.Unmarshal([]byte(plain), &secret); err != nil {
		return err
	}
	c := &davClient{secret.AppleID, secret.Password}
	base := src.BaseUrl.String
	if !src.BaseUrl.Valid || base == "" {
		if base, err = c.home(ctx); err != nil {
			return err
		}
		// Kept even when a later step fails, as Python's pending change is
		err = inTx(ctx, conn, func(tx *q.Queries) error {
			if err := sourceStillThere(ctx, tx, src.ID); err != nil {
				return err
			}
			return tx.SetSourceBaseURL(ctx, q.SetSourceBaseURLParams{BaseUrl: nullString(base), ID: src.ID})
		})
		if err != nil {
			return err
		}
	}
	remote, err := c.calendars(ctx, base)
	if err != nil {
		return err
	}
	// The same href twice: the later one counts, in the place of the first
	var listing []RemoteCalendar
	at := map[string]int{}
	for _, cal := range remote {
		if i, ok := at[cal.Href]; ok {
			listing[i] = cal
		} else {
			at[cal.Href] = len(listing)
			listing = append(listing, cal)
		}
	}
	kept, err := q.New(conn).CalendarsOfSource(ctx, src.ID)
	if err != nil {
		return err
	}
	// An account without a single calendar is far more likely a hiccup at iCloud than the truth: keep everything (and
	// the parents' settings for each calendar) until it lists calendars again
	if len(kept) > 0 && len(listing) == 0 {
		return fail(CodeInvalid)
	}
	keptBy := map[string]q.Calendar{}
	for _, cal := range kept {
		keptBy[cal.RemoteID] = cal
	}
	err = inTx(ctx, conn, func(tx *q.Queries) error {
		if err := sourceStillThere(ctx, tx, src.ID); err != nil {
			return err
		}
		for _, cal := range kept {
			if _, ok := at[cal.RemoteID]; !ok {
				if err := tx.DeleteCalendar(ctx, cal.ID); err != nil {
					return err
				}
			}
		}
		for _, found := range listing {
			cal, ok := keptBy[found.Href]
			if !ok {
				if _, err := tx.InsertCalendar(ctx, q.InsertCalendarParams{
					SourceID: src.ID, RemoteID: found.Href, Name: found.Name}); err != nil {
					return err
				}
				continue
			}
			if err := tx.SetCalendarName(ctx, q.SetCalendarNameParams{Name: found.Name, ID: cal.ID}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	now := Now()
	windowStart, _ := config.Window(now)
	for _, found := range listing {
		cal, ok := keptBy[found.Href]
		if !ok {
			continue // new: waits for a parent's tick
		}
		// With the window's first day: an unchanged calendar is still read once a day, as events far ahead move into
		// the window (and old ones out)
		marker := ""
		if found.CTag != nil {
			marker = *found.CTag + "|" + windowStart.Format("2006-01-02")
		}
		if !cal.Enabled || (!force && found.CTag != nil && cal.Ctag.Valid && cal.Ctag.String == marker) {
			continue
		}
		series, refs, err := c.events(ctx, found.Href, now)
		if err != nil {
			return err
		}
		err = inTx(ctx, conn, func(tx *q.Queries) error {
			if err := sourceStillThere(ctx, tx, src.ID); err != nil {
				return err
			}
			if err := replaceSeries(ctx, tx, cal.ID, series, refs); err != nil {
				return err
			}
			return tx.SetCalendarCtag(ctx, q.SetCalendarCtagParams{Ctag: nullString(marker), ID: cal.ID})
		})
		if err != nil {
			return err
		}
	}
	return nil
}
