package api

// The people a calendar can be given to (settings_api.people).

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
)

func (s *server) registerPeople() {
	loggedIn(s, huma.Operation{
		OperationID: "people", Method: http.MethodGet, Path: "/api/people", Tags: []string{"settings"}, Summary: "People",
	}, true, func(ctx context.Context, _ *struct{}) (*struct{ Body []PersonOut }, error) {
		rows, err := q.New(s.DB).ActivePeopleByName(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]PersonOut, 0, len(rows))
		for _, p := range rows {
			out = append(out, PersonOut{ID: p.ID, Name: p.Name, Color: textOf(p.Color)})
		}
		return &struct{ Body []PersonOut }{out}, nil
	})
}
