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
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/ianaindex"

	"github.com/frankandreas/family-planner/backend-go/internal/pytext"
)

// Transport is what all requests to sources go through; nil is the default transport. Tests set it to a fake
// (sources/fakeweb) before they start anything.
var Transport http.RoundTripper

// Now is the clock of the sync (the window of events, the stamps on sources). Tests set it.
var Now = time.Now

const (
	timeoutSeconds = 20
	maxRedirects   = 20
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

func client() *http.Client {
	rt := Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	return &http.Client{
		Transport: rt,
		Timeout:   timeoutSeconds * time.Second,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return errors.New("too many redirects") // never shown: do() turns every failure into a code
			}
			return nil
		},
	}
}

// request is a request to a source. An address that isn't one is source_invalid (httpx's InvalidURL); the parse error
// carries the address and is dropped.
func request(ctx context.Context, method, rawURL string, body []byte) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return nil, fail(CodeInvalid)
	}
	req.Header.Set("User-Agent", "family-planner")
	return req, nil
}

// do sends the request and reads the answer: a network error is source_unreachable (its text has the URL and is
// dropped), a status from 400 on is its code. A canceled ctx is its own error.
func do(ctx context.Context, req *http.Request) (body []byte, header http.Header, err error) {
	resp, err := client().Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, fail(CodeUnreachable)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, nil, httpError(resp.StatusCode)
	}
	body, err = io.ReadAll(resp.Body)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, fail(CodeUnreachable)
	}
	return body, resp.Header, nil
}

// decodeText is httpx's response.text: the body in the charset of the Content-Type, or else as UTF-8; whatever isn't
// valid is U+FFFD. A charset the planner doesn't know counts as none.
func decodeText(body []byte, contentType string) string {
	if enc := charsetEncoding(contentType); enc != nil {
		if out, err := enc.NewDecoder().Bytes(body); err == nil {
			return string(out)
		}
	}
	return utf8Replace(body)
}

// charsetEncoding is the encoding the Content-Type's charset names, nil when it has none or it is unknown (httpx's
// charset_encoding with codecs.lookup).
func charsetEncoding(contentType string) encoding.Encoding {
	_, params, ok := strings.Cut(contentType, ";")
	if !ok {
		return nil
	}
	for _, param := range strings.Split(params, ";") {
		name, value, found := strings.Cut(param, "=")
		if !found || strings.ToLower(pytext.Strip(name)) != "charset" {
			continue
		}
		return lookupCharset(strings.Trim(pytext.Strip(value), `"'`))
	}
	return nil
}

// lookupCharset finds a charset by its IANA name first (ISO-8859-1 is Latin-1, not the browsers' Windows-1252, as in
// Python), then by the WHATWG labels.
func lookupCharset(name string) encoding.Encoding {
	if name == "" {
		return nil
	}
	if enc, err := ianaindex.IANA.Encoding(name); err == nil && enc != nil {
		return enc
	}
	if enc, err := htmlindex.Get(name); err == nil {
		return enc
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
