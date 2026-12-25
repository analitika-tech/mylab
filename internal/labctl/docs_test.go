package labctl

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// labctl docs --company reads the company's docs (DOC-03) with the
// context's session: the platform's, or the project's with --project.
// Without a session, the master refuses it.
func TestCompanyDocs(t *testing.T) {
	m := newFakeMaster(t)
	tree := `{"title":"Example Co","folder":"docs/","commit":"0123456789abcdef0123","home":{"path":"","title":"Example Co"},` +
		`"items":[{"path":"decisions","title":"Decisions","has_page":true,"items":[{"path":"decisions/b","title":"B","has_page":true,"items":[]}]},` +
		`{"path":"site","title":"site","has_page":false,"items":[{"path":"site/master","title":"The master","has_page":true,"items":[]}]}],` +
		`"problems":[{"path":"docs/README.md","line":3,"message":"links to x.md, which isn't in the repository at the synced commit"}]}`
	m.json("GET /company-docs", tree)
	m.json("GET /projects/"+projectID+"/company-docs", `{"title":"Genomics","folder":"projects/genomics/docs/","commit":"abc","home":null,"items":[],"problems":[]}`)
	page := func(path, markdown string) {
		m.handle("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("format") == "markdown" {
				w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
				_, _ = io.WriteString(w, markdown)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"path":"decisions/b","commit":"0123456789abcdef0123"}`)
		})
	}
	page("/company-docs/decisions/b", "# B\n\nWhy \x1b[31mnot\x1b[0m.\n")
	page("/company-docs/README.md", "# Example Co\n")
	page("/projects/"+projectID+"/company-docs/runbook", "# Runbook\n")
	m.handle("GET /company-docs/images/flow.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = io.WriteString(w, "\x89PNG\r\n")
	})
	m.json("GET /company-docs/search", `{"items":[{"project_id":null,"project_name":null,"path":"decisions/b","title":"B",`+
		`"heading":"Why","heading_id":"why","snippet":"x"},{"project_id":"`+projectID+`","project_name":"genomics","path":"",`+
		`"title":"Genomics","heading":"","heading_id":"","snippet":"y"}],"next_cursor":null}`)

	u := loggedIn(t, m)
	u.check(0, []string{"docs", "--company"})
	want := "Example Co: docs/ at 0123456789ab\n/              Example Co\ndecisions      Decisions\n  decisions/b  B\n" +
		"site           (no page)\n  site/master  The master\n"
	if u.out.String() != want {
		t.Errorf("labctl docs --company prints\n%s\nwant\n%s", u.out.String(), want)
	}
	if !strings.Contains(u.err.String(), "The pages have 1 problems") {
		t.Errorf("labctl docs --company doesn't say that there are problems: %s", u.err.String())
	}
	u.check(0, []string{"docs", "--company", "list", "-o", "json"}, `"has_page":false`)

	// A page, by its folder, its README.md or its link in the web UI; the
	// home page; an image, as it is.
	for _, arg := range []string{"decisions/b", "decisions/b/", "decisions/b/README.md", m.srv.URL + "/docs/company/decisions/b#why"} {
		u.out.Reset()
		u.check(0, []string{"docs", "--company", arg})
		if want := "# B\n\nWhy �[31mnot�[0m.\n"; u.out.String() != want {
			t.Errorf("labctl docs --company %s prints %q, want %q", arg, u.out.String(), want)
		}
	}
	u.check(0, []string{"docs", "--company", "decisions/b", "-o", "json"}, `"commit":"0123456789abcdef0123"`)
	u.check(0, []string{"docs", "--company", "/"}, "# Example Co")
	u.out.Reset()
	u.check(0, []string{"docs", "--company", "images/flow.png"})
	if u.out.String() != "\x89PNG\r\n" {
		t.Errorf("an image prints %q", u.out.String())
	}
	for _, c := range m.calls {
		if strings.HasPrefix(c.op, "GET /company-docs") && c.auth == "" {
			t.Errorf("%s was sent without the session's token", c.op)
		}
	}

	// A project's, by its name.
	u.check(0, []string{"docs", "--company", "--project", "genomics"}, "Genomics: projects/genomics/docs/ at abc")
	u.check(0, []string{"docs", "--company", "--project", "genomics", "runbook"}, "# Runbook")

	// The search: every tree that the user reads.
	u.check(0, []string{"docs", "search", "--company", "why", "--limit", "5"},
		"PROJECT", "-         decisions/b#why  B › Why", "genomics  /                Genomics")
	if calls := m.callsTo("GET /company-docs/search"); calls[len(calls)-1].query != "limit=5&q=why" {
		t.Errorf("labctl docs search --company asks for %q", calls[len(calls)-1].query)
	}

	// Mistakes.
	u.check(3, []string{"docs", "--company", "versions"}, "no versions")
	u.check(3, []string{"docs", "--company", "--version", "1.1"}, "--version is for mylab's own docs")
	u.check(3, []string{"docs", "search", "--company", "x", "--project", "genomics"}, "--project isn't for search")
	u.check(3, []string{"docs", "--project", "genomics"}, "--project is for --company")
	u.check(3, []string{"docs", "--company", "nope"}, "not_found")

	// Without a session: the master refuses, and labctl says why.
	n := newUser(t)
	n.env.Getenv = func(k string) string {
		if k == "MYLAB_URL" {
			return m.srv.URL
		}
		return ""
	}
	n.check(3, []string{"docs", "--company", "--debug"}, "401", "the company's docs need a session")
}
