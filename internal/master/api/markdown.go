package api

import (
	"bytes"
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"
)

// The media type of a Markdown document.
const (
	markdownMediaType   = "text/markdown"
	markdownContentType = markdownMediaType + "; charset=utf-8"
)

// DocumentOutput is the output of the handler of an operation that answers
// with a T, as JSON, or with the same as a Markdown document, such as a
// project's inventory for ?format=markdown: DocumentJSON and
// DocumentMarkdown return it. Register documents both.
type DocumentOutput[T any] struct {
	Body func(huma.Context)
}

// DocumentJSON returns the output that answers with v, as JSON.
func DocumentJSON[T any](v T) (*DocumentOutput[T], error) {
	// Encoded before anything is sent, so that a failure is a 500.
	var b bytes.Buffer
	if err := huma.DefaultJSONFormat.Marshal(&b, v); err != nil {
		return nil, err
	}
	return document[T]("application/json", b.Bytes()), nil
}

// DocumentMarkdown returns the output that answers with the Markdown.
func DocumentMarkdown[T any](md []byte) *DocumentOutput[T] {
	return document[T](markdownContentType, md)
}

func document[T any](contentType string, body []byte) *DocumentOutput[T] {
	return &DocumentOutput[T]{Body: func(hctx huma.Context) {
		hctx.SetHeader("Content-Type", contentType)
		hctx.SetStatus(http.StatusOK)
		_, _ = hctx.BodyWriter().Write(body)
	}}
}

// documented is an output that documents its operation's response itself.
type documented interface {
	document(op *huma.Operation, r huma.Registry)
}

// document documents the operation's two answers.
func (DocumentOutput[T]) document(op *huma.Operation, r huma.Registry) {
	op.Responses = map[string]*huma.Response{"200": {
		Description: "The document, as JSON, or as Markdown.",
		Content: map[string]*huma.MediaType{
			"application/json": {Schema: r.Schema(reflect.TypeFor[T](), true, "")},
			markdownMediaType:  {Schema: &huma.Schema{Type: huma.TypeString}},
		},
	}}
}
