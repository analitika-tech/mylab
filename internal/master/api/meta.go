package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
)

// Pong is the answer of GET /api/v1/ping.
type Pong struct {
	Pong bool `json:"pong" example:"true" doc:"Always true."`
}

type pingOutput struct {
	Body Pong
}

type openAPIOutput struct {
	Body func(huma.Context)
}

// registerMeta registers the operations about the API itself.
func (a *API) registerMeta() {
	Register(a, Operation{
		Operation: huma.Operation{
			OperationID: "ping",
			Method:      http.MethodGet,
			Path:        BasePath + "/ping",
			Summary:     "Check connectivity",
			Description: `Answers {"pong": true}, to show that the API is reachable. It needs no credential, and checks nothing else: /readyz tells whether the master is ready.`,
			Tags:        []string{"Meta"},
		},
		Permission: Public,
	}, func(context.Context, *struct{}) (*pingOutput, error) {
		return &pingOutput{Body: Pong{Pong: true}}, nil
	})

	Register(a, Operation{
		Operation: huma.Operation{
			OperationID: "get-openapi",
			Method:      http.MethodGet,
			Path:        BasePath + "/openapi.json",
			Summary:     "Get the OpenAPI document",
			Description: "Returns this document: the OpenAPI 3.1 description of the API.",
			Tags:        []string{"Meta"},
			Responses: map[string]*huma.Response{
				"200": {
					Description: "The OpenAPI document.",
					Content: map[string]*huma.MediaType{
						"application/json": {Schema: &huma.Schema{Type: huma.TypeObject, Description: "An OpenAPI 3.1 document."}},
					},
				},
			},
		},
		Permission: Public,
	}, func(context.Context, *struct{}) (*openAPIOutput, error) {
		doc, err := a.Document()
		if err != nil {
			return nil, err
		}
		return &openAPIOutput{Body: func(ctx huma.Context) {
			ctx.SetHeader("Content-Type", "application/json")
			ctx.SetStatus(http.StatusOK)
			_, _ = ctx.BodyWriter().Write(doc)
		}}, nil
	})
}
