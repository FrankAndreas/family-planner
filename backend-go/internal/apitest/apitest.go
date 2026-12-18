// Package apitest is the shared setup of the API tests: a fresh database, data folder and encryption key per test, a fake
// family hub and a fake calendar web, and requests straight into the handler.
package apitest

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/frankandreas/family-hub/go/hub"
	"github.com/frankandreas/family-hub/go/hub/fakehub"

	"github.com/frankandreas/family-planner/backend-go/internal/api"
	"github.com/frankandreas/family-planner/backend-go/internal/auth"
	"github.com/frankandreas/family-planner/backend-go/internal/db"
	"github.com/frankandreas/family-planner/backend-go/internal/people"
	"github.com/frankandreas/family-planner/backend-go/internal/sources"
	"github.com/frankandreas/family-planner/backend-go/internal/sources/fakeweb"
)

// Admin is the parent every test starts with.
const Admin = "Admin"

// Now is the clock of the tests (the sync's window of events): the events of the invented feeds are in autumn 2026.
var Now = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

// Headers are request headers. "Host" sets the request's host (Go takes it from there, not from the header map).
type Headers map[string]string

// With is a copy of h with more headers added (later ones win).
func (h Headers) With(more ...Headers) Headers {
	out := Headers{}
	for _, part := range append([]Headers{h}, more...) {
		for k, v := range part {
			out[k] = v
		}
	}
	return out
}

// Bearer logs in with a hub token as Authorization: Bearer.
func Bearer(token string) Headers { return Headers{"Authorization": "Bearer " + token} }

// Login is the headers of a hub login for that person (the fake hub's token).
func Login(name string) Headers { return Bearer(fakehub.Token(name)) }

// Cookie logs in with the person's hub_session cookie, as the browser does at home; csrf adds the header a change
// needs with it.
func Cookie(name string, csrf bool) Headers {
	h := Headers{"Cookie": auth.CookieName + "=" + fakehub.Token(name)}
	if csrf {
		h[auth.CSRFHeader] = auth.CSRFValue
	}
	return h
}

// World is one test's app: its database, data folder, key file, a fake family hub with the parent Admin, and the handler.
type World struct {
	t  *testing.T
	DB *sql.DB
	// Client is the hub client of the app (its Transport is the fake hub's; a test may wrap it).
	Client *hub.Client
	// Hub is the fake family hub.
	Hub *fakehub.Hub
	// Web is the fake web of the calendar sources (sources.Transport): no test reaches the network.
	Web    *fakeweb.Web
	Auth   *auth.Auth
	People *people.People
	// DataDir is the folder of the app's files (DATA_DIR), empty at first.
	DataDir string
	// KeyFile is ENC_KEY_FILE: a key made for this test.
	KeyFile string
	Handler http.Handler
}

// New is the setup every test starts with, as tests/conftest.py makes it: the environment points at a data folder and
// a key of the test's own, sync is off, an empty database is set up.
func New(t *testing.T) *World {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("DEFAULT_LANGUAGE", "de")
	t.Setenv("SYNC_DISABLED", "1")
	t.Setenv("ALLOWED_HOSTS", "")
	t.Setenv("TZ", "")
	keyFile := filepath.Join(dir, "enc_key")
	// A fixed invented key: tests need no randomness
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("planner-test-key"), 2))
	if err := os.WriteFile(keyFile, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENC_KEY_FILE", keyFile)
	conn, err := db.Open("sqlite:///" + filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Setup(conn, dir); err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := &hub.Client{DefaultAppKey: "planner"}
	a := auth.New(conn, client, quiet)
	w := &World{t: t, DB: conn, Client: client, Auth: a, People: a.People, DataDir: dir, KeyFile: keyFile}
	w.Hub = fakehub.New(client, a.People.Forget)
	w.Hub.Add(Admin, "PARENT")
	w.Web = fakeweb.New()
	sources.Transport, sources.Now = w.Web, func() time.Time { return Now }
	w.Handler = api.New(api.Deps{DB: conn, Hub: client, Auth: a})
	t.Cleanup(func() {
		sources.Transport, sources.Now = nil, time.Now
		client.Forget(nil)
		a.People.Forget()
		a.Forget()
		conn.Close()
	})
	return w
}

// Response is an answer of the handler.
type Response struct {
	t      *testing.T
	Status int
	Header http.Header
	Body   []byte
}

// Decode reads the JSON body into v.
func (r *Response) Decode(v any) {
	r.t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		r.t.Fatalf("answer %d is not the JSON expected (%v): %s", r.Status, err, r.Body)
	}
}

// JSON is the body as a JSON object.
func (r *Response) JSON() map[string]any {
	r.t.Helper()
	var m map[string]any
	r.Decode(&m)
	return m
}

// Detail is the body's "detail" (an error's code, or the code with its values).
func (r *Response) Detail() any { return r.JSON()["detail"] }

// Do sends a request to the handler; body (unless nil) goes as JSON.
func (w *World) Do(method, path string, body any, headers ...Headers) *Response {
	w.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			w.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, h := range headers {
		for k, v := range h {
			if http.CanonicalHeaderKey(k) == "Host" {
				req.Host = v
				continue
			}
			req.Header.Set(k, v)
		}
	}
	return w.Serve(req)
}

// Serve is the handler's answer to the request. It never ends the test, so it may run in a goroutine.
func (w *World) Serve(req *http.Request) *Response {
	rec := httptest.NewRecorder()
	w.Handler.ServeHTTP(rec, req)
	return &Response{t: w.t, Status: rec.Code, Header: rec.Header(), Body: rec.Body.Bytes()}
}

// Get is Do with GET and no body.
func (w *World) Get(path string, headers ...Headers) *Response {
	w.t.Helper()
	return w.Do(http.MethodGet, path, nil, headers...)
}
