package web

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// goldenInventory returns an inventory's document as the API renders it: a
// golden file of the master's own tests, so that the UI's follow the document.
func goldenInventory(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "master", "inventory", "inventoryapi", "testdata", name)) //nolint:gosec // G304: a file that the test names.
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// serveInventory answers GET /projects/{id}/inventory?format=markdown, which
// project.read opens, so that everyone who sees the project gets it: the
// project's document, or its other one for a caller without webhooks.manage.
// Without the format, it answers the JSON's attention section, which a
// stack's page reads for its restore after a failed deploy (#254).
func (f *fakeAPI) serveInventory(w http.ResponseWriter, r *http.Request, email, id string) {
	p := f.visibleProjectLocked(email, id)
	switch {
	case p == nil:
		writeProjectNotFound(w)
	case r.Method == http.MethodGet && r.URL.Query().Get("format") == "":
		p.inventoryReads++
		if p.attention == nil {
			writeProblem(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"attention": map[string]any{"items": p.attention}})
	case r.Method != http.MethodGet || r.URL.Query().Get("format") != "markdown":
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the UI gets the Markdown")
	case p.inventory == "":
		writeProblem(w, http.StatusInternalServerError, "internal_error", "internal server error")
	default:
		md := p.inventory
		if p.inventoryForbidden != "" && !slices.Contains(f.projectPermissionsLocked(email, p), "webhooks.manage") {
			md = p.inventoryForbidden
		}
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		_, _ = io.WriteString(w, md)
	}
}
