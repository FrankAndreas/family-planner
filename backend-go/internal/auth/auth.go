// Package auth says who is logged in, for the settings: the family hub's login, as in the sibling apps (app/auth.py).
//
// Viewing needs no login. At home the browser sends the hub's cookie hub_session (set for local.<domain>, so every
// family app gets it); tests and scripts may send the same token as Authorization: Bearer. Requests from outside never
// get this far: the home-only check in package api refuses everything that carries Cf-Connecting-Ip.
package auth

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/frankandreas/family-hub/go/hub"

	"github.com/frankandreas/family-planner/backend-go/internal/apierr"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/people"
	"github.com/frankandreas/family-planner/backend-go/internal/pytext"
)

const (
	CookieName = "hub_session"
	// CSRFHeader: with the cookie, a change must carry this header. Another site can make the browser send the
	// cookie (sibling apps share the site), but not a custom header without this app allowing it.
	CSRFHeader = "X-Requested-With"
	CSRFValue  = "planner"
	// RenewHeader: the hub login is in its last week; the page sends the browser once through the hub, which renews
	// it (api.ts).
	RenewHeader = "X-Hub-Renew"
)

var safeMethods = map[string]bool{http.MethodGet: true, http.MethodHead: true, http.MethodOptions: true}

// look is the login's look: theme and colour, "" for none.
type look struct{ theme, color string }

type forcedKey struct {
	person int
	login  string // hub.Key of the login
}

// Auth resolves the requests' logins. It owns the app's People and the memory of forced refreshes, so each test starts
// afresh.
type Auth struct {
	DB     *sql.DB
	Hub    *hub.Client
	People *people.People
	Log    *slog.Logger

	mu sync.Mutex
	// The login look (theme, colour) a people refresh was last forced for, per person and login: one person's logins
	// on several devices can carry different looks and mustn't take turns forcing (family-sized, so never pruned)
	forcedFor map[forcedKey]look
}

// New is the login of the app's database, asked through client, with its own People.
func New(conn *sql.DB, client *hub.Client, log *slog.Logger) *Auth {
	return &Auth{DB: conn, Hub: client, People: people.New(conn, client, log), Log: log}
}

func (a *Auth) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

// Forget drops the memory of forced refreshes (tests).
func (a *Auth) Forget() {
	a.mu.Lock()
	a.forcedFor = nil
	a.mu.Unlock()
}

func (a *Auth) forced(key forcedKey) (look, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	l, ok := a.forcedFor[key]
	return l, ok
}

func (a *Auth) setForced(key forcedKey, l look) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.forcedFor == nil {
		a.forcedFor = map[forcedKey]look{}
	}
	a.forcedFor[key] = l
}

func (a *Auth) settled(key forcedKey) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.forcedFor, key)
}

// RequestLogin is the request's hub login (nil: none), and whether it came as the cookie (then a change needs the
// header).
func RequestLogin(r *http.Request) (*hub.Login, bool) {
	scheme, value, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if strings.EqualFold(scheme, "bearer") && pytext.Strip(value) != "" {
		return &hub.Login{Token: pytext.Strip(value)}, false
	}
	// Of two cookies with one name the last counts, as Starlette's cookie parser has it
	token := ""
	for _, cookie := range r.Cookies() {
		if cookie.Name == CookieName {
			token = cookie.Value
		}
	}
	if token != "" {
		return &hub.Login{Token: token}, true
	}
	return nil, false
}

func notLoggedIn() error {
	return &apierr.Error{
		Status: http.StatusUnauthorized, Detail: "not_logged_in", Headers: http.Header{"Www-Authenticate": {"Bearer"}},
	}
}

func noAccess() error { return apierr.New(http.StatusForbidden, "no_access", nil) }

// Resolve is the person behind the request's login, and whether the hub login asks to be renewed (auth._resolve). The
// errors are the API's answers: 401 not_logged_in (with WWW-Authenticate), 403 csrf, 403 no_access, 503
// hub_unavailable; anything else is an error 500.
func (a *Auth) Resolve(r *http.Request) (people.Person, bool, error) {
	login, fromCookie := RequestLogin(r)
	if login == nil {
		return people.Person{}, false, notLoggedIn()
	}
	if fromCookie && !safeMethods[r.Method] && r.Header.Get(CSRFHeader) != CSRFValue {
		return people.Person{}, false, apierr.New(http.StatusForbidden, "csrf", nil)
	}
	person, renew, err := a.resolve(r.Context(), *login)
	if errors.Is(err, hub.ErrUnavailable) {
		// The error's text names the hub's address at most, never the login
		a.log().Warn("The family hub can't be reached", "error", err)
		return people.Person{}, false, apierr.New(http.StatusServiceUnavailable, "hub_unavailable", nil)
	}
	return person, renew, err
}

func (a *Auth) active(ctx context.Context, hubID int) (people.Person, bool, error) {
	return people.Active(ctx, q.New(a.DB), hubID)
}

func (a *Auth) resolve(ctx context.Context, login hub.Login) (people.Person, bool, error) {
	none := people.Person{}
	session, err := a.Hub.Session(login)
	if err != nil {
		return none, false, err
	}
	person := session.Person
	if person == nil {
		return none, false, notLoggedIn()
	}
	if !session.Access {
		return none, false, noAccess()
	}
	// The routine refresh: at most once a minute, and not when another request is on it
	if _, err := a.People.Refresh(ctx, login, false); err != nil {
		return none, false, err
	}
	row, found, err := a.active(ctx, person.ID)
	if err != nil {
		return none, false, err
	}
	// Given access a moment ago, or the role or name changed: the people kept here are older than that
	stale := !found || row.Role != people.RoleFromHub(person.Role) || row.Name != person.Name
	// The look (theme, colour) differs: refreshed once per person and login look. When the kept login is the older
	// one, another refresh can't settle it, and it would cost a hub call on every request
	seen := look{person.Theme, person.Color}
	key := forcedKey{person.ID, hub.Key(login)}
	differs := found && (look{deref(row.Theme), deref(row.Color)}) != seen
	if !differs {
		// Settled: a look set back to an earlier one must be forced anew
		a.settled(key)
	}
	was, wasForced := a.forced(key)
	forceLook := differs && !(wasForced && was == seen)
	if stale || forceLook {
		ran, err := a.People.Refresh(ctx, login, true)
		if err != nil {
			// Only the look differs (the kept login can be older than the people): the person kept here still
			// answers during an outage
			if !errors.Is(err, hub.ErrUnavailable) || stale {
				return none, false, err
			}
			ran = true
		}
		switch {
		case forceLook && ran:
			a.setForced(key, seen)
		case forceLook:
			// Skipped, another refresh is running and may have fetched before the change: wait, and force again at
			// the next request
			a.People.WaitForRunning(hub.TimeoutSeconds * time.Second)
		}
		if row, found, err = a.active(ctx, person.ID); err != nil {
			return none, false, err
		}
	}
	if !found {
		// Another request of theirs was refreshing at the same moment: wait for it, then look again
		a.People.WaitForRunning(hub.TimeoutSeconds * time.Second)
		if row, found, err = a.active(ctx, person.ID); err != nil {
			return none, false, err
		}
	}
	if !found {
		return none, false, noAccess()
	}
	return row, session.Renew, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

type personKey struct{}

// PersonFrom is the person Middleware resolved for the request.
func PersonFrom(ctx context.Context) people.Person { return ctx.Value(personKey{}).(people.Person) }

// Middleware is the Huma operation middleware of the routes behind the login: it resolves the person (PersonFrom), sets
// X-Hub-Renew when the hub asks, or answers the error. parentOnly adds the rule of require_parent: 403 parents_only.
func (a *Auth) Middleware(api huma.API, parentOnly bool) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		r, _ := humago.Unwrap(ctx)
		person, renew, err := a.Resolve(r)
		if err == nil && parentOnly && !person.IsParent() {
			err = apierr.New(http.StatusForbidden, "parents_only", nil)
		}
		if err != nil {
			apierr.Write(api, ctx, err)
			return
		}
		if renew {
			ctx = &renewing{ctx}
		}
		next(huma.WithValue(ctx, personKey{}, person))
	}
}

// renewing adds X-Hub-Renew to an answer that went well: an error answer doesn't ask for the renewal (the next
// request will), as FastAPI drops the headers set on its response when the route raises.
type renewing struct{ inner }

// inner names the embedded context otherwise than Context, which huma.Context has as a method
type inner = huma.Context

func (c *renewing) SetStatus(code int) {
	if code < http.StatusBadRequest {
		c.inner.SetHeader(RenewHeader, "1")
	}
	c.inner.SetStatus(code)
}

// Unwrap lets humago.Unwrap reach the request.
func (c *renewing) Unwrap() huma.Context { return c.inner }
