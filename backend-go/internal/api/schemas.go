package api

// The API's request and response types, under the names Python's OpenAPI document gave them where it had any. Every
// answer field is always sent, if need be as null; a list is never null.
//
// A request key that may be left out and may be null is a pointer (`nullable:"true"`): null counts as left out, as with
// Pydantic's `str | None = None`. Where "left out" and null differ (a calendar's person_id and color), it is an
// opt.Of. The lengths are Pydantic's (code points).

import (
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-planner/backend-go/internal/db"
	"github.com/frankandreas/family-planner/backend-go/internal/occurrences"
	"github.com/frankandreas/family-planner/backend-go/internal/opt"
)

// The kinds of source.
const (
	kindGoogle = "google_ical"
	kindICloud = "icloud_caldav"
)

// PersonRef is whose a calendar is.
type PersonRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// EventOut is an event of a range: a timed one carries its offset ("2026-11-05T09:00:00+01:00"), an all-day one is a
// date ("2026-11-05"), its end the day after its last.
type EventOut occurrences.Entry

// CalendarOut is a calendar as the wall lists it: no error details, only whether its source is fine.
type CalendarOut struct {
	ID            int64       `json:"id"`
	Name          string      `json:"name"`
	Color         string      `json:"color"`
	Person        *PersonRef  `json:"person"`
	Visible       bool        `json:"visible"`
	OK            bool        `json:"ok"`
	LastSuccessAt *db.UTCTime `json:"last_success_at" nullable:"true"`
}

// TransformSchema: a person or null (Huma can't say that for a type that has a schema of its own).
func (CalendarOut) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["person"] = &huma.Schema{AnyOf: []*huma.Schema{s.Properties["person"], {Type: huma.TypeNull}}}
	return s
}

// ConfigOut is what the screens know without a login.
type ConfigOut struct {
	Language    string `json:"language" enum:"de,en"`
	FamilyColor string `json:"family_color"`
	// The wall's look: it has no login, a parent picks it in the settings
	WallTheme string      `json:"wall_theme"`
	SyncedAt  *db.UTCTime `json:"synced_at" nullable:"true"`
}

// SourceCalendarOut is a calendar in the settings.
type SourceCalendarOut struct {
	ID       int64   `json:"id"`
	Name     string  `json:"name"`
	Enabled  bool    `json:"enabled"`
	Visible  bool    `json:"visible"`
	PersonID *int64  `json:"person_id" nullable:"true"`
	Color    *string `json:"color" nullable:"true"`
}

// SourceOut is a source in the settings: it says that a login is stored, never what it is.
type SourceOut struct {
	ID            int64       `json:"id"`
	Kind          string      `json:"kind" enum:"google_ical,icloud_caldav"`
	Name          string      `json:"name"`
	HasCredential bool        `json:"has_credential"`
	LastSuccessAt *db.UTCTime `json:"last_success_at" nullable:"true"`
	// An error code (source_auth, source_not_found, source_unreachable, source_invalid, source_key), never a message
	LastError *string             `json:"last_error" nullable:"true"`
	Calendars []SourceCalendarOut `json:"calendars"`
}

// PersonOut is a person a calendar can be given to.
type PersonOut struct {
	ID    int64   `json:"id"`
	Name  string  `json:"name"`
	Color *string `json:"color" nullable:"true"`
}

// SettingsOut is the settings after a change.
type SettingsOut struct {
	FamilyColor string `json:"family_color"`
	WallTheme   string `json:"wall_theme"`
}

// GoogleIn is a Google calendar's secret iCal address.
type GoogleIn struct {
	Kind string `json:"kind" enum:"google_ical"`
	Name string `json:"name" minLength:"1" maxLength:"100"`
	URL  string `json:"url" minLength:"1" maxLength:"2000"`
}

// ICloudIn is an iCloud account.
type ICloudIn struct {
	Kind     string `json:"kind" enum:"icloud_caldav"`
	Name     string `json:"name" minLength:"1" maxLength:"100"`
	AppleID  string `json:"apple_id" minLength:"3" maxLength:"200"`
	Password string `json:"password" minLength:"1" maxLength:"200"`
}

// SourceIn is a new source: a GoogleIn or an ICloudIn, told apart by kind. The schema says that; what arrives here has
// passed it, so the fields of the other kind are empty.
type SourceIn struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	AppleID  string `json:"apple_id"`
	Password string `json:"password"`
}

// Schema is one of the two, by kind.
func (SourceIn) Schema(r huma.Registry) *huma.Schema {
	google := r.Schema(reflect.TypeFor[GoogleIn](), true, "GoogleIn")
	icloud := r.Schema(reflect.TypeFor[ICloudIn](), true, "ICloudIn")
	return &huma.Schema{
		OneOf: []*huma.Schema{google, icloud},
		Discriminator: &huma.Discriminator{PropertyName: "kind", Mapping: map[string]string{
			kindGoogle: google.Ref, kindICloud: icloud.Ref,
		}},
	}
}

// SourcePatch is a change: only the keys sent (and not null) change.
type SourcePatch struct {
	Name     *string `json:"name,omitempty" nullable:"true" minLength:"1" maxLength:"100"`
	URL      *string `json:"url,omitempty" nullable:"true" minLength:"1" maxLength:"2000"`
	AppleID  *string `json:"apple_id,omitempty" nullable:"true" minLength:"3" maxLength:"200"`
	Password *string `json:"password,omitempty" nullable:"true" minLength:"1" maxLength:"200"`
}

// CalendarPatch is a change: only the keys sent change. person_id null gives the calendar back to the family, color
// null or empty takes its own colour away; visible and enabled null count as left out.
type CalendarPatch struct {
	PersonID opt.Of[int64]  `json:"person_id,omitzero" nullable:"true"`
	Color    opt.Of[string] `json:"color,omitzero" nullable:"true"`
	Visible  *bool          `json:"visible,omitempty" nullable:"true"`
	Enabled  *bool          `json:"enabled,omitempty" nullable:"true"`
}

// SettingsPatch is a change: only the keys sent (and not null) change.
type SettingsPatch struct {
	FamilyColor *string `json:"family_color,omitempty" nullable:"true"`
	WallTheme   *string `json:"wall_theme,omitempty" nullable:"true"`
}
