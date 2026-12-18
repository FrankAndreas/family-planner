package sources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/ics"
	"github.com/frankandreas/family-planner/backend-go/internal/memtrim"
	"github.com/frankandreas/family-planner/backend-go/internal/pytext"
)

// googleRemoteID is the one calendar of a Google source.
const googleRemoteID = "ics"

// GoogleAddress is the address to download: webcal:// is https://.
func GoogleAddress(url string) string {
	url = pytext.Strip(url)
	if len(url) >= len("webcal://") && strings.EqualFold(url[:len("webcal://")], "webcal://") {
		return "https://" + url[len("webcal://"):]
	}
	return url
}

func download(ctx context.Context, url string) (string, error) {
	req, err := request(ctx, "GET", GoogleAddress(url), nil, CodeInvalid)
	if err != nil {
		return "", err
	}
	body, header, err := do(ctx, req)
	if err != nil {
		return "", err
	}
	return decodeText(body, header.Get("Content-Type")), nil
}

func parseWindow(text string, now time.Time) ([]ics.Series, error) {
	start, end := config.Window(now)
	series, err := ics.Parse(text, [2]time.Time{start, end}, config.TZ())
	if errors.Is(err, ics.ErrNotACalendar) {
		return nil, fail(CodeInvalid)
	}
	return series, err
}

// CheckGoogle tries an address before it is saved: its events in the window.
func CheckGoogle(ctx context.Context, url string) ([]ics.Series, error) {
	defer memtrim.Soon() // the feed was downloaded and parsed: give the memory back a moment after the answer
	text, err := download(ctx, url)
	if err != nil {
		return nil, err
	}
	return parseWindow(text, Now())
}

func syncGoogle(ctx context.Context, conn dbConn, src q.Source, force bool) error {
	url, err := credential(src)
	if err != nil {
		return err
	}
	text, err := download(ctx, url)
	if err != nil {
		return err
	}
	now := Now()
	// With the window's first day in it, an unchanged feed is still read once a day as the window moves on
	start, _ := config.Window(now)
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\n%s", start.Format("2006-01-02"), text)))
	digest := hex.EncodeToString(sum[:])
	calendars, err := q.New(conn).CalendarsOfSource(ctx, src.ID)
	if err != nil {
		return err
	}
	var calendar *q.Calendar
	for i := range calendars {
		if calendars[i].RemoteID == googleRemoteID {
			calendar = &calendars[i]
			break
		}
	}
	if calendar != nil && src.ContentHash.Valid && src.ContentHash.String == digest && !force {
		return nil
	}
	series, err := parseWindow(text, now)
	if err != nil {
		return err
	}
	return inTx(ctx, conn, func(tx *q.Queries) error {
		if err := sourceStillThere(ctx, tx, src.ID); err != nil {
			return err
		}
		var calendarID int64
		if calendar == nil {
			calendarID, err = tx.InsertCalendar(ctx, q.InsertCalendarParams{
				SourceID: src.ID, RemoteID: googleRemoteID, Name: src.Name, Enabled: true})
			if err != nil {
				return err
			}
		} else {
			calendarID = calendar.ID
		}
		if err := replaceSeries(ctx, tx, calendarID, series, nil); err != nil {
			return err
		}
		return tx.SetSourceContentHash(ctx, q.SetSourceContentHashParams{
			ContentHash: nullString(digest), ID: src.ID})
	})
}
