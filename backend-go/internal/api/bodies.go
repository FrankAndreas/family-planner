package api

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/frankandreas/family-planner/backend-go/internal/pyjson"
)

// onlyKnownKeys is for the whole API (as in brightville): it drops every key of a JSON body that isn't exactly a
// property's name, before the body is validated and decoded, so both see the same. Pydantic ignores such keys, and so
// does this; Go's JSON would take "Name" for "name", and a key sent twice counts once (the last value).
func (s *server) onlyKnownKeys(ctx huma.Context, next func(huma.Context)) {
	if schema := bodySchema(ctx.Operation()); schema != nil {
		r, _ := humago.Unwrap(ctx)
		r.Body = &knownKeysBody{ReadCloser: r.Body, limit: ctx.Operation().MaxBodyBytes,
			clean: func(body []byte) []byte { return knownKeys(s.api.OpenAPI().Components.Schemas, schema, body) }}
	}
	next(ctx)
}

func bodySchema(op *huma.Operation) *huma.Schema {
	if op.RequestBody == nil || op.RequestBody.Content["application/json"] == nil {
		return nil
	}
	return op.RequestBody.Content["application/json"].Schema
}

// knownKeysBody is a request's body after clean; nothing is read before Huma does.
type knownKeysBody struct {
	io.ReadCloser
	limit int64 // Huma's, none if not above 0
	clean func([]byte) []byte
	out   io.Reader
}

func (b *knownKeysBody) Read(p []byte) (int, error) {
	if b.out == nil {
		src := io.Reader(b.ReadCloser)
		if b.limit > 0 {
			src = io.LimitReader(src, b.limit+1)
		}
		body, err := io.ReadAll(src)
		switch {
		case err != nil:
			b.out = io.MultiReader(bytes.NewReader(body), failing{err})
		case b.limit > 0 && int64(len(body)) > b.limit:
			// Huma's to refuse: as it came
			b.out = io.MultiReader(bytes.NewReader(body), b.ReadCloser)
		default:
			b.out = bytes.NewReader(b.clean(body))
		}
	}
	return b.out.Read(p)
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }

// knownKeys is the body with only the keys its schema has; what is no JSON, or not an object, stays as it is, for the
// validation to refuse.
func knownKeys(registry huma.Registry, schema *huma.Schema, body []byte) []byte {
	if !json.Valid(body) {
		return body
	}
	for schema != nil && schema.Ref != "" {
		schema = registry.SchemaFromRef(schema.Ref)
	}
	trimmed := bytes.TrimSpace(body)
	if schema == nil || len(trimmed) == 0 || trimmed[0] != '{' {
		return body
	}
	// A body of one of several kinds has the keys of them all
	known := map[string]bool{}
	for _, variant := range append([]*huma.Schema{schema}, schema.OneOf...) {
		for variant != nil && variant.Ref != "" {
			variant = registry.SchemaFromRef(variant.Ref)
		}
		if variant != nil {
			for name := range maps.Keys(variant.Properties) {
				known[name] = true
			}
		}
	}
	members, ok := pyjson.Members(trimmed)
	if !ok {
		return body
	}
	out := []byte{'{'}
	for _, member := range members {
		if !known[member.Key] {
			continue
		}
		if len(out) > 1 {
			out = append(out, ',')
		}
		key, err := json.Marshal(member.Key)
		if err != nil {
			return body
		}
		out = append(append(append(out, key...), ':'), member.Value...)
	}
	return append(out, '}')
}
