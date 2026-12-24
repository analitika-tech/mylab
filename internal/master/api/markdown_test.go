package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
)

type gadgetInput struct {
	Format string `query:"format" enum:"json,markdown" default:"json"`
}

// An operation with a DocumentOutput answers JSON or Markdown, each with its
// media type, and the OpenAPI document has both.
func TestDocumentOutput(t *testing.T) {
	ta := newAPI(t, api.Config{})
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "get-gadget", Method: http.MethodGet, Path: "/api/v1/gadget"},
		Permission: api.Public,
	}, func(_ context.Context, in *gadgetInput) (*api.DocumentOutput[Gadget], error) {
		if in.Format == "markdown" {
			return api.DocumentMarkdown[Gadget]([]byte("# Sprocket\n")), nil
		}
		return api.DocumentJSON(Gadget{Name: "<sprocket>", Size: 3})
	})
	for target, want := range map[string]struct {
		status            int
		contentType, body string
	}{
		"/api/v1/gadget":                 {200, "application/json", `{"name":"<sprocket>","size":3}`},
		"/api/v1/gadget?format=json":     {200, "application/json", `{"name":"<sprocket>","size":3}`},
		"/api/v1/gadget?format=markdown": {200, "text/markdown; charset=utf-8", "# Sprocket"},
		"/api/v1/gadget?format=html":     {422, "application/problem+json", "query.format"},
	} {
		rec := ta.get(t, target, "")
		if rec.Code != want.status || rec.Header().Get("Content-Type") != want.contentType || !strings.Contains(rec.Body.String(), want.body) {
			t.Errorf("GET %s = %d, %s, %s", target, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
	}
	doc, err := ta.Document()
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Content map[string]struct {
					Schema map[string]any
				}
			}
		}
	}
	decodeJSON(t, doc, &got)
	content := got.Paths["/api/v1/gadget"]["get"].Responses["200"].Content
	if len(content) != 2 || content["application/json"].Schema["$ref"] != "#/components/schemas/Gadget" ||
		content["text/markdown"].Schema["type"] != "string" {
		t.Errorf("the operation's responses are %+v", content)
	}
}
