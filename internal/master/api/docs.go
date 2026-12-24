package api

import (
	"io"
	"net/http"
	"strings"
)

// docsPage is the interactive reference page: Stoplight Elements, which
// loads from unpkg and renders the OpenAPI document. The integrity hashes pin
// the files, as huma's own page does (huma v2.41.0, api.go).
const docsPage = `<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8">
    <meta name="referrer" content="no-referrer">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <title>myLab API reference</title>
    <link rel="stylesheet" href="https://unpkg.com/@stoplight/elements@9.0.29/styles.min.css" crossorigin integrity="sha384-iVQBHadsD+eV0M5+ubRCEVXrXEBj+BqcuwjUwPoVJc0Pb1fmrhYSAhL+BFProHdV">
    <script src="https://unpkg.com/@stoplight/elements@9.0.29/web-components.min.js" crossorigin integrity="sha384-enyjBaVmV00WFIo0D7AIVgtZ/4x0idVNWHotG8WUpvQo9HXgMSGAAW2YEOpiJTpP"></script>
  </head>
  <body style="height: 100vh;">
    <elements-api
      apiDescriptionUrl="` + BasePath + `/openapi.json"
      router="hash"
      layout="sidebar"
      tryItCredentialsPolicy="same-origin"
    ></elements-api>
  </body>
</html>
`

// docsCSP is the page's Content-Security-Policy: the pinned files, and
// requests to the API only.
var docsCSP = strings.Join([]string{
	"default-src 'none'",
	"base-uri 'none'",
	"connect-src 'self'",
	"form-action 'none'",
	"frame-ancestors 'none'",
	"sandbox allow-same-origin allow-scripts allow-popups allow-popups-to-escape-sandbox allow-downloads",
	"script-src https://unpkg.com/@stoplight/elements@9.0.29/web-components.min.js",
	"style-src 'unsafe-inline' https://unpkg.com/@stoplight/elements@9.0.29/styles.min.css",
}, "; ")

// serveDocs serves the reference page, which only development has (DESIGN
// §5). It isn't an operation, so the OpenAPI document leaves it out.
func serveDocs(w http.ResponseWriter, _ *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", docsCSP)
	_, _ = io.WriteString(w, docsPage)
}
