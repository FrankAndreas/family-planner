package api

// The parents' calendar sources (settings_api.py): where calendars come from, and the calendars of each. A login is tried
// before it is saved and never sent back: the answers say only that one is stored.
//
// Checking a source, discovering the account's calendars and syncing all call another server: never inside a
// transaction (there is one connection). An answer carries a source's error code and nothing else of what went wrong.
// A write goes on when the client hangs up, as Python's thread did.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-planner/backend-go/internal/apierr"
	"github.com/frankandreas/family-planner/backend-go/internal/crypto"
	"github.com/frankandreas/family-planner/backend-go/internal/db"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/pytext"
	"github.com/frankandreas/family-planner/backend-go/internal/sources"
	"github.com/frankandreas/family-planner/backend-go/internal/store"
)

type sourceIDInput struct {
	ID int64 `path:"source_id"`
}

func (s *server) registerSources() {
	loggedIn(s, huma.Operation{
		OperationID: "sources", Method: http.MethodGet, Path: "/api/sources", Tags: []string{"settings"},
		Summary: "Sources",
	}, true, func(ctx context.Context, _ *struct{}) (*struct{ Body []SourceOut }, error) {
		rows, err := q.New(s.DB).AllSources(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]SourceOut, 0, len(rows))
		for _, row := range rows {
			item, err := s.sourceOut(ctx, row)
			if err != nil {
				return nil, err
			}
			out = append(out, item)
		}
		return &struct{ Body []SourceOut }{out}, nil
	})

	loggedIn(s, huma.Operation{
		OperationID: "add_source", Method: http.MethodPost, Path: "/api/sources", Tags: []string{"settings"},
		Summary: "Add Source", DefaultStatus: http.StatusCreated,
	}, true, func(ctx context.Context, in *struct{ Body SourceIn }) (*struct{ Body SourceOut }, error) {
		// Huma's one-of check lets a null kind through (it is no string to tell the two apart by)
		if in.Body.Kind != kindGoogle && in.Body.Kind != kindICloud {
			return nil, &apierr.Error{Status: http.StatusUnprocessableEntity, Detail: []apierr.ValidationItem{
				{Type: "union_tag_invalid", Loc: []any{"body"}, Msg: "Input tag does not match any of the expected tags: 'google_ical', 'icloud_caldav'"},
			}}
		}
		out, err := s.addSource(context.WithoutCancel(ctx), in.Body)
		if err != nil {
			return nil, err
		}
		return &struct{ Body SourceOut }{out}, nil
	})

	loggedIn(s, huma.Operation{
		OperationID: "patch_source", Method: http.MethodPatch, Path: "/api/sources/{source_id}", Tags: []string{"settings"},
		Summary: "Patch Source",
	}, true, func(ctx context.Context, in *struct {
		ID   int64 `path:"source_id"`
		Body SourcePatch
	}) (*struct{ Body SourceOut }, error) {
		out, err := s.patchSource(context.WithoutCancel(ctx), in.ID, in.Body)
		if err != nil {
			return nil, err
		}
		return &struct{ Body SourceOut }{out}, nil
	})

	loggedIn(s, huma.Operation{
		OperationID: "delete_source", Method: http.MethodDelete, Path: "/api/sources/{source_id}", Tags: []string{"settings"},
		Summary: "Delete Source", DefaultStatus: http.StatusNoContent,
	}, true, func(ctx context.Context, in *sourceIDInput) (*struct{}, error) {
		// Its calendars and their series go with it
		n, err := q.New(s.DB).DeleteSource(context.WithoutCancel(ctx), in.ID)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, notFound()
		}
		return &struct{}{}, nil
	})

	loggedIn(s, huma.Operation{
		OperationID: "sync_source", Method: http.MethodPost, Path: "/api/sources/{source_id}/sync", Tags: []string{"settings"},
		Summary: "Sync Source",
	}, true, func(ctx context.Context, in *sourceIDInput) (*struct{ Body SourceOut }, error) {
		ctx = context.WithoutCancel(ctx)
		if _, err := q.New(s.DB).GetSource(ctx, in.ID); err != nil {
			return nil, noRows(err)
		}
		out, err := s.syncAndRead(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		return &struct{ Body SourceOut }{out}, nil
	})
}

// noRows is 404 for a row that isn't there, any other error as it is.
func noRows(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return notFound()
	}
	return err
}

// tried is a source check's failure as the answer: a source's own error is its code as a 422. Anything else (a
// canceled request, a bug) is an error 500, and its text goes nowhere: it may carry an address.
func tried(err error) error {
	var failure *sources.Error
	if errors.As(err, &failure) {
		return unprocessable(failure.Code)
	}
	if errors.Is(err, sources.ErrSourceGone) {
		return notFound()
	}
	return err
}

// timeOf is a stored time for the answer (nil: none).
func timeOf(t db.NullUTCTime) *db.UTCTime {
	if !t.Valid {
		return nil
	}
	at := t.V
	return &at
}

func textOf(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	return &s.String
}

func (s *server) sourceOut(ctx context.Context, row q.Source) (SourceOut, error) {
	calendars, err := q.New(s.DB).CalendarsOfSource(ctx, row.ID)
	if err != nil {
		return SourceOut{}, err
	}
	// By name, then id (bytewise, as Python orders code points)
	slices.SortFunc(calendars, func(a, b q.Calendar) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return int(a.ID - b.ID)
	})
	out := SourceOut{
		ID: row.ID, Kind: row.Kind, Name: row.Name, HasCredential: true, LastSuccessAt: timeOf(row.LastSuccessAt),
		LastError: textOf(row.LastError), Calendars: make([]SourceCalendarOut, 0, len(calendars)),
	}
	for _, c := range calendars {
		out.Calendars = append(out.Calendars, calendarOut(c))
	}
	return out, nil
}

func calendarOut(c q.Calendar) SourceCalendarOut {
	out := SourceCalendarOut{ID: c.ID, Name: c.Name, Enabled: c.Enabled, Visible: c.Visible, Color: textOf(c.Color)}
	if c.PersonID.Valid {
		out.PersonID = &c.PersonID.Int64
	}
	return out
}

// readSource is the source as it is now (404: it is gone).
func (s *server) readSource(ctx context.Context, id int64) (SourceOut, error) {
	row, err := q.New(s.DB).GetSource(ctx, id)
	if err != nil {
		return SourceOut{}, noRows(err)
	}
	return s.sourceOut(ctx, row)
}

// syncAndRead syncs the source now (its result, good or bad, is stored on it) and reads it. A source a parent deleted
// meanwhile is 404, as if the delete had come a moment before the request.
func (s *server) syncAndRead(ctx context.Context, id int64) (SourceOut, error) {
	if err := sources.SyncSource(ctx, s.DB, id, true); err != nil {
		return SourceOut{}, tried(err)
	}
	return s.readSource(ctx, id)
}

// login is the JSON an iCloud source keeps as its credential.
type login struct {
	AppleID  string `json:"apple_id"`
	Password string `json:"password"`
}

func (l login) encrypted() (string, error) {
	var text bytes.Buffer
	enc := json.NewEncoder(&text)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(l); err != nil {
		return "", err
	}
	return crypto.Encrypt(strings.TrimSuffix(text.String(), "\n"))
}

func (s *server) addSource(ctx context.Context, in SourceIn) (SourceOut, error) {
	queries := q.New(s.DB)
	var id int64
	if in.Kind == kindGoogle {
		if _, err := sources.CheckGoogle(ctx, in.URL); err != nil {
			return SourceOut{}, tried(err)
		}
		token, err := crypto.Encrypt(sources.GoogleAddress(in.URL))
		if err != nil {
			return SourceOut{}, err
		}
		if id, err = queries.InsertSource(ctx, q.InsertSourceParams{Kind: in.Kind, Name: in.Name, Credential: token}); err != nil {
			return SourceOut{}, err
		}
		return s.syncAndRead(ctx, id)
	}
	appleID := pytext.Strip(in.AppleID)
	home, found, err := sources.Discover(ctx, appleID, in.Password)
	if err != nil {
		return SourceOut{}, tried(err)
	}
	token, err := login{appleID, in.Password}.encrypted()
	if err != nil {
		return SourceOut{}, err
	}
	err = store.InTx(ctx, s.DB, func(tx *q.Queries) error {
		var err error
		id, err = tx.InsertSource(ctx, q.InsertSourceParams{
			Kind: in.Kind, Name: in.Name, Credential: token, BaseUrl: sql.NullString{String: home, Valid: true},
			LastSuccessAt: db.NullUTCTime{V: db.UTCTime{Time: sources.Now().UTC()}, Valid: true},
		})
		if err != nil {
			return err
		}
		// Found calendars wait for a parent's tick
		for _, remote := range found {
			if _, err := tx.InsertCalendar(ctx, q.InsertCalendarParams{
				SourceID: id, RemoteID: remote.Href, Name: remote.Name, Enabled: false,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return SourceOut{}, err
	}
	return s.readSource(ctx, id)
}

func (s *server) patchSource(ctx context.Context, id int64, in SourcePatch) (SourceOut, error) {
	queries := q.New(s.DB)
	row, err := queries.GetSource(ctx, id)
	if err != nil {
		return SourceOut{}, noRows(err)
	}
	// Everything that can fail is tried first (no download inside a transaction), so a refusal saves nothing
	var newCredential *string
	var newHome string
	switch {
	case row.Kind == kindGoogle && in.URL != nil:
		if _, err := sources.CheckGoogle(ctx, *in.URL); err != nil {
			return SourceOut{}, tried(err)
		}
		token, err := crypto.Encrypt(sources.GoogleAddress(*in.URL))
		if err != nil {
			return SourceOut{}, err
		}
		newCredential = &token
	case row.Kind == kindICloud && (in.AppleID != nil || in.Password != nil):
		var old login
		if in.AppleID == nil || in.Password == nil {
			plain, err := crypto.Decrypt(row.Credential)
			if errors.Is(err, crypto.ErrCannotDecrypt) {
				return SourceOut{}, unprocessable(sources.CodeKey)
			}
			if err != nil {
				return SourceOut{}, err
			}
			// A credential without the keys is Python's KeyError: an error 500
			var stored struct {
				AppleID  *string `json:"apple_id"`
				Password *string `json:"password"`
			}
			if err := json.Unmarshal([]byte(plain), &stored); err != nil || stored.AppleID == nil || stored.Password == nil {
				return SourceOut{}, errors.New("a stored login without its Apple ID or password")
			}
			old = login{*stored.AppleID, *stored.Password}
		}
		next := login{AppleID: old.AppleID, Password: old.Password}
		if in.AppleID != nil {
			next.AppleID = *in.AppleID
		}
		if in.Password != nil {
			next.Password = *in.Password
		}
		next.AppleID = pytext.Strip(next.AppleID)
		home, _, err := sources.Discover(ctx, next.AppleID, next.Password)
		if err != nil {
			return SourceOut{}, tried(err)
		}
		token, err := next.encrypted()
		if err != nil {
			return SourceOut{}, err
		}
		newCredential, newHome = &token, home
	}
	err = store.InTx(ctx, s.DB, func(tx *q.Queries) error {
		if in.Name != nil {
			if err := tx.SetSourceName(ctx, q.SetSourceNameParams{Name: *in.Name, ID: id}); err != nil {
				return err
			}
			if row.Kind == kindGoogle {
				if err := tx.SetCalendarNamesOfSource(ctx, q.SetCalendarNamesOfSourceParams{Name: *in.Name, SourceID: id}); err != nil {
					return err
				}
			}
		}
		switch {
		case newCredential != nil && row.Kind == kindGoogle:
			return tx.SetSourceAddress(ctx, q.SetSourceAddressParams{Credential: *newCredential, ID: id})
		case newCredential != nil:
			return tx.SetSourceLogin(ctx, q.SetSourceLoginParams{
				Credential: *newCredential, BaseUrl: sql.NullString{String: newHome, Valid: true}, ID: id})
		}
		return nil
	})
	if err != nil {
		return SourceOut{}, err
	}
	// Any of the three, whatever the kind, syncs (as Python does)
	if in.URL != nil || in.AppleID != nil || in.Password != nil {
		return s.syncAndRead(ctx, id)
	}
	return s.readSource(ctx, id)
}
