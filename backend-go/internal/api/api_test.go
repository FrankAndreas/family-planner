package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/frankandreas/family-planner/backend-go/internal/api"
	"github.com/frankandreas/family-planner/backend-go/internal/apitest"
)

// tunnel is what Cloudflare adds to everything through its tunnel
var tunnel = apitest.Headers{"Cf-Connecting-Ip": "203.0.113.7"}

func TestHealth(t *testing.T) {
	w := apitest.New(t)
	r := w.Get("/health")
	if r.Status != http.StatusOK || strings.TrimSpace(string(r.Body)) != `{"status":"ok"}` {
		t.Errorf("answer = %d %s, want 200 {\"status\":\"ok\"}", r.Status, r.Body)
	}
}

func TestDocumentIsThePlannersAPI(t *testing.T) {
	doc, err := api.Document()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"title": "Family Planner API"`, `"version": "0.1.0"`, `"/health"`} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("document lacks %s", want)
		}
	}
}

// What the tunnel's header gets is 403 "outside", whatever the path (also one the planner has no route for, as Python)
func TestOutsideHeader403OnEventsAndSettings(t *testing.T) {
	w := apitest.New(t)
	for _, path := range []string{"/api/events", "/api/sources", "/api/anything"} {
		r := w.Get(path, tunnel.With(apitest.Login(admin)))
		if r.Status != http.StatusForbidden || r.Detail() != "outside" {
			t.Errorf("%s: %d %s, want 403 outside", path, r.Status, r.Body)
		}
		if got := string(r.Body); got != `{"detail":"outside"}` {
			t.Errorf("%s: body %s", path, got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("%s: Content-Type %q", path, got)
		}
	}
}

func TestHealthAnswersOutside(t *testing.T) {
	w := apitest.New(t)
	if r := w.Get("/health", tunnel); r.Status != http.StatusOK {
		t.Errorf("/health through the tunnel: %d", r.Status)
	}
}

// DNS rebinding: a web page that points its own name at the NAS gets nothing (the wall needs no login).
func TestForeignHostRefusedWhenHostsAreSet(t *testing.T) {
	w := apitest.New(t)
	t.Setenv("ALLOWED_HOSTS", "kalender.local.example.ch, localhost")
	r := w.Get("/api/calendars", apitest.Headers{"Host": "evil.example.com"})
	if r.Status != http.StatusBadRequest || string(r.Body) != `{"detail":"bad_host"}` {
		t.Errorf("evil host: %d %s, want 400 bad_host", r.Status, r.Body)
	}
	if got := r.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type %q", got)
	}
	for _, host := range []string{"kalender.local.example.ch", "Kalender.Local.Example.CH", "localhost:8090"} {
		if r := w.Get("/api/calendars", apitest.Headers{"Host": host}); r.Status != http.StatusOK {
			t.Errorf("host %s: %d %s", host, r.Status, r.Body)
		}
	}
	if r := w.Get("/health", apitest.Headers{"Host": "evil.example.com"}); r.Status != http.StatusOK {
		t.Errorf("/health under a foreign host: %d", r.Status)
	}
}

// Hosts compare without the port, the brackets of an IPv6 address and the case
func TestHostIsComparedWithoutPortBracketsAndCase(t *testing.T) {
	w := apitest.New(t)
	t.Setenv("ALLOWED_HOSTS", " Kalender.Local ,::1")
	for host, ok := range map[string]bool{
		"kalender.local":      true,
		"KALENDER.LOCAL:8090": true,
		"[::1]:8090":          true,
		"kalender.local.evil": false,
		"":                    false,
	} {
		r := w.Do(http.MethodGet, "/api/calendars", nil, apitest.Headers{"Host": host})
		if bad := r.Status == http.StatusBadRequest; bad == ok {
			t.Errorf("host %q: %d %s", host, r.Status, r.Body)
		}
	}
}

func TestAnyHostWhenNotSet(t *testing.T) {
	w := apitest.New(t)
	t.Setenv("ALLOWED_HOSTS", "")
	if r := w.Get("/api/calendars", apitest.Headers{"Host": "192.168.1.20:8090"}); r.Status != http.StatusOK {
		t.Errorf("a host was refused: %d %s", r.Status, r.Body)
	}
}

// The tunnel check comes first
func TestOutsideBeatsTheHostCheck(t *testing.T) {
	w := apitest.New(t)
	t.Setenv("ALLOWED_HOSTS", "kalender.local")
	r := w.Get("/api/events", tunnel.With(apitest.Headers{"Host": "evil.example.com"}))
	if r.Status != http.StatusForbidden || r.Detail() != "outside" {
		t.Errorf("%d %s", r.Status, r.Body)
	}
}

// Every route of Python's /openapi.json is in the document (methods and paths, as FastAPI wrote them)
func TestDocumentListsEveryRoutePythonHas(t *testing.T) {
	doc, err := api.Document()
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Paths map[string]map[string]json.RawMessage
	}
	if err := json.Unmarshal(doc, &parsed); err != nil {
		t.Fatal(err)
	}
	for path, methods := range map[string][]string{
		"/health":                       {"get"},
		"/api/events":                   {"get"},
		"/api/calendars":                {"get"},
		"/api/calendars/{calendar_id}":  {"patch"},
		"/api/config":                   {"get"},
		"/api/hub":                      {"get"},
		"/api/me":                       {"get"},
		"/api/sources":                  {"get", "post"},
		"/api/sources/{source_id}":      {"patch", "delete"},
		"/api/sources/{source_id}/sync": {"post"},
		"/api/people":                   {"get"},
		"/api/settings":                 {"patch"},
	} {
		for _, method := range methods {
			if _, ok := parsed.Paths[path][method]; !ok {
				t.Errorf("the document lacks %s %s", method, path)
			}
		}
	}
}
