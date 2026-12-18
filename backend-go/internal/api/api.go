// Package api builds the HTTP handler: the planner's routes, served with Huma on net/http, behind the home-only check.
package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/frankandreas/family-hub/go/hub"

	"github.com/frankandreas/family-planner/backend-go/internal/auth"
	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/memtrim"
)

// Deps is what the handlers need. Its fields come with the parts that use them.
type Deps struct {
	DB *sql.DB
	// Hub is the family hub as the planner sees it (nil: the real one, "planner" as the app's key).
	Hub *hub.Client
	// Auth resolves the logins and owns the people refresh (nil: a new one for DB and Hub).
	Auth *auth.Auth
}

type healthOutput struct {
	// Any JSON in the document
	Body any
}

// New returns the API handler. Everything goes through the home-only check (homeOnly) but /health.
func New(deps Deps) http.Handler {
	_, mux := newServer(deps)
	return Track(homeOnly(trimAfterBigEvents(mux)))
}

// Document is the API's OpenAPI document, as JSON (served at /openapi.json too).
func Document() ([]byte, error) {
	s, _ := newServer(Deps{})
	return json.MarshalIndent(s.api.OpenAPI(), "", "  ")
}

type server struct {
	Deps
	api huma.API
}

// loggedIn registers an operation behind the hub login (and the change header of a cookie login); parentOnly adds the
// parents' rule. Viewing (the wall's routes) needs no login and doesn't use it.
func loggedIn[I, O any](s *server, op huma.Operation, parentOnly bool, handler func(context.Context, *I) (*O, error)) {
	op.Middlewares = append(op.Middlewares, s.Auth.Middleware(s.api, parentOnly))
	huma.Register(s.api, op, handler)
}

func newServer(deps Deps) (*server, *http.ServeMux) {
	if deps.Hub == nil {
		deps.Hub = &hub.Client{DefaultAppKey: "planner"}
	}
	if deps.Auth == nil {
		deps.Auth = auth.New(deps.DB, deps.Hub, nil)
	}
	mux := http.NewServeMux()
	s := &server{Deps: deps, api: humago.New(mux, newConfig())}
	huma.Register(s.api, huma.Operation{
		OperationID: "health",
		Method:      http.MethodGet,
		Path:        "/health",
	}, func(ctx context.Context, _ *struct{}) (*healthOutput, error) {
		return &healthOutput{Body: map[string]string{"status": "ok"}}, nil
	})
	s.api.UseMiddleware(s.onlyKnownKeys)
	s.registerLogins()
	s.registerEvents()
	s.registerSources()
	s.registerCalendarPatch()
	s.registerPeople()
	s.registerSettings()
	allowUnknownProperties(s.api.OpenAPI().Components.Schemas)
	return s, mux
}

// allowUnknownProperties makes the request bodies take properties they don't know and ignore them, as Pydantic does
// (Huma refuses them with "additionalProperties": false). Dropping the keyword, not setting it to true, keeps it out of
// the document's types. Called when every route is registered.
func allowUnknownProperties(r huma.Registry) {
	for _, schema := range r.Map() {
		if allowed, ok := schema.AdditionalProperties.(bool); ok && !allowed {
			schema.AdditionalProperties = nil
		}
	}
}

func newConfig() huma.Config {
	cfg := huma.DefaultConfig("Family Planner API", "0.1.0")
	// No "$schema" property in response bodies: the answers are plain JSON
	cfg.CreateHooks = nil
	return cfg
}

// tunnelHeader is set by Cloudflare on everything through its tunnel. The planner is for the home network only and has
// no tunnel route; should one appear by mistake, nothing but the health check answers through it.
const tunnelHeader = "Cf-Connecting-Ip"

// allowedHosts are the names the planner answers under (ALLOWED_HOSTS, comma-separated, e.g. kalender.local.<domain>);
// empty: any. Viewing needs no login, so a web page that points a name of its own at the NAS (DNS rebinding) must get
// nothing.
func allowedHosts() map[string]bool {
	hosts := map[string]bool{}
	for _, host := range strings.Split(config.Env("ALLOWED_HOSTS", ""), ",") {
		if host = strings.ToLower(strings.TrimSpace(host)); host != "" {
			hosts[host] = true
		}
	}
	return hosts
}

// hostName is the Host header without its port, the brackets of an IPv6 address and the case: Python's
// `host.rsplit(":", 1)[0].strip("[]").lower()`, quirks included (an IPv6 address without a port loses its last group).
func hostName(host string) string {
	if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}

// refuse answers like Python's JSONResponse({"detail": code}): compact JSON.
func refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"detail":"` + code + `"}`))
}

// homeOnly is Python's home_only middleware: the tunnel's header gets 403 "outside", a host that is not in
// ALLOWED_HOSTS 400 "bad_host"; /health answers always.
func homeOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			// Present is enough, whatever the value
			if _, outside := r.Header[http.CanonicalHeaderKey(tunnelHeader)]; outside {
				refuse(w, http.StatusForbidden, "outside")
				return
			}
			if hosts := allowedHosts(); len(hosts) > 0 && !hosts[hostName(r.Host)] {
				refuse(w, http.StatusBadRequest, "bad_host")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// bigAnswer is the size from which an /api/events answer leaves memory worth giving back (62 days of a busy feed).
const bigAnswer = 1 << 20

// countWriter counts the bytes of an answer.
type countWriter struct {
	http.ResponseWriter
	n int
}

func (c *countWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.n += n
	return n, err
}

// Unwrap lets http.ResponseController reach the real writer.
func (c *countWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// trimAfterBigEvents asks memtrim to give the memory back after an /api/events answer of more than 1 MiB: the heap that
// built it is larger than the process needs from then on, as after a large sync.
func trimAfterBigEvents(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/events" {
			next.ServeHTTP(w, r)
			return
		}
		c := &countWriter{ResponseWriter: w}
		next.ServeHTTP(c, r)
		if c.n > bigAnswer {
			memtrim.Soon()
		}
	})
}

// running counts the requests being answered; their handlers may go on after the client is gone (the writes run on
// contexts that nobody cancels), so a stop waits for them (WaitIdle).
var running sync.WaitGroup

// Track counts the requests of next as running until their handlers return.
func Track(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		running.Add(1)
		defer running.Done()
		next.ServeHTTP(w, r)
	})
}

// WaitIdle waits up to d for the running requests to return and tells whether they have. Call it once no new request can
// come (after the server's Shutdown).
func WaitIdle(d time.Duration) bool {
	idle := make(chan struct{})
	go func() {
		running.Wait()
		close(idle)
	}()
	select {
	case <-idle:
		return true
	case <-time.After(d):
		return false
	}
}
