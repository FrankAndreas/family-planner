package api_test

// Logging in through the family hub, and the people the hub gives the planner (tests/test_hub_login.py). Invented people.
//
// The routes behind the login are the real ones, as in Python: GET /api/sources (parents only), PATCH /api/settings (a
// change), and the people are read through /api/people and /api/calendars.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frankandreas/family-hub/go/hub"
	"github.com/frankandreas/family-hub/go/hub/fakehub"

	"github.com/frankandreas/family-planner/backend-go/internal/apitest"
)

const admin = apitest.Admin

// sources is the route the tests use for "a request behind the login, for parents only" (Python: GET /api/sources)
const sources = "/api/sources"

var colorBody = map[string]string{"family_color": "#112233"}

func code(r *apitest.Response) any { return r.JSON()["detail"] }

func wantError(t *testing.T, r *apitest.Response, status int, detail string) {
	t.Helper()
	if r.Status != status || code(r) != detail {
		t.Fatalf("got %d %s, want %d %q", r.Status, r.Body, status, detail)
	}
}

func wantStatus(t *testing.T, r *apitest.Response, status int) {
	t.Helper()
	if r.Status != status {
		t.Fatalf("got %d %s, want %d", r.Status, r.Body, status)
	}
}

func me(w *apitest.World, headers apitest.Headers) *apitest.Response {
	return w.Get("/api/me", headers)
}

// row is a row of the people table.
type row struct {
	id, hubID    int
	name, role   string
	color, theme sql.NullString
	isActive     bool
}

func people(t *testing.T, w *apitest.World) []row {
	t.Helper()
	rows, err := w.DB.Query("SELECT id, hub_id, name, role, color, theme, is_active FROM people ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var found []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.hubID, &r.name, &r.role, &r.color, &r.theme, &r.isActive); err != nil {
			t.Fatal(err)
		}
		found = append(found, r)
	}
	return found
}

func personNamed(t *testing.T, w *apitest.World, name string) row {
	t.Helper()
	var found []row
	for _, r := range people(t, w) {
		if r.name == name {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d rows named %q, want one", len(found), name)
	}
	return found[0]
}

func setHere(t *testing.T, w *apitest.World, column, value, name string) {
	t.Helper()
	// column is one of ours, never a request's
	if _, err := w.DB.Exec("UPDATE people SET "+column+" = ? WHERE name = ?", value, name); err != nil {
		t.Fatal(err)
	}
}

func theme(t *testing.T, r *apitest.Response) any {
	t.Helper()
	wantStatus(t, r, 200)
	return r.JSON()["theme"]
}

// countPeopleRequests wraps the hub client's transport and counts the people lists it fetches.
func countPeopleRequests(w *apitest.World) *int {
	calls := new(int)
	inner := w.Client.Transport
	w.Client.Transport = func(path string, headers map[string]string) (int, []byte, error) {
		if strings.HasSuffix(path, "/people") {
			*calls++
		}
		return inner(path, headers)
	}
	return calls
}

func TestNoLogin401NotLoggedIn(t *testing.T) {
	w := apitest.New(t)
	r := w.Get(sources)
	wantError(t, r, 401, "not_logged_in")
	if got := r.Header.Get("WWW-Authenticate"); got != "Bearer" {
		t.Fatalf("WWW-Authenticate = %q", got)
	}
}

func TestUnknownToken401(t *testing.T) {
	w := apitest.New(t)
	wantStatus(t, w.Get(sources, apitest.Bearer("tok-nobody")), 401)
}

func TestChild403ParentsOnly(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Lea", "CHILD")
	wantError(t, w.Get(sources, apitest.Login("Lea")), 403, "parents_only")
}

func TestParentOkAndPersonRowHasHubColor(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Mama", "PARENT", fakehub.Color("#e11d48"))
	r := me(w, apitest.Login("Mama"))
	if r.Status != 200 || r.JSON()["name"] != "Mama" {
		t.Fatalf("got %d %s", r.Status, r.Body)
	}
	found := personNamed(t, w, "Mama")
	if found.color.String != "#e11d48" || !found.isActive || found.hubID == 0 {
		t.Fatalf("row = %+v", found)
	}
}

func TestNoAccess403(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Gast", "PARENT", fakehub.NoAccess())
	wantError(t, w.Get(sources, apitest.Login("Gast")), 403, "no_access")
}

func TestHubDown503HubUnavailable(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Down(true)
	wantError(t, w.Get(sources, apitest.Login(admin)), 503, "hub_unavailable")
}

func TestCookieChangeWithoutHeader403Csrf(t *testing.T) {
	w := apitest.New(t)
	wantError(t, w.Do("PATCH", "/api/settings", colorBody, apitest.Cookie(admin, false)), 403, "csrf")
	// Every change, before its body is read
	wantError(t, w.Do("POST", sources, map[string]string{}, apitest.Cookie(admin, false)), 403, "csrf")
	wantError(t, w.Do("DELETE", sources+"/1", nil, apitest.Cookie(admin, false)), 403, "csrf")
	// A bearer login needs no header
	wantStatus(t, w.Do("PATCH", "/api/settings", colorBody, apitest.Login(admin)), 200)
}

func TestCookieChangeWithHeaderXRequestedWithPlannerOk(t *testing.T) {
	w := apitest.New(t)
	wantStatus(t, w.Do("PATCH", "/api/settings", colorBody, apitest.Cookie(admin, true)), 200)
	// Past the check the routes answer as they do: a body that is no source, a source that is not there
	wantStatus(t, w.Do("POST", sources, map[string]string{}, apitest.Cookie(admin, true)), 422)
	wantError(t, w.Do("DELETE", sources+"/1", nil, apitest.Cookie(admin, true)), 404, "not_found")
	// Another value of the header is none
	wrong := apitest.Cookie(admin, false).With(apitest.Headers{"X-Requested-With": "inventory"})
	wantError(t, w.Do("PATCH", "/api/settings", colorBody, wrong), 403, "csrf")
}

func TestCookieReadNeedsNoHeader(t *testing.T) {
	w := apitest.New(t)
	wantStatus(t, w.Get(sources, apitest.Cookie(admin, false)), 200)
}

func TestPersonDroppedByHubBecomesInactive(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Noah", "CHILD")
	w.Get(sources, apitest.Login(admin))
	w.Hub.RemoveAccess("Noah")
	w.Get(sources, apitest.Login(admin))
	if personNamed(t, w, "Noah").isActive {
		t.Fatal("Noah is still active")
	}
}

func TestHubChangesFollow(t *testing.T) {
	t.Run("rename", func(t *testing.T) {
		w := apitest.New(t)
		w.Hub.Add("Lea", "CHILD")
		w.Get(sources, apitest.Login(admin))
		w.Hub.Rename("Lea", "Lea M.")
		w.Get(sources, apitest.Login(admin))
		personNamed(t, w, "Lea M.")
	})
	t.Run("role", func(t *testing.T) {
		w := apitest.New(t)
		w.Hub.Add("Lea", "CHILD")
		w.Get(sources, apitest.Login(admin))
		w.Hub.SetRole("Lea", "PARENT")
		wantStatus(t, w.Get(sources, apitest.Login("Lea")), 200)
	})
}

func TestUnknownHubRoleCountsAsChild(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Gast", "GUEST")
	wantError(t, w.Get(sources, apitest.Login("Gast")), 403, "parents_only")
	var listed []struct{ Name string }
	w.Get("/api/people", apitest.Login(admin)).Decode(&listed)
	if !slices.ContainsFunc(listed, func(p struct{ Name string }) bool { return p.Name == "Gast" }) {
		t.Fatalf("people = %+v", listed)
	}
	if found := personNamed(t, w, "Gast"); !found.isActive || found.role != "CHILD" {
		t.Fatalf("row = %+v", found)
	}
}

// App integration review 2026-11-07: someone who only opens the planner never opens the hub, which renews a login. In
// its last week the hub says so, and the settings page sends the browser through the hub once (frontend api.ts)
func TestALoginInItsLastWeekIsRenewedThroughTheHub(t *testing.T) {
	w := apitest.New(t)
	if _, sent := me(w, apitest.Login(admin)).Header["X-Hub-Renew"]; sent {
		t.Fatal("X-Hub-Renew sent for a fresh login")
	}
	w.Hub.Renewing(admin)
	w.Client.Forget(nil)
	if got := me(w, apitest.Login(admin)).Header.Get("X-Hub-Renew"); got != "1" {
		t.Fatalf("X-Hub-Renew = %q", got)
	}
}

// App integration review 2026-11-07 (as in the budget app): the first requests of someone given access come together;
// the one that finds another refreshing waits for it instead of answering "no access"
func TestANewPersonsRequestsAtTheSameMoment(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Mama", "PARENT")
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.Client.Transport = func(path string, headers map[string]string) (int, []byte, error) {
		if strings.HasSuffix(path, "/people") {
			// The other request's refresh: it holds on until the moment is over
			once.Do(func() { close(entered); <-release })
		}
		return w.Hub.Transport(path, headers)
	}
	other := make(chan error)
	go func() {
		_, err := w.People.Refresh(context.Background(), hub.Login{Token: fakehub.Token("Mama")}, true)
		other <- err
	}()
	<-entered
	time.AfterFunc(200*time.Millisecond, func() { close(release) })
	r := me(w, apitest.Login("Mama"))
	if err := <-other; err != nil {
		t.Fatal(err)
	}
	wantStatus(t, r, 200)
}

func TestThemeChangeInTheHubIsSeenAtOnce(t *testing.T) {
	// A person picks another look in the hub and comes back: the login is asked anew, but the people list kept here
	// is younger than its refresh interval. Its stored theme must not win (light themes design 2026-11-29)
	w := apitest.New(t)
	if got := theme(t, me(w, apitest.Login(admin))); got != "aurora" {
		t.Fatalf("theme = %v", got)
	}
	w.Hub.Edit(admin, func(p *hub.Person) { p.Theme = "pastel" })
	w.Client.Forget(nil)
	if got := theme(t, me(w, apitest.Login(admin))); got != "pastel" {
		t.Fatalf("theme = %v", got)
	}
}

func TestColourChangeInTheHubIsSeenAtOnce(t *testing.T) {
	// A person picks another colour in the hub and opens the planner: their calendars show it without waiting for the
	// people list's refresh interval (person colours design 2026-11-29). /api/me carries no colour, so the people
	// list and the calendars stand for it
	w := apitest.New(t)
	wantStatus(t, me(w, apitest.Login(admin)), 200)
	w.AddCalendar(apitest.Fussball, apitest.Calendar{Person: int64(personNamed(t, w, admin).id)})
	w.Hub.Edit(admin, func(p *hub.Person) { p.Color = "#e11d48" })
	w.Client.Forget(nil)
	wantStatus(t, me(w, apitest.Login(admin)), 200)
	if got := peopleColours(t, w); !slices.Equal(got, []string{"#e11d48"}) {
		t.Fatalf("people colours = %v", got)
	}
	var shown []struct{ Color string }
	w.Get("/api/calendars").Decode(&shown)
	if len(shown) != 1 || shown[0].Color != "#e11d48" {
		t.Fatalf("calendars = %+v", shown)
	}
}

// peopleColours are the colours /api/people lists for Admin.
func peopleColours(t *testing.T, w *apitest.World) []string {
	t.Helper()
	var listed []struct {
		Name  string
		Color *string
	}
	w.Get("/api/people", apitest.Login(admin)).Decode(&listed)
	out := []string{}
	for _, p := range listed {
		if p.Name == admin && p.Color != nil {
			out = append(out, *p.Color)
		}
	}
	return out
}

func TestAColourThatDiffersDuringAnOutageKeepsThePersonIn(t *testing.T) {
	// Same as for the theme: the login kept (or its grace answer) can lag behind the people kept here
	w := apitest.New(t)
	wantStatus(t, me(w, apitest.Login(admin)), 200)
	setHere(t, w, "color", "#e11d48", admin)
	w.Hub.Down(true)
	wantStatus(t, me(w, apitest.Login(admin)), 200)
}

func TestALookThatDiffersDuringAnOutageKeepsThePersonIn(t *testing.T) {
	// The login the client keeps (or its grace answer while the hub is down) may carry an older theme than the people
	// kept here: during an outage that must not turn into "hub can't be reached" (final review 2026-11-29)
	w := apitest.New(t)
	wantStatus(t, me(w, apitest.Login(admin)), 200)
	setHere(t, w, "theme", "pastel", admin)
	w.Hub.Down(true)
	r := me(w, apitest.Login(admin))
	if r.Status != 200 || r.JSON()["theme"] != "pastel" {
		t.Fatalf("got %d %s", r.Status, r.Body)
	}
}

func TestALookTheKeptLoginLagsBehindIsRefreshedOnce(t *testing.T) {
	// The people kept here already have the new theme, the login the client keeps (up to a minute, or its grace answer
	// during an outage) still the old one: one forced refresh can't settle that, so it isn't repeated on every request
	w := apitest.New(t)
	if got := theme(t, me(w, apitest.Login(admin))); got != "aurora" {
		t.Fatalf("theme = %v", got)
	}
	w.Hub.Edit(admin, func(p *hub.Person) { p.Theme = "pastel" })
	setHere(t, w, "theme", "pastel", admin)
	calls := countPeopleRequests(w)
	for range 3 {
		wantStatus(t, me(w, apitest.Login(admin)), 200)
	}
	if *calls > 1 {
		t.Fatalf("the people were fetched %d times", *calls)
	}
}

func TestAColourTheKeptLoginLagsBehindIsRefreshedOnce(t *testing.T) {
	w := apitest.New(t)
	wantStatus(t, me(w, apitest.Login(admin)), 200)
	w.Hub.Edit(admin, func(p *hub.Person) { p.Color = "#e11d48" })
	setHere(t, w, "color", "#e11d48", admin)
	calls := countPeopleRequests(w)
	for range 3 {
		wantStatus(t, me(w, apitest.Login(admin)), 200)
	}
	if *calls > 1 {
		t.Fatalf("the people were fetched %d times", *calls)
	}
}

func TestALookSetBackIsSeenAtOnce(t *testing.T) {
	// A parent changes the look A to B in the hub: the login the person keeps still says A, one refresh is forced.
	// When they pick A again themselves, that must be forced anew, not mistaken for the old A
	w := apitest.New(t)
	if got := theme(t, me(w, apitest.Login(admin))); got != "aurora" {
		t.Fatalf("theme = %v", got)
	}
	w.Hub.Edit(admin, func(p *hub.Person) { p.Theme = "pastel" })
	setHere(t, w, "theme", "pastel", admin)
	wantStatus(t, me(w, apitest.Login(admin)), 200) // kept login lags: forced once
	w.Client.Forget(nil)
	if got := theme(t, me(w, apitest.Login(admin))); got != "pastel" { // login and people agree
		t.Fatalf("theme = %v", got)
	}
	w.Hub.Edit(admin, func(p *hub.Person) { p.Theme = "aurora" })
	w.Client.Forget(nil)
	if got := theme(t, me(w, apitest.Login(admin))); got != "aurora" {
		t.Fatalf("theme = %v", got)
	}
}

func TestAColourSetBackIsSeenAtOnce(t *testing.T) {
	w := apitest.New(t)
	before := "#112233"
	w.Hub.Edit(admin, func(p *hub.Person) { p.Color = before })
	w.Client.Forget(nil)
	w.People.Forget()
	wantStatus(t, me(w, apitest.Login(admin)), 200)
	w.Hub.Edit(admin, func(p *hub.Person) { p.Color = "#e11d48" })
	setHere(t, w, "color", "#e11d48", admin)
	wantStatus(t, me(w, apitest.Login(admin)), 200) // kept login lags: forced once
	w.Client.Forget(nil)
	wantStatus(t, me(w, apitest.Login(admin)), 200) // login and people agree
	w.Hub.Edit(admin, func(p *hub.Person) { p.Color = before })
	w.Client.Forget(nil)
	wantStatus(t, me(w, apitest.Login(admin)), 200)
	if got := peopleColours(t, w); !slices.Equal(got, []string{before}) {
		t.Fatalf("colours = %v, want %q", got, before)
	}
}

func TestASkippedForcedRefreshIsTriedAgain(t *testing.T) {
	// Another refresh was running and may have fetched the people from before the change: the skipped, forced one
	// must not count as done. (Python makes the forced refresh return "skipped" once; here another refresh really
	// runs, holding the people it fetched from before the change.)
	w := apitest.New(t)
	if got := theme(t, me(w, apitest.Login(admin))); got != "aurora" {
		t.Fatalf("theme = %v", got)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	asked := 0 // people requests other than the other refresh's
	w.Client.Transport = func(path string, h map[string]string) (int, []byte, error) {
		status, body, err := w.Hub.Transport(path, h)
		if strings.HasSuffix(path, "/people") {
			first := false
			once.Do(func() { first = true })
			if first {
				// The other refresh: fetched now, before the change, and slow to finish
				close(entered)
				<-release
			} else {
				asked++
			}
		}
		return status, body, err
	}
	other := make(chan error)
	go func() {
		_, err := w.People.Refresh(context.Background(), hub.Login{Token: fakehub.Token(admin)}, true)
		other <- err
	}()
	<-entered
	w.Hub.Edit(admin, func(p *hub.Person) { p.Theme = "pastel" })
	w.Client.Forget(nil)
	time.AfterFunc(200*time.Millisecond, func() { close(release) })
	wantStatus(t, me(w, apitest.Login(admin)), 200)
	if err := <-other; err != nil {
		t.Fatal(err)
	}
	if asked != 0 {
		t.Fatalf("the forced refresh wasn't skipped (%d people requests)", asked)
	}
	if got := theme(t, me(w, apitest.Login(admin))); got != "pastel" {
		t.Fatalf("theme = %v", got)
	}
}

func TestTwoLoginsOfOnePersonDontTakeTurns(t *testing.T) {
	// Phone and tablet: the phone's login says the look the people kept here have, the tablet's kept login an older
	// one. The phone's requests must not make the tablet's force a hub call again each time, not even with the hub down
	w := apitest.New(t)
	if got := theme(t, me(w, apitest.Login(admin))); got != "aurora" {
		t.Fatalf("theme = %v", got)
	}
	w.Hub.Edit(admin, func(p *hub.Person) { p.Theme = "pastel" })
	setHere(t, w, "theme", "pastel", admin)
	w.Client.Forget(nil)
	// The tablet's login is Admin's, and its session still carries the old look
	calls := 0
	w.Client.Transport = func(path string, h map[string]string) (int, []byte, error) {
		tablet := h["Authorization"] == "Bearer tablet-tok"
		if tablet {
			h = apitest.Login(admin)
			if strings.HasSuffix(path, "/people") {
				calls++
			}
		}
		status, body, err := w.Hub.Transport(path, h)
		if tablet && err == nil && strings.HasPrefix(path, "/api/session") {
			var answer map[string]any
			if err := json.Unmarshal(body, &answer); err != nil {
				return 0, nil, err
			}
			answer["person"].(map[string]any)["theme"] = "aurora"
			body, err = json.Marshal(answer)
			return status, body, err
		}
		return status, body, err
	}
	phone, tablet := apitest.Login(admin), apitest.Bearer("tablet-tok")
	for range 6 {
		wantStatus(t, me(w, phone), 200)
		wantStatus(t, me(w, tablet), 200)
	}
	if calls > 1 {
		t.Fatalf("the tablet's login fetched the people %d times", calls)
	}
	w.Auth.Forget()
	calls = 0
	w.Hub.Down(true)
	for range 6 {
		wantStatus(t, me(w, phone), 200)
		wantStatus(t, me(w, tablet), 200)
	}
	if calls > 1 {
		t.Fatalf("the tablet's login asked for the people %d times with the hub down", calls)
	}
}

// Beyond the Python tests: what Task 2 adds as routes

func TestMeHasWhatThePageNeeds(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Mia", "CHILD", fakehub.Language("fr"), fakehub.Theme(""))
	got := me(w, apitest.Login("Mia")).JSON()
	if id, ok := got["id"].(float64); !ok || id < 1 {
		t.Fatalf("id = %v", got["id"])
	}
	want := map[string]any{"id": got["id"], "name": "Mia", "role": "CHILD", "language": nil, "theme": "aurora"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s = %v, want %v (%v)", k, got[k], v, got)
		}
	}
}

func TestHubLinksNeedNoLogin(t *testing.T) {
	w := apitest.New(t)
	t.Setenv("HUB_PUBLIC_URL", "http://hub.local.test/")
	r := w.Get("/api/hub")
	wantStatus(t, r, 200)
	got := r.JSON()
	if got["login_url"] != "http://hub.local.test" || got["logout_url"] != "http://hub.local.test/logout" {
		t.Fatalf("got %v", got)
	}
}

// Of two cookies with one name the last counts, as Starlette's cookie parser has it
func TestTheLastOfTwoHubSessionCookiesCounts(t *testing.T) {
	w := apitest.New(t)
	both := func(first, second string) apitest.Headers {
		return apitest.Headers{"Cookie": "hub_session=" + fakehub.Token(first) + "; hub_session=" + fakehub.Token(second)}
	}
	wantStatus(t, w.Get(sources, both("nobody", admin)), 200)
	wantStatus(t, w.Get(sources, both(admin, "nobody")), 401)
}

// A hub that stops answering just as someone's role changed is a 503, not an error 500 or a login on old data
func TestAStalePersonWhileTheHubFailsOnTheForcedRefreshIs503(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Mama", "PARENT")
	wantStatus(t, me(w, apitest.Login("Mama")), 200) // the routine refresh has just run
	w.Hub.Edit("Mama", func(p *hub.Person) { p.Role = "CHILD" })
	w.Client.Forget(nil)
	inner := w.Client.Transport
	w.Client.Transport = func(path string, h map[string]string) (int, []byte, error) {
		if strings.HasSuffix(path, "/people") {
			return 0, nil, fmt.Errorf("%w: down", hub.ErrUnavailable)
		}
		return inner(path, h)
	}
	wantError(t, me(w, apitest.Login("Mama")), 503, "hub_unavailable")
}
