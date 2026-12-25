package web

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/platform/docs"
)

// Notes (UI-41, DESIGN §13): the board of every note that the viewer may
// read, GET /notes; the platform's notes under Administration,
// /admin/notes, for holders of platform_notes.read; a project's, Notes in
// its side navigation, /projects/{id}/notes, for holders of notes.read; a
// note's page, with its description rendered as the docs render a page;
// the editor; done, archive, reopen and delete; and the notes about a
// resource on its page (notesbox.go). The API is NOTE-01's.

// The notes' messages of the 403 page.
const (
	projectNotesNotAllowed  = "Reading a project's notes requires the permission notes.read."
	manageNotesNotAllowed   = "Changing a project's notes requires the permission notes.manage."
	platformNotesNotAllowed = "Reading the platform's notes requires the permission platform_notes.read, which admins hold."
	managePlatformNotesNot  = "Changing the platform's notes requires the permission platform_notes.manage, which admins hold."
)

// The notes' paths that aren't in a project.
const (
	notesBoardPath = "/notes"
	adminNotesPath = "/admin/notes"
)

// The states of a note.
const (
	noteOpen     = "open"
	noteDone     = "done"
	noteArchived = "archived"
)

// notesPageSize is how many notes a page of a list shows.
const notesPageSize = 50

// apiNote is a note, as the API shows it (NOTE-01). The UI leaves out who
// created, changed, marked done and archived it: they're user IDs, which
// only the holders of users.read can look up.
type apiNote struct {
	ID string `json:"id"`
	// Scope is platform or project, and ProjectID the project's, or nil.
	Scope       string        `json:"scope"`
	ProjectID   *string       `json:"project_id"`
	Title       string        `json:"title"`
	Description string        `json:"description"`
	Labels      []string      `json:"labels"`
	Refs        []apiNoteRef  `json:"refs"`
	Links       []apiNoteLink `json:"links"`
	// State is open, done or archived.
	State string `json:"state"`
	// DoneAt and DoneComment are when it was last marked done, and what
	// was done, while it's done, or archived after; else nil.
	DoneAt      *time.Time `json:"done_at"`
	DoneComment *string    `json:"done_comment"`
	ArchivedAt  *time.Time `json:"archived_at"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	// DueAt is when it's due, or nil (NOTE-02). With Alert, the date
	// raises reminder_due at each of its lead times before it, such as
	// 30d, 7d and 1d, the longest first; Repeat, such as 12mo, moves the
	// date on each time that it's done.
	DueAt  *time.Time `json:"due_at"`
	Alert  bool       `json:"alert"`
	Lead   []string   `json:"lead"`
	Repeat *string    `json:"repeat"`
	// SuggestDone and SuggestArchive are NOTE-03's suggestions: a
	// referenced resource changed in its lead time, or every reference is
	// deleted.
	SuggestDone    bool `json:"suggest_done"`
	SuggestArchive bool `json:"suggest_archive"`
	// Cycles are its latest cycles, newest first, which only the
	// operations on one note answer with: each done, with its date then.
	Cycles []apiNoteCycle `json:"cycles"`
}

// apiNoteCycle is a time that a note was marked done (NOTE-02): with the
// date that it had then, or nil, and what was done.
type apiNoteCycle struct {
	DueAt   *time.Time `json:"due_at"`
	DoneAt  time.Time  `json:"done_at"`
	Comment string     `json:"comment"`
}

// apiLinkedNote is a note that references a resource, as the resource's
// get shows it (NOTE-03): open and done ones, open first.
type apiLinkedNote struct {
	ID    string     `json:"id"`
	Scope string     `json:"scope"`
	Title string     `json:"title"`
	State string     `json:"state"`
	DueAt *time.Time `json:"due_at"`
}

// apiNoteRef is a reference of a note to a resource, as the viewer sees it:
// its name now; deleted once it's gone; or hidden, its type alone, for a
// viewer who may not read resources of its type.
type apiNoteRef struct {
	Type string  `json:"type"`
	ID   string  `json:"id"`
	Name *string `json:"name"`
	// ProjectID is the project of a platform note's resource that belongs
	// to one, such as a worker; else nil.
	ProjectID *string `json:"project_id"`
	Deleted   bool    `json:"deleted"`
	Hidden    bool    `json:"hidden"`
}

// apiNoteLink is a link outside mylab: a URL, a title, or both.
type apiNoteLink struct {
	URL   string `json:"url,omitempty"`
	Title string `json:"title,omitempty"`
}

// apiNoteRefKey names a resource that a note references, in a request.
type apiNoteRefKey struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// noteScope is where notes are: the platform's, or a project's.
type noteScope struct {
	// project is the project whose notes they are, or nil for the
	// platform's.
	project *apiProject
}

// projectNoteScope returns the scope of the project's notes.
func projectNoteScope(p apiProject) noteScope { return noteScope{project: &p} }

func (sc noteScope) isPlatform() bool { return sc.project == nil }

// projectID is the scope's project's ID, or "" for the platform's.
func (sc noteScope) projectID() string {
	if sc.project == nil {
		return ""
	}
	return sc.project.ID
}

// apiPath is the API's path of the scope's notes.
func (sc noteScope) apiPath() string {
	if sc.project == nil {
		return "/platform-notes"
	}
	return "/projects/" + url.PathEscape(sc.project.ID) + "/notes"
}

func (sc noteScope) apiNotePath(id string) string { return sc.apiPath() + "/" + url.PathEscape(id) }

// path is the path of the scope's list of notes, below which are its
// notes' pages and its editor.
func (sc noteScope) path() string {
	if sc.project == nil {
		return adminNotesPath
	}
	return sc.project.notesPath()
}

func (sc noteScope) notePath(id string) string { return sc.path() + "/" + url.PathEscape(id) }
func (sc noteScope) newPath() string           { return sc.path() + "/new" }

// newPathWith returns the path of the editor of a new note that references
// the resource: "type:id".
func (sc noteScope) newPathWith(ref string) string {
	return sc.newPath() + "?" + url.Values{"ref": {ref}}.Encode()
}

// canRead and canManage report whether perms read, and change, the
// scope's notes.
func (sc noteScope) canRead(perms myPermissions) bool {
	if sc.project == nil {
		return perms.can("platform_notes.read")
	}
	return perms.canInProject("notes.read")
}

func (sc noteScope) canManage(perms myPermissions) bool {
	if sc.project == nil {
		return perms.can("platform_notes.manage")
	}
	return perms.canInProject("notes.manage")
}

// readNotAllowed and manageNotAllowed are the messages of the 403 page.
func (sc noteScope) readNotAllowed() string {
	if sc.project == nil {
		return platformNotesNotAllowed
	}
	return projectNotesNotAllowed
}

func (sc noteScope) manageNotAllowed() string {
	if sc.project == nil {
		return managePlatformNotesNot
	}
	return manageNotesNotAllowed
}

// title is the title of the scope's list.
func (sc noteScope) title() string {
	if sc.project == nil {
		return "Platform notes"
	}
	return "Notes"
}

// noteLabel says which kind of note it is: "Platform note", or "Note".
func (sc noteScope) noteLabel() string {
	if sc.project == nil {
		return "Platform note"
	}
	return "Note"
}

func (p apiProject) notesPath() string { return projectPath(p.ID) + "/notes" }

// scopeOf returns the scope of the note n, whose project is in projects,
// by ID, or a project of that ID alone when it isn't.
func scopeOf(n apiNote, projects map[string]apiProject) noteScope {
	if n.ProjectID == nil {
		return noteScope{}
	}
	p, ok := projects[*n.ProjectID]
	if !ok {
		p = apiProject{ID: *n.ProjectID}
	}
	return noteScope{project: &p}
}

// notesPage returns a page of the notes at path, the board's or a scope's,
// with the query's filters.
func (c *apiClient) notesPage(path string, q url.Values) (apiPage[apiNote], error) {
	var page apiPage[apiNote]
	err := c.call(http.MethodGet, path+"?"+q.Encode(), nil, &page)
	return page, err
}

func (c *apiClient) note(sc noteScope, id string) (apiNote, error) {
	var n apiNote
	err := c.call(http.MethodGet, sc.apiNotePath(id), nil, &n)
	return n, err
}

func (c *apiClient) createNote(sc noteScope, body map[string]any) (apiNote, error) {
	var n apiNote
	err := c.call(http.MethodPost, sc.apiPath(), body, &n)
	return n, err
}

func (c *apiClient) updateNote(sc noteScope, id string, body map[string]any) (apiNote, error) {
	var n apiNote
	err := c.call(http.MethodPatch, sc.apiNotePath(id), body, &n)
	return n, err
}

// noteAction posts done, archive or reopen of the note, with body, done's
// comment, or nil.
func (c *apiClient) noteAction(sc noteScope, id, action string, body any) (apiNote, error) {
	var n apiNote
	err := c.call(http.MethodPost, sc.apiNotePath(id)+"/"+action, body, &n)
	return n, err
}

func (c *apiClient) deleteNote(sc noteScope, id string) error {
	return c.call(http.MethodDelete, sc.apiNotePath(id), nil, nil)
}

// noteHandler is the handler of a page of notes of a scope.
type noteHandler func(w http.ResponseWriter, r *http.Request, v *viewer, sc noteScope)

// platformNotes returns the handler of a page of the platform's notes,
// for signed-in users.
func (s *server) platformNotes(h noteHandler) http.HandlerFunc {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, v *viewer) {
		h(w, r, v, noteScope{})
	})
}

// projectNotes returns the handler of a page of a project's notes.
func (s *server) projectNotes(h noteHandler) http.HandlerFunc {
	return s.inProject(func(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
		h(w, r, v, projectNoteScope(proj))
	})
}

// noteStateStatus returns the status and the label of a note's state.
func noteStateStatus(state string) (status, string) {
	switch state {
	case noteDone:
		return statusSuccess, "Done"
	case noteArchived:
		return statusInactive, "Archived"
	}
	return statusPending, "Open"
}

// noteFilter is the filters of a list of notes: q, a search; scope,
// platform or project, and project, a project's ID, on the board; label;
// state; due, which dates (noteDueWindows); sort, "" for what's due first
// or updated for the newest change first; and the page's cursor, which is
// of its sort.
type noteFilter struct {
	q, scope, project, label, state, due, sort, cursor string
}

// The states that the lists' filter has: "" is the open and done notes.
var noteFilterStates = []string{noteOpen, noteDone, noteArchived, "all"}

// noteDueWindows are the filter of the notes' dates: how far from now the
// API's due_before is, by the filter's value. "dated" has a date at all,
// and "now" one that has passed. The API has no filter of the notes
// without a date: what's due first puts them last.
var noteDueWindows = map[string]time.Duration{"now": 0, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}

// noteDueForever is due_before for the notes with a date at all.
var noteDueForever = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)

// noteFilterOf returns the filter of the query q, for the board when board
// is true: a value that isn't one of a select's is left out.
func noteFilterOf(q url.Values, board bool) noteFilter {
	f := noteFilter{q: strings.TrimSpace(q.Get("q")), label: strings.TrimSpace(q.Get("label")), state: q.Get("state"),
		due: q.Get("due"), sort: q.Get("sort"), cursor: q.Get("cursor")}
	if !slices.Contains(noteFilterStates, f.state) {
		f.state = ""
	}
	if _, ok := noteDueWindows[f.due]; !ok && f.due != "dated" {
		f.due = ""
	}
	if f.sort != "updated" {
		f.sort = ""
	}
	if board {
		f.project = q.Get("project")
		if f.scope = q.Get("scope"); f.scope != "platform" && f.scope != "project" {
			f.scope = ""
		}
		if f.scope == "platform" {
			f.project = ""
		}
	}
	return f
}

// query returns the filter as the page's query, which has only what's set.
func (f noteFilter) query() url.Values {
	q := url.Values{}
	for _, kv := range [][2]string{{"q", f.q}, {"scope", f.scope}, {"project", f.project}, {"label", f.label},
		{"state", f.state}, {"due", f.due}, {"sort", f.sort}, {"cursor", f.cursor}} {
		if kv[1] != "" {
			q.Set(kv[0], kv[1])
		}
	}
	return q
}

// apiQuery returns the filter as the API's query, at now, with the page's
// size: what's due first, unless the filter sorts by the last change.
func (f noteFilter) apiQuery(now time.Time) url.Values {
	q := url.Values{"limit": {strconv.Itoa(notesPageSize)}, "sort": {cmp.Or(f.sort, "due")}}
	for _, kv := range [][2]string{{"q", f.q}, {"scope", f.scope}, {"project_id", f.project}, {"label", f.label},
		{"state", f.state}, {"cursor", f.cursor}} {
		if kv[1] != "" {
			q.Set(kv[0], kv[1])
		}
	}
	if d, ok := noteDueWindows[f.due]; ok {
		q.Set("due_before", now.Add(d).UTC().Format(time.RFC3339))
	} else if f.due == "dated" {
		q.Set("due_before", noteDueForever.Format(time.RFC3339))
	}
	return q
}

// filtered reports whether a filter other than the search is set.
func (f noteFilter) filtered() bool {
	return f.scope != "" || f.project != "" || f.label != "" || f.state != "" || f.due != "" || f.sort != ""
}

// notesListView is a list of notes: the board, or a scope's.
type notesListView struct {
	// scope is the list's scope, or nil for the board.
	scope *noteScope
	notes []apiNote
	// projects are the projects that the viewer sees, by ID, which the
	// board's Scope column names, and its filter lists.
	projects     map[string]apiProject
	projectOrder []apiProject
	filter       noteFilter
	// next is the API's cursor of the next page, or "".
	next string
	// now is when the page renders, which the notes' dates' statuses are
	// of.
	now time.Time
	// canManage says that the viewer may create a note of the scope, and
	// platform that they read the platform's notes, which the board's
	// scope filter has then.
	canManage, platform bool
	// q, label, scopeField, projectField and state are the filters'
	// fields.
	q, label                                    formField
	scopeField, projectField, states, due, sort selectField
	failed                                      *alert
}

// newNotesListView returns the view of a list of notes, for the scope, or
// for the board when sc is nil, with the query's filters.
func newNotesListView(sc *noteScope, q url.Values, perms myPermissions) notesListView {
	v := notesListView{scope: sc, filter: noteFilterOf(q, sc == nil), platform: perms.can("platform_notes.read"),
		now: time.Now()}
	if sc != nil {
		v.canManage = sc.canManage(perms)
	}
	v.q = formField{id: "notes-q", name: "q", label: "Search", kind: "search", value: v.filter.q,
		hint: "A word of the title, the description or a label. A search finds archived notes too, unless the state says otherwise."}
	v.label = formField{id: "notes-label", name: "label", label: "Label", kind: "text", value: v.filter.label, verbatim: true,
		hint: "One label, such as secret-rotation."}
	v.states = selectField{id: "notes-state", name: "state", label: "State", value: v.filter.state, options: []selectOption{
		{value: "", label: "Open and done"}, {value: noteOpen, label: "Open"}, {value: noteDone, label: "Done"},
		{value: noteArchived, label: "Archived"}, {value: "all", label: "All, archived too"},
	}}
	v.due = selectField{id: "notes-due", name: "due", label: "Date", value: v.filter.due, options: []selectOption{
		{value: "", label: "Any, or none"}, {value: "dated", label: "With a date"}, {value: "now", label: "Due by now"},
		{value: "7d", label: "Due within 7 days"}, {value: "30d", label: "Due within 30 days"},
	}, hint: "Due within counts those whose date has passed too: State Open leaves out what's done."}
	v.sort = selectField{id: "notes-sort", name: "sort", label: "Order", value: v.filter.sort, options: []selectOption{
		{value: "", label: "What's due first"}, {value: "updated", label: "Newest change first"},
	}, hint: "What's due first puts the notes without a date last, each newest change first."}
	v.scopeField = selectField{id: "notes-scope", name: "scope", label: "Scope", value: v.filter.scope, options: []selectOption{
		{value: "", label: "All"}, {value: "platform", label: "Platform"}, {value: "project", label: "Projects"},
	}}
	return v
}

// withProjects sets the projects that the board names, and that its filter
// lists.
func (v *notesListView) withProjects(projects []apiProject) {
	v.projects, v.projectOrder = map[string]apiProject{}, projects
	v.projectField = selectField{id: "notes-project", name: "project", label: "Project", value: v.filter.project,
		options: []selectOption{{value: "", label: "All"}}, hint: "Only its notes: those of the projects in which you hold notes.read."}
	for _, p := range projects {
		v.projects[p.ID] = p
		v.projectField.options = append(v.projectField.options, selectOption{value: p.ID, label: p.Name})
	}
}

// basePath is the path of the list, without a query.
func (v notesListView) basePath() string {
	if v.scope == nil {
		return notesBoardPath
	}
	return v.scope.path()
}

// pathOf returns the path of the page of the list that f shows.
func (v notesListView) pathOf(f noteFilter) string {
	if q := f.query().Encode(); q != "" {
		return v.basePath() + "?" + q
	}
	return v.basePath()
}

// title is the list's title.
func (v notesListView) title() string {
	if v.scope == nil {
		return "Notes"
	}
	return v.scope.title()
}

// intro is the line under the list's title.
func (v notesListView) intro() string {
	switch {
	case v.scope == nil && v.platform:
		return "Every note that you may read: the platform's, and those of the projects. A note says what something is, why it's there, and what will need doing, and links the resources that it's about."
	case v.scope == nil:
		return "The notes of the projects in which you may read them. A note says what something is, why it's there, and what will need doing, and links the resources that it's about."
	case v.scope.isPlatform():
		return "The platform's notes: about its variables and playbooks, the users, the projects, and any project's workers and join tokens. Only admins read them."
	}
	return "The project's notes: what its resources are, why they're there, and what will need doing."
}

// filtersOpen reports whether the filters' disclosure starts open.
func (v notesListView) filtersOpen() bool { return v.filter.filtered() || v.failed != nil }

// clearPath is the list without filters, but its search.
func (v notesListView) clearPath() string { return v.pathOf(noteFilter{q: v.filter.q}) }

// morePath returns the path of the next page, or "" on the last.
func (v notesListView) morePath() string {
	if v.next == "" {
		return ""
	}
	f := v.filter
	f.cursor = v.next
	return v.pathOf(f)
}

// firstPath returns the path of the first page, or "" on the first.
func (v notesListView) firstPath() string {
	if v.filter.cursor == "" {
		return ""
	}
	f := v.filter
	f.cursor = ""
	return v.pathOf(f)
}

// empty says what the list lacks.
func (v notesListView) empty() string {
	switch {
	case v.filter.cursor != "":
		return "There are no more notes."
	case v.filter.q != "" || v.filter.filtered():
		return "No notes match."
	case v.scope == nil:
		return "There are no notes yet. A project's Notes, in its side navigation, adds one."
	case v.canManage:
		return "There are no notes yet. New note adds one."
	}
	return "There are no notes yet."
}

// scopeOfNote returns the scope of the note n of the list.
func (v notesListView) scopeOfNote(n apiNote) noteScope {
	if v.scope != nil {
		return *v.scope
	}
	return scopeOf(n, v.projects)
}

// scopeName names the scope of the note on the board: Platform, or its
// project's name.
func (v notesListView) scopeName(n apiNote) string {
	sc := v.scopeOfNote(n)
	if sc.isPlatform() {
		return "Platform"
	}
	return cmp.Or(sc.project.Name, sc.project.ID)
}

// cols returns the classes of the list's columns: the board's have Scope.
func (v notesListView) cols() string {
	if v.scope == nil {
		return "note-cols"
	}
	return "note-cols note-cols-scoped"
}

// placeError puts a filter that the API refused under its field, or above
// the filters, and returns the notice.
func (v *notesListView) placeError(s *server, r *http.Request, err error) alert {
	if fields, _, ok := validationErrors(queryErrors(err)); ok {
		n := 0
		for name, msg := range fields {
			switch name {
			case "q":
				v.q.err, n = fieldError(v.q.label, msg), n+1
			case "label":
				v.label.err, n = fieldError(v.label.label, msg), n+1
			}
		}
		if n > 0 {
			return alert{kind: noticeError, title: "Filters not applied.", message: fixBelow(n)}
		}
	}
	a, _ := s.failure(r, err)
	a.title = "Filters not applied."
	return a
}

// queryErrors returns err with its errors of the query as if they were of
// the body, which validationErrors reads.
func queryErrors(err error) error {
	e, ok := asAPIError(err)
	if !ok {
		return err
	}
	c := *e
	c.fields = nil
	for _, f := range e.fields {
		f.Location = "body." + strings.TrimPrefix(f.Location, "query.")
		c.fields = append(c.fields, f)
	}
	return &c
}

// notesBoard serves GET /notes: every note that the viewer may read, of
// the platform and of the projects, with the query's filters, a page at a
// time.
func (s *server) notesBoard(w http.ResponseWriter, r *http.Request, v *viewer) {
	lv := newNotesListView(nil, r.URL.Query(), v.perms)
	projects, err := v.api.projects()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv.withProjects(projects)
	s.serveNotesList(w, r, v, lv, notesBoardPath)
}

// noteList serves GET …/notes: the scope's notes, with the query's
// filters, a page at a time.
func (s *server) noteList(w http.ResponseWriter, r *http.Request, v *viewer, sc noteScope) {
	if !sc.canRead(v.perms) {
		s.notAllowed(w, r, v, sc.readNotAllowed())
		return
	}
	s.serveNotesList(w, r, v, newNotesListView(&sc, r.URL.Query(), v.perms), sc.apiPath())
}

// serveNotesList serves a page of the list lv, from the API's apiPath. A
// query that isn't as the page's links write it, such as the filters'
// form's, which sends the fields that are empty too, goes to the page's own
// path. A filter that the API refuses gets the page with its error, and no
// notes.
func (s *server) serveNotesList(w http.ResponseWriter, r *http.Request, v *viewer, lv notesListView, apiPath string) {
	if lv.filter.query().Encode() != r.URL.RawQuery {
		http.Redirect(w, r, lv.pathOf(lv.filter), http.StatusSeeOther) //nolint:gosec // G710: the path is the list's, whose project ID projectPath escapes, and its query is encoded, so it stays on this site.
		return
	}
	status := http.StatusOK
	page, err := v.api.notesPage(apiPath, lv.filter.apiQuery(time.Now()))
	switch {
	case err == nil:
		lv.notes = page.Items
		if page.NextCursor != nil {
			lv.next = *page.NextCursor
		}
	case isUnauthenticated(err) || statusOf(err) >= 500 || statusOf(err) == 0:
		s.failPage(w, r, v, err)
		return
	default:
		a := lv.placeError(s, r, err)
		lv.failed, status = &a, cmp.Or(statusOf(err), http.StatusUnprocessableEntity)
	}
	s.render(w, r, status, notesListPage(s.newPage(r, v, lv.title()), lv))
}

// notePageView is a note's page.
type notePageView struct {
	scope noteScope
	note  apiNote
	// html is the description, rendered.
	html string
	// projects names the projects of a platform note's references, by ID.
	projects  map[string]apiProject
	canManage bool
	// comment is the field of Mark done's comment.
	comment formField
	failed  *alert
	// now is when the page renders, which its date's status is of.
	now time.Time
	// alerts are the note's reminder_due alert while it's pending or
	// firing (NOTE-02), or nil.
	alerts *targetAlertsView
	// timeline is a page of the note's timeline (NOTE-03), timelineNext
	// the API's cursor of the next, or "", and timelineFailed why it can't
	// be read, or "".
	timeline       []apiTimelineEvent
	timelineAt     string
	timelineNext   string
	timelineFailed string
	// readsAudit says that the viewer reads the references' events too:
	// audit.read in the project, or audit.read_all for a platform note.
	readsAudit bool
}

// apiTimelineEvent is an event of a note's timeline (NOTE-03): an audit
// event about the note, or about a resource that it references, whose
// name, as the reference shows it now, the target has.
type apiTimelineEvent struct {
	ID         string     `json:"id"`
	OccurredAt time.Time  `json:"occurred_at"`
	Actor      auditActor `json:"actor"`
	Action     string     `json:"action"`
	Target     struct {
		Type string  `json:"type"`
		ID   string  `json:"id"`
		Name *string `json:"name"`
	} `json:"target"`
}

// timelinePageSize is how many events a page of a note's timeline shows.
const timelinePageSize = 50

// timelinePage returns a page of the note's timeline, from cursor.
func (c *apiClient) timelinePage(sc noteScope, id, cursor string) (apiPage[apiTimelineEvent], error) {
	q := url.Values{"limit": {strconv.Itoa(timelinePageSize)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var page apiPage[apiTimelineEvent]
	err := c.call(http.MethodGet, sc.apiNotePath(id)+"/timeline?"+q.Encode(), nil, &page)
	return page, err
}

// actorName says who did it: a user's email address, or what the actor is.
func (e apiTimelineEvent) actorName() string {
	return apiAuditEvent{Actor: e.Actor}.actorName()
}

// about says what the event is about: the note, or the referenced
// resource, by its type and its name now, or its ID once it's gone.
func (e apiTimelineEvent) about() string {
	if e.Target.Type == "note" {
		return "The note"
	}
	name := str(e.Target.Name)
	if name == "" {
		return refTypeLabel(e.Target.Type) + " " + e.Target.ID + ", deleted"
	}
	return refTypeLabel(e.Target.Type) + " " + name
}

// timelineMorePath returns the page of the note with the timeline's next
// events, or "".
func (v notePageView) timelineMorePath() string {
	if v.timelineNext == "" {
		return ""
	}
	return v.scope.notePath(v.note.ID) + "?" + url.Values{"timeline": {v.timelineNext}}.Encode() + "#note-timeline"
}

// noteAlerts returns the view of the note's reminder_due alert while it's
// pending or firing, on its page at r, or nil when there's none, or the
// viewer may not read it: alerts.read in the project, or, for a platform
// note's, which is of no project, alerts.read_all, which the API checks.
// One that can't be read is left out.
func (s *server) noteAlerts(r *http.Request, v *viewer, sc noteScope, id string) *targetAlertsView {
	q := url.Values{"target_type": {"note"}, "target_id": {id}, "silenced": {"show"},
		"since": {time.Now().UTC().Format(time.RFC3339)}}
	all, projects := alertsPath, []apiProject(nil)
	switch {
	case sc.project != nil && v.perms.canInProject("alerts.read"):
		q.Set("project_id", sc.project.ID)
		all, projects = sc.project.alertsPath(), []apiProject{*sc.project}
	case sc.project == nil:
	default:
		return nil
	}
	as, err := listAll[apiAlert](v.api, "/alerts?"+q.Encode())
	if err != nil {
		if !isUnauthenticated(err) {
			s.log.Warn("can't read a note's alerts", "note_id", id, "error", err.Error())
		}
		return nil
	}
	active := as[:0]
	for _, a := range as {
		if a.State != "resolved" && a.Target.Type == "note" && a.Target.ID == id {
			active = append(active, a)
		}
	}
	if len(active) == 0 {
		return nil
	}
	return &targetAlertsView{rows: rowsOf(active, projects), all: all, next: r.URL.RequestURI()}
}

// renderNoteText renders a note's description as the docs render a page,
// with the UI's icons and copy buttons in their places.
func renderNoteText(ctx context.Context, md string) (string, error) {
	h, err := docs.RenderText([]byte(md), "md-")
	if err != nil {
		return "", err
	}
	return decorateDocs(ctx, h)
}

// newCommentField returns the field of Mark done's comment.
func newCommentField(value string) formField {
	return formField{id: "note-comment", name: "comment", label: "What was done (optional)", rows: 3, value: value,
		hint: "It stays on the note, as knowledge for the next time: up to 10,000 characters."}
}

// loadNotePage returns the page of the note of the path, or answers why
// not, and ok is false.
func (s *server) loadNotePage(w http.ResponseWriter, r *http.Request, v *viewer, sc noteScope) (notePageView, bool) {
	if !sc.canRead(v.perms) {
		s.notAllowed(w, r, v, sc.readNotAllowed())
		return notePageView{}, false
	}
	n, err := v.api.note(sc, r.PathValue("note_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return notePageView{}, false
	}
	pv := notePageView{scope: sc, note: n, canManage: sc.canManage(v.perms), comment: newCommentField("")}
	if pv.html, err = renderNoteText(r.Context(), n.Description); err != nil {
		s.log.Error("can't render a note's description", "note_id", n.ID, "error", err.Error())
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return notePageView{}, false
	}
	if sc.isPlatform() && slices.ContainsFunc(n.Refs, func(ref apiNoteRef) bool { return ref.ProjectID != nil }) {
		pv.projects = projectsByID(s, r, v)
	}
	pv.now = time.Now()
	pv.alerts = s.noteAlerts(r, v, sc, n.ID)
	pv.readsAudit = sc.isPlatform() && v.perms.can("audit.read_all") || !sc.isPlatform() && v.perms.canInProject("audit.read")
	pv.timelineAt = r.URL.Query().Get("timeline")
	switch page, err := v.api.timelinePage(sc, n.ID, pv.timelineAt); {
	case err == nil:
		pv.timeline = page.Items
		if page.NextCursor != nil {
			pv.timelineNext = *page.NextCursor
		}
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return notePageView{}, false
	default:
		a, _ := s.failure(r, err)
		pv.timelineFailed = a.message
	}
	return pv, true
}

// projectsByID returns the projects that the viewer sees, by ID, or none
// when they can't be listed: the page names their IDs then.
func projectsByID(s *server, r *http.Request, v *viewer) map[string]apiProject {
	out := map[string]apiProject{}
	list, err := v.api.projects()
	if err != nil {
		if !isUnauthenticated(err) {
			s.log.Warn("can't list the projects of a note's references", "path", r.URL.Path, "error", err.Error())
		}
		return out
	}
	for _, p := range list {
		out[p.ID] = p
	}
	return out
}

// showNote serves GET …/notes/{note_id}: the note, with its description
// rendered, its references, links and labels, and for those who may change
// it, Edit, Mark done, Archive, Reopen and Delete.
func (s *server) showNote(w http.ResponseWriter, r *http.Request, v *viewer, sc noteScope) {
	pv, ok := s.loadNotePage(w, r, v, sc)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, notePage(s.newPage(r, v, pv.note.Title), pv))
}

// The actions of a note's page, as the API names them.
var noteActions = map[string]string{
	"done": "marked done", "archive": "archived", "reopen": "reopened",
}

// noteActionPost serves POST …/notes/{note_id}/{action}: done, with its
// comment, archive or reopen. It goes back to the note's page, with a flash
// that says what it did, or why not; a comment that the API refuses shows
// under its field.
func (s *server) noteActionPost(w http.ResponseWriter, r *http.Request, v *viewer, sc noteScope) {
	action := r.PathValue("action")
	did, ok := noteActions[action]
	if !ok {
		s.notFound(w, r, v)
		return
	}
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !sc.canManage(v.perms) {
		s.notAllowed(w, r, v, sc.manageNotAllowed())
		return
	}
	id := r.PathValue("note_id")
	var body any
	comment := lineFeeds(form.Get("comment"))
	if action == "done" && strings.TrimSpace(comment) != "" {
		body = map[string]string{"comment": comment}
	}
	_, err := v.api.noteAction(sc, id, action, body)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Note " + did + "."})
	case refused(err) || isUnauthenticated(err):
		s.failPage(w, r, v, err)
		return
	default:
		if fields, _, ok := validationErrors(err); ok && fields["comment"] != "" {
			pv, ok := s.loadNotePage(w, r, v, sc)
			if !ok {
				return
			}
			pv.comment = newCommentField(comment)
			pv.comment.err = fieldError("The comment", fields["comment"])
			pv.failed = &alert{kind: noticeError, title: "Note not marked done.", message: fixBelow(1)}
			s.render(w, r, http.StatusUnprocessableEntity, notePage(s.newPage(r, v, pv.note.Title), pv))
			return
		}
		a, _ := s.failure(r, err)
		a.title = "Note not " + did + "."
		s.setFlash(w, a)
	}
	http.Redirect(w, r, sc.notePath(id), http.StatusSeeOther) //nolint:gosec // G710: notePath escapes the IDs, so the path stays below the notes on this site.
}

// deleteNoteForm serves GET …/notes/{note_id}/delete: what goes, and
// Delete note.
func (s *server) deleteNoteForm(w http.ResponseWriter, r *http.Request, v *viewer, sc noteScope) {
	if !sc.canManage(v.perms) {
		s.notAllowed(w, r, v, sc.manageNotAllowed())
		return
	}
	n, err := v.api.note(sc, r.PathValue("note_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, deleteNotePage(s.newPage(r, v, "Delete note"), sc, n))
}

// deleteNote serves POST …/notes/{note_id}/delete: it deletes the note,
// and goes to the list.
func (s *server) deleteNote(w http.ResponseWriter, r *http.Request, v *viewer, sc noteScope) {
	if !sc.canManage(v.perms) {
		s.notAllowed(w, r, v, sc.manageNotAllowed())
		return
	}
	id := r.PathValue("note_id")
	if err := v.api.deleteNote(sc, id); err != nil {
		if refused(err) || isUnauthenticated(err) {
			s.failPage(w, r, v, err)
			return
		}
		a, _ := s.failure(r, err)
		a.title = "Note not deleted."
		s.setFlash(w, a)
		http.Redirect(w, r, sc.notePath(id), http.StatusSeeOther) //nolint:gosec // G710: notePath escapes the IDs, so the path stays below the notes on this site.
		return
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: "Note deleted.", message: "The audit log keeps its history."})
	http.Redirect(w, r, sc.path(), http.StatusSeeOther) //nolint:gosec // G710: the scope's path escapes the project's ID, so it stays on this site.
}

// text returns a link's text: its title, or its URL.
func (l apiNoteLink) text() string { return cmp.Or(l.Title, l.URL) }

// isURL reports whether the link goes somewhere: an http or https URL,
// which the API checks.
func (l apiNoteLink) isURL() bool {
	return strings.HasPrefix(l.URL, "http://") || strings.HasPrefix(l.URL, "https://")
}

// doneComment is the note's done comment, or "".
func (n apiNote) doneComment() string { return str(n.DoneComment) }
