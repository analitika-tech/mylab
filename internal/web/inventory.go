package web

import (
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
)

func (p apiProject) inventoryPath() string { return projectPath(p.ID) + "/inventory" }

// inventory returns the project's inventory, as the Markdown document that the
// API makes of it, for the viewer, at the call (INV-01).
func (c *apiClient) inventory(projectID string) ([]byte, error) {
	b, _, err := c.raw("/projects/"+url.PathEscape(projectID)+"/inventory?format=markdown", "text/markdown")
	return b, err
}

// apiAttentionItem is an item of an inventory's attention section, as its
// JSON has it: what a page takes from the master rather than work out
// itself, such as the restore that it suggests after a failed deploy
// (#254).
type apiAttentionItem struct {
	Code     string `json:"code"`
	Resource *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"resource"`
	Command *string `json:"command"`
}

// attention returns the items of the project's inventory's attention
// section, for the viewer, at the call. The inventory is made for each call,
// the cluster's live parts included, so a page asks for it only when it
// needs an item.
func (c *apiClient) attention(projectID string) ([]apiAttentionItem, error) {
	var inv struct {
		Attention struct {
			Items []apiAttentionItem `json:"items"`
		} `json:"attention"`
	}
	err := c.call(http.MethodGet, "/projects/"+url.PathEscape(projectID)+"/inventory", nil, &inv)
	return inv.Attention.Items, err
}

// inventoryView is a project's inventory, rendered, or as its Markdown.
type inventoryView struct {
	project apiProject
	// markdown is the document as the API sent it, and html what the
	// preview shows of it.
	markdown, html string
	// source is whether the page shows the Markdown rather than the preview.
	source bool
	// generated is when the document says that it was made.
	generated time.Time
	// alerts says that the viewer may read the project's alerts, to which
	// the page links (UI-44).
	alerts bool
}

// sourceView is the value of the query's view that shows the Markdown.
const sourceView = "source"

// path returns the path of the view that the page shows, which Refresh loads
// again.
func (v inventoryView) path() string {
	if v.source {
		return v.project.inventoryPath() + "?view=" + sourceView
	}
	return v.project.inventoryPath()
}

// views are the links of the switch between the two views.
func (v inventoryView) views() []switchLink {
	return []switchLink{
		{label: "Preview", href: v.project.inventoryPath(), current: !v.source},
		{label: "Markdown", href: v.project.inventoryPath() + "?view=" + sourceView, current: v.source},
	}
}

// download is the path of the document as a file, and fileName the name that
// the browser saves it as.
func (v inventoryView) download() string { return v.project.inventoryPath() + ".md" }
func (v inventoryView) fileName() string { return inventoryFileName(v.project.Name) }

// inventoryFileName returns the name of the file of a project's inventory: the
// project's name, in which what a file's name can't have, or shouldn't, is a
// hyphen, then -inventory.md.
func inventoryFileName(project string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Cf, r):
			return -1
		case unicode.IsControl(r) || strings.ContainsRune(`\/:*?"<>|%`, r):
			return '-'
		}
		return r
	}, project)
	// A leading dot would hide the file.
	if name = strings.Trim(name, " .-"); name == "" {
		return "inventory.md"
	}
	return name + "-inventory.md"
}

// generatedAt finds when an inventory's document was made, in its Project
// section. Nothing that others wrote starts a line of it.
var generatedAt = regexp.MustCompile(`(?m)^- Generated at: (\S+)$`)

// newInventoryView returns the view of the project's inventory.
func newInventoryView(proj apiProject, md []byte, source bool) (inventoryView, error) {
	v := inventoryView{project: proj, markdown: string(md), source: source}
	if m := generatedAt.FindSubmatch(md); m != nil {
		v.generated, _ = time.Parse(time.RFC3339, string(m[1]))
	}
	if source {
		return v, nil
	}
	var err error
	v.html, err = renderMarkdown(md)
	return v, err
}

// showInventory serves GET /projects/{id}/inventory: the project's inventory,
// made for this request, rendered, or with ?view=source as its Markdown.
// Everyone who sees the project may open it: the document itself says what the
// viewer may not see, and what the cluster didn't answer.
func (s *server) showInventory(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	md, err := v.api.inventory(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	iv, err := newInventoryView(proj, md, r.URL.Query().Get("view") == sourceView)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	iv.alerts = v.perms.canInProject("alerts.read")
	s.render(w, r, http.StatusOK, inventoryPage(s.newPage(r, v, "Inventory"), iv))
}

// downloadInventory serves GET /projects/{id}/inventory.md: the project's
// inventory, made for this request, as a file, byte for byte as the API
// answers it.
func (s *server) downloadInventory(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	md, err := v.api.inventory(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/markdown; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": inventoryFileName(proj.Name)}))
	_, _ = w.Write(md)
}
