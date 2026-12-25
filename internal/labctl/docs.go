package labctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/labctl/api"
	"github.com/analitika-tech/mylab/internal/labctl/client"
	"github.com/analitika-tech/mylab/internal/labctl/config"
)

// docsCommand prints the master's docs (DOC-01): a page's Markdown, the
// list of pages, a search's sections, or the versions. The docs are public,
// so it needs no session, and sends no token: it reads them from the master
// of --url, of --context, of MYLAB_URL, or of the current context. With
// --company, it prints the company's own docs instead (DOC-03), which need
// the session of the context.
func docsCommand() *command {
	var (
		version, target string
		limit           int
		company         bool
	)
	return &command{
		name: "docs", args: "[<page> | list | search <words> | versions]", nargs: -1,
		summary: "Read the master's docs, or the company's: a page, the list of pages, or a search",
		doc: `With a page, such as guides/swarm-cluster, it prints the page's Markdown.
The page may also be a link to it in the web UI. Without one, or with list,
it lists the pages; search lists the sections that have every word, the last
as a prefix; and versions lists the versions of the docs that the master has.

The docs are public: it needs no login. It reads them from the master of
--url, or of --context, or of MYLAB_URL, or of the current context. A page
called list, search or versions is read with .md after its name.

With --company, it reads the company's own docs, from git: the platform's,
or the project's of --project. A page is a folder, such as decisions/x, and
/ is the home page; without one, it lists the folders, those without a page
marked so. search finds the sections of the platform's docs and of every
project's that you read. They need a login: with the context's session; or,
with --url and without a session, none, which the master refuses. A page
called list or search is read with a / after its name.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&version, "version", "current", "the docs' `version`: current, or an earlier one, as labctl docs versions lists them")
			fs.StringVar(&target, "url", "", "read the docs of the master at this `URL`, such as https://lab.example.com")
			fs.IntVar(&limit, "limit", 20, "with search, the most `sections` to list, from 1 to 50")
			fs.BoolVar(&company, "company", false, "read the company's docs, from git: the platform's, or the project's with --project")
		},
		ops: []string{
			"get-docs-page", "get-docs-nav", "search-docs", "list-docs-versions",
			"get-company-docs", "get-company-docs-page", "search-company-docs", "get-project-company-docs",
			"get-project-company-docs-page",
		},
		run: func(ctx context.Context, a *app, in call) error {
			verb := ""
			if len(in.args) > 0 {
				verb = in.args[0]
			}
			if in.set["limit"] && verb != "search" {
				return usagef("--limit is for search")
			}
			if company {
				return companyDocs(ctx, a, in, target, limit)
			}
			if a.opts.project != "" {
				return usagef("--project is for --company: mylab's own docs are the same in every project")
			}
			switch verb {
			case "", "list", "versions":
				if len(in.args) > 1 {
					return usagef("unexpected argument %q", in.args[1])
				}
			case "search":
				if len(in.args) == 1 {
					return usagef("missing argument: want the words to find")
				}
				if limit < 1 || limit > 50 {
					return usagef("--limit must be from 1 to 50")
				}
			default:
				if len(in.args) > 1 {
					return usagef("unexpected argument %q: give one page", in.args[1])
				}
			}
			c, err := a.docsClient(target)
			if err != nil {
				return err
			}
			d := docsReader{a: a, c: c, version: version}
			switch verb {
			case "", "list":
				return d.nav(ctx)
			case "versions":
				return d.versions(ctx)
			case "search":
				return d.search(ctx, strings.Join(in.args[1:], " "), limit)
			}
			slug, page := docsPageOf(verb)
			if slug != "" && !in.set["version"] {
				d.version = slug
			}
			return d.page(ctx, page)
		},
	}
}

// docsClient returns a client of the master whose docs the command reads,
// without a token: the docs are public, so it sends none, and needs no
// session. So an http:// URL is allowed too, since nothing secret goes in the
// clear.
func (a *app) docsClient(target string) (*client.Client, error) {
	if target == "" && a.opts.context == "" {
		target = a.Getenv("MYLAB_URL")
	}
	if target == "" {
		f, err := a.load()
		if err != nil {
			return nil, err
		}
		if a.opts.context == "" && f.Current == "" {
			return nil, usagef("give the master's URL with --url, or set MYLAB_URL: the docs need no login")
		}
		_, c, err := a.currentContext()
		if err != nil {
			return nil, err
		}
		target = c.URL
	}
	u, err := config.ParseURL(target, true)
	if err != nil {
		return nil, usagef("%v", err)
	}
	c := client.New(client.Config{URL: u, Debug: a.debugf, Sleep: a.Sleep})
	a.checkVersion(c, u.String())
	return c, nil
}

// docsPageOf returns the version and the path of the page that arg names:
// a page's path, such as guides/swarm-cluster, with .md or without it, or a
// link to it in the web UI, such as
// https://lab.example.com/docs/0.1/guides/swarm-cluster#run-it, whose version
// it returns too. The version is "" when arg doesn't name one.
func docsPageOf(arg string) (version, page string) {
	p := arg
	if u, err := url.Parse(arg); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		p = u.Path
	}
	p, _, _ = strings.Cut(p, "#")
	if rest, ok := strings.CutPrefix(p, "/docs/"); ok {
		version, p, _ = strings.Cut(rest, "/")
	}
	p = strings.TrimSuffix(strings.Trim(p, "/"), ".md")
	if p == "" {
		p = "index"
	}
	return version, p
}

// docsReader reads the docs of a version from a master.
type docsReader struct {
	a       *app
	c       *client.Client
	version string
}

// call calls the operation with the version, and the other params.
func (d docsReader) call(ctx context.Context, op string, params map[string]string, q url.Values) (client.Response, error) {
	ps := map[string]string{"version": d.version}
	for k, v := range params {
		ps[k] = v
	}
	return d.c.Call(ctx, client.Request{Op: api.ByID(op), Params: ps, Query: q})
}

// page prints the page's Markdown, or its JSON with --output json or yaml.
func (d docsReader) page(ctx context.Context, page string) error {
	if d.a.opts.output != "table" {
		res, err := d.call(ctx, "get-docs-page", map[string]string{"path": page}, nil)
		if err != nil {
			return err
		}
		_, err = d.a.printJSON(res.Body)
		return err
	}
	var b bytes.Buffer
	if err := d.c.Copy(ctx, client.Request{
		Op: api.ByID("get-docs-page"), Params: map[string]string{"version": d.version, "path": page},
		Query: url.Values{"format": {"markdown"}},
	}, &b); err != nil {
		return err
	}
	_, err := fmt.Fprintln(d.a.Stdout, strings.TrimSuffix(docsText(b.String()), "\n"))
	return err
}

// docsNavPage is a page of the navigation, with its children.
type docsNavPage struct {
	Path  string        `json:"path"`
	Title string        `json:"title"`
	Pages []docsNavPage `json:"pages"`
}

// nav lists the pages, by section, the children of a page indented below
// it, each with its path, which labctl docs takes, and its title.
func (d docsReader) nav(ctx context.Context) error {
	res, err := d.call(ctx, "get-docs-nav", nil, nil)
	if err != nil {
		return err
	}
	if done, err := d.a.printJSON(res.Body); done {
		return err
	}
	var nav struct {
		Sections []struct {
			Title string        `json:"title"`
			Pages []docsNavPage `json:"pages"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(res.Body, &nav); err != nil {
		return fmt.Errorf("the docs' navigation: %w", err)
	}
	// The titles line up, after the longest path with its indent.
	type line struct{ path, title string }
	var lines [][]line
	var add func(lines []line, pages []docsNavPage, depth int) []line
	add = func(lines []line, pages []docsNavPage, depth int) []line {
		for _, p := range pages {
			lines = append(lines, line{strings.Repeat("  ", depth) + plain(p.Path), plain(p.Title)})
			lines = add(lines, p.Pages, depth+1)
		}
		return lines
	}
	width := 0
	for _, s := range nav.Sections {
		ls := add(nil, s.Pages, 1)
		for _, l := range ls {
			width = max(width, utf8.RuneCountInString(l.path))
		}
		lines = append(lines, ls)
	}
	var b strings.Builder
	for i, s := range nav.Sections {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(plain(s.Title) + "\n")
		for _, l := range lines[i] {
			fmt.Fprintf(&b, "%s%s  %s\n", l.path, strings.Repeat(" ", width-utf8.RuneCountInString(l.path)), l.title)
		}
	}
	_, err = fmt.Fprint(d.a.Stdout, b.String())
	return err
}

// search lists the sections that have the words: each one's page, with its
// heading's id, which labctl docs takes, and its title and heading.
func (d docsReader) search(ctx context.Context, words string, limit int) error {
	res, err := d.call(ctx, "search-docs", nil, url.Values{"q": {words}, "limit": {strconv.Itoa(limit)}})
	if err != nil {
		return err
	}
	if done, err := d.a.printJSON(res.Body); done {
		return err
	}
	var found struct {
		Items []struct {
			Path      string `json:"path"`
			Title     string `json:"title"`
			Heading   string `json:"heading"`
			HeadingID string `json:"heading_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(res.Body, &found); err != nil {
		return fmt.Errorf("the search's answer: %w", err)
	}
	if len(found.Items) == 0 {
		d.a.notef("No section of the docs has %s.", plain(words))
		return nil
	}
	tw := tabwriter.NewWriter(d.a.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "PAGE\tSECTION")
	for _, it := range found.Items {
		page, section := it.Path, it.Title
		if it.HeadingID != "" {
			page += "#" + it.HeadingID
			section += " › " + it.Heading
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\n", plain(page), plain(section))
	}
	return tw.Flush()
}

// versions lists the versions of the docs that the master has.
func (d docsReader) versions(ctx context.Context) error {
	res, err := d.c.Call(ctx, client.Request{Op: api.ByID("list-docs-versions")})
	if err != nil {
		return err
	}
	if done, err := d.a.printJSON(res.Body); done {
		return err
	}
	p, err := pageOf(res.Body)
	if err != nil {
		return errors.New("the versions' answer isn't JSON")
	}
	return d.a.table(cols("VERSION slug, RELEASE version, CURRENT current"), p.Items)
}

// docsText returns the Markdown of a page as the terminal gets it: without
// the characters that would do something to it, but with its line breaks
// and its tabs, which code blocks may need, as a Caddyfile's do.
func docsText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n', r == '\t':
			return r
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r):
			return utf8.RuneError
		}
		return r
	}, strings.ReplaceAll(s, "\r\n", "\n"))
}

// companyDocs prints the company's docs (DOC-03): the list of a tree's
// folders, a page's Markdown, or a search's sections.
func companyDocs(ctx context.Context, a *app, in call, target string, limit int) error {
	verb := ""
	if len(in.args) > 0 {
		verb = in.args[0]
	}
	switch {
	case in.set["version"]:
		return usagef("--version is for mylab's own docs: the company's are as git has them")
	case verb == "versions":
		return usagef("the company's docs have no versions: git has their history")
	case verb == "search" && len(in.args) == 1:
		return usagef("missing argument: want the words to find")
	case verb == "search" && (limit < 1 || limit > 50):
		return usagef("--limit must be from 1 to 50")
	case verb == "search" && a.opts.project != "":
		return usagef("--project isn't for search: it finds the platform's docs and every project's that you read")
	case verb != "search" && len(in.args) > 1:
		return usagef("unexpected argument %q: give one page", in.args[1])
	}
	c, signedIn, err := a.companyClient(target)
	if err != nil {
		return err
	}
	d := companyReader{a: a, c: c}
	if a.opts.project != "" {
		if d.project, err = a.projectID(ctx); err != nil {
			return err
		}
	}
	switch verb {
	case "", "list":
		err = d.tree(ctx)
	case "search":
		err = d.search(ctx, strings.Join(in.args[1:], " "), limit)
	default:
		err = d.page(ctx, companyPageOf(verb))
	}
	if !signedIn && client.SessionEnded(err) {
		return errors.New("the company's docs need a session, and the master refused to answer without one: run labctl login")
	}
	return err
}

// companyClient returns the client of the master whose company docs the
// command reads, and whether it has a session: the context's, which the
// docs need. Without one, or with --url, it's the master's of the docs
// (docsClient), without a token, which the master refuses.
func (a *app) companyClient(target string) (*client.Client, bool, error) {
	if target == "" {
		if _, c, err := a.currentContext(); err == nil && c.Token != "" {
			cl, err := a.api()
			return cl, true, err
		}
	}
	cl, err := a.docsClient(target)
	return cl, false, err
}

// companyPageOf returns the path of the page, or the image, that arg names:
// a folder, such as decisions/x, with a slash at its end or not, its
// README.md, / for the home page, or a link to it in the web UI.
func companyPageOf(arg string) string {
	p := arg
	if u, err := url.Parse(arg); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		p = u.Path
	}
	p, _, _ = strings.Cut(p, "#")
	if rest, ok := strings.CutPrefix(p, "/docs/company/"); ok {
		p = rest
	} else if strings.HasPrefix(p, "/projects/") {
		if _, rest, ok := strings.Cut(strings.TrimPrefix(p, "/projects/"), "/docs/"); ok {
			p = rest
		}
	}
	p = strings.Trim(p, "/")
	if p == "README.md" {
		p = ""
	}
	if p = strings.TrimSuffix(p, "/README.md"); p == "" || p == "." {
		// The home page, which has no folder of its own.
		return "README.md"
	}
	return p
}

// companyReader reads the company's docs: the platform's, or the
// project's.
type companyReader struct {
	a       *app
	c       *client.Client
	project string
}

// call calls the platform's operation, or the project's of projectOp.
func (d companyReader) call(ctx context.Context, op, projectOp string, params map[string]string, q url.Values) (client.Response, error) {
	ps := map[string]string{}
	for k, v := range params {
		ps[k] = v
	}
	if d.project != "" {
		op, ps["project_id"] = projectOp, d.project
	}
	return d.c.Call(ctx, client.Request{Op: api.ByID(op), Params: ps, Query: q})
}

// companyItem is a folder of the tree, with its subfolders.
type companyItem struct {
	Path    string        `json:"path"`
	Title   string        `json:"title"`
	HasPage bool          `json:"has_page"`
	Items   []companyItem `json:"items"`
}

// tree lists the tree's folders, the subfolders of each indented below it,
// each with its path, which labctl docs --company takes, and its page's
// title, or (no page).
func (d companyReader) tree(ctx context.Context) error {
	res, err := d.call(ctx, "get-company-docs", "get-project-company-docs", nil, nil)
	if err != nil {
		return err
	}
	if done, err := d.a.printJSON(res.Body); done {
		return err
	}
	var t struct {
		Title    string        `json:"title"`
		Folder   string        `json:"folder"`
		Commit   string        `json:"commit"`
		Home     *companyItem  `json:"home"`
		Items    []companyItem `json:"items"`
		Problems []struct{}    `json:"problems"`
	}
	if err := json.Unmarshal(res.Body, &t); err != nil {
		return fmt.Errorf("the company's docs: %w", err)
	}
	type line struct{ path, title string }
	var lines []line
	if t.Home != nil {
		lines = append(lines, line{"/", plain(t.Home.Title)})
	}
	var add func(items []companyItem, depth int)
	add = func(items []companyItem, depth int) {
		for _, it := range items {
			title := plain(it.Title)
			if !it.HasPage {
				title = "(no page)"
			}
			lines = append(lines, line{strings.Repeat("  ", depth) + plain(it.Path), title})
			add(it.Items, depth+1)
		}
	}
	add(t.Items, 0)
	width := 0
	for _, l := range lines {
		width = max(width, utf8.RuneCountInString(l.path))
	}
	var b strings.Builder
	commit := t.Commit
	if len(commit) > 12 {
		commit = commit[:12]
	}
	fmt.Fprintf(&b, "%s: %s at %s\n", plain(t.Title), plain(t.Folder), plain(commit))
	for _, l := range lines {
		fmt.Fprintf(&b, "%s%s  %s\n", l.path, strings.Repeat(" ", width-utf8.RuneCountInString(l.path)), l.title)
	}
	if _, err := fmt.Fprint(d.a.Stdout, b.String()); err != nil {
		return err
	}
	if n := len(t.Problems); n > 0 {
		d.a.notef("The pages have %d problems: -o json lists them, with each page's.", n)
	}
	return nil
}

// page prints the page's Markdown, or its JSON with --output json or yaml,
// or an image as it is.
func (d companyReader) page(ctx context.Context, p string) error {
	params := map[string]string{"path": p}
	op, projectOp := "get-company-docs-page", "get-project-company-docs-page"
	if d.a.opts.output != "table" && !companyImage(p) {
		res, err := d.call(ctx, op, projectOp, params, nil)
		if err != nil {
			return err
		}
		_, err = d.a.printJSON(res.Body)
		return err
	}
	if d.project != "" {
		op, params["project_id"] = projectOp, d.project
	}
	req := client.Request{Op: api.ByID(op), Params: params, Query: url.Values{"format": {"markdown"}}}
	if companyImage(p) {
		return d.c.Copy(ctx, req, d.a.Stdout)
	}
	var b bytes.Buffer
	if err := d.c.Copy(ctx, req, &b); err != nil {
		return err
	}
	_, err := fmt.Fprintln(d.a.Stdout, strings.TrimSuffix(docsText(b.String()), "\n"))
	return err
}

// companyImage reports whether p names an image, which the docs serve as it
// is.
func companyImage(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

// search lists the sections of the company's docs that have the words:
// each one's project, or - for the platform's, its page, with its heading's
// id, which labctl docs --company takes, and its title and heading.
func (d companyReader) search(ctx context.Context, words string, limit int) error {
	res, err := d.c.Call(ctx, client.Request{Op: api.ByID("search-company-docs"),
		Query: url.Values{"q": {words}, "limit": {strconv.Itoa(limit)}}})
	if err != nil {
		return err
	}
	if done, err := d.a.printJSON(res.Body); done {
		return err
	}
	var found struct {
		Items []struct {
			ProjectName *string `json:"project_name"`
			Path        string  `json:"path"`
			Title       string  `json:"title"`
			Heading     string  `json:"heading"`
			HeadingID   string  `json:"heading_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(res.Body, &found); err != nil {
		return fmt.Errorf("the search's answer: %w", err)
	}
	if len(found.Items) == 0 {
		d.a.notef("No section of the company's docs has %s.", plain(words))
		return nil
	}
	tw := tabwriter.NewWriter(d.a.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "PROJECT\tPAGE\tSECTION")
	for _, it := range found.Items {
		project := "-"
		if it.ProjectName != nil {
			project = *it.ProjectName
		}
		page, section := it.Path, it.Title
		if page == "" {
			page = "/"
		}
		if it.HeadingID != "" {
			page += "#" + it.HeadingID
			section += " › " + it.Heading
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", plain(project), plain(page), plain(section))
	}
	return tw.Flush()
}
