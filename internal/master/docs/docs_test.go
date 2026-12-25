package docs_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	docssite "github.com/analitika-tech/mylab/docs/site"
	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/docs"
	"github.com/analitika-tech/mylab/internal/master/health"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	sitedocs "github.com/analitika-tech/mylab/internal/platform/docs"
)

const publicURL = "https://lab.example.com"

// master returns the URL of a master with /readyz and the docs of sources,
// as serve loads them, and what it logs.
func master(t *testing.T, sources ...sitedocs.Source) (string, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	lib := sitedocs.NewLibrary(log, sitedocs.Values{PublicURL: publicURL, Version: "0.3.1"}, sources...)
	t.Cleanup(func() { _ = lib.Close() })
	mux := http.NewServeMux()
	health.Register(mux, log, &health.Checks{}, health.Version{Info: buildinfo.Get()})
	a := api.New(api.Config{}, log)
	docs.RegisterDocs(a, lib)
	mux.Handle(api.BasePath+"/", a)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, &logs
}

// fixtures returns the URL of a master that serves the fixtures.
func fixtures(t *testing.T) string {
	t.Helper()
	url, _ := master(t, sitedocs.FixtureSources("0.3.1")...)
	return url
}

type response struct {
	StatusCode int
	Header     http.Header
	Body       string
}

// get sends a GET without a credential, with the header's fields.
func get(t *testing.T, url string, header ...string) response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{StatusCode: res.StatusCode, Header: res.Header, Body: string(b)}
}

func decode[T any](t *testing.T, r response) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(r.Body), &v); err != nil {
		t.Fatalf("%d %s: %v", r.StatusCode, r.Body, err)
	}
	return v
}

type problem struct {
	Code   string `json:"code"`
	Errors []struct {
		Location string `json:"location"`
		Message  string `json:"message"`
	} `json:"errors"`
}

type page struct {
	Path, Title, Description, HTML string
	Headings                       []struct {
		Level    int
		ID, Text string
	}
	Breadcrumbs    []struct{ Path, Title string }
	Previous, Next *struct{ Path, Title string }
}

// Without a session, the docs that the master embeds give their index as
// HTML, and with Accept: text/markdown or ?format=markdown as Markdown, with
// the instance's values filled in.
func TestEmbeddedIndex(t *testing.T) {
	url, logs := master(t, sitedocs.Source{Slug: sitedocs.CurrentSlug, Version: "0.3.1", FS: docssite.FS})
	r := get(t, url+"/api/v1/docs/current/pages/index")
	p := decode[page](t, r)
	if r.StatusCode != http.StatusOK || r.Header.Get("Content-Type") != "application/json" || p.Path != "index" || p.Title != "myLab" ||
		!strings.Contains(p.HTML, `This instance is <a href="`+publicURL+`">`) || r.Header.Get("Vary") != "Accept" || p.Previous != nil {
		t.Errorf("the index = %d %v %+v", r.StatusCode, r.Header, p)
	}
	for _, header := range [][]string{{"Accept", "text/markdown"}, {"Accept", "text/markdown, application/json;q=0.5"}} {
		md := get(t, url+"/api/v1/docs/current/pages/index", header...)
		if md.StatusCode != http.StatusOK || md.Header.Get("Content-Type") != "text/markdown; charset=utf-8" ||
			!strings.HasPrefix(md.Body, "---\ntitle: myLab\n") || !strings.Contains(md.Body, "This instance is "+publicURL+", and runs myLab\n0.3.1.") {
			t.Errorf("%v: %d %v\n%s", header, md.StatusCode, md.Header, md.Body)
		}
	}
	if md := get(t, url+"/api/v1/docs/current/pages/index?format=markdown", "Accept", "application/json"); !strings.HasPrefix(md.Body, "---\n") {
		t.Errorf("?format=markdown = %s", md.Body)
	}
	if js := get(t, url+"/api/v1/docs/current/pages/index?format=json", "Accept", "text/markdown"); !strings.HasPrefix(js.Body, "{") {
		t.Errorf("?format=json = %s", js.Body)
	}
	if js := get(t, url+"/api/v1/docs/current/pages/index", "Accept", "application/json, text/markdown"); !strings.HasPrefix(js.Body, "{") {
		t.Errorf("JSON first = %s", js.Body)
	}
	if strings.Contains(logs.String(), "ERROR") {
		t.Errorf("the docs logged errors: %s", logs.String())
	}
}

// The versions, the navigation and the pages of the fixtures, with their
// values filled in, in the HTML and the Markdown.
func TestFixtures(t *testing.T) {
	url := fixtures(t)
	type versions struct {
		Items []struct {
			Slug, Version string
			Current, Dev  bool
		}
		NextCursor *string `json:"next_cursor"`
	}
	vs := decode[versions](t, get(t, url+"/api/v1/docs/versions"))
	if len(vs.Items) != 2 || vs.Items[0].Slug != "current" || vs.Items[0].Version != "0.3.1" || !vs.Items[0].Current ||
		vs.Items[1].Slug != "0.1" || vs.Items[1].Version != sitedocs.FixtureVersion || vs.Items[1].Current || vs.NextCursor != nil {
		t.Errorf("versions = %+v", vs)
	}
	type navPage struct {
		Path, Title string
		Pages       []struct{ Path, Title string }
	}
	nav := decode[struct {
		Title    string
		Sections []struct {
			Title string
			Pages []navPage
		}
	}](t, get(t, url+"/api/v1/docs/current/nav"))
	if nav.Title != "myLab" || len(nav.Sections) != 3 || nav.Sections[1].Pages[1].Pages[0].Path != "guides/platform-playbooks" {
		t.Errorf("nav = %+v", nav)
	}
	p := decode[page](t, get(t, url+"/api/v1/docs/current/pages/guides/platform-playbooks"))
	if p.Title != "Platform playbooks" || len(p.Breadcrumbs) != 2 || p.Breadcrumbs[1].Path != "guides/playbooks" ||
		p.Previous == nil || p.Previous.Path != "guides/playbooks" || p.Next == nil || p.Next.Path != "reference/notices" {
		t.Errorf("platform playbooks = %+v", p)
	}
	escaped := decode[page](t, get(t, url+"/api/v1/docs/current/pages/getting-started%2Finstall"))
	want := publicURL + "/api/v1/cli/downloads/linux/amd64"
	md := get(t, url+"/api/v1/docs/current/pages/getting-started/install", "Accept", "text/markdown")
	if !strings.Contains(escaped.HTML, want) || !strings.Contains(md.Body, want) || strings.Contains(escaped.HTML+md.Body, "%%") {
		t.Errorf("the install page lacks %s:\n%s\n%s", want, escaped.HTML, md.Body)
	}
	if old := decode[page](t, get(t, url+"/api/v1/docs/0.1/pages/index")); !strings.Contains(old.HTML, `href="/docs/0.1/getting-started/install"`) {
		t.Errorf("0.1's index = %s", old.HTML)
	}
}

// A version, a page or a file that the master doesn't serve is a 404 of its
// own; the version's lists the versions.
func TestNotFound(t *testing.T) {
	url := fixtures(t)
	r := get(t, url+"/api/v1/docs/9.9/nav")
	p := decode[problem](t, r)
	if r.StatusCode != http.StatusNotFound || p.Code != "docs_version_not_found" || len(p.Errors) != 2 ||
		p.Errors[0].Location != "versions[0]" || p.Errors[0].Message != "current" || p.Errors[1].Message != "0.1" ||
		!strings.Contains(r.Body, "the master serves the docs of current, 0.1 only") {
		t.Errorf("an unknown version = %d %s", r.StatusCode, r.Body)
	}
	for path, code := range map[string]string{
		"/api/v1/docs/current/pages/nowhere":                    "docs_page_not_found",
		"/api/v1/docs/0.1/pages/guides/platform-playbooks":      "docs_page_not_found",
		"/api/v1/docs/current/pages/guides/playbooks.md":        "docs_page_not_found",
		"/api/v1/docs/current/files/images/none.png":            "docs_file_not_found",
		"/api/v1/docs/current/files/getting-started/install.md": "docs_file_not_found",
		"/api/v1/docs/9.9/search?q=x":                           "docs_version_not_found",
		"/api/v1/docs/current/pages/../../versions":             "",
	} {
		r := get(t, url+path)
		if code == "" {
			// The client resolves the dots: no answer is a page.
			if strings.Contains(r.Body, `"html"`) {
				t.Errorf("%s = %d %s", path, r.StatusCode, r.Body)
			}
			continue
		}
		if r.StatusCode != http.StatusNotFound || decode[problem](t, r).Code != code {
			t.Errorf("%s = %d %s", path, r.StatusCode, r.Body)
		}
	}
}

// Each answer has an ETag, which If-None-Match matches with a 304, and which
// differs between a page's JSON and its Markdown.
func TestETag(t *testing.T) {
	url := fixtures(t)
	for _, path := range []string{"/api/v1/docs/versions", "/api/v1/docs/current/nav", "/api/v1/docs/current/pages/index",
		"/api/v1/docs/current/files/images/deploy-flow.svg"} {
		r := get(t, url+path)
		etag := r.Header.Get("ETag")
		if r.StatusCode != http.StatusOK || etag == "" || r.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s = %d %v", path, r.StatusCode, r.Header)
			continue
		}
		if again := get(t, url+path, "If-None-Match", `"old", `+etag); again.StatusCode != http.StatusNotModified || again.Body != "" {
			t.Errorf("%s with a current copy = %d %q", path, again.StatusCode, again.Body)
		}
		if old := get(t, url+path, "If-None-Match", `"old"`); old.StatusCode != http.StatusOK {
			t.Errorf("%s with an old copy = %d", path, old.StatusCode)
		}
	}
	js := get(t, url+"/api/v1/docs/current/pages/index").Header.Get("ETag")
	md := get(t, url+"/api/v1/docs/current/pages/index", "Accept", "text/markdown").Header.Get("ETag")
	old := get(t, url+"/api/v1/docs/0.1/pages/index").Header.Get("ETag")
	if js == md || js == old {
		t.Errorf("the ETags of the JSON, the Markdown and 0.1's: %s %s %s", js, md, old)
	}
}

// An image has its type, and a Content-Security-Policy that sandboxes it.
func TestFile(t *testing.T) {
	r := get(t, fixtures(t)+"/api/v1/docs/current/files/images/deploy-flow.svg")
	if r.StatusCode != http.StatusOK || r.Header.Get("Content-Type") != "image/svg+xml" || !strings.HasPrefix(r.Body, "<svg") ||
		r.Header.Get("Content-Security-Policy") != docs.FileCSP {
		t.Errorf("the image = %d %v", r.StatusCode, r.Header)
	}
}

// Searching "deplo" finds the heading about deploying first, with a
// snippet; the limit is 50 at most.
func TestSearch(t *testing.T) {
	url := fixtures(t)
	type results struct {
		Items []struct {
			Path, Title, Heading, Snippet string
			HeadingID                     string `json:"heading_id"`
		}
		NextCursor *string `json:"next_cursor"`
	}
	rs := decode[results](t, get(t, url+"/api/v1/docs/current/search?q=deplo"))
	if len(rs.Items) == 0 || rs.Items[0].Path != "guides/deploy-a-stack" || rs.Items[0].HeadingID != "deploy" ||
		rs.Items[0].Heading != "Deploy" || !strings.Contains(rs.Items[0].Snippet, "<mark>") || rs.NextCursor != nil {
		t.Errorf("results = %+v", rs)
	}
	if rs := decode[results](t, get(t, url+"/api/v1/docs/0.1/search?q=platform")); len(rs.Items) != 0 {
		t.Errorf("0.1 has no platform playbooks: %+v", rs)
	}
	for _, q := range []string{"", "?q=", "?q=x&limit=51", "?q=x&limit=0"} {
		if r := get(t, url+"/api/v1/docs/current/search"+q); r.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%q = %d %s", q, r.StatusCode, r.Body)
		}
	}
}

// Each client IP address searches 60 times a minute: its bucket holds 60
// searches, and gains one each second, so that a slow run of the test, as
// on a busy runner, gets a few more before the first refusal.
func TestSearchRateLimit(t *testing.T) {
	url := fixtures(t) + "/api/v1/docs/current/search?q=deploy"
	start := time.Now()
	allowed := 0
	for {
		r := get(t, url)
		if r.StatusCode == http.StatusTooManyRequests {
			if r.Header.Get("Retry-After") == "" {
				t.Errorf("the refusal has no Retry-After: %v", r.Header)
			}
			break
		}
		if r.StatusCode != http.StatusOK {
			t.Fatalf("search %d = %d", allowed+1, r.StatusCode)
		}
		if allowed++; allowed > 120 {
			t.Fatal("120 searches, and none refused")
		}
	}
	if most := 60 + int(time.Since(start)/time.Second) + 1; allowed < 60 || allowed > most {
		t.Errorf("%d searches before the first refusal, want 60 to %d", allowed, most)
	}
}

// A bundle that fails its checks at startup is logged as an error, with
// its problems, and left out, and the master is ready.
func TestBrokenBundle(t *testing.T) {
	broken := fstest.MapFS{
		"nav.yaml": {Data: []byte("format: 1\ntitle: T\nsections:\n  - title: S\n    pages:\n      - index.md\n")},
		"index.md": {Data: []byte("# Home\n\nSee [the guide](guide.md).\n")},
	}
	url, logs := master(t, sitedocs.Source{Slug: sitedocs.CurrentSlug, Version: "0.3.1", FS: broken})
	if r := get(t, url+"/readyz"); r.StatusCode != http.StatusOK {
		t.Errorf("/readyz = %d %s", r.StatusCode, r.Body)
	}
	if !strings.Contains(logs.String(), `"level":"ERROR","msg":"the docs of a version fail their checks, and aren't served"`) ||
		!strings.Contains(logs.String(), "index.md:3: links to guide.md, which isn't a page of the docs") {
		t.Errorf("logs = %s", logs.String())
	}
	if r := get(t, url+"/api/v1/docs/versions"); r.Body != `{"items":[],"next_cursor":null}`+"\n" {
		t.Errorf("versions = %q", r.Body)
	}
	if r := get(t, url+"/api/v1/docs/current/pages/index"); r.StatusCode != http.StatusNotFound ||
		!strings.Contains(r.Body, "the master serves no docs") {
		t.Errorf("the index = %d %s", r.StatusCode, r.Body)
	}
}
