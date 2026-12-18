package api_test

// The parents' settings (tests/test_settings_api.py). Invented addresses and logins.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/frankandreas/family-hub/go/hub/fakehub"

	"github.com/frankandreas/family-planner/backend-go/internal/apitest"
	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/crypto"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/sources/fakeweb"
)

const (
	googleURL = "https://calendar.google.com/calendar/ical/a%40example.com/private-s3cr3t/basic.ics"
	appleID   = "familie@example.com"
	password  = "abcd-efgh-ijkl-mnop"
)

type sourceOut struct {
	ID            int64   `json:"id"`
	Kind          string  `json:"kind"`
	Name          string  `json:"name"`
	HasCredential bool    `json:"has_credential"`
	LastSuccessAt *string `json:"last_success_at"`
	LastError     *string `json:"last_error"`
	Calendars     []struct {
		ID       int64   `json:"id"`
		Name     string  `json:"name"`
		Enabled  bool    `json:"enabled"`
		Visible  bool    `json:"visible"`
		PersonID *int64  `json:"person_id"`
		Color    *string `json:"color"`
	} `json:"calendars"`
}

func source(t *testing.T, r *apitest.Response) sourceOut {
	t.Helper()
	var out sourceOut
	r.Decode(&out)
	return out
}

func addGoogle(w *apitest.World, url, name string) *apitest.Response {
	w.Web.Set(url, apitest.Fussball)
	return w.Do("POST", "/api/sources", map[string]any{"kind": "google_ical", "name": name, "url": url}, apitest.Login(admin))
}

func addICloud(w *apitest.World, pass string) *apitest.Response {
	return w.Do("POST", "/api/sources", map[string]any{"kind": "icloud_caldav", "name": "iCloud", "apple_id": appleID,
		"password": pass}, apitest.Login(admin))
}

// dbSource is the one source row.
func dbSource(t *testing.T, w *apitest.World) q.Source {
	t.Helper()
	rows, err := w.DB.Query("SELECT id FROM sources")
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 1 {
		t.Fatalf("%d sources, want one", len(ids))
	}
	row, err := q.New(w.DB).GetSource(context.Background(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestAddGoogleSourceChecksUrlFirst(t *testing.T) {
	w := apitest.New(t)
	r := w.Do("POST", "/api/sources", map[string]any{"kind": "google_ical", "name": "Mama", "url": googleURL}, apitest.Login(admin))
	wantError(t, r, 422, "source_not_found")
	if n := w.Count("sources"); n != 0 {
		t.Fatalf("%d sources", n)
	}
}

func TestAddGoogleSourceImportsOnce(t *testing.T) {
	w := apitest.New(t)
	r := addGoogle(w, googleURL, "Mama")
	wantStatus(t, r, 201)
	body := source(t, r)
	if body.Kind != "google_ical" || !body.HasCredential || body.LastError != nil {
		t.Fatalf("source = %+v", body)
	}
	if len(body.Calendars) != 1 {
		t.Fatalf("calendars = %+v", body.Calendars)
	}
	if c := body.Calendars[0]; c.Name != "Mama" || !c.Enabled || !c.Visible {
		t.Fatalf("calendar = %+v", c)
	}
	if n := w.Count("series"); n != 1 {
		t.Fatalf("%d series", n)
	}
}

func TestStoredCredentialIsEncrypted(t *testing.T) {
	w := apitest.New(t)
	addGoogle(w, googleURL, "Mama")
	stored := dbSource(t, w).Credential
	plain, err := crypto.Decrypt(stored)
	if strings.Contains(stored, "s3cr3t") || err != nil || plain != googleURL {
		t.Fatalf("stored %q, decrypted %q (%v)", stored, plain, err)
	}
}

func TestResponsesNeverContainCredentials(t *testing.T) {
	w := apitest.New(t)
	w.Web.DAV.Calendar("home", "Familie", nil)
	texts := []string{
		string(addGoogle(w, googleURL, "Mama").Body),
		string(addICloud(w, password).Body),
		string(w.Get("/api/sources", apitest.Login(admin)).Body),
		string(w.Get("/api/calendars").Body),
		string(w.Get("/api/config").Body),
	}
	joined := strings.Join(texts, " ")
	for _, secret := range []string{"s3cr3t", password, "private-"} {
		if strings.Contains(joined, secret) {
			t.Errorf("an answer contains %q: %s", secret, joined)
		}
	}
	if !strings.Contains(joined, `"has_credential":true`) {
		t.Errorf("has_credential is not true: %s", joined)
	}
}

func TestAddIcloudListsCalendarsDisabled(t *testing.T) {
	w := apitest.New(t)
	w.Web.DAV.Calendar("home", "Familie", nil)
	w.Web.DAV.Calendar("work", "Arbeit", nil)
	r := addICloud(w, password)
	wantStatus(t, r, 201)
	got := []string{}
	for _, c := range source(t, r).Calendars {
		got = append(got, fmt.Sprintf("%s %v", c.Name, c.Enabled))
	}
	slices.Sort(got)
	if want := []string{"Arbeit false", "Familie false"}; !slices.Equal(got, want) {
		t.Fatalf("calendars = %v", got)
	}
	row := dbSource(t, w)
	plain, err := crypto.Decrypt(row.Credential)
	var secret map[string]string
	if err != nil || json.Unmarshal([]byte(plain), &secret) != nil {
		t.Fatalf("credential: %v", err)
	}
	if row.BaseUrl.String != fakeweb.Home || secret["apple_id"] != appleID || secret["password"] != password {
		t.Fatalf("base_url %q, credential %v", row.BaseUrl.String, secret)
	}
	if !row.LastSuccessAt.Valid {
		t.Fatal("last_success_at is not set")
	}
}

func TestAddIcloudWrongPassword422(t *testing.T) {
	w := apitest.New(t)
	wantError(t, addICloud(w, "falsch"), 422, "source_auth")
	if n := w.Count("sources"); n != 0 {
		t.Fatalf("%d sources", n)
	}
}

func TestEnablingIcloudCalendarImportsIt(t *testing.T) {
	w := apitest.New(t)
	w.Web.DAV.Calendar("home", "Familie", map[string]string{fakeweb.Home + "home/a.ics": apitest.Fussball})
	body := source(t, addICloud(w, password))
	calendarID := body.Calendars[0].ID
	wantStatus(t, w.Do("PATCH", fmt.Sprintf("/api/calendars/%d", calendarID), map[string]any{"enabled": true}, apitest.Login(admin)), 200)
	if n := w.Count("series"); n != 1 {
		t.Fatalf("%d series", n)
	}
}

func TestChangeUrlIsCheckedAndResyncs(t *testing.T) {
	w := apitest.New(t)
	id := source(t, addGoogle(w, googleURL, "Mama")).ID
	path := fmt.Sprintf("/api/sources/%d", id)
	wantStatus(t, w.Do("PATCH", path, map[string]any{"url": "https://example.com/gone.ics"}, apitest.Login(admin)), 422)
	next := "https://calendar.google.com/calendar/ical/b%40example.com/private-neu/basic.ics"
	w.Web.Set(next, apitest.Fussball)
	r := w.Do("PATCH", path, map[string]any{"url": next, "name": "Mama neu"}, apitest.Login(admin))
	if r.Status != 200 || r.JSON()["name"] != "Mama neu" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if plain, err := crypto.Decrypt(dbSource(t, w).Credential); err != nil || plain != next {
		t.Fatalf("credential %q (%v)", plain, err)
	}
}

func TestDeleteSource(t *testing.T) {
	w := apitest.New(t)
	id := source(t, addGoogle(w, googleURL, "Mama")).ID
	r := w.Do("DELETE", fmt.Sprintf("/api/sources/%d", id), nil, apitest.Login(admin))
	if r.Status != 204 || len(r.Body) != 0 {
		t.Fatalf("%d %q", r.Status, r.Body)
	}
	if n := w.Count("calendars"); n != 0 {
		t.Fatalf("%d calendars", n)
	}
}

func TestSyncNow(t *testing.T) {
	w := apitest.New(t)
	id := source(t, addGoogle(w, googleURL, "Mama")).ID
	w.Web.Set(googleURL, "<html></html>")
	r := w.Do("POST", fmt.Sprintf("/api/sources/%d/sync", id), nil, apitest.Login(admin))
	wantStatus(t, r, 200)
	if got := r.JSON()["last_error"]; got != "source_invalid" {
		t.Fatalf("last_error = %v", got)
	}
}

func TestPatchCalendarPersonAndBadColor(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Lea", "CHILD", fakehub.Color("#16a34a"))
	calendarID := source(t, addGoogle(w, googleURL, "Mama")).Calendars[0].ID
	lea := int64(personNamed(t, w, "Lea").id)
	path := fmt.Sprintf("/api/calendars/%d", calendarID)
	r := w.Do("PATCH", path, map[string]any{"person_id": lea, "visible": false}, apitest.Login(admin))
	wantStatus(t, r, 200)
	var person *int64
	var visible bool
	if err := w.DB.QueryRow("SELECT person_id, visible FROM calendars WHERE id = ?", calendarID).Scan(&person, &visible); err != nil {
		t.Fatal(err)
	}
	if person == nil || *person != lea || visible {
		t.Fatalf("person %v, visible %v", person, visible)
	}
	for _, bad := range []string{"red", "#12345", "#GGGGGG"} {
		wantError(t, w.Do("PATCH", path, map[string]any{"color": bad}, apitest.Login(admin)), 422, "bad_color")
	}
	wantStatus(t, w.Do("PATCH", path, map[string]any{"color": "#AABBCC"}, apitest.Login(admin)), 200)
	var color string
	if err := w.DB.QueryRow("SELECT color FROM calendars WHERE id = ?", calendarID).Scan(&color); err != nil || color != "#aabbcc" {
		t.Fatalf("color %q (%v)", color, err)
	}
}

func TestPatchCalendarUnknownOrInactivePerson(t *testing.T) {
	w := apitest.New(t)
	gone := w.AddPerson("Gone", apitest.Person{Gone: true})
	calendarID := source(t, addGoogle(w, googleURL, "Mama")).Calendars[0].ID
	for _, id := range []int64{gone, 9999} {
		r := w.Do("PATCH", fmt.Sprintf("/api/calendars/%d", calendarID), map[string]any{"person_id": id}, apitest.Login(admin))
		wantError(t, r, 422, "unknown_person")
	}
}

func TestPeopleListsActive(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Lea", "CHILD", fakehub.Color("#16a34a"))
	r := w.Get("/api/people", apitest.Login(admin))
	var body []struct {
		ID    int64   `json:"id"`
		Name  string  `json:"name"`
		Color *string `json:"color"`
	}
	r.Decode(&body)
	names := []string{}
	for _, p := range body {
		names = append(names, p.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"Admin", "Lea"}) {
		t.Fatalf("people = %s", r.Body)
	}
}

func TestFamilyColor(t *testing.T) {
	w := apitest.New(t)
	wantStatus(t, w.Do("PATCH", "/api/settings", map[string]any{"family_color": "#112233"}, apitest.Login(admin)), 200)
	if got := w.Get("/api/config").JSON()["family_color"]; got != "#112233" {
		t.Fatalf("family_color = %v", got)
	}
}

func TestWallTheme(t *testing.T) {
	// The wall has no login: its look is the family's, set by a parent (themes 2026-11-28)
	w := apitest.New(t)
	patch := func(body map[string]any) *apitest.Response {
		return w.Do("PATCH", "/api/settings", body, apitest.Login(admin))
	}
	wallTheme := func() any { return w.Get("/api/config").JSON()["wall_theme"] }
	if got := wallTheme(); got != "aurora" {
		t.Fatalf("wall_theme = %v", got)
	}
	r := patch(map[string]any{"wall_theme": "aurora"})
	if r.Status != 200 || r.JSON()["wall_theme"] != "aurora" || wallTheme() != "aurora" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	for _, theme := range []string{"light", "pastel"} {
		if got := patch(map[string]any{"wall_theme": theme}).JSON()["wall_theme"]; got != theme {
			t.Fatalf("patched %v, want %v", got, theme)
		}
		if got := wallTheme(); got != theme {
			t.Fatalf("config %v, want %v", got, theme)
		}
	}
	patch(map[string]any{"wall_theme": "aurora"})
	r = patch(map[string]any{"wall_theme": "daely"})
	wantStatus(t, r, 422)
	wantError(t, r, 422, "unknown_theme")
	// The family colour alone, as before
	if got := patch(map[string]any{"family_color": "#445566"}).JSON()["wall_theme"]; got != "aurora" {
		t.Fatalf("wall_theme = %v", got)
	}
}

func TestMeThemeFollowsTheHub(t *testing.T) {
	w := apitest.New(t)
	if got := me(w, apitest.Login(admin)).JSON()["theme"]; got != "aurora" {
		t.Fatalf("theme = %v", got)
	}
	w.Hub.SetTheme(admin, "daely")
	if got := me(w, apitest.Login(admin)).JSON()["theme"]; got != "daely" {
		t.Fatalf("theme = %v", got)
	}
}

func TestChildGetsParentsOnly(t *testing.T) {
	for _, c := range []struct{ method, path string }{{"GET", "/api/sources"}, {"POST", "/api/sources"}, {"GET", "/api/people"},
		{"PATCH", "/api/settings"}, {"PATCH", "/api/calendars/1"}, {"PATCH", "/api/sources/1"}, {"DELETE", "/api/sources/1"},
		{"POST", "/api/sources/1/sync"}} {
		t.Run(c.method+" "+c.path, func(t *testing.T) {
			w := apitest.New(t)
			w.Hub.Add("Lea", "CHILD")
			var body any
			if c.method != "GET" && c.method != "DELETE" {
				body = map[string]any{}
			}
			wantError(t, w.Do(c.method, c.path, body, apitest.Login("Lea")), 403, "parents_only")
		})
	}
}

func TestMeForAChild(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Lea", "CHILD")
	if got := me(w, apitest.Login("Lea")).JSON()["role"]; got != "CHILD" {
		t.Fatalf("role = %v", got)
	}
}

func TestInactivePersonFallsBackToFamily(t *testing.T) {
	w := apitest.New(t)
	w.Hub.Add("Lea", "CHILD", fakehub.Color("#16a34a"))
	w.Get("/api/people", apitest.Login(admin))
	lea := int64(personNamed(t, w, "Lea").id)
	calendar := w.AddCalendar(apitest.Fussball, apitest.Calendar{Person: lea})
	w.Hub.RemoveAccess("Lea")
	w.Get("/api/people", apitest.Login(admin))
	found := calendars(t, w)
	if len(found) != 1 || found[0].ID != calendar || found[0].Person != nil {
		t.Fatalf("calendars = %+v", found)
	}
}

func TestAddingAnInvalidUrlIs422SourceInvalid(t *testing.T) {
	w := apitest.New(t)
	r := w.Do("POST", "/api/sources", map[string]any{"kind": "google_ical", "name": "Mama",
		"url": "https://exa mple.com/\x00.ics"}, apitest.Login(admin))
	wantError(t, r, 422, "source_invalid")
	if n := w.Count("sources"); n != 0 {
		t.Fatalf("%d sources", n)
	}
}

func TestSourcePatchLimits(t *testing.T) {
	for _, c := range []struct {
		field, value string
	}{{"url", strings.Repeat("x", 2001)}, {"apple_id", strings.Repeat("a", 201)}, {"password", strings.Repeat("p", 201)}, {"name", ""}} {
		t.Run(c.field, func(t *testing.T) {
			w := apitest.New(t)
			id := source(t, addGoogle(w, googleURL, "Mama")).ID
			r := w.Do("PATCH", fmt.Sprintf("/api/sources/%d", id), map[string]any{c.field: c.value}, apitest.Login(admin))
			if _, isList := r.Detail().([]any); r.Status != 422 || !isList { // refused by validation, before any source check
				t.Fatalf("%d %s", r.Status, r.Body)
			}
		})
	}
}

func TestSyncTimesCarryUtc(t *testing.T) {
	w := apitest.New(t)
	addGoogle(w, googleURL, "Mama")
	var body []sourceOut
	w.Get("/api/sources", apitest.Login(admin)).Decode(&body)
	if len(body) != 1 || body[0].LastSuccessAt == nil || !strings.HasSuffix(*body[0].LastSuccessAt, "+00:00") {
		t.Fatalf("sources = %+v", body)
	}
}

func TestThemesMatchThePackage(t *testing.T) {
	// The planner knows exactly the themes of the installed family-hub-theme (light themes design 2026-11-29)
	index := filepath.Join("..", "..", "..", "frontend", "node_modules", "family-hub-theme", "index.js")
	text, err := os.ReadFile(index)
	if err != nil {
		t.Skip("frontend dependencies not installed")
	}
	listed := regexp.MustCompile(`THEMES = Object\.freeze\(\[([^\]]*)\]\)`).FindSubmatch(text)
	if listed == nil {
		t.Fatal("the package lists no THEMES")
	}
	var want []string
	for _, m := range regexp.MustCompile(`'([\w-]+)'`).FindAllSubmatch(listed[1], -1) {
		want = append(want, string(m[1]))
	}
	if !reflect.DeepEqual(config.Themes, want) {
		t.Fatalf("themes %v, package %v", config.Themes, want)
	}
}

// Beyond the Python tests: what the Go routes decide for themselves

// A source deleted while the route syncs it: the route says what it would have said a moment earlier.
func TestSyncOfASourceDeletedMeanwhileIs404(t *testing.T) {
	w := apitest.New(t)
	id := source(t, addGoogle(w, googleURL, "Mama")).ID
	w.Web.Before = func(*http.Request) { _, _ = w.DB.Exec("DELETE FROM sources WHERE id = ?", id) }
	wantError(t, w.Do("POST", fmt.Sprintf("/api/sources/%d/sync", id), nil, apitest.Login(admin)), 404, "not_found")
}

func TestUnknownSourceAndCalendarAre404(t *testing.T) {
	w := apitest.New(t)
	for _, c := range []struct{ method, path string }{{"PATCH", "/api/sources/99"}, {"DELETE", "/api/sources/99"},
		{"POST", "/api/sources/99/sync"}, {"PATCH", "/api/calendars/99"}} {
		var body any
		if c.method == "PATCH" {
			body = map[string]any{}
		}
		wantError(t, w.Do(c.method, c.path, body, apitest.Login(admin)), 404, "not_found")
	}
}

// A source whose stored credential can't be read says source_key, as the sync does
func TestPatchOfASourceWithAnUnreadableCredentialIs422SourceKey(t *testing.T) {
	w := apitest.New(t)
	w.Web.DAV.Calendar("home", "Familie", nil)
	id := source(t, addICloud(w, password)).ID
	if _, err := w.DB.Exec("UPDATE sources SET credential = 'garbage' WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	r := w.Do("PATCH", fmt.Sprintf("/api/sources/%d", id), map[string]any{"apple_id": "neu@example.com"}, apitest.Login(admin))
	wantError(t, r, 422, "source_key")
}

// A new Apple ID alone keeps the stored password (and the other way round)
func TestPatchOfAnIcloudLoginMergesWithTheStoredOne(t *testing.T) {
	w := apitest.New(t)
	w.Web.DAV.Calendar("home", "Familie", nil)
	id := source(t, addICloud(w, password)).ID
	w.Web.DAV.AppleID, w.Web.DAV.Password = "neu@example.com", "neues-passwort"
	r := w.Do("PATCH", fmt.Sprintf("/api/sources/%d", id), map[string]any{"apple_id": " neu@example.com "}, apitest.Login(admin))
	wantError(t, r, 422, "source_auth") // the password is still the old one, which the account no longer takes
	r = w.Do("PATCH", fmt.Sprintf("/api/sources/%d", id), map[string]any{"apple_id": "neu@example.com", "password": "neues-passwort"}, apitest.Login(admin))
	wantStatus(t, r, 200)
	plain, _ := crypto.Decrypt(dbSource(t, w).Credential)
	if !strings.Contains(plain, "neu@example.com") || !strings.Contains(plain, "neues-passwort") {
		t.Fatalf("credential = %s", plain)
	}
	// Now only the Apple ID changes again: the new password stays
	w.Web.DAV.AppleID = "dritte@example.com"
	wantStatus(t, w.Do("PATCH", fmt.Sprintf("/api/sources/%d", id), map[string]any{"apple_id": "dritte@example.com"}, apitest.Login(admin)), 200)
	plain, _ = crypto.Decrypt(dbSource(t, w).Credential)
	if !strings.Contains(plain, "dritte@example.com") || !strings.Contains(plain, "neues-passwort") {
		t.Fatalf("credential = %s", plain)
	}
}

// person_id and color: absent is not null. Null gives the calendar back to the family, an empty colour clears it.
func TestPatchCalendarTellsAbsentFromNull(t *testing.T) {
	w := apitest.New(t)
	lea := w.AddPerson("Lea", apitest.Person{})
	calendar := w.AddCalendar(apitest.Fussball, apitest.Calendar{Person: lea, Color: "#123456"})
	path := fmt.Sprintf("/api/calendars/%d", calendar)
	row := func() (person *int64, color *string) {
		if err := w.DB.QueryRow("SELECT person_id, color FROM calendars WHERE id = ?", calendar).Scan(&person, &color); err != nil {
			t.Fatal(err)
		}
		return
	}
	wantStatus(t, w.Do("PATCH", path, map[string]any{"visible": false}, apitest.Login(admin)), 200)
	if person, color := row(); person == nil || color == nil {
		t.Fatalf("an absent key changed the calendar: %v %v", person, color)
	}
	wantStatus(t, w.Do("PATCH", path, map[string]any{"person_id": nil}, apitest.Login(admin)), 200)
	if person, color := row(); person != nil || color == nil || *color != "#123456" {
		t.Fatalf("person_id null: %v %v", person, color)
	}
	r := w.Do("PATCH", path, map[string]any{"color": ""}, apitest.Login(admin))
	if _, color := row(); r.Status != 200 || color != nil || r.JSON()["color"] != nil {
		t.Fatalf("color empty: %d %s", r.Status, r.Body)
	}
	wantStatus(t, w.Do("PATCH", path, map[string]any{"color": " #ABCDEF "}, apitest.Login(admin)), 200)
	if _, color := row(); color == nil || *color != "#abcdef" {
		t.Fatalf("color = %v", color)
	}
	wantStatus(t, w.Do("PATCH", path, map[string]any{"color": nil}, apitest.Login(admin)), 200)
	if _, color := row(); color != nil {
		t.Fatalf("color null: %v", color)
	}
	r = w.Do("PATCH", path, map[string]any{}, apitest.Login(admin))
	want := map[string]any{"id": float64(calendar), "name": "Mama", "enabled": true, "visible": false, "person_id": nil, "color": nil}
	if !reflect.DeepEqual(r.JSON(), want) {
		t.Fatalf("answer = %s", r.Body)
	}
}

// Every field of a refused PATCH is checked before anything is saved
func TestARefusedSettingsPatchSavesNothing(t *testing.T) {
	w := apitest.New(t)
	r := w.Do("PATCH", "/api/settings", map[string]any{"family_color": "#112233", "wall_theme": "daely"}, apitest.Login(admin))
	wantError(t, r, 422, "unknown_theme")
	if got := w.Get("/api/config").JSON()["family_color"]; got != "#7c3aed" {
		t.Fatalf("family_color = %v", got)
	}
	wantError(t, w.Do("PATCH", "/api/settings", map[string]any{"family_color": "red"}, apitest.Login(admin)), 422, "bad_color")
}

// The answer's exact JSON: field names, order and nulls
func TestSourceAnswerFieldsAndOrder(t *testing.T) {
	w := apitest.New(t)
	r := addGoogle(w, googleURL, "Mama")
	body := string(r.Body)
	for _, want := range []string{`{"id":1,"kind":"google_ical","name":"Mama","has_credential":true,"last_success_at":"`,
		`"last_error":null,"calendars":[{"id":1,"name":"Mama","enabled":true,"visible":true,"person_id":null,"color":null}]}`} {
		if !strings.Contains(body, want) {
			t.Errorf("body %s lacks %s", body, want)
		}
	}
}

// Pydantic's lengths count code points, and a name is not trimmed
func TestLimitsCountCodePoints(t *testing.T) {
	w := apitest.New(t)
	name := strings.Repeat("ä", 100)
	r := addGoogle(w, googleURL, name)
	wantStatus(t, r, 201)
	wantStatus(t, addGoogle(w, googleURL+"?2", name+"x"), 422)
}

func TestPostWithAnUnknownKindOrMissingFieldsIs422WithAList(t *testing.T) {
	w := apitest.New(t)
	for _, body := range []map[string]any{{"kind": "other", "name": "x"}, {"kind": "google_ical", "name": "x"},
		{"kind": "icloud_caldav", "name": "x", "apple_id": "ab", "password": "p"}, {"name": "x"}, {"kind": "google_ical", "name": "", "url": "u"},
		// Found by the contract check: a null kind was taken for iCloud's
		{"kind": nil, "name": "x", "url": "u"}, {"kind": nil, "name": "x", "apple_id": "abc", "password": "p"}} {
		r := w.Do("POST", "/api/sources", body, apitest.Login(admin))
		if _, isList := r.Detail().([]any); r.Status != 422 || !isList {
			t.Errorf("%v: %d %s", body, r.Status, r.Body)
		}
	}
}

// A key that matches a field only in another letter case is an unknown key, which Pydantic ignores: it is never taken
// as the field (Go's JSON would).
func TestKeysInOtherLettersAreIgnored(t *testing.T) {
	w := apitest.New(t)
	login := apitest.Login(admin)
	// POST: both kinds miss their fields
	for _, body := range []map[string]any{
		{"Kind": "google_ical", "Name": "x", "URL": googleURL},
		{"kind": "google_ical", "Name": "x", "url": googleURL},
		{"kind": "google_ical", "name": "x", "Url": googleURL},
		{"kind": "icloud_caldav", "name": "x", "Apple_Id": appleID, "password": password},
		{"kind": "icloud_caldav", "name": "x", "apple_id": appleID, "PASSWORD": password},
	} {
		w.Web.Set(googleURL, apitest.Fussball)
		r := w.Do("POST", "/api/sources", body, login)
		if _, isList := r.Detail().([]any); r.Status != 422 || !isList {
			t.Errorf("%v: %d %s", body, r.Status, r.Body)
		}
	}
	if n := w.Count("sources"); n != 0 {
		t.Fatalf("%d sources", n)
	}
	created := source(t, addGoogle(w, googleURL, "Mama"))
	id, calendar := created.ID, created.Calendars[0].ID
	// PATCH source: nothing changes, and nothing is synced
	before := len(w.Web.Requests())
	r := w.Do("PATCH", fmt.Sprintf("/api/sources/%d", id), map[string]any{"Name": "x", "URL": "https://example.com/gone.ics"}, login)
	if r.Status != 200 || r.JSON()["name"] != "Mama" || len(w.Web.Requests()) != before {
		t.Fatalf("PATCH source: %d %s (%d requests)", r.Status, r.Body, len(w.Web.Requests())-before)
	}
	// PATCH calendar
	r = w.Do("PATCH", fmt.Sprintf("/api/calendars/%d", calendar), map[string]any{"PERSON_ID": 9999, "Color": "red", "Visible": false, "ENABLED": false}, login)
	want := map[string]any{"id": float64(calendar), "name": "Mama", "enabled": true, "visible": true, "person_id": nil, "color": nil}
	if r.Status != 200 || !reflect.DeepEqual(r.JSON(), want) {
		t.Fatalf("PATCH calendar: %d %s", r.Status, r.Body)
	}
	// PATCH settings
	r = w.Do("PATCH", "/api/settings", map[string]any{"Family_Color": "red", "WALL_THEME": "daely"}, login)
	if r.Status != 200 || r.JSON()["family_color"] != "#7c3aed" || r.JSON()["wall_theme"] != "aurora" {
		t.Fatalf("PATCH settings: %d %s", r.Status, r.Body)
	}
	// The exact key still works, beside a wrong one
	r = w.Do("PATCH", "/api/settings", map[string]any{"Family_Color": "red", "family_color": "#010203"}, login)
	if r.Status != 200 || r.JSON()["family_color"] != "#010203" {
		t.Fatalf("PATCH settings: %d %s", r.Status, r.Body)
	}
}
