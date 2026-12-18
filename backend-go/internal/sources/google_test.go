package sources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/frankandreas/family-planner/backend-go/internal/ics"
)

const (
	googleURL = "https://calendar.google.com/calendar/ical/a%40example.com/private-s3cr3t/basic.ics"
	otherURL  = "https://calendar.google.com/calendar/ical/b%40example.com/private-x/basic.ics"
)

var one = vcal(veventSummary("one@test", "Zahnarzt", "DTSTART;TZID=Europe/Zurich:20261105T090000"))

func (e *env) addGoogle(url, name string) int64 { return e.addSource("google_ical", name, url) }

// seriesOf is series with these UIDs, for a test that writes them straight in.
func seriesOf(uids ...string) []ics.Series {
	var series []ics.Series
	for _, uid := range uids {
		series = append(series, ics.Series{UID: uid, ICS: "x", FirstStart: fixedNow})
	}
	return series
}

func TestFirstImportCreatesCalendarAndSeries(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, fussball)
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	cals := e.calendars(id)
	if len(cals) != 1 || cals[0].RemoteID != "ics" || cals[0].Name != "Mama" {
		t.Fatalf("calendars = %+v", cals)
	}
	if !cals[0].Enabled || !cals[0].Visible {
		t.Errorf("a Google calendar is visible and enabled: %+v", cals[0])
	}
	if got := e.seriesUIDs(id); !slices.Equal(got, []string{"fussball@test"}) {
		t.Errorf("series = %v", got)
	}
	src := e.source(id)
	if !src.LastSuccessAt.Valid || src.LastError.Valid || src.LastErrorAt.Valid {
		t.Errorf("source = %+v", src)
	}
}

func TestUnchangedHashSkipsParse(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, fussball)
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	// An unchanged feed isn't read again: what a parse would write over stays as it is
	e.exec("UPDATE series SET ics = 'not parsed again'")
	e.sync(id)
	if rows := e.series(e.calendars(id)[0].ID); len(rows) != 1 || rows[0].ICS != "not parsed again" {
		t.Errorf("series = %+v", rows)
	}
	if e.source(id).LastError.Valid {
		t.Error("error on an unchanged feed")
	}
	e.sync(id, true)
	if rows := e.series(e.calendars(id)[0].ID); len(rows) != 1 || rows[0].ICS == "not parsed again" {
		t.Errorf("a forced sync reads the feed again: %+v", rows)
	}
}

func TestChangedFeedReplacesEvents(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, fussball)
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	e.web.Set(googleURL, one)
	e.sync(id)
	if got := e.seriesUIDs(id); !slices.Equal(got, []string{"one@test"}) {
		t.Errorf("series = %v", got)
	}
}

func TestHTML200KeepsOldEventsAndSetsSourceInvalid(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, fussball)
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	e.web.Set(googleURL, "<html><body>Anmelden</body></html>")
	e.sync(id)
	if got := e.source(id).LastError.String; got != "source_invalid" {
		t.Errorf("last_error = %q", got)
	}
	if got := e.seriesUIDs(id); !slices.Equal(got, []string{"fussball@test"}) {
		t.Errorf("series = %v", got)
	}
}

func TestEmptyVcalendarEmptiesCalendar(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, fussball)
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	e.web.Set(googleURL, vcal())
	e.sync(id)
	if got := e.seriesUIDs(id); len(got) != 0 || e.source(id).LastError.Valid {
		t.Errorf("series = %v, error %v", got, e.source(id).LastError)
	}
}

func TestHTTPErrors(t *testing.T) {
	for _, c := range []struct {
		status int
		code   string
	}{{404, "source_not_found"}, {410, "source_not_found"}, {401, "source_auth"}, {403, "source_auth"}, {500, "source_unreachable"}} {
		t.Run(fmt.Sprint(c.status), func(t *testing.T) {
			e := newEnv(t)
			e.web.SetStatus(googleURL, c.status, "nope")
			id := e.addGoogle(googleURL, "Mama")
			e.sync(id)
			src := e.source(id)
			if src.LastError.String != c.code || !src.LastErrorAt.Valid {
				t.Errorf("source = %+v, want %s", src, c.code)
			}
		})
	}
}

func TestConnectErrorSourceUnreachable(t *testing.T) {
	e := newEnv(t)
	e.web.Fail(googleURL)
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	if got := e.source(id).LastError.String; got != "source_unreachable" {
		t.Errorf("last_error = %q", got)
	}
}

func TestErrorNeverContainsSecret(t *testing.T) {
	e := newEnv(t)
	logged := captureLog(t)
	e.web.Fail(googleURL) // the fake's error has the URL in it, as the real one has
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	_, err := CheckGoogle(context.Background(), googleURL)
	var failure *Error
	if !errors.As(err, &failure) {
		t.Fatalf("err = %v, want a *sources.Error", err)
	}
	src := e.source(id)
	if strings.Contains(src.LastError.String, "s3cr3t") || strings.Contains(logged.String(), "s3cr3t") {
		t.Errorf("secret in the error %q or the log %q", src.LastError.String, logged)
	}
	// nothing behind the code: no message, no cause
	if strings.Contains(err.Error(), "s3cr3t") || errors.Unwrap(err) != nil {
		t.Errorf("error %q, cause %v", err, errors.Unwrap(err))
	}
	if logged.String() == "" {
		t.Error("the failure wasn't logged at all")
	}
}

func TestImportIsAtomic(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, fussball)
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	calendar := e.calendars(id)[0]
	twice := seriesOf("dup@test", "dup@test")
	if err := ReplaceSeries(context.Background(), e.conn, calendar.ID, twice); err == nil {
		t.Fatal("two series with one UID were taken")
	}
	if got := e.seriesUIDs(id); !slices.Equal(got, []string{"fussball@test"}) {
		t.Errorf("series = %v", got)
	}
}

func TestOneFailingSourceOthersSync(t *testing.T) {
	e := newEnv(t)
	e.web.Fail(googleURL)
	e.web.Set(otherURL, one)
	broken, good := e.addGoogle(googleURL, "Mama"), e.addGoogle(otherURL, "Papa")
	if err := SyncAll(context.Background(), e.conn); err != nil {
		t.Fatal(err)
	}
	if got := e.source(broken).LastError.String; got != "source_unreachable" {
		t.Errorf("broken: %q", got)
	}
	if got := e.seriesUIDs(good); !slices.Equal(got, []string{"one@test"}) {
		t.Errorf("good: %v", got)
	}
}

func TestWebcalScheme(t *testing.T) {
	e := newEnv(t)
	e.web.Set(googleURL, one)
	id := e.addGoogle(strings.Replace(googleURL, "https://", "webcal://", 1), "Mama")
	e.sync(id)
	if got := e.seriesUIDs(id); !slices.Equal(got, []string{"one@test"}) {
		t.Errorf("series = %v", got)
	}
	if GoogleAddress("  WebCal://x.example/a.ics ") != "https://x.example/a.ics" {
		t.Errorf("address = %q", GoogleAddress("  WebCal://x.example/a.ics "))
	}
}

func TestCredentialWithOtherKeyGivesSourceKey(t *testing.T) {
	e := newEnv(t)
	res, err := e.conn.Exec("INSERT INTO sources (kind, name, credential) VALUES ('google_ical', 'Mama', 'v1:AAAA')")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	e.sync(id)
	if got := e.source(id).LastError.String; got != "source_key" {
		t.Errorf("last_error = %q", got)
	}
}

// Python: httpx logs every request with its full URL at INFO. Go logs none, and this keeps it that way.
func TestSuccessfulSyncLogsNoSecret(t *testing.T) {
	e := newEnv(t)
	logged := captureLog(t)
	e.web.Set(googleURL, one)
	e.sync(e.addGoogle(googleURL, "Mama"))
	if strings.Contains(logged.String(), "s3cr3t") {
		t.Errorf("secret in the log: %s", logged)
	}
}

func TestInvalidURLIsSourceInvalid(t *testing.T) {
	newEnv(t)
	_, err := CheckGoogle(context.Background(), "https://exa mple.com/\x00.ics")
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != "source_invalid" {
		t.Errorf("err = %v", err)
	}
}

// The text of a response is decoded by its Content-Type's charset (httpx's response.text), so a Latin-1 feed keeps its
// umlauts.
func TestLatin1FeedKeepsItsUmlauts(t *testing.T) {
	e := newEnv(t)
	feed := vcal(veventSummary("umlaut@test", "Zahnärzte Grüsse", "DTSTART;TZID=Europe/Zurich:20261105T090000"))
	latin1 := []byte(strings.NewReplacer("ä", "\xe4", "ü", "\xfc").Replace(feed))
	e.web.Respond(googleURL, http.StatusOK, "text/calendar; charset=iso-8859-1", latin1)
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	rows := e.series(e.calendars(id)[0].ID)
	if len(rows) != 1 || !strings.Contains(rows[0].ICS, "Zahnärzte Grüsse") {
		t.Errorf("series = %+v", rows)
	}
	// a charset with quotes and capitals, and one that is unknown (then UTF-8 as without)
	e.web.Respond(googleURL, http.StatusOK, `text/calendar; Charset="ISO-8859-1"`, latin1)
	e.sync(id, true)
	if rows := e.series(e.calendars(id)[0].ID); len(rows) != 1 || !strings.Contains(rows[0].ICS, "Zahnärzte") {
		t.Errorf("quoted charset: %+v", rows)
	}
}

// Without a charset the text is UTF-8, and a byte that isn't valid is U+FFFD (httpx: errors="replace").
func TestFeedWithoutCharsetGetsReplacementCharacters(t *testing.T) {
	e := newEnv(t)
	feed := vcal(veventSummary("umlaut@test", "Zahnärzte", "DTSTART;TZID=Europe/Zurich:20261105T090000"))
	latin1 := []byte(strings.NewReplacer("ä", "\xe4").Replace(feed))
	for _, contentType := range []string{"text/calendar", "text/calendar; charset=klingon", ""} {
		e.web.Respond(googleURL, http.StatusOK, contentType, latin1)
		id := e.addGoogle(googleURL, "Mama")
		e.sync(id)
		rows := e.series(e.calendars(id)[0].ID)
		if len(rows) != 1 || !strings.Contains(rows[0].ICS, "Zahn\uFFFDrzte") {
			t.Errorf("%q: series = %+v", contentType, rows)
		}
		e.exec("DELETE FROM sources WHERE id = ?", id)
	}
}

// The hash is over the decoded text, as in Python: "<window start date>\n<text>".
func TestTheGoogleHashIsOverTheDecodedText(t *testing.T) {
	e := newEnv(t)
	feed := vcal(veventSummary("umlaut@test", "Zahnärzte", "DTSTART;TZID=Europe/Zurich:20261105T090000"))
	latin1 := []byte(strings.NewReplacer("ä", "\xe4").Replace(feed))
	e.web.Respond(googleURL, http.StatusOK, "text/calendar; charset=iso-8859-1", latin1)
	id := e.addGoogle(googleURL, "Mama")
	e.sync(id)
	sum := sha256.Sum256([]byte("2026-09-18\n" + feed))
	if got := e.source(id).ContentHash.String; got != hex.EncodeToString(sum[:]) {
		t.Errorf("content_hash = %s", got)
	}
}

func TestUTF8ReplaceIsPythonsReplace(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"abc äö", "abc äö"},
		{"a\xe4r", "a\uFFFDr"},
		{"\xff\xfe", "\uFFFD\uFFFD"},
		{"\xe2\x82a", "\uFFFDa"},               // a euro sign cut short is one
		{"\xf0\x9f\x98a", "\uFFFDa"},           // so is an emoji
		{"\xc0\x80", "\uFFFD\uFFFD"},           // C0 never starts a character
		{"\xed\xa0\x80", "\uFFFD\uFFFD\uFFFD"}, // a surrogate is none
		{"\xe2\x82", "\uFFFD"},                 // cut off at the end
		{"\x80\x80", "\uFFFD\uFFFD"},
	} {
		if got := utf8Replace([]byte(c.in)); got != c.want || !utf8.ValidString(got) {
			t.Errorf("%q: %q, want %q", c.in, got, c.want)
		}
	}
}
