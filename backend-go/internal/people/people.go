// Package people is the planner's people: everyone the family hub lets use the planner gets a row, linked by hub_id;
// name, role, colour, language and theme follow the hub (app/hub_people.py). A row the hub no longer lists is hidden
// (is_active false). The wall has no login, so the list is refreshed with the login of whoever uses the settings.
package people

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/mattn/go-sqlite3"

	"github.com/frankandreas/family-hub/go/hub"

	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/store"
)

const (
	RefreshSeconds = 60
	// BackoffSeconds: after the hub failed to answer, the next try waits this long (requests go on with the people
	// kept here).
	BackoffSeconds = 10
)

// Person is a row of the people table.
type Person struct {
	ID    int // the planner's own id
	HubID int
	Name  string
	// Role is "PARENT" or "CHILD"
	Role     string
	Color    *string
	Language *string
	Theme    *string
	IsActive bool
}

func (p Person) IsParent() bool { return p.Role == "PARENT" }

func optional(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	return &s.String
}

// FromRow is the person a row of the table stands for.
func FromRow(row q.Person) Person {
	return Person{
		ID: int(row.ID), HubID: int(row.HubID), Name: row.Name, Role: row.Role,
		Color: optional(row.Color), Language: optional(row.Language), Theme: optional(row.Theme), IsActive: row.IsActive,
	}
}

// RoleFromHub is the hub's role; one the planner doesn't know counts as a child (no settings).
func RoleFromHub(role string) string {
	if role == "PARENT" {
		return "PARENT"
	}
	return "CHILD"
}

// Active is the active person with this hub id (ok false: none).
func Active(ctx context.Context, queries *q.Queries, hubID int) (Person, bool, error) {
	row, err := queries.ActivePersonByHubID(ctx, int64(hubID))
	if errors.Is(err, sql.ErrNoRows) {
		return Person{}, false, nil
	}
	if err != nil {
		return Person{}, false, err
	}
	return FromRow(row), true, nil
}

// People refreshes the people from the hub: at most every RefreshSeconds unless forced, one refresh at a time. The
// state (when the last refresh finished, whether one is running) belongs to the value, so each test has its own.
type People struct {
	DB  *sql.DB
	Hub *hub.Client
	Log *slog.Logger

	mu sync.Mutex
	// last is when the last refresh finished; zero: not yet. (time.Now carries the monotonic clock.)
	last time.Time
	// running is closed when the running refresh ends; nil: none. A channel rather than a sync.Cond, so a waiter can
	// stop after a timeout.
	running chan struct{}
}

// New is the people of the app's database, refreshed through client.
func New(conn *sql.DB, client *hub.Client, log *slog.Logger) *People {
	return &People{DB: conn, Hub: client, Log: log}
}

// Forget makes the next chance refresh (tests).
func (p *People) Forget() {
	p.mu.Lock()
	p.last = time.Time{}
	p.mu.Unlock()
}

// Refresh takes the planner's people from the hub, at most every RefreshSeconds unless forced. When the hub answers
// no one (the asking person has no access), nothing changes. One refresh at a time: other requests meanwhile go on
// with the people kept here instead of waiting for a slow hub. Returns whether it went to the hub (false: skipped).
// The hub is asked outside any transaction; the request hanging up doesn't stop a refresh half way.
func (p *People) Refresh(ctx context.Context, login hub.Login, force bool) (bool, error) {
	p.mu.Lock()
	if p.running != nil || (!force && !p.last.IsZero() && time.Since(p.last) < RefreshSeconds*time.Second) {
		p.mu.Unlock()
		return false, nil
	}
	done := make(chan struct{})
	p.running = done
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.running = nil
		close(done)
		p.mu.Unlock()
	}()
	return true, p.fetchAndApply(context.WithoutCancel(ctx), login)
}

func (p *People) fetchAndApply(ctx context.Context, login hub.Login) error {
	fetched, err := p.Hub.FetchPeople(login)
	if err != nil {
		if errors.Is(err, hub.ErrUnavailable) {
			p.mu.Lock()
			p.last = time.Now().Add(-(RefreshSeconds - BackoffSeconds) * time.Second)
			p.mu.Unlock()
		}
		return err
	}
	if len(fetched) == 0 {
		return nil
	}
	err = p.apply(ctx, fetched)
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrConstraint {
		// Another process got there first: start from what it wrote
		err = p.apply(ctx, fetched)
	}
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.last = time.Now()
	p.mu.Unlock()
	return nil
}

// WaitForRunning waits until a refresh another request is running has finished, at most timeout. Only for a person
// the app doesn't know yet: their first requests often come together, and the one that didn't refresh would answer
// "no access" a moment before the other one adds them. Everyone else goes on without waiting (one refresh at a time).
func (p *People) WaitForRunning(timeout time.Duration) {
	p.mu.Lock()
	running := p.running
	p.mu.Unlock()
	if running == nil {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-running:
	case <-timer.C:
	}
}

func language(l string) sql.NullString {
	return sql.NullString{String: l, Valid: l == "de" || l == "en"}
}

// nullable: the hub's "" (no colour, no theme) is NULL here. Python's client tells "" from null; hub client v0.2.0
// doesn't (a difference noted in the design).
func nullable(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

// apply is one transaction: the listed people are added or updated and active, the others hidden.
func (p *People) apply(ctx context.Context, listed []hub.Person) error {
	return store.InTx(ctx, p.DB, func(tx *q.Queries) error {
		rows, err := tx.AllPeople(ctx)
		if err != nil {
			return err
		}
		byHub := map[int64]q.Person{}
		for _, row := range rows {
			byHub[row.HubID] = row
		}
		seen := map[int64]bool{}
		for _, person := range listed {
			seen[int64(person.ID)] = true
			color, lang, theme := nullable(person.Color), language(person.Language), nullable(person.Theme)
			role := RoleFromHub(person.Role)
			if row, ok := byHub[int64(person.ID)]; ok {
				err = tx.UpdatePersonFromHub(ctx, q.UpdatePersonFromHubParams{
					Name: person.Name, Role: role, Color: color, Language: lang, Theme: theme, ID: row.ID,
				})
			} else {
				err = tx.InsertPerson(ctx, q.InsertPersonParams{
					HubID: int64(person.ID), Name: person.Name, Role: role, Color: color, Language: lang, Theme: theme,
				})
			}
			if err != nil {
				return err
			}
		}
		for _, row := range rows {
			if !seen[row.HubID] {
				if err := tx.HidePerson(ctx, row.ID); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
