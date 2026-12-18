package api

// The family colour and the wall's theme (settings_api.patch_settings).

import (
	"context"
	"database/sql"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/frankandreas/family-planner/backend-go/internal/config"
	"github.com/frankandreas/family-planner/backend-go/internal/db/q"
	"github.com/frankandreas/family-planner/backend-go/internal/store"
)

func (s *server) registerSettings() {
	loggedIn(s, huma.Operation{
		OperationID: "patch_settings", Method: http.MethodPatch, Path: "/api/settings", Tags: []string{"settings"},
		Summary: "Patch Settings",
	}, true, func(ctx context.Context, in *struct{ Body SettingsPatch }) (*struct{ Body SettingsOut }, error) {
		// A write finishes when the client hangs up
		ctx = context.WithoutCancel(ctx)
		var out SettingsOut
		// Both are checked before either is saved
		err := store.InTx(ctx, s.DB, func(tx *q.Queries) error {
			row, err := store.Settings(ctx, tx)
			if err != nil {
				return err
			}
			if in.Body.FamilyColor != nil {
				if row.FamilyColor, err = colour(*in.Body.FamilyColor); err != nil {
					return err
				}
			}
			if in.Body.WallTheme != nil {
				if !slices.Contains(config.Themes, *in.Body.WallTheme) {
					return unprocessable("unknown_theme")
				}
				row.WallTheme = sql.NullString{String: *in.Body.WallTheme, Valid: true}
			}
			if err := tx.UpdateSettings(ctx, q.UpdateSettingsParams{FamilyColor: row.FamilyColor, WallTheme: row.WallTheme}); err != nil {
				return err
			}
			out = SettingsOut{FamilyColor: row.FamilyColor, WallTheme: store.WallTheme(row)}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return &struct{ Body SettingsOut }{out}, nil
	})
}
