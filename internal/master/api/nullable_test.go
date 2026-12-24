package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
)

// Gadget is the object of the Nullable fields of the tests.
type Gadget struct {
	Name string `json:"name" doc:"The gadget's name."`
	Size int    `json:"size" doc:"The gadget's size."`
}

type nullableOutput struct {
	Body struct {
		Set    api.Nullable[Gadget] `json:"set" doc:"A gadget."`
		Unset  api.Nullable[Gadget] `json:"unset" doc:"No gadget."`
		Scalar api.Nullable[int]    `json:"scalar" doc:"A number."`
	}
}

func registerNullable(ta *testAPI) {
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "get-gadgets", Method: http.MethodGet, Path: "/api/v1/gadgets"},
		Permission: api.Public,
	}, func(context.Context, *struct{}) (*nullableOutput, error) {
		out := &nullableOutput{}
		out.Body.Set = api.NullableOf(Gadget{Name: "sprocket", Size: 3})
		out.Body.Unset = api.NullableFrom[Gadget](nil)
		out.Body.Scalar = api.NullableOf(7)
		return out, nil
	})
}

// A Nullable is its value in a response, or null.
func TestNullableInAResponse(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerNullable(ta)
	rec := ta.get(t, "/api/v1/gadgets", "")
	const want = `{"set":{"name":"sprocket","size":3},"unset":null,"scalar":7}`
	var got, wanted any
	decodeJSON(t, rec.Body.Bytes(), &got)
	decodeJSON(t, []byte(want), &wanted)
	if rec.Code != http.StatusOK || !reflect.DeepEqual(got, wanted) {
		t.Errorf("GET /api/v1/gadgets = %d %s, want 200 %s", rec.Code, rec.Body, want)
	}
}

// The OpenAPI document shows a Nullable as anyOf its value's schema, by
// $ref for an object, and null, with its field's description, and the
// field as required: it's always there, if only as null.
func TestNullableSchema(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerNullable(ta)
	oapi := ta.OpenAPI()
	body := oapi.Paths["/api/v1/gadgets"].Get.Responses["200"].Content["application/json"].Schema
	schema := oapi.Components.Schemas.SchemaFromRef(body.Ref)
	for name, want := range map[string]struct {
		description string
		value       huma.Schema
	}{
		"set":    {"A gadget.", huma.Schema{Ref: "#/components/schemas/Gadget"}},
		"unset":  {"No gadget.", huma.Schema{Ref: "#/components/schemas/Gadget"}},
		"scalar": {"A number.", huma.Schema{Type: huma.TypeInteger}},
	} {
		s := schema.Properties[name]
		switch {
		case s == nil:
			t.Errorf("the schema has no property %s", name)
		case s.Description != want.description:
			t.Errorf("the description of %s is %q, want %q", name, s.Description, want.description)
		case len(s.AnyOf) != 2 || s.AnyOf[0].Ref != want.value.Ref || s.AnyOf[0].Type != want.value.Type ||
			s.AnyOf[1].Type != huma.TypeNull:
			got, _ := json.Marshal(s)
			t.Errorf("the schema of %s is %s, want anyOf %+v and null", name, got, want.value)
		}
		if !slices.Contains(schema.Required, name) {
			t.Errorf("%s isn't required, want it to be: it's always there", name)
		}
	}
	gadget := oapi.Components.Schemas.Map()["Gadget"]
	if gadget == nil || gadget.Properties["name"] == nil || gadget.Properties["size"] == nil {
		t.Errorf("the schema of Gadget is %+v, want its properties", gadget)
	}
}

func TestNullableJSON(t *testing.T) {
	for _, tc := range []struct {
		value api.Nullable[Gadget]
		json  string
	}{
		{api.Nullable[Gadget]{}, `null`},
		{api.NullableFrom[Gadget](nil), `null`},
		{api.NullableFrom(&Gadget{Name: "cog"}), `{"name":"cog","size":0}`},
		{api.NullableOf(Gadget{Name: "sprocket", Size: 3}), `{"name":"sprocket","size":3}`},
	} {
		b, err := json.Marshal(tc.value)
		if err != nil || string(b) != tc.json {
			t.Errorf("json.Marshal(%+v) = %s, %v; want %s", tc.value, b, err, tc.json)
		}
		// Over a value, which a null clears.
		got := api.NullableOf(Gadget{Name: "old", Size: 9})
		if err := json.Unmarshal([]byte(tc.json), &got); err != nil {
			t.Errorf("json.Unmarshal(%s): %v", tc.json, err)
			continue
		}
		switch {
		case tc.value.Value == nil && got.Value != nil:
			t.Errorf("json.Unmarshal(%s) = %+v, want null", tc.json, *got.Value)
		case tc.value.Value != nil && (got.Value == nil || *got.Value != *tc.value.Value):
			t.Errorf("json.Unmarshal(%s) = %+v, want %+v", tc.json, got.Value, *tc.value.Value)
		}
	}
	// In an object, a field that's missing stays as it is.
	var out struct {
		G api.Nullable[Gadget] `json:"g"`
		H api.Nullable[Gadget] `json:"h"`
	}
	out.H = api.NullableOf(Gadget{Name: "kept"})
	if err := json.Unmarshal([]byte(`{"g":{"name":"cog","size":1}}`), &out); err != nil ||
		out.G.Value == nil || *out.G.Value != (Gadget{Name: "cog", Size: 1}) ||
		out.H.Value == nil || out.H.Value.Name != "kept" {
		t.Errorf("json.Unmarshal = %+v, %+v, %v; want cog and kept", out.G.Value, out.H.Value, err)
	}
	var bad api.Nullable[Gadget]
	if err := json.Unmarshal([]byte(`{"name":7}`), &bad); err == nil {
		t.Errorf("json.Unmarshal of a wrong type = %+v, want an error", bad.Value)
	}
}
