package api

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// schemaRefPrefix starts a reference to a schema of the OpenAPI document,
// and a link to one in a description, such as
// #/components/schemas/PlaybookRun.
const schemaRefPrefix = "#/components/schemas/"

// eventDataExtension is the extension of an SSE operation's stream schema
// that refers to the schemas of its events' data (documentSSE).
const eventDataExtension = "x-event-data"

// schemaLink matches a link to a schema of the document in a text.
var schemaLink = regexp.MustCompile(regexp.QuoteMeta(schemaRefPrefix) + `([A-Za-z0-9_.-]+)`)

// schemaLinks returns the names of the schemas that the text links to, in
// order, each once.
func schemaLinks(text string) []string {
	var names []string
	for _, m := range schemaLink.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(names, m[1]) {
			names = append(names, m[1])
		}
	}
	return names
}

// checkSchemaLinks returns an error when the document, decoded into any,
// refers or links to a schema that it doesn't have, in a $ref or in a text,
// such as a description. huma leaves out of the document the schemas that
// nothing in it refers to, so a schema that only a text names is missing
// from it (#190).
func checkSchemaLinks(doc any) error {
	root, _ := doc.(map[string]any)
	components, _ := root["components"].(map[string]any)
	schemas, _ := components["schemas"].(map[string]any)
	var missing []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		case string:
			for _, name := range schemaLinks(v) {
				if _, ok := schemas[name]; !ok && !slices.Contains(missing, name) {
					missing = append(missing, name)
				}
			}
		}
	}
	walk(doc)
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("api: the OpenAPI document links to schemas that it doesn't have, which only texts "+
			"name: refer to each, as an SSE operation's description does to its events' data: %s",
			strings.Join(missing, ", "))
	}
	return nil
}
