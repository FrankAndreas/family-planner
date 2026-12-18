package api

// Who is logged in, and where browsers log in and out (settings_api.me, public_api.hub_links).

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-planner/backend-go/internal/auth"
	"github.com/frankandreas/family-planner/backend-go/internal/config"
)

// MeOut is the person using the settings.
type MeOut struct {
	ID       int     `json:"id"`
	Name     string  `json:"name"`
	Role     string  `json:"role" enum:"PARENT,CHILD"`
	Language *string `json:"language" nullable:"true"`
	Theme    string  `json:"theme"`
}

// HubLinksOut is where the browser logs in and out.
type HubLinksOut struct {
	LoginURL  string `json:"login_url"`
	LogoutURL string `json:"logout_url"`
}

func (s *server) registerLogins() {
	loggedIn(s, huma.Operation{
		OperationID: "me", Method: http.MethodGet, Path: "/api/me", Tags: []string{"settings"}, Summary: "Me",
	}, false, func(ctx context.Context, _ *struct{}) (*struct{ Body MeOut }, error) {
		person := auth.PersonFrom(ctx)
		out := MeOut{ID: person.ID, Name: person.Name, Role: person.Role, Language: person.Language, Theme: config.DefaultTheme}
		if person.Theme != nil && *person.Theme != "" {
			out.Theme = *person.Theme
		}
		return &struct{ Body MeOut }{out}, nil
	})

	huma.Register(s.api, huma.Operation{
		OperationID: "hub_links", Method: http.MethodGet, Path: "/api/hub", Tags: []string{"public"},
		Summary: "Hub Links",
		Description: "Where browsers log in (the family hub at home) and out (the hub's logout ends it for every " +
			"family app).",
	}, func(ctx context.Context, _ *struct{}) (*struct{ Body HubLinksOut }, error) {
		publicURL := s.Hub.PublicURL()
		return &struct{ Body HubLinksOut }{HubLinksOut{LoginURL: publicURL, LogoutURL: publicURL + "/logout"}}, nil
	})
}
