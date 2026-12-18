// Package sources brings the calendars of the sources into the database (app/{fetch,google,caldav,importer}.py): a
// Google calendar's secret iCal address, or an iCloud account through CalDAV. A calendar's events are replaced in one
// transaction, so no screen sees a half-updated calendar; a failing source keeps its last good events and an error
// code, and the others go on.
//
// Nothing here logs, stores or returns a URL, a password or an error's message: those carry the secret address. An
// error is a *Error with a code, and a log line says the error's type only.
package sources

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/ianaindex"

	"github.com/frankandreas/family-planner/backend-go/internal/pytext"
)

// Transport is what all requests to sources go through; nil is the default transport. Tests set it to a fake
// (sources/fakeweb) before they start anything.
var Transport http.RoundTripper

// Now is the clock of the sync (the window of events, the stamps on sources). Tests set it.
var Now = time.Now

// The time and size limits of a request. Python's httpx has 20 s per phase (connect, read of each piece of the body)
// and no total and no size limit; the planner adds a total per request and a cap on the body, so one source can't hold
// the sync loop forever or fill the container's memory (spec: Deliberate differences). Tests change them.
var (
	// ReadIdleTimeout: nothing arrives for this long (also while waiting for the headers) and the request ends.
	ReadIdleTimeout = 20 * time.Second
	// RequestDeadline is the most a whole request may take, whatever arrives in between.
	RequestDeadline = 2 * time.Minute
	// MaxBody is the most bytes a response body may have; more is source_invalid.
	MaxBody int64 = 32 << 20
)

const (
	phaseTimeout = 20 * time.Second // dial, TLS handshake, response headers
	maxRedirects = 20
)

// The error codes a source can have.
const (
	CodeUnreachable = "source_unreachable"
	CodeAuth        = "source_auth"
	CodeNotFound    = "source_not_found"
	CodeInvalid     = "source_invalid"
	CodeKey         = "source_key"
)

// Error is a failed source: Code says how, and the error carries nothing else (no message, no cause).
type Error struct{ Code string }

func (e *Error) Error() string { return e.Code }

func fail(code string) error { return &Error{Code: code} }

// httpError is the code of a bad status.
func httpError(status int) error {
	switch status {
	case 401, 403:
		return fail(CodeAuth)
	case 404, 410:
		return fail(CodeNotFound)
	}
	return fail(CodeUnreachable)
}

var defaultTransport = sync.OnceValue(func() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: phaseTimeout, KeepAlive: 30 * time.Second}).DialContext
	t.TLSHandshakeTimeout = phaseTimeout
	t.ResponseHeaderTimeout = phaseTimeout
	return t
})

func transport() http.RoundTripper {
	if Transport != nil {
		return Transport
	}
	return defaultTransport()
}

// request is a request to a source. An address that isn't one is invalidCode (httpx's InvalidURL: Google says
// source_invalid, CalDAV source_unreachable); the parse error carries the address and is dropped.
func request(ctx context.Context, method, rawURL string, body []byte, invalidCode string) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return nil, fail(invalidCode)
	}
	req.Header.Set("User-Agent", "family-planner")
	return req, nil
}

// origin is the scheme, host and port as httpx compares them for dropping credentials.
func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	if !strings.EqualFold(a.Hostname(), b.Hostname()) {
		return false
	}
	if a.Scheme == b.Scheme && port(a) == port(b) {
		return true
	}
	return a.Scheme == "http" && b.Scheme == "https" && port(a) == "80" && port(b) == "443" // an upgrade
}

// send makes the request and follows redirects as httpx does: 303 becomes GET (HEAD stays), 301 and 302 turn only a POST
// into GET, everything else (307, 308, and PROPFIND or REPORT through a 301) keeps method and body. Up to 20 hops;
// credentials go only to the same origin.
func send(ctx context.Context, req *http.Request) (*http.Response, error) {
	c := &http.Client{Transport: transport(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for hops := 0; ; hops++ {
		resp, err := c.Do(req)
		if err != nil {
			return nil, err
		}
		code := resp.StatusCode
		location := resp.Header.Get("Location")
		if (code != 301 && code != 302 && code != 303 && code != 307 && code != 308) || location == "" {
			return resp, nil
		}
		resp.Body.Close()
		if hops >= maxRedirects {
			return nil, errors.New("too many redirects")
		}
		target, err := req.URL.Parse(location)
		if err != nil {
			return nil, err
		}
		method := req.Method
		if code == 303 && method != http.MethodHead || (code == 301 || code == 302) && method == http.MethodPost {
			method = http.MethodGet
		}
		next, err := http.NewRequestWithContext(ctx, method, target.String(), nil)
		if err != nil {
			return nil, err
		}
		next.Header = req.Header.Clone()
		if method == req.Method && req.GetBody != nil {
			if next.Body, err = req.GetBody(); err != nil {
				return nil, err
			}
			next.GetBody, next.ContentLength = req.GetBody, req.ContentLength
		} else {
			next.Header.Del("Content-Type")
			next.Header.Del("Content-Length")
			next.Header.Del("Transfer-Encoding")
		}
		if !sameOrigin(req.URL, target) {
			next.Header.Del("Authorization")
		}
		req = next
	}
}

// do sends the request and reads the answer: a network error is source_unreachable (its text has the URL and is
// dropped), a status from 400 on is its code, a body over MaxBody is source_invalid. A canceled ctx is its own error.
// The request ends when nothing arrives for ReadIdleTimeout, or after RequestDeadline in all.
func do(ctx context.Context, req *http.Request) (body []byte, header http.Header, err error) {
	inner, cancel := context.WithCancel(ctx)
	defer cancel()
	total := time.AfterFunc(RequestDeadline, cancel)
	defer total.Stop()
	idle := time.AfterFunc(ReadIdleTimeout, cancel)
	defer idle.Stop()
	failed := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fail(CodeUnreachable)
	}
	resp, err := send(inner, req.WithContext(inner))
	if err != nil {
		return nil, nil, failed()
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, nil, httpError(resp.StatusCode)
	}
	if resp.ContentLength > MaxBody {
		return nil, nil, fail(CodeInvalid)
	}
	var out bytes.Buffer
	if resp.ContentLength > 0 {
		out.Grow(int(resp.ContentLength))
	}
	chunk := make([]byte, 32<<10)
	for {
		n, err := io.LimitReader(resp.Body, MaxBody+1-int64(out.Len())).Read(chunk)
		out.Write(chunk[:n])
		idle.Reset(ReadIdleTimeout)
		if int64(out.Len()) > MaxBody {
			return nil, nil, fail(CodeInvalid)
		}
		if err == io.EOF {
			return out.Bytes(), resp.Header, nil
		}
		if err != nil {
			return nil, nil, failed()
		}
	}
}

// decodeText is httpx's response.text: the body in the charset of the Content-Type, or else as UTF-8; whatever isn't
// valid is U+FFFD. A charset the planner doesn't know counts as none.
func decodeText(body []byte, contentType string) string {
	name := charsetName(contentType)
	switch normalize(name) {
	case "":
	case "utf8", "utf_8", "u8", "utf", "cp65001":
		return utf8Replace(body)
	case "ascii", "us_ascii", "646", "ansi_x3.4_1968", "iso646_us", "us":
		out := []rune(nil)
		for _, b := range body {
			if b < 0x80 {
				out = append(out, rune(b))
			} else {
				out = append(out, '\uFFFD')
			}
		}
		return string(out)
	default:
		if enc := lookupCharset(name); enc != nil {
			if out, err := enc.NewDecoder().Bytes(body); err == nil {
				return string(out)
			}
		}
	}
	return utf8Replace(body)
}

// charsetName is the charset the Content-Type names ("" when it has none), as httpx reads it.
func charsetName(contentType string) string {
	_, params, ok := strings.Cut(contentType, ";")
	if !ok {
		return ""
	}
	for _, param := range strings.Split(params, ";") {
		name, value, found := strings.Cut(param, "=")
		if found && strings.ToLower(pytext.Strip(name)) == "charset" {
			return strings.Trim(pytext.Strip(value), `"'`)
		}
	}
	return ""
}

// normalize is how Python's codecs.lookup reads a name: lower case, hyphens and spaces as underscores.
func normalize(name string) string {
	return strings.NewReplacer("-", "_", " ", "_").Replace(strings.ToLower(pytext.Strip(name)))
}

// lookupCharset finds the encoding of a charset name, nil when it is none the planner knows. Python's aliases come
// first (ISO-8859-1 and "latin-1" are real Latin-1, not the browsers' Windows-1252), then the IANA names, then the
// WHATWG labels; the labels that mean "replacement" are no encoding.
func lookupCharset(name string) encoding.Encoding {
	switch normalize(name) {
	case "":
		return nil
	case "latin1", "latin_1", "latin", "l1", "iso8859_1", "iso_8859_1", "iso8859", "8859", "cp819", "iso_ir_100", "ibm819":
		return charmap.ISO8859_1
	case "cp1252", "windows_1252", "1252":
		return charmap.Windows1252
	}
	for _, try := range []func(string) (encoding.Encoding, error){ianaindex.IANA.Encoding, htmlindex.Get} {
		if enc, err := try(name); err == nil && enc != nil && enc != encoding.Replacement {
			return enc
		}
	}
	return nil
}

// utf8Replace is bytes.decode("utf-8", "replace"): one U+FFFD for each byte that can't start or continue a character,
// and one for a character cut short (the maximal part of it that was valid).
func utf8Replace(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var out strings.Builder
	out.Grow(len(b))
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError || size > 1 {
			out.Write(b[i : i+size])
			i += size
			continue
		}
		out.WriteString("\uFFFD")
		i += truncatedLength(b[i:])
	}
	return out.String()
}

// truncatedLength is how many bytes at the start of b are the beginning of a valid character that then breaks off, at
// least 1.
func truncatedLength(b []byte) int {
	lo, hi := byte(0x80), byte(0xBF) // the range of the second byte (Unicode's table 3-7)
	need := 0
	switch c := b[0]; {
	case c >= 0xC2 && c <= 0xDF:
		need = 1
	case c == 0xE0:
		need, lo = 2, 0xA0
	case c >= 0xE1 && c <= 0xEC, c == 0xEE, c == 0xEF:
		need = 2
	case c == 0xED:
		need, hi = 2, 0x9F
	case c == 0xF0:
		need, lo = 3, 0x90
	case c >= 0xF1 && c <= 0xF3:
		need = 3
	case c == 0xF4:
		need, hi = 3, 0x8F
	default:
		return 1
	}
	n := 1
	for ; n <= need && n < len(b); n++ {
		if b[n] < lo || b[n] > hi {
			break
		}
		lo, hi = 0x80, 0xBF
	}
	return n
}
