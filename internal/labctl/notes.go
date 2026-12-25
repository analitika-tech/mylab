package labctl

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/labctl/api"
)

var (
	noteCols  = cols("TITLE title, STATE state, DUE due_at, LABELS labels, REFERENCES refs, UPDATED updated_at, ID id")
	boardCols = cols("TITLE title, SCOPE scope, PROJECT project_id, STATE state, DUE due_at, LABELS labels, REFERENCES refs, " +
		"UPDATED updated_at, ID id")
	noteInfo = cols("ID id, Title title, Scope scope, Project project_id, State state, Labels labels, Due due_at, " +
		"Alert alert, Lead lead, Repeat repeat, Done done_at, Done_by done_by, Done_comment done_comment, " +
		"Archived archived_at, Created created_at, Updated updated_at")
	timelineCols = cols("TIME occurred_at, ACTION action, ACTOR actor.email, ACTOR_TYPE actor.type, TARGET target.type, " +
		"NAME target.name, TARGET_ID target.id")
)

// noteOps are the operations of a note command: the project's, and the
// platform's, which --platform calls.
type noteOps struct{ project, platform string }

func (o noteOps) of(platform bool) string {
	if platform {
		return o.platform
	}
	return o.project
}

// noteCommands are the notes' commands (NOTE-01).
func noteCommands() *command {
	return group("note", "Notes: what the platform and the project hold, and what will need doing, with the resources that they're about",
		noteListCommand(), noteBoardCommand(),
		noteActionCommand("get", "Print a note", noteOps{"get-project-note", "get-platform-note"}, "GET", ""),
		noteCreateCommand(), noteUpdateCommand(), noteDoneCommand(), noteTimelineCommand(),
		noteActionCommand("archive", "Archive a note that no longer applies: read-only, and left out of the lists",
			noteOps{"archive-project-note", "archive-platform-note"}, "POST", ""),
		noteActionCommand("reopen", "Open a done or archived note again",
			noteOps{"reopen-project-note", "reopen-platform-note"}, "POST", ""),
		noteActionCommand("delete", "Delete a note made by mistake: archive one that no longer applies",
			noteOps{"delete-project-note", "delete-platform-note"}, "DELETE", "Note deleted."),
	)
}

// noteRefTypes are the types that --ref takes, by the names that labctl
// gives them, and the API's, with the kind of resolve that looks a name up,
// or "" for an ID alone.
var noteRefTypes = map[string]struct{ api, ref string }{
	"variable":          {"variable", "variable"},
	"registry":          {"registry", "registry"},
	"ssh-key":           {"ssh_key", "ssh-key"},
	"server":            {"server", "server"},
	"stack":             {"stack", "stack"},
	"resource":          {"resource", "resource"},
	"namespace":         {"namespace", "namespace"},
	"playbook":          {"playbook", "playbook"},
	"webhook":           {"webhook_token", "webhook"},
	"deployment":        {"deployment", ""},
	"worker":            {"worker", "worker"},
	"join-token":        {"join_token", "join-token"},
	"platform-variable": {"platform_variable", "platform-variable"},
	"platform-playbook": {"platform_playbook", "platform-playbook"},
	"user":              {"user", "user"},
	"project":           {"project", "project"},
}

// noteRefNames are labctl's names of the API's reference types, as the
// tables print them, and as --ref takes them back.
var noteRefNames = func() map[string]string {
	m := make(map[string]string, len(noteRefTypes))
	for name, t := range noteRefTypes {
		m[t.api] = name
	}
	return m
}()

// refTypeName returns labctl's name of the API's reference type, such as
// platform-variable for platform_variable.
func refTypeName(apiType string) string {
	if name, ok := noteRefNames[apiType]; ok {
		return name
	}
	return strings.ReplaceAll(apiType, "_", "-")
}

const noteRefDoc = "--ref names a resource as type:name or type:ID, such as variable:BACKUP_S3_KEY or server:vm-1. " +
	"A project's notes reference its variable, registry, ssh-key, server, stack, resource, namespace, playbook, " +
	"webhook (by its service), deployment (by its ID), worker and join-token (by its description); the platform's, " +
	"with --platform, platform-variable, platform-playbook, user, project, and a worker or join-token of --project."

// noteRef returns a --ref's type and ID, as the API names them.
func (a *app) noteRef(ctx context.Context, value string) (string, string, error) {
	kind, name, ok := strings.Cut(value, ":")
	t, known := noteRefTypes[strings.ReplaceAll(kind, "_", "-")]
	if kind == "webhook-token" || kind == "webhook_token" {
		t, known = noteRefTypes["webhook"], true
	}
	switch {
	case !ok || kind == "" || name == "":
		return "", "", usagef("--ref must be type:name or type:ID, such as variable:BACKUP_S3_KEY")
	case !known:
		return "", "", usagef("--ref's type %q isn't one that notes reference: %s", kind, noteRefDoc)
	case t.ref == "" && !uuid.MatchString(name):
		return "", "", usagef("--ref %s takes the %s's ID", value, kind)
	case t.ref == "":
		return t.api, name, nil
	}
	id, err := a.resolve(ctx, t.ref, name)
	return t.api, id, err
}

// noteFilters are the flags that filter the lists of notes, and sort them.
type noteFilters struct {
	label, state, ref, q, dueBefore, sort string
}

func (f *noteFilters) define(fs *flag.FlagSet) {
	fs.StringVar(&f.label, "label", "", "only the notes with this `label`")
	fs.StringVar(&f.state, "state", "", "only the notes in this `state`: open, done, archived or all; without it, the open and done ones, or all with -q")
	fs.StringVar(&f.ref, "ref", "", "only the notes that reference this `resource`, as type:name or type:ID, such as variable:BACKUP_S3_KEY")
	fs.StringVar(&f.q, "q", "", "only the notes with this `text` in the title, the description or a label, ignoring case")
	fs.StringVar(&f.dueBefore, "due-before", "", "only the notes with a date before this `time`: RFC 3339, such as 2027-12-09T17:59:00Z, or a day, 2027-12-09, from midnight UTC")
	fs.StringVar(&f.sort, "sort", "", "the `order`: updated, the newest change first, as without it, or due, the soonest date first, then the notes without one")
}

func (f *noteFilters) query(ctx context.Context, a *app) (url.Values, error) {
	q := url.Values{}
	for name, v := range map[string]string{"label": f.label, "state": f.state, "q": f.q, "sort": f.sort} {
		if v != "" {
			q.Set(name, v)
		}
	}
	if f.dueBefore != "" {
		t, err := noteTime("--due-before", f.dueBefore)
		if err != nil {
			return nil, err
		}
		q.Set("due_before", t)
	}
	if f.ref != "" {
		kind, id, err := a.noteRef(ctx, f.ref)
		if err != nil {
			return nil, err
		}
		q.Set("ref_type", kind)
		q.Set("ref_id", id)
	}
	return q, nil
}

// noteTime returns a flag's time as the API takes it: RFC 3339, or a day
// alone, from midnight UTC.
func noteTime(flagName, v string) (string, error) {
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t.Format(time.RFC3339), nil
	}
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		return t.UTC().Format(time.RFC3339), nil
	}
	return "", usagef("%s must be an RFC 3339 time, such as 2027-12-09T17:59:00Z, or a day, such as 2027-12-09", flagName)
}

// pageFlags are a list's flags of one page.
type pageFlags struct {
	limit  int
	cursor string
}

func (p *pageFlags) define(fs *flag.FlagSet) {
	fs.IntVar(&p.limit, "limit", 0, "print one page, of up to this `number` of items, from 1 to 200; a table has every page without it")
	fs.StringVar(&p.cursor, "cursor", "", "start after the page whose next_cursor this `cursor` was")
}

// noteListCommand lists the project's notes, or the platform's.
func noteListCommand() *command {
	var (
		platform bool
		f        noteFilters
		p        pageFlags
	)
	return &command{
		name: "list", summary: "List the project's notes, or the platform's, newest change first",
		ops: []string{"list-project-notes", "list-platform-notes"}, shows: noteCols,
		doc: `It lists the project's notes, or with --platform the platform's, which
needs platform_notes.read. Archived notes are left out, unless --state asks
for them, or -q searches.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&platform, "platform", false, "the platform's notes, rather than the project's")
			f.define(fs)
			p.define(fs)
		},
		run: func(ctx context.Context, a *app, in call) error {
			q, err := f.query(ctx, a)
			if err != nil {
				return err
			}
			return a.pages(ctx, api.ByID(noteOps{"list-project-notes", "list-platform-notes"}.of(platform)), nil, q, in, p,
				noteCols, namedRefs)
		},
	}
}

// noteBoardCommand lists every note that the caller may read.
func noteBoardCommand() *command {
	var (
		scope, project string
		f              noteFilters
		p              pageFlags
	)
	return &command{
		name: "board", summary: "List every note that you may read, the platform's and the projects', newest change first",
		ops: []string{"list-notes"}, shows: boardCols,
		doc: `It lists the platform's notes, if you may read them, and those of every
project in which you may: --scope and --of-project narrow it.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&scope, "scope", "", "only the notes of this `scope`: platform or project")
			fs.StringVar(&project, "of-project", "", "only the notes of this `project`, by its name or ID")
			f.define(fs)
			p.define(fs)
		},
		run: func(ctx context.Context, a *app, in call) error {
			q, err := f.query(ctx, a)
			if err != nil {
				return err
			}
			if scope != "" {
				q.Set("scope", scope)
			}
			if project != "" {
				id, err := a.resolve(ctx, "project", project)
				if err != nil {
					return err
				}
				q.Set("project_id", id)
			}
			return a.pages(ctx, api.ByID("list-notes"), nil, q, in, p, boardCols, func(items []any) []any {
				return a.projectNames(ctx, namedRefs(items))
			})
		},
	}
}

// pages prints a list, as spec.list does: a table has every page, unless
// --limit or --cursor asks for one, and each item as prepare makes it.
func (a *app) pages(ctx context.Context, op api.Operation, known map[string]string, q url.Values, in call, p pageFlags,
	cs []column, prepare func([]any) []any) error {
	if a.opts.output == "table" && !in.set["limit"] && !in.set["cursor"] {
		items, err := a.listAll(ctx, op, known, q)
		if err != nil {
			return err
		}
		return a.table(cs, prepare(items))
	}
	if in.set["limit"] {
		q.Set("limit", strconv.Itoa(p.limit))
	}
	if in.set["cursor"] {
		q.Set("cursor", p.cursor)
	}
	res, err := a.do(ctx, op.ID, known, q, nil, "")
	if err != nil {
		return err
	}
	pg, err := pageOf(res.Body)
	if err != nil {
		return err
	}
	if done, err := a.printJSON(res.Body); err != nil {
		return err
	} else if !done {
		if err := a.table(cs, prepare(pg.Items)); err != nil {
			return err
		}
	}
	if pg.NextCursor != "" {
		a.notef("There are more: add --cursor %s for the next page.", pg.NextCursor)
	}
	return nil
}

// namedRefs names each reference of the notes as a table shows it:
// type:name, or with its ID when it's deleted or hidden.
func namedRefs(items []any) []any {
	for _, it := range items {
		refs, _ := lookup(it, "refs").([]any)
		for _, r := range refs {
			if m, ok := r.(map[string]any); ok {
				m["name"] = refText(m)
			}
		}
	}
	return items
}

// projectNames names the project of each note as the board's table shows
// it, in its project_id: the project's name, its ID when the caller's
// projects don't have it, and nothing for a platform note.
func (a *app) projectNames(ctx context.Context, items []any) []any {
	var names map[string]string
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["project_id"].(string)
		if id == "" {
			continue
		}
		if names == nil {
			names = map[string]string{}
			// A list that fails leaves the IDs: the notes are what was
			// asked for.
			projects, _ := a.listAll(ctx, api.ByID("list-projects"), nil, nil)
			for _, p := range projects {
				pid, _ := lookup(p, "id").(string)
				name, _ := lookup(p, "name").(string)
				names[pid] = name
			}
		}
		m["project_id"] = cmp.Or(names[id], id)
	}
	return items
}

// refText returns a reference as a table shows it, by labctl's name of its
// type, which --ref takes back.
func refText(m map[string]any) string {
	apiType, _ := m["type"].(string)
	t := refTypeName(apiType)
	name, _ := m["name"].(string)
	id, _ := m["id"].(string)
	switch {
	case m["deleted"] == true:
		return t + ":" + id + " (deleted)"
	case m["hidden"] == true:
		return t + " (hidden)"
	}
	return t + ":" + plain(name)
}

// printNote prints a note: its fields, what it suggests, its references and
// links, then its description.
func printNote(a *app, v any) error {
	if err := a.details(noteInfo, v); err != nil {
		return err
	}
	// The suggestions (NOTE-03), which only a user carries out.
	id, _ := lookup(v, "id").(string)
	if lookup(v, "scope") == "platform" {
		id = "--platform " + id
	}
	if lookup(v, "suggest_done") == true {
		_, _ = fmt.Fprintf(a.Stdout, "Mark done? Someone changed a resource that it references in its lead time: labctl note done %s\n", id)
	}
	if lookup(v, "suggest_archive") == true {
		_, _ = fmt.Fprintf(a.Stdout, "Archive? Every resource that it references is deleted: labctl note archive %s\n", id)
	}
	refs, _ := lookup(v, "refs").([]any)
	if len(refs) > 0 {
		_, _ = fmt.Fprintln(a.Stdout, "References:")
		for _, r := range refs {
			if m, ok := r.(map[string]any); ok {
				_, _ = fmt.Fprintln(a.Stdout, "  "+refText(m))
			}
		}
	}
	links, _ := lookup(v, "links").([]any)
	if len(links) > 0 {
		_, _ = fmt.Fprintln(a.Stdout, "Links:")
		for _, l := range links {
			u, _ := lookup(l, "url").(string)
			t, _ := lookup(l, "title").(string)
			_, _ = fmt.Fprintln(a.Stdout, "  "+strings.TrimSpace(plain(u)+" "+plain(t)))
		}
	}
	cycles, _ := lookup(v, "cycles").([]any)
	if len(cycles) > 0 {
		_, _ = fmt.Fprintln(a.Stdout, "Cycles:")
		for _, c := range cycles {
			line := "  " + cell(lookup(c, "done_at")) + " by " + cell(lookup(c, "done_by"))
			if due := lookup(c, "due_at"); due != nil {
				line += ", due " + cell(due)
			}
			if comment, _ := lookup(c, "comment").(string); comment != "" {
				line += ": " + firstLine(plainText(comment))
			}
			_, _ = fmt.Fprintln(a.Stdout, line)
		}
	}
	if d, _ := lookup(v, "description").(string); strings.TrimSpace(d) != "" {
		_, _ = fmt.Fprintln(a.Stdout, "\n"+strings.TrimRight(plainText(d), "\n"))
	}
	return nil
}

// noteActionCommand is a command on one note, by its ID, without a body:
// get, archive, reopen and delete.
func noteActionCommand(name, summary string, ops noteOps, method, done string) *command {
	var platform bool
	c := &command{
		name: name, args: "<note>", nargs: 1, summary: summary, ops: []string{ops.project, ops.platform},
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&platform, "platform", false, "a platform note, rather than one of the project")
		},
		run: func(ctx context.Context, a *app, in call) error {
			check := ""
			if method != "GET" {
				check = "labctl note get " + in.args[0]
			}
			res, err := a.do(ctx, ops.of(platform), map[string]string{"note_id": in.args[0]}, nil, nil, check)
			if err != nil {
				return err
			}
			if done != "" {
				if a.opts.output == "table" {
					_, err = fmt.Fprintln(a.Stdout, done)
				}
				return err
			}
			return a.printResource(res.Body, noteInfo, printNote)
		},
	}
	if done == "" {
		c.shows = noteInfo
	}
	return c
}

// noteContent are the flags of a note's content and its date, of create and
// update.
type noteContent struct {
	title, description, file string
	refs, labels, links      stringList
	due, lead, repeat        string
	alert                    bool
}

func (c *noteContent) define(fs *flag.FlagSet) {
	fs.StringVar(&c.title, "title", "", "the note's `title`")
	fs.StringVar(&c.description, "description", "", "the note's `description`, in Markdown")
	fs.StringVar(&c.file, "file", "", "read the description from this `file`, in Markdown, or from stdin for -")
	fs.StringVar(&c.file, "f", "", "the same as --file")
	fs.Var(&c.refs, "ref", "a `resource` that the note is about, as type:name or type:ID (may be given more than once)")
	fs.Var(&c.labels, "label", "a `label`, such as secret-rotation (may be given more than once)")
	fs.Var(&c.links, "link", "a `link` outside mylab: a URL, a URL then a title, or text alone, such as a file that a script reads (may be given more than once)")
	fs.StringVar(&c.due, "due", "", "when the note is due, a `time`: RFC 3339, such as 2027-12-09T17:59:00Z, or a day, 2027-12-09, at midnight UTC")
	fs.BoolVar(&c.alert, "alert", false, "raise the alert reminder_due ahead of the date, at its lead times")
	fs.StringVar(&c.lead, "lead", "", "the alert's lead `times`, comma-separated, in days, hours or minutes: 30d,7d,1d without it")
	fs.StringVar(&c.repeat, "repeat", "", "how often the date repeats, in months or days, such as 12mo or 90d: done moves it on, and the note stays open")
}

// body returns the fields of the content that the command line gave.
func (c *noteContent) body(ctx context.Context, a *app, in call) (map[string]any, error) {
	body := map[string]any{}
	if in.set["title"] {
		body["title"] = c.title
	}
	switch {
	case in.set["description"] && (in.set["file"] || in.set["f"]):
		return nil, usagef("give --description or --file, not both")
	case in.set["description"]:
		body["description"] = c.description
	case in.set["file"] || in.set["f"]:
		b, err := a.readFile(c.file)
		if err != nil {
			return nil, err
		}
		body["description"] = string(b)
	}
	if in.set["ref"] {
		refs := make([]map[string]string, len(c.refs))
		for i, r := range c.refs {
			kind, id, err := a.noteRef(ctx, r)
			if err != nil {
				return nil, err
			}
			refs[i] = map[string]string{"type": kind, "id": id}
		}
		body["refs"] = refs
	}
	if in.set["label"] {
		body["labels"] = []string(c.labels)
	}
	if in.set["link"] {
		links := make([]map[string]string, len(c.links))
		for i, l := range c.links {
			links[i] = linkOf(l)
		}
		body["links"] = links
	}
	if in.set["due"] {
		t, err := noteTime("--due", c.due)
		if err != nil {
			return nil, err
		}
		body["due_at"] = t
	}
	if in.set["alert"] {
		body["alert"] = c.alert
	}
	if in.set["lead"] {
		lead := []string{}
		for l := range strings.SplitSeq(c.lead, ",") {
			if l = strings.TrimSpace(l); l != "" {
				lead = append(lead, l)
			}
		}
		body["lead"] = lead
	}
	if in.set["repeat"] {
		body["repeat"] = c.repeat
	}
	return body, nil
}

// linkOf returns a --link: a URL, which ends at the first space, with the
// rest its title, or text alone.
func linkOf(s string) map[string]string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		u, title, _ := strings.Cut(s, " ")
		return map[string]string{"url": u, "title": strings.TrimSpace(title)}
	}
	return map[string]string{"title": s}
}

// noteCreateCommand creates a note.
func noteCreateCommand() *command {
	var (
		platform bool
		c        noteContent
	)
	ops := noteOps{"create-project-note", "create-platform-note"}
	return &command{
		name: "create", summary: "Create a note of the project, or of the platform", ops: []string{ops.project, ops.platform},
		shows: noteInfo,
		doc: `It creates an open note of the project, or with --platform of the platform,
which needs platform_notes.manage. ` + noteRefDoc + `

--due gives it a date, which --alert makes raise the alert reminder_due ahead
of time: a warning at its first lead time, which changes at each further
one, and critical once the date has passed. --lead sets the lead times, 30d,
7d and 1d without it. --repeat 12mo makes the date move on by 12 months each
time that the note is marked done.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&platform, "platform", false, "a platform note, rather than one of the project")
			c.define(fs)
		},
		run: func(ctx context.Context, a *app, in call) error {
			if !in.set["title"] {
				return usagef("--title is required")
			}
			body, err := c.body(ctx, a, in)
			if err != nil {
				return err
			}
			check := "labctl note list"
			if platform {
				check += " --platform"
			}
			res, err := a.do(ctx, ops.of(platform), nil, nil, body, check)
			if err != nil {
				return err
			}
			return a.printResource(res.Body, noteInfo, printNote)
		},
	}
}

// noteUpdateCommand changes a note.
func noteUpdateCommand() *command {
	var (
		platform                  bool
		noRefs, noLabels, noLinks bool
		noDue, noAlert, noRepeat  bool
		c                         noteContent
	)
	ops := noteOps{"update-project-note", "update-platform-note"}
	return &command{
		name: "update", args: "<note>", nargs: 1, summary: "Change a note", ops: []string{ops.project, ops.platform},
		shows: noteInfo,
		doc: `It changes what the flags give. --ref, --label and --link replace the
note's references, labels and links; --no-refs, --no-labels and --no-links
clear them. ` + noteRefDoc + `

--due changes the note's date, and --no-due removes it, with its alert and
its repeat. --alert turns the alert on, with its lead times, 30d, 7d and 1d
unless --lead gives others, and --no-alert turns it off. --no-repeat makes
the date not repeat.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&platform, "platform", false, "a platform note, rather than one of the project")
			c.define(fs)
			fs.BoolVar(&noRefs, "no-refs", false, "no references")
			fs.BoolVar(&noLabels, "no-labels", false, "no labels")
			fs.BoolVar(&noLinks, "no-links", false, "no links")
			fs.BoolVar(&noDue, "no-due", false, "no date, which removes the alert and the repeat too")
			fs.BoolVar(&noAlert, "no-alert", false, "no alert: the date is only shown")
			fs.BoolVar(&noRepeat, "no-repeat", false, "the date doesn't repeat")
		},
		run: func(ctx context.Context, a *app, in call) error {
			body, err := c.body(ctx, a, in)
			if err != nil {
				return err
			}
			for _, clear := range []struct {
				field, flag string
				no          bool
			}{{"refs", "ref", noRefs}, {"labels", "label", noLabels}, {"links", "link", noLinks}} {
				if !clear.no {
					continue
				}
				if _, given := body[clear.field]; given {
					return usagef("give --%s or --no-%s, not both", clear.flag, clear.field)
				}
				body[clear.field] = []any{}
			}
			for _, clear := range []struct {
				field, flag, no string
				set             bool
				value           any
			}{
				{"due_at", "due", "no-due", noDue, ""}, {"alert", "alert", "no-alert", noAlert, false},
				{"repeat", "repeat", "no-repeat", noRepeat, ""},
			} {
				if !clear.set {
					continue
				}
				if _, given := body[clear.field]; given {
					return usagef("give --%s or --%s, not both", clear.flag, clear.no)
				}
				body[clear.field] = clear.value
			}
			if len(body) == 0 {
				return usagef("nothing to change: give a flag")
			}
			res, err := a.do(ctx, ops.of(platform), map[string]string{"note_id": in.args[0]}, nil, body,
				"labctl note get "+in.args[0])
			if err != nil {
				return err
			}
			return a.printResource(res.Body, noteInfo, printNote)
		},
	}
}

// noteDoneCommand marks a note done.
func noteDoneCommand() *command {
	var (
		platform bool
		comment  string
	)
	ops := noteOps{"mark-project-note-done", "mark-platform-note-done"}
	return &command{
		name: "done", args: "<note>", nargs: 1, summary: "Mark an open note done, with what was done",
		ops: []string{ops.project, ops.platform}, shows: noteInfo,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&platform, "platform", false, "a platform note, rather than one of the project")
			fs.StringVar(&comment, "comment", "", "what was done, which stays on the note as knowledge for the next time")
		},
		run: func(ctx context.Context, a *app, in call) error {
			res, err := a.do(ctx, ops.of(platform), map[string]string{"note_id": in.args[0]}, nil,
				map[string]any{"comment": comment}, "labctl note get "+in.args[0])
			if err != nil {
				return err
			}
			return a.printResource(res.Body, noteInfo, printNote)
		},
	}
}

// isLinkedNote reports whether v is a note as a resource's get lists it
// (NOTE-03): {id, scope, title, state, due_at}.
func isLinkedNote(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	_, title := m["title"].(string)
	_, state := m["state"].(string)
	_, scope := m["scope"].(string)
	_, due := m["due_at"]
	return title && state && scope && due
}

// noteText returns a note as a resource's get prints it: its title, with
// its date, and done when it is, such as "Rotate the backup key (due
// 2027-12-09)".
func noteText(m map[string]any) string {
	title, _ := m["title"].(string)
	var about []string
	if due, _ := m["due_at"].(string); due != "" {
		if t, err := time.Parse(time.RFC3339Nano, due); err == nil {
			about = append(about, "due "+t.UTC().Format(time.DateOnly))
		}
	}
	if m["state"] == "done" {
		about = append(about, "done")
	}
	if m["scope"] == "platform" {
		about = append(about, "platform")
	}
	if len(about) == 0 {
		return plain(title)
	}
	return plain(title) + " (" + strings.Join(about, ", ") + ")"
}

// withNotes returns the lines of a resource's get with its notes (NOTE-03),
// before its content, which ends it.
func withNotes(cs []column) []column {
	notes := column{"Notes", "notes"}
	if n := len(cs); n > 0 && cs[n-1].path == "content" {
		return append(slices.Clone(cs[:n-1]), notes, cs[n-1])
	}
	return append(slices.Clone(cs), notes)
}

// noteTimelineCommand lists what happened to a note and to the resources
// that it references (NOTE-03).
func noteTimelineCommand() *command {
	var (
		platform bool
		p        pageFlags
	)
	ops := noteOps{"list-project-note-timeline", "list-platform-note-timeline"}
	return &command{
		name: "timeline", args: "<note>", nargs: 1, ops: []string{ops.project, ops.platform}, shows: timelineCols,
		summary: "List what happened to a note and to the resources that it references, newest first",
		doc: `It lists the note's own events, and the audit log's events about the
resources that it references, such as variable.updated or variable.deleted,
with who did it and when: those of a project's note with audit.read in the
project, and those of a platform note with audit.read_all. Without it, it
lists the note's own.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&platform, "platform", false, "a platform note, rather than one of the project")
			p.define(fs)
		},
		run: func(ctx context.Context, a *app, in call) error {
			return a.pages(ctx, api.ByID(ops.of(platform)), map[string]string{"note_id": in.args[0]}, url.Values{}, in, p,
				timelineCols, func(items []any) []any { return items })
		},
	}
}
