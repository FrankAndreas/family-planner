package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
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

// hrefElement is an element with <d:href>s; the first counts, as Python's findtext does.
type hrefElement struct {
	Hrefs []string `xml:"DAV: href"`
}

func (h *hrefElement) href() string {
	if h == nil || len(h.Hrefs) == 0 {
		return ""
	}
	return pytext.Strip(h.Hrefs[0])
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
		Hrefs     []string `xml:"DAV: href"`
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

// urljoin is Python's urllib.parse.urljoin (3.15) for the hrefs a server sends. The string is kept as sent (not
// re-encoded): it is the calendar's remote_id and stays the same as Python's.
func urljoin(base, ref string) string {
	if base == "" {
		return ref
	}
	if ref == "" {
		return base
	}
	bScheme, bNet, bPath, bQuery, _ := splitURL(base)
	scheme, netloc, p, query, fragment := splitURL(ref)
	if scheme != "" && scheme != bScheme {
		return ref
	}
	if scheme == "" {
		scheme = bScheme
	}
	if netloc != "" {
		return joinURL(scheme, netloc, removeDots(p), query, fragment)
	}
	netloc = bNet
	if p == "" {
		p = bPath
		if query == "" {
			query = bQuery
		}
		return joinURL(scheme, netloc, p, query, fragment)
	}
	if !strings.HasPrefix(p, "/") {
		p = bPath[:strings.LastIndex(bPath, "/")+1] + p
	}
	return joinURL(scheme, netloc, removeDots(p), query, fragment)
}

// splitURL is urlsplit: scheme (lower case), "//netloc", path, query and fragment, the last two with their marks
// dropped (a query "?" alone is lost, as in Python).
func splitURL(u string) (scheme, netloc, p, query, fragment string) {
	u, fragment, _ = strings.Cut(u, "#")
	if i := strings.Index(u, ":"); i > 0 {
		valid := true
		for j, r := range u[:i] {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || j > 0 && (r >= '0' && r <= '9' || r == '+' || r == '-' || r == '.')) {
				valid = false
			}
		}
		if valid {
			scheme, u = strings.ToLower(u[:i]), u[i+1:]
		}
	}
	if rest, ok := strings.CutPrefix(u, "//"); ok {
		end := strings.IndexAny(rest, "/?")
		if end < 0 {
			end = len(rest)
		}
		netloc, u = rest[:end], rest[end:]
	}
	u, query, _ = strings.Cut(u, "?")
	return scheme, netloc, u, query, fragment
}

func joinURL(scheme, netloc, p, query, fragment string) string {
	out := p
	if netloc != "" || scheme != "" && p != "" && strings.HasPrefix(p, "//") {
		out = "//" + netloc + p
	}
	if scheme != "" {
		out = scheme + ":" + out
	}
	if query != "" {
		out += "?" + query
	}
	if fragment != "" {
		out += "#" + fragment
	}
	return out
}

// removeDots is RFC 3986's remove_dot_segments: "." and ".." go, empty segments (a "//") stay.
func removeDots(p string) string {
	if !strings.HasPrefix(p, "/") {
		return p
	}
	segments := strings.Split(p, "/")[1:]
	out := []string{""}
	for i, s := range segments {
		last := i == len(segments)-1
		switch s {
		case ".":
			if last {
				out = append(out, "")
			}
		case "..":
			if len(out) > 1 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, s)
		}
	}
	return strings.Join(out, "/")
}

// request is a WebDAV request; its <response>s with a 200 status, as (absolute href, prop).
func (c *davClient) request(ctx context.Context, method, rawURL, body, depth string) ([]davItem, error) {
	req, err := request(ctx, method, rawURL, []byte(body), CodeUnreachable)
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
		href := ""
		if len(item.Hrefs) > 0 {
			href = pytext.Strip(item.Hrefs[0])
		}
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
		if href := pick(item.Prop).href(); href != "" {
			return href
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
		if p.CTag != nil && *p.CTag != "" { // blank is a ctag too, as in Python: it is the empty one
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
		AppleID  *string `json:"apple_id"`
		Password *string `json:"password"`
	}
	if err := json.Unmarshal([]byte(plain), &secret); err != nil {
		return err
	}
	if secret.AppleID == nil || secret.Password == nil {
		return errors.New("credential without apple_id or password") // Python's KeyError: source_invalid, logged by type
	}
	c := &davClient{*secret.AppleID, *secret.Password}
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
